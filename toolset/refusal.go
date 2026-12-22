package toolset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/tool"
)

// An engine's error is a code, a reason and details. A refusal is that and
// what is true now, the call that works next, and whether to try again
// (docs/workspace-1.md §3.6). This file is where the one becomes the other:
// each code the engine can answer a tool with has a row saying the
// contract's code for it and how its `now` and `next` are said. A code with
// no row is the engine's own failure to a caller, `internal`, and a test
// walks the engine's source and fails for a code that has neither a row nor
// a stated reason to have none.

// asked is what a refusal is about: the tool that was called and the
// server it was called on.
type asked struct {
	tool string
	s    *server
}

// row is how one engine code is said to a caller.
type row struct {
	// code is the contract's code.
	code string
	// now says what is true now, and next the call that works next. Either
	// may be nil: nowDefault and nextDefault then speak. reason, when set,
	// says the reason in place of the engine's own words.
	now    func(a asked, e *fault.Error) string
	next   func(a asked, e *fault.Error) string
	reason func(a asked, e *fault.Error) string
}

func fixed(s string) func(asked, *fault.Error) string {
	return func(asked, *fault.Error) string { return s }
}

// detail is the value of the first detail of e with that code, "" when it
// has none.
func detail(e *fault.Error, code string) string {
	for _, d := range e.Details {
		if d.Code == code {
			return d.Value
		}
	}
	return ""
}

