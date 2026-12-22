package toolset

import (
	"context"
	"fmt"
	"strings"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// The gated git tools (docs/workspace-1.md §6.5,
// docs/decisions/git-credential.md): a fetch and a push that the server
// makes with a credential the caller never holds, to the one remote the
// workspace's owner named.

// writesGit says a command can change the repository's own metadata: only
// where it is not confined. Under a confinement `.git` is closed to every
// command, so git in the shell reads and does not commit, switch or merge.
func (s *server) writesGit() bool {
	strat, err := s.e.Strategy()
	return err == nil && strat.Name() == "none"
}

// integrate says how what a fetch brought is brought into the branch, as
// it is possible here.
func (s *server) integrate() string {
	if s.lists(contract.ToolShell) && s.writesGit() {
		return "merge it with shell (`git merge origin/<branch>`)"
	}
	return "compare it with git_diff {\"from\": \"HEAD\", \"to\": \"origin/<branch>\"}; no tool of this workspace merges yet, and git in the shell cannot change the repository here, so merging is the workspace's owner's to do"
}

type movedRef struct {
	Ref string `json:"ref"`
	Old string `json:"old"`
	New string `json:"new"`
}

type gitFetchResult struct {
	Remote string     `json:"remote"`
	Moved  []movedRef `json:"moved"`
	Total  int        `json:"total"`
}

func (s *server) gitFetchTool() tool.Tool {
	def := contract.GitFetch()
	with := "It uses a credential the workspace holds and you never see. "
	switch {
	case s.e.RemoteFromCaller():
		with = "This workspace holds no credential for it: the caller supplies one with the call, as `{remote, token, operations, expires_at}` in the call's `_meta` under `" + contract.MetaCredential +
			"` (a bare token for this remote, listing git_fetch, ending soon). It is used only if the remote asks, and dropped when the call ends; a remote that gives anyone what it holds needs none. " +
			"Without one a remote that asks refuses with needs.credential: tell your user the workspace needs a credential for this remote. The host that runs you supplies it, never you, and you never put a token in a tool's arguments, a file or a command. "
	case !s.e.RemoteCredential():
		with = "This workspace holds no credential for it: it fetches what the remote gives anyone. "
	}
	def.Description = fmt.Sprintf("Fetches the branches of %s into `refs/remotes/origin/*`, and nothing else: it moves no branch of yours and touches no file. "+
		"That remote is the one the workspace's owner named, whatever remotes the repository's own configuration has. %s"+
		"The result is each ref that moved with its old and new commit (at most %d, with `total`); nothing moved is an empty list, not a failure. "+
		"To bring in what was fetched: %s.", cut(oneLine(s.e.RemoteURL()), 200), with, contract.FetchRefs, s.integrate())
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo string `json:"repo"`
	}) (*gitFetchResult, error) {
		call := tool.CallOf(ctx)
		// what the call carries is judged before a repeat is recalled
		if err := s.e.CheckRemote(ctx, contract.ToolGitFetch); err != nil {
			return nil, err
		}
		if call.ID != "" {
			if was, ok := s.cmd.recall(def.Name, call.ID).(*gitFetchResult); ok {
				call.Repeat()
				return was, nil
			}
		}
		if _, err := s.repo(ctx, def.Name, a.Repo); err != nil {
			return nil, err
		}
		got, err := s.e.Fetch(ctx)
		if err != nil {
			return nil, err
		}
		out := &gitFetchResult{Remote: got.Remote, Moved: []movedRef{}, Total: len(got.Moved)}
		for _, m := range got.Moved[:min(len(got.Moved), contract.FetchRefs)] {
			out.Moved = append(out.Moved, movedRef{Ref: m.Ref, Old: m.Old, New: m.New})
		}
		if call.ID != "" {
			s.cmd.remember(def.Name, call.ID, out)
		}
		return out, nil
	})}
}

type gitPushResult struct {
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Pushed bool   `json:"pushed"`
	// SaveBranch, SaveMoved and SaveLeftAlone say what the push did to the ref the
	// workspace's saves go to, where its owner set one: moved to the pushed commit
	// (a fast-forward), or left alone and why. Left out where there is none.
	SaveBranch    string `json:"save_branch,omitempty"`
	SaveMoved     bool   `json:"save_moved,omitempty"`
	SaveLeftAlone string `json:"save_left_alone,omitempty"`
}