// rows are the engine's codes a tool can meet, by the engine's code.
var rows = map[string]row{
	"req.invalid":        {code: contract.CodeParams},
	"req.invalid.params": {code: contract.CodeParams},
	"req.invalid.pattern": {code: contract.CodeParams,
		next: fixed("call again with a pattern in RE2 syntax (no backreferences, no lookaround)")},
	"req.invalid.path": {code: contract.CodePath,
		now:  func(a asked, _ *fault.Error) string { return "the workspace's root is " + a.s.root },
		next: fixed("name a path inside the root, relative to it")},
	"req.invalid.placeholder": {code: contract.CodePlaceholder,
		next: fixed("send the whole content, with nothing standing for text left out")},
	"req.invalid.binary_file": {code: contract.CodeBinary, now: fixed("the file is not text"), next: nextForBinary},
	"req.invalid.image":       {code: contract.CodeBinary, now: fixed("the file is an image, which this server does not return"), next: nextForBinary},
	"req.invalid.file_too_large": {code: contract.CodeTooLarge,
		next: fixed("read a part of it with offset and limit, or search it with grep")},
	"auth.forbidden": {code: contract.CodeForbiddenWrite,
		now:  fixed("the path is one no tool of this workspace writes"),
		next: fixed("make the change in another file, or ask a person to edit this one")},
	// a file tool's write of a protected path, or a commit or a push that
	// would carry one (the details say which: carry.go)
	"auth.forbidden.protected_path": {code: contract.CodeForbiddenWrite,
		now: func(_ asked, e *fault.Error) string {
			switch _, _, op := gitws.ProtectedIn(e); op {
			case "commit":
				return "nothing was committed: the index and the files are as they were"
			case "push":
				return "nothing was sent, and the remote's branch is where it was"
			case "checkout":
				return "the checkout was not made, and the tree is as it was"
			}
			return "the path is on the protected list, which no tool of this workspace writes"
		},
		next: protectedNext},
	"auth.forbidden.deny_read": {code: contract.CodeForbiddenRead,
		now:  fixed("the workspace's configuration hides this path from every tool and every listing"),
		next: fixed("work without this file, or ask the workspace's owner to change what is hidden")},
	"not_found.file": {code: contract.CodeNoFile,
		now: func(_ asked, e *fault.Error) string {
			var near []string
			for _, d := range e.Details {
				if d.Code == "nearest" {
					near = append(near, d.Value)
				}
			}
			if len(near) == 0 {
				return "no path in the workspace is near that name"
			}
			return "the nearest paths are " + strings.Join(near, ", ")
		},
		next: func(a asked, _ *fault.Error) string {
			return "call " + a.tool + " with one of the nearest paths, or find the file with " + a.s.oneOf(contract.ToolGlob, contract.ToolList, contract.ToolStat)
		}},
	"not_found.edit_match": {code: contract.CodeNoEditMatch, next: fixed("read the file, then send an old string copied from what it holds now")},
	"not_found.ref":        {code: contract.CodeNoRef, next: fixed("name a commit, a branch or a tag the repository has")},
	"not_found.process":    {code: contract.CodeNoProcess, next: fixed("list the processes, then name one of them")},
	// no snapshot could be taken: before a command, or a change with a
	// check, the owner said does not run without one, or before a restore. A
	// tree that was changing may be still shortly; one past the guard is not
	// tried again before its time
	engine.CodeNoSnapshot: {code: contract.CodeNoSnapshotTaken, now: noSnapshotNow, next: noSnapshotNext},
	engine.CodeProcessRunning: {code: contract.CodeProcessRunning, now: func(_ asked, e *fault.Error) string {
		return "running: " + detail(e, "running")
	}, next: fixed("end each with process_kill, or wait for it with process_wait until exit, then call again")},
	gitws.CodeSnapshotNotFound:  {code: contract.CodeNoSnapshot, now: fixed("nothing was put back"), next: fixed("list the snapshots that are kept, then name one of them")},
	"not_found.watch":           {code: contract.CodeParams, next: fixed("name a watch the process has, or give a pattern")},
	"not_found.artifact":        {code: contract.CodeNoFile, now: fixed("the workspace keeps nothing under that reference"), next: fixed("run the command again, or read its process's output")},
	"conflict.stale_read":       {code: contract.CodeVersion, next: fixed("read the file, then call again with the version that read returns")},
	"conflict.unread_overwrite": {code: contract.CodeVersionRequired, next: fixed("read the file, then call again with the version that read returns")},
	files.CodeExists: {code: contract.CodeExists,
		next: func(a asked, _ *fault.Error) string {
			if a.tool == contract.ToolPatch {
				return "move the file to a path where nothing is, or delete what is there with a patch of its own first"
			}
			return "name a path where nothing is, or delete what is there first, naming its version"
		}},
	"conflict.edit_ambiguous": {code: contract.CodeEditAmbiguous, next: fixed("send an old string with more of the lines around it, so that it occurs once, or set replace_all")},
	"conflict.quota":          {code: contract.CodeLimitQuota, next: fixed("remove files the work no longer needs, then call again")},
	"conflict.coding_limit":   {code: contract.CodeLimitProcesses, next: fixed("wait for a command to end or kill a process, then call again")},
	"conflict.process_state":  {code: contract.CodeParams, now: fixed("the process has ended"), next: fixed("read its output, or start the command again")},
	"conflict.watch_name":     {code: contract.CodeParams, next: fixed("give the watch another name")},
	"conflict.git":            {code: contract.CodeGit},
	// git's own words, bounded, are what is true now (§4)
	gitws.CodeGit: {code: contract.CodeGit,
		reason: func(a asked, _ *fault.Error) string { return "git refused what " + a.tool + " asked of it" },
		now:    func(_ asked, e *fault.Error) string { return cut(oneLine(e.Reason), 600) },
		next: func(a asked, e *fault.Error) string {
			if changedAsRead(e.Reason) {
				// a file that vanished or was being written as git read it:
				// nothing to correct, and the same call may succeed
				return "call " + a.tool + " again, the same call: a file vanished or was being written as git read it, and nothing was changed"
			}
			return "read what git said, correct the call, and call again"
		}},
	// a diff of the tree whose files kept changing as git read them: the
	// caller's own git call, said in the server's words, since git's name a
	// file the caller never made
	gitws.CodeTreeChanging: {code: contract.CodeGit,
		now: fixed("nothing was changed"),
		next: func(a asked, _ *fault.Error) string {
			next := "call " + a.tool + " again shortly, when the files may have stopped changing"
			if a.s.lists(contract.ToolProcessList) {
				next += "; a command running in the background may be writing them (process_list)"
			}
			return next
		}},
	// a commit that would carry a file git cannot read, which a command
	// left (a file of mode 000): named, never git's own failure
	gitws.CodeUnreadable: {code: contract.CodeGit,
		now: fixed("nothing was committed: the index and the files are as they were"),
		next: func(a asked, e *fault.Error) string {
			var names []string
			for _, d := range e.Details {
				if d.Code == gitws.DetailUnreadable {
					names = append(names, d.Value)
				}
			}
			fix := "ask the workspace's owner to make each readable or remove it"
			if a.s.lists(contract.ToolShell) {
				fix = "make each readable with shell (`chmod u+r <path>`) or remove it"
			}
			return fix + " (" + strings.Join(names, ", ") + "), then call " + a.tool + " again; or commit the other files by calling git_commit with `paths` naming them"
		}},
	// a commit of named paths that the git on this machine answered without
	// staging every file under them: a fault of that git, not of the files
	gitws.CodeNotStaged: {code: contract.CodeGit,
		now: fixed("nothing was committed: the index and the files are as they were"),
		next: func(a asked, e *fault.Error) string {
			var names []string
			for _, d := range e.Details {
				if d.Code == gitws.DetailNotStaged {
					names = append(names, d.Value)
				}
			}
			return "the git on this machine did not stage the named files (" + strings.Join(names, ", ") + "): call " + a.tool +
				" again naming each file itself in `paths`, or without `paths` to commit every change"
		}},
	// a lock a command's own git left in the repository, where commands may
	// write it
	gitws.CodeIndexLocked: {code: contract.CodeGit,
		now: fixed("nothing was committed: the index and the files are as they were"),
		next: func(a asked, _ *fault.Error) string {
			if a.s.lists(contract.ToolShell) && a.s.writesGit() {
				return "if no command running git is left (process_list), remove the lock with shell (`rm \"$(git rev-parse --git-path index.lock)\"`), then call " + a.tool + " again"
			}
			return "call " + a.tool + " again shortly; if it is refused the same way, ask the workspace's owner to remove the repository's index.lock"
		}},
	"conflict.held": {code: contract.CodeBusy, next: fixed("call again shortly")},
	// the change lock: one change to the files at a time, refused at once
	files.CodeBusy: {code: contract.CodeBusy,
		reason: func(a asked, e *fault.Error) string {
			if process, left, ok := busyCheck(e, a.s.e.Clock().Now()); ok {
				return "another change to the workspace's files is being made: " + checkHolds(process, left)
			}
			return e.Reason
		},
		now: fixed("another change to the workspace's files is being made, and this call changed nothing"),
		next: func(a asked, e *fault.Error) string {
			if _, left, ok := busyCheck(e, a.s.e.Clock().Now()); ok {
				return fmt.Sprintf("call %s again, the same call, in %d seconds or once that change's check has ended", a.tool, left)
			}
			return "call " + a.tool + " again, the same call, once that change is made"
		}},
	// a change whose check failed is said by the tool, with the check's
	// output (check.go); this is the engine's words where it is not
	engine.CodeCheckFailed: {code: contract.CodeCheckFailed,
		now: func(_ asked, e *fault.Error) string {
			if files.CheckGateRejected(e) {
				return "the change was not made: the check rejected it before anything was written"
			}
			return "the change was put back: every file it named is as it was before the call"
		},
		next: func(_ asked, e *fault.Error) string {
			if files.CheckGateRejected(e) {
				return "correct the change so that the check passes, then call again"
			}
			return "correct the change so that the check passes, and send it again; or send it without check"
		}},
	"conflict.busy": {code: contract.CodeBusy, next: fixed("call again shortly")},
	"req.invalid.patch": {code: contract.CodePatch, now: fixed("nothing was changed"),
		next: fixed("correct the patch at the line named, keeping the grammar patch's description gives, and send it again")},
	"req.invalid.patch_verification": {code: contract.CodePatchVerification, now: fixed("nothing was changed"),
		next: func(_ asked, e *fault.Error) string {
			if files.LooksApplied(e) {
				return "read the files the patch names; if they are as you want them, the change is made, and no patch is needed"
			}
			return "read the files the patch touches, then send a patch made against what they hold now"
		}},
	engine.CodeNeedsApproval: {code: contract.CodeNeedsApproval,
		now: func(a asked, _ *fault.Error) string {
			if a.s.noApprover {
				return "the command was not run, and nobody can approve a command in this workspace"
			}
			return "the command was not run"
		},
		next: func(a asked, e *fault.Error) string {
			if in := detail(e, engine.DetailApprovalInstead); in != "" {
				next := "run it as `" + in + "`, the same command with no argument that expands at run time, which needs no approval"
				if !a.s.noApprover {
					next += "; or ask a person to approve this one"
				}
				return next
			}
			if a.s.noApprover {
				return "do it another way: remove files by name in place of a recursive delete, write a file with write in place of piping a download into a shell, and name a command plainly in place of building its name"
			}
			return "ask a person to approve this command, or run one the workspace's rule does not hold"
		}},
	engine.CodeEnvUnresolved: {code: contract.CodeNeedsCredential, now: fixed("the command was not run"),
		next: fixed("ask the workspace's owner to provide the secret the workspace's configuration names")},
	engine.CodeCredential: {code: contract.CodeNeedsCredential, now: fixed("nothing was sent to the remote"),
		next: fixed("ask the workspace's owner to provide the repository's credential")},
	"unavailable.coding_exec": {code: contract.CodeNoShell, now: fixed("the command was not run"), next: fixed("ask the workspace's owner; the machine could not start a command")},
	sandbox.CodeUnavailable: {code: contract.CodeNoSandbox, now: fixed("nothing ran"),
		next: fixed("ask the workspace's owner; no command runs here until a confinement is available")},
	engine.CodeGitUnavailable: {code: contract.CodeNoGit, now: fixed("git cannot be run on this machine"), next: fixed("ask the workspace's owner to install git")},
	"unavailable.check":       {code: contract.CodeNoCheck, now: fixed("the change was not made"), next: fixed("ask the workspace's owner; a check is configured for this file and cannot be run here")},
	gitws.CodePush: {code: contract.CodeNoRemote,
		reason: fixed("the push did not reach the remote"), now: gitSaid("nothing was pushed"), next: fixed("call again; the remote could not be reached")},
	gitws.CodeFetch: {code: contract.CodeNoRemote,
		reason: fixed("the fetch did not reach the remote"), now: gitSaid("nothing was fetched"), next: fixed("call again; the remote could not be reached")},
	// a credential is the workspace's owner's to give, or the caller's to
	// supply with the call where the owner said so: no tool takes one in its
	// arguments (§8)
	gitws.CodeCredentialRefused: {code: contract.CodeNeedsCredential,
		reason: func(a asked, _ *fault.Error) string {
			switch {
			case a.s.e.RemoteFromCaller():
				return "the remote refused the credential the call carried, or asked for one and the call carried none that it accepts"
			case !a.s.e.RemoteCredential():
				return "the remote asked for a credential, and this workspace holds none for it"
			}
			return "the remote refused the credential this workspace holds for it; it may have expired"
		},
		now: gitSaid("nothing was sent or fetched"),
		next: func(a asked, _ *fault.Error) string {
			if a.s.e.RemoteFromCaller() {
				return callerNext(a.tool, "one the remote accepts")
			}
			return "ask the workspace's owner to give the workspace a credential for this remote, or to renew it; no tool takes one from a caller"
		}},
	// a credential the caller supplied with the call, and what is wrong with it
	gitws.CodeCallerCredentialInvalid: {code: contract.CodeParams, now: fixed("nothing was sent to the remote"),
		next: func(a asked, e *fault.Error) string {
			kind := ""
			if len(e.Details) > 0 {
				kind = e.Details[0].Code
			}
			switch kind {
			case "remote":
				return callerNext(a.tool, "one made for this workspace's remote, which `workspace` says")
			case "operation":
				return callerNext(a.tool, "one whose `operations` include "+a.tool)
			case "too_long":
				return callerNext(a.tool, "one that ends sooner")
			case "not_taken":
				return "tell your user that the host that runs you sent a credential with the call and this workspace takes none (it holds its own, or none); you never put a token in a tool's arguments, a file or a command"
			}
			return "call " + a.tool + " again with the credential corrected, or without one"
		}},
	gitws.CodeCallerCredentialExpired: {code: contract.CodeCredentialUnavailable, now: fixed("nothing was sent to the remote"),
		next: func(a asked, _ *fault.Error) string {
			return callerNext(a.tool, "a fresh one, made after this one ended")
		}},
	gitws.CodeCallerCredentialMissing: {code: contract.CodeNeedsCredential, now: fixed("nothing was sent or fetched"),
		next: func(a asked, _ *fault.Error) string { return callerNext(a.tool, "one") }},
	gitws.CodePushRejected: {code: contract.CodeGit,
		reason: fixed("the remote refused the push: its branch has commits this branch lacks, and git_push never forces"),
		now:    gitSaid("nothing was pushed, and the remote's branch is where it was"),
		next: func(a asked, _ *fault.Error) string {
			if a.s.lists(contract.ToolShell) && a.s.writesGit() {
				return "call git_fetch, merge with shell (`git merge origin/<branch>`), then call git_push again"
			}
			return "call git_fetch to see what the remote has (git_diff {\"from\": \"HEAD\", \"to\": \"origin/<branch>\"}); no tool of this workspace merges yet, so bringing the two together is the workspace's owner's to do"
		}},
	gitws.CodeSteered: {code: contract.CodeGit,
		reason: func(_ asked, e *fault.Error) string {
			return "the repository's own git configuration sets " + cut(oneLine(detail(e, "key")), 120) + ", which could send a fetch or a push somewhere else or add to what it carries"
		},
		now: fixed("nothing was sent anywhere"),
		next: func(_ asked, e *fault.Error) string {
			key := strings.ToLower(detail(e, "key"))
			if key == "extensions.partialclone" || strings.HasSuffix(key, ".promisor") || strings.HasSuffix(key, ".partialclonefilter") {
				return "ask the workspace's owner to make the clone whole: in the repository, `git fetch --refetch --no-filter <its remote>`, then `git config --unset` for remote.<name>.promisor and remote.<name>.partialclonefilter; a gated tool does not run from a partial clone"
			}
			return "ask the workspace's owner to remove that key from the repository's configuration; a gated tool does not run while it is set"
		}},
	engine.CodeRemoteNotReady: {code: contract.CodeGit,
		now:  fixed("nothing was sent anywhere"),
		next: fixed("ask the workspace's owner to read the server's log, which says what it could not show, and to restart the server, which shows it again")},
	gitws.CodeNoBranch: {code: contract.CodeGit,
		now: fixed("the tree's head is detached: it is on no branch"),
		next: func(a asked, _ *fault.Error) string {
			if a.s.lists(contract.ToolShell) && a.s.writesGit() {
				return "switch to a branch with shell (`git switch <branch>`), then call " + a.tool + " again"
			}
			return "ask the workspace's owner to put the tree on a branch; no tool of this workspace switches one yet"
		}},
	engine.CodeCheckoutBranch: {code: contract.CodeGit,
		now: fixed("nothing was committed or moved: the tree is on another branch than the workspace's own"),
		next: func(a asked, _ *fault.Error) string {
			if a.s.lists(contract.ToolShell) && a.s.writesGit() {
				return "switch back to the workspace's branch with shell (`git switch <branch>`), then call " + a.tool + " again"
			}
			return "ask the workspace's owner to put the tree back on the workspace's own branch; no tool of this workspace switches one"
		}},
}

// callerNext is the way on from a call that lacked a credential or had one
// that cannot be used. A model cannot set a call's `_meta` and must never put
// a token anywhere itself: the host that runs it supplies the credential,
// with the call, and the model tells its user what is needed.
func callerNext(name, what string) string {
	return "tell your user that " + name + " needs a credential for this remote (" + what + "): the host that runs you supplies it with the call, in `_meta` under `" + contract.MetaCredential +
		"`; you never put a token in a tool's arguments, a file or a command"
}

// notATools are the engine's codes no tool's caller meets, each with why.
// The test that walks the engine's codes reads it.
var notATools = map[string]string{
	engine.CodeClosed:               "a daemon's engine closes only when the daemon stops; to a caller it is the server's failure",
	engine.CodePolicy:               "refused when the engine is constructed, before any tool exists",
	engine.CodePushRefused:          "the push of an embedder's own operation (Do); git_push is the engine's PushBranch",
	engine.CodeSaveBranch:           "a save is an embedder's operation (Engine.Save), reached by the daemon's control route and never by a tool",
	engine.CodeNoRemote:             "git_fetch and git_push are listed only where the engine has a remote and may push",
	"auth.forbidden.local_root":     "placing a repository is the embedder's, before any tool exists",
	"req.invalid.place_source":      "placing a repository is the embedder's",
	"req.invalid.local_clone":       "placing a repository is the embedder's",
	"req.invalid.branch_is_ref":     "placing a repository is the embedder's",
	"conflict.tree_exists":          "placing a repository is the embedder's",
	"conflict.branch_exists":        "placing a repository is the embedder's",
	"not_found.commit":              "placing a repository is the embedder's",
	"req.invalid.branch_is_default": "making and removing a workspace's branch is the embedder's",
	"conflict.branch_checked_out":   "removing a workspace's refs is the embedder's, after its tree is gone",
	state.CodeLocked:                "refused when the state is opened, before any tool exists",
	state.CodeNewer:                 "refused when the state is opened",
	state.CodeNoLock:                "refused when the state is opened",
	state.CodeBlobNotFound:          "the engine answers not_found.artifact for it",
	state.CodeReceiptNotFound:       "a receipt's id is the engine's own, and no tool of the contract takes one",
	state.CodeBeforeNotFound:        "what was there before is read by the engine alone, to put a change back",
	state.CodeReceiptState:          "a receipt is begun and committed in the engine's own order, never at a caller's word",
	state.CodeReceiptCall:           "the engine looks a call up before it begins a receipt: a repeat is answered from the receipt, not refused",
	"conflict.closed":               "the proxy's own, never a tool's answer",
	"not_found.secret":              "a resolver's answer inside the engine, said to a caller as needs.credential",
	fault.CodeLimitBudget:           "declared by the error type for an embedder's use; the engine answers it nowhere",
	engine.CodeValuesDropped:        "a redactor of an embedder's own program (Prepared.Redactor), asked for in Go; no tool asks for one",
	engine.CodeRedactorClosed:       "a write to an embedder's own redactor (Prepared.Redactor) after its Close; no tool writes to one",
}