func (s *server) gitPushTool() tool.Tool {
	def := contract.GitPush()
	using := "the push uses a credential the workspace holds and you never see. "
	if s.e.RemoteFromCaller() {
		using = "this workspace holds no credential: the caller supplies one with the call, as `{remote, token, operations, expires_at}` in the call's `_meta` under `" + contract.MetaCredential +
			"` (a bare token that may push to this remote, listing git_push, ending soon), used only if the remote asks and dropped when the call ends. " +
			"Without one the push is refused with needs.credential: tell your user the workspace needs a credential to push to this remote. The host that runs you supplies it, never you, and you never put a token in a tool's arguments, a file or a command. "
	}
	def.Description = fmt.Sprintf("Pushes the branch the tree is on to the branch of the same name on %s, and nothing else: no other branch, no tag, no delete. "+
		"That remote is the one the workspace's owner named, whatever remotes the repository's own configuration has; "+using+
		"It pushes commits, so commit first (git_commit). It never forces: when the remote's branch has commits yours lacks, the push is refused and the remote is as it was. "+
		"Hooks do not run. A branch already there is `pushed` false: a result, not a failure.", cut(oneLine(s.e.RemoteURL()), 200))
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo string `json:"repo"`
	}) (*gitPushResult, error) {
		call := tool.CallOf(ctx)
		if err := s.e.CheckRemote(ctx, contract.ToolGitPush); err != nil {
			return nil, err
		}
		if call.ID != "" {
			if was, ok := s.cmd.recall(def.Name, call.ID).(*gitPushResult); ok {
				call.Repeat()
				return was, nil
			}
		}
		if _, err := s.repo(ctx, def.Name, a.Repo); err != nil {
			return nil, err
		}
		got, save, err := s.e.PushBranchAndSaveRef(ctx)
		if err != nil {
			return nil, err
		}
		out := &gitPushResult{Remote: got.Remote, Branch: got.Branch, Head: got.Head, Pushed: !got.UpToDate,
			SaveBranch: save.Branch, SaveMoved: save.Moved, SaveLeftAlone: save.LeftAlone}
		if call.ID != "" {
			s.cmd.remember(def.Name, call.ID, out)
		}
		return out, nil
	})}
}

type plannedCommit struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
}

type plannedFile struct {
	Path      string `json:"path"`
	Change    string `json:"change"`
	Protected bool   `json:"protected"`
	Why       string `json:"why,omitempty"`
}

type plannedRefusal struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
	Now    string `json:"now"`
	Next   string `json:"next"`
}

type gitPushPlanResult struct {
	Remote      string          `json:"remote"`
	Branch      string          `json:"branch"`
	Head        string          `json:"head"`
	RemoteHead  string          `json:"remote_head,omitempty"`
	UpToDate    bool            `json:"up_to_date"`
	WouldPush   bool            `json:"would_push"`
	Commits     []plannedCommit `json:"commits"`
	CommitTotal int             `json:"commit_total"`
	Files       []plannedFile   `json:"files"`
	FileTotal   int             `json:"file_total"`
	Hidden      int             `json:"hidden,omitempty"`
	Refused     *plannedRefusal `json:"refused,omitempty"`
}