// protectedNext is the way on from a refusal for a protected path, saying
// only what works here today. A commit's: commit the other files by name.
// Then who can put the protected files back. Where commands are not
// confined, a command can: it can write anything. Under a confinement no
// tool of the caller's can: the file tools refuse a protected path, and
// the confinement closes it to every command where it exists, which on
// Linux includes a file an earlier command created where none was. So a
// person removes or commits it. A push's: its commits carry the files, and
// the engine rewrites no history: a new commit that puts them back, made
// by a command where commands can, or the owner's own push. A repository
// of its own inside the tree is never sent to a command to delete, since it
// may be the owner's: a person removes it or commits it, and the other
// files are committed by name.
func protectedNext(a asked, e *fault.Error) string {
	changes, total, op := gitws.ProtectedIn(e)
	if op == "" {
		return "make the change in another file, or ask a person to edit this one"
	}
	repos := gitws.RepositoriesIn(e)
	var added, other []string
	for _, c := range changes {
		if slices.Contains(repos, c.Path) {
			continue
		}
		if c.Change == "added" {
			added = append(added, c.Path)
		} else {
			other = append(other, c.Path)
		}
	}
	if more := total - len(changes); more > 0 {
		other = append(other, fmt.Sprintf("%d more", more))
	}
	unconfined := a.s.lists(contract.ToolShell) && a.s.writesGit()
	if op == "push" {
		if unconfined {
			return "make a commit with shell that puts each back as the remote has it (after git_fetch, `git checkout origin/<branch> -- <path>`, or `git rm -r <path>` where the remote has none, then `git commit`), and call git_push again; or ask the workspace's owner to push this branch himself"
		}
		return "ask the workspace's owner to push this branch himself, or to make a commit that puts these files back as the remote has them: no tool of this workspace can change them, and none rewrites a commit"
	}
	var ways []string
	if op == "commit" {
		ways = append(ways, "commit the other files by calling git_commit with `paths` naming them, leaving these out")
	}
	if len(added) == 0 && len(other) == 0 {
		// only repositories inside the tree
	} else if unconfined {
		var how []string
		if len(added) > 0 {
			how = append(how, "`rm -r "+strings.Join(added, " ")+"` removes what was added")
		}
		if len(other) > 0 {
			how = append(how, "`git checkout HEAD -- <path>` puts back one changed or deleted")
		}
		ways = append(ways, "put them back with shell: "+strings.Join(how, ", and "))
	} else {
		var ask []string
		if len(added) > 0 {
			ask = append(ask, "to remove "+strings.Join(added, ", ")+" or commit it himself")
		}
		if len(other) > 0 {
			ask = append(ask, "to commit or put back "+strings.Join(other, ", "))
		}
		ways = append(ways, "ask a person "+strings.Join(ask, ", and ")+": no tool of this workspace can change these files, since the file tools refuse them and the confinement closes them to every command")
	}
	if len(repos) > 0 {
		ways = append(ways, "ask a person to remove "+strings.Join(repos, ", ")+" or commit it himself: a repository inside the workspace is not committed with it, and it stays in the tree as it is until then")
	}
	return strings.Join(ways, "; or ")
}

// protectedDetails are a protected refusal's paths, for the refusal's
// details: each path with its change, and how many in all.
func protectedDetails(e *fault.Error) map[string]any {
	changes, total, op := gitws.ProtectedIn(e)
	if op == "" {
		return nil
	}
	list := make([]any, len(changes))
	for i, c := range changes {
		list[i] = map[string]any{"path": c.Path, "change": c.Change}
	}
	out := map[string]any{"protected_paths": list, "protected_total": total}
	// a path the owner hides is counted and never named to a model
	if hidden := gitws.HiddenIn(e); hidden > 0 {
		out["hidden_total"] = hidden
	}
	return out
}

// noSnapshotNow says what a call refused for want of a snapshot did not do.
func noSnapshotNow(a asked, _ *fault.Error) string {
	switch a.tool {
	case contract.ToolShell:
		return "the command was not run"
	case contract.ToolRestoreFiles:
		return "nothing was put back"
	}
	return "nothing was changed, and the check did not run"
}

// changedAsRead says git's words are of a file that vanished or was being
// written as git read it (gitws's changing.go has the forms).
func changedAsRead(reason string) bool {
	return strings.Contains(reason, "git add failed") && (strings.Contains(reason, "No such file or directory") || strings.Contains(reason, "short read while indexing"))
}