func (s *server) gitPushPlanTool() tool.Tool {
	def := contract.GitPushPlan()
	using := "it reads with the credential a push uses, which you never see. "
	if s.e.RemoteFromCaller() {
		using = "it reads with a push's credential, which the caller supplies in the call's `_meta` under `" + contract.MetaCredential +
			"` (listing git_push), as git_push's: without one a remote that asks refuses with needs.credential, and your host supplies it, never you. "
	}
	def.Description = fmt.Sprintf("Shows what git_push would send to %s, and sends nothing: the commits the branch has that the remote's lacks (newest first, at most %d, with subjects, which are what git_log shows, and their total), "+
		"the files they change (at most %d, with their total), `up_to_date`, and whether git_push would be refused and why (`refused`, in its words). "+
		"It asks the remote which commit its branch is at, fetches nothing and writes no ref, so it is safe to repeat; "+using+
		"A hidden path is counted in `hidden`, never named. Where `refused` says the remote has commits this branch lacks, `commits` is empty though some may be pending. Call it before git_push.",
		cut(oneLine(s.e.RemoteURL()), 200), contract.PushPlanCommits, contract.PushPlanFiles)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo string `json:"repo"`
	}) (*gitPushPlanResult, error) {
		if err := s.e.CheckRemote(ctx, contract.ToolGitPush); err != nil {
			return nil, err
		}
		g, err := s.repo(ctx, def.Name, a.Repo)
		if err != nil {
			return nil, err
		}
		p, err := s.e.PushBranchPlan(ctx)
		if err != nil {
			return nil, err
		}
		out := &gitPushPlanResult{Remote: p.Remote, Branch: p.Branch, Head: p.Head, RemoteHead: p.RemoteHead, UpToDate: p.UpToDate,
			Commits: []plannedCommit{}, CommitTotal: p.CommitCount, Files: []plannedFile{}, FileTotal: p.FileCount, Hidden: p.HiddenCount}
		ids := p.Commits[:min(len(p.Commits), contract.PushPlanCommits)]
		subjects, err := g.Subjects(ctx, s.root, ids)
		if err != nil {
			return nil, err
		}
		for i, id := range ids {
			out.Commits = append(out.Commits, plannedCommit{Commit: id, Subject: cut(oneLine(subjects[i]), 300)})
		}
		for _, f := range p.Files[:min(len(p.Files), contract.PushPlanFiles)] {
			out.Files = append(out.Files, plannedFile{Path: f.Path, Change: f.Change, Protected: f.Protected, Why: f.Why})
		}
		if p.Refused != nil {
			// in the words git_push would answer it with
			ref := s.refuse(ctx, contract.ToolGitPush, p.Refused)
			out.Refused = &plannedRefusal{Code: ref.Code, Reason: ref.Reason, Now: ref.Now, Next: ref.Next}
		}
		out.WouldPush = p.Refused == nil && !p.UpToDate
		return out, nil
	})}
}

// gitInShell is the line a shell result carries when a command tried to
// change the repository's metadata, which no command can under a
// confinement: why, and the tool that does it. "" when nothing in what the
// command printed says that.
//
// It is given on what was printed and not on the command's exit code: a
// model writes `git commit -m x; echo done`, or pipes git to tail, and the
// line's exit code is then the last command's, 0, with git's failure in the
// middle of the output. Nor on the command's text: a script may run git.
func (s *server) gitInShell(output string) string {
	if s.writesGit() || !refusedInGit(output) {
		return ""
	}
	return "git could not change the repository: `.git` is closed to every command in this workspace. " + s.gitWays()
}

// refusedInGit says a line of output names a path of the repository's own
// metadata together with the words a confinement refuses a write with:
// git's own complaint that it could not create a lock, write its
// configuration or move a ref.
func refusedInGit(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, ".git/") {
			continue
		}
		for _, words := range []string{"Operation not permitted", "Read-only file system", "Permission denied"} {
			if strings.Contains(line, words) {
				return true
			}
		}
	}
	return false
}

// gitTools is gitWays as a description says it, where every character
// counts.
func (s *server) gitTools() string {
	var names []string
	for _, n := range []string{contract.ToolGitCommit, contract.ToolGitFetch, contract.ToolGitPush, contract.ToolGitReset} {
		if s.lists(n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return "No tool here changes it either."
	}
	return "Change it with " + strings.Join(names, ", ") + "; nothing switches a branch, stashes or merges yet."
}

// gitWays names the tools that change the repository, as this server lists
// them.
func (s *server) gitWays() string {
	var ways []string
	if s.lists(contract.ToolGitCommit) {
		ways = append(ways, "commit with git_commit")
	}
	if s.lists(contract.ToolGitFetch) {
		ways = append(ways, "fetch with git_fetch")
	}
	if s.lists(contract.ToolGitPush) {
		ways = append(ways, "push with git_push")
	}
	if s.lists(contract.ToolGitReset) {
		ways = append(ways, "move the branch to another commit with git_reset")
	}
	if len(ways) == 0 {
		return "No tool of this workspace changes it either."
	}
	return "Use the tools: " + strings.Join(ways, ", ") + ". Nothing here switches a branch, stashes or merges yet."
}