// noSnapshotNext is the call that works next where no snapshot could be
// taken: the same call shortly, where the files were changing, and later
// where the repository is past the guard; for a change with a check, the
// change without it, which needs none. Only where the owner chose that a
// command does not run without a snapshot is a command or a change with a
// check refused for one, and the owner is named.
func noSnapshotNext(a asked, e *fault.Error) string {
	var ways []string
	if e.Retryable {
		ways = append(ways, "call "+a.tool+" again shortly, when the files may have stopped changing")
	}
	switch a.tool {
	case contract.ToolShell:
		if !e.Retryable {
			ways = append(ways, "call again later, when a snapshot may succeed")
		}
		ways = append(ways, "ask the workspace's owner, who chose that a command does not run without a snapshot")
	case contract.ToolRestoreFiles:
		if !e.Retryable {
			ways = append(ways, "call "+a.tool+" again later, when a snapshot may succeed")
		}
	default:
		if !e.Retryable {
			ways = append(ways, "call "+a.tool+" again later, when a snapshot may succeed")
		}
		ways = append(ways, "send the same change without check, which needs no snapshot",
			"ask the workspace's owner, who chose that a command, a check among them, does not run without a snapshot")
	}
	return strings.Join(ways, "; or ")
}

// busyCheck says a busy refusal's lock is held by a change's check: its
// process, and for at most how many more seconds (engine.DetailCheckUntil).
// The seconds are from now, by the engine's clock, to the time the engine
// said.
func busyCheck(e *fault.Error, now time.Time) (process string, left int, ok bool) {
	if e.Code != files.CodeBusy {
		return "", 0, false
	}
	for _, d := range e.Details {
		if d.Code != engine.DetailCheckUntil {
			continue
		}
		until, err := time.Parse(time.RFC3339, d.Value)
		if err != nil {
			return "", 0, false
		}
		return d.Message, max(1, int((until.Sub(now)+time.Second-1)/time.Second)), true
	}
	return "", 0, false
}

// gitSaid is a `now` that says what did not happen and then git's own
// words, bounded. The engine has taken the credential's text out of them.
func gitSaid(first string) func(asked, *fault.Error) string {
	return func(_ asked, e *fault.Error) string {
		_, said, ok := strings.Cut(e.Reason, ": ")
		if !ok || said == "" {
			return first
		}
		return first + "; git said: " + cut(oneLine(said), 500)
	}
}

func nextForBinary(a asked, _ *fault.Error) string {
	if a.s.lists(contract.ToolShell) {
		return "inspect it with a command through shell (file, xxd, strings)"
	}
	return "call stat for its size and version; this workspace has no tool that shows a file that is not text"
}

// refuse says err as a refusal of a call to the tool named name. An error
// that is no engine error, or whose code has no row, is the server's own
// failure and says nothing of its cause.
func (s *server) refuse(ctx context.Context, name string, err error) *tool.Refusal {
	if ref, ok := tool.AsRefusal(err); ok {
		return ref
	}
	if other := (*files.OtherCall)(nil); errors.As(err, &other) {
		return otherCall(name, other.Receipt)
	}
	e := fault.As(err)
	if e == nil {
		return s.internal(name)
	}
	if paths := files.NotPutBack(err); len(paths) > 0 {
		return s.notPutBack(ctx, e, paths, "", "")
	}
	r, ok := rows[e.Code]
	if !ok && files.PutBackWhole(err) {
		// a change that failed, and was put back: its failure is the
		// server's, and what is true now is known
		return &tool.Refusal{Code: contract.CodeInternal, Reason: name + " failed inside the server, and its change was put back",
			Now: "nothing was changed: every file the change touched was put back as it was", Next: "call " + name + " again, the same call",
			Retry: contract.Retry(contract.CodeInternal)}
	}
	if !ok {
		return s.internal(name)
	}
	a := asked{tool: name, s: s}
	ref := &tool.Refusal{Code: r.code, Reason: oneLine(e.Reason), Retry: contract.Retry(r.code)}
	if r.reason != nil {
		ref.Reason = oneLine(r.reason(a, e))
	}
	if _, left, ok := busyCheck(e, s.e.Clock().Now()); ok {
		ref.Retry = tool.RetryAfter(left)
	}
	if e.Code == gitws.CodeTreeChanging && e.Retryable || e.Code == gitws.CodeGit && changedAsRead(e.Reason) {
		// files that were changing as git read them may have stopped
		ref.Retry = tool.RetryYes
	}
	if r.now != nil {
		ref.Now = oneLine(r.now(a, e))
	}
	if ref.Now == "" {
		ref.Now = "nothing was changed"
	}
	if r.next != nil {
		ref.Next = oneLine(r.next(a, e))
	}
	if ref.Next == "" {
		ref.Next = fmt.Sprintf("call %s again with the argument corrected", name)
	}
	if d := protectedDetails(e); d != nil {
		ref.Details = d
	}
	for _, d := range e.Details {
		if d.Field != "" {
			ref.Details = map[string]any{"field": d.Field}
			if d.Message != "" {
				ref.Details["must_be"] = d.Message
			}
			break
		}
	}
	return ref
}

// notPutBack is the refusal of a change that failed and could not be put
// back whole (docs/workspace-1.md §4, conflict.not_put_back): "nothing was
// changed" is then untrue, so it says, in the engine's own words, which
// paths are not as they were, and the version each is at now, read when
// the refusal is made, and that they are to be read before anything else:
// the cheaper way back, first. It is not retried by a layer in front: the
// paths are for the caller to see.
//
// Then the wider way back. Where an added tool reverts a receipt
// (Config.Revert) it is named, with the change's receipt. Otherwise, where
// snapshots are on, restore_files and the latest snapshot of the
// repository that holds the paths, said with what that puts back: a change
// of the file tools takes no snapshot of its own, so the latest is from
// before the last command or restore, and everything changed since goes
// with it. A change that carried a check is the exception: its check's
// snapshot was taken before the change (before), and is the one named, with
// what that puts back; where none could be taken (none says why), the
// latest is named, and why this change has none of its own. An engine is
// one workspace with one repository, at
// its root, so every path is in it; a path git ignores is in no snapshot
// where snapshots leave out what git ignores, and the refusal says so.
func (s *server) notPutBack(ctx context.Context, e *fault.Error, paths []string, before, none string) *tool.Refusal {
	list := strings.Join(paths, ", ")
	now := make([]string, len(paths))
	t, terr := s.e.Files()
	for i, p := range paths {
		switch {
		case terr != nil:
			now[i] = p + " could not be read"
		case strings.HasSuffix(p, "/"):
			// a directory the change made and could not remove
			if st, err := t.Stat(ctx, strings.TrimSuffix(p, "/")); err != nil {
				now[i] = p + " could not be read"
			} else if !st.Exists {
				now[i] = p + " is " + contract.Absent
			} else {
				now[i] = p + " is a directory"
			}
		default:
			st, err := t.Stat(ctx, p)
			switch {
			case err != nil:
				now[i] = p + " could not be read"
			case !st.Exists:
				now[i] = p + " is " + contract.Absent
			case st.Dir:
				now[i] = p + " is a directory"
			default:
				now[i] = p + " is at version " + contract.VersionOfHash(st.Hash)
			}
		}
	}
	what := "it holds"
	if len(paths) > 1 {
		what = "each holds"
	}
	next := "each path named is as `now` says: read " + list + " before anything else, to see what " + what + ", then make the change again against that"
	switch receipt := detail(e, "receipt"); {
	case s.revert != "" && receipt != "":
		next += fmt.Sprintf("; or %s with receipt %s, the change's", s.revert, receipt)
	case s.lists(contract.ToolRestoreFiles):
		snaps, err := s.e.Snapshots(ctx)
		at := slices.IndexFunc(snaps, func(g gitws.Snapshot) bool { return g.ID == before })
		switch {
		case err != nil || len(snaps) == 0:
		case at >= 0:
			taken := snaps[at]
			next += fmt.Sprintf("; or, as the wider way back, restore_files with snapshot %s of the repository at %s (which holds %s), taken %s before this change and its check: it puts back every file of the repository as it was then, "+
				"undoing this change, what its check wrote and everything changed since", taken.ID, repoPath, list, taken.At.UTC().Format(time.RFC3339))
		default:
			latest := snaps[0]
			since := "since a change of write, edit, patch or change takes no snapshot unless it carries a check"
			if none != "" {
				since = "since no snapshot could be taken before this change and its check: " + none
			}
			next += fmt.Sprintf("; or, as the wider way back, restore_files with snapshot %s, the latest of the repository at %s (which holds %s; %s, taken %s): it puts back every file of the repository as it was then, "+
				"undoing everything changed since and not this change alone, %s",
				latest.ID, repoPath, list, latest.Why, latest.At.UTC().Format(time.RFC3339), since)
		}
		if err == nil && len(snaps) > 0 {
			if !s.e.SnapshotsIgnored() {
				next += "; a path git ignores is in no snapshot"
			}
		}
	}
	return &tool.Refusal{Code: contract.CodeNotPutBack, Reason: oneLine(e.Reason),
		Now:   "these paths are not as they were before the call: " + strings.Join(now, "; ") + "; every other path of the change was put back",
		Next:  next,
		Retry: contract.Retry(contract.CodeNotPutBack), Details: map[string]any{"not_put_back": paths}}
}

func (s *server) internal(name string) *tool.Refusal {
	return &tool.Refusal{Code: contract.CodeInternal, Reason: name + " failed inside the server",
		Now: "the call may or may not have taken effect", Next: "check the state " + name + " works on, then call it again", Retry: tool.RetryYes}
}

// badArgument is a refusal for an argument a handler found wrong where the
// schema could not say so.
func badArgument(name, field, reason, next string) *tool.Refusal {
	return &tool.Refusal{Code: contract.CodeParams, Reason: reason, Now: "nothing was done", Next: next, Retry: tool.RetryNo,
		Details: map[string]any{"field": field}}
}

// oneLine is a text of the engine's as one line of a refusal: a refusal's
// fields each hold one line, and the engine's texts name some tools as
// Arbor's module lists them (`ws_read`), which here are listed without the
// prefix.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "ws_", "")
	return strings.Join(strings.Fields(s), " ")
}

// compact is a call's arguments on one line, for a `next` that gives the
// call whole.
func compact(args map[string]any) string {
	raw, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return string(raw)
}
