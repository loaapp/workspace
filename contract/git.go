package contract

import (
	"fmt"

	"github.com/loaapp/workspace/tool"
)

// The tools of §6.5 that a server may list first.
const (
	ToolGitStatus = "git_status"
	ToolGitLog    = "git_log"
	ToolGitCommit = "git_commit"
	ToolGitReset  = "git_reset"
)

// The bounds of the git tools (§6.5).
const (
	StatusPage  = 500
	LogPage     = 20
	LogCeiling  = 100
	DiffLines   = 2000
	CommitFiles = 500
)

// WorkingTree is what `to` says of a diff whose other side is the files as
// they are.
const WorkingTree = "working tree"

func repo() map[string]any {
	return str("The repository's path; leave it out where the workspace has one.")
}

func changedFile() map[string]any {
	return object(props{
		"path":  str("The file, relative to the repository."),
		"state": enum("What happened to it.", "modified", "added", "deleted", "renamed", "untracked", "changed"),
		"from":  str("For a renamed file: the path it had."),
	}, "path", "state")
}

// GitStatus is the definition of `git_status` (§6.5).
func GitStatus() tool.Def {
	return tool.Def{
		Name:  ToolGitStatus,
		Input: object(paged(props{"repo": repo()}, StatusPage, StatusPage)),
		Output: object(pagedResult(props{
			"repo":     str("The repository, as a path in the workspace."),
			"branch":   str("The branch the tree is on."),
			"head":     str("The commit the tree is at; empty in a repository with no commit yet."),
			"upstream": str("The branch this one tracks, when it tracks one."),
			"ahead":    integer("Commits this branch has that its upstream has not; left out when the branch tracks none.", 0),
			"behind":   integer("Commits its upstream has that this branch has not; left out when the branch tracks none.", 0),
			"files":    array("The files that differ from the head, by path.", changedFile()),
			"hidden":   integer("How many files differ that the workspace's configuration hides from every tool: they are not in `files`, and no name is given; a person decides what to do about them. Left out when none.", 1),
			"total":    integer("How many files differ in all, those in `hidden` apart.", 0),
		}), "repo", "branch", "head", "files", "total", "cut"),
		Hints: readOnly,
	}
}

// GitDiff is the definition of `git_diff` (§6.5).
func GitDiff() tool.Def {
	return tool.Def{
		Name: ToolGitDiff,
		Input: object(props{
			"repo":   repo(),
			"from":   str("The commit, branch or tag to compare from. Default the head."),
			"to":     str("The commit, branch or tag to compare to. Default the files as they are, untracked ones included."),
			"path":   str("Only this file or directory, relative to the repository."),
			"offset": integer("The first line of the diff to return, 1-based. Default 1.", 1),
		}),
		Output: object(props{
			"from":        str("What was compared from: a commit."),
			"to":          str("What was compared to: a commit, or `" + WorkingTree + "`."),
			"files":       integer("How many files the whole diff touches.", 0),
			"insertions":  integer("How many lines the whole diff adds.", 0),
			"deletions":   integer("How many lines the whole diff removes.", 0),
			"hidden":      integer("How many files the diff leaves out because the workspace's configuration hides their paths from every tool: no name and no line of theirs is shown, and the counts here do not include them. Left out when none.", 1),
			"total_lines": integer("How many lines the whole diff has.", 0),
			"cut":         boolean("True when lines of the diff follow those returned."),
			"next_offset": integer("The offset that returns the next lines, when cut.", 1),
			"diff":        str("The diff, in git's unified form."),
		}, "from", "to", "files", "insertions", "deletions", "total_lines", "cut", "diff"),
		Text:  TextForm(ToolGitDiff),
		Hints: readOnly,
	}
}

// GitLog is the definition of `git_log` (§6.5).
func GitLog() tool.Def {
	return tool.Def{
		Name:  ToolGitLog,
		Input: object(paged(props{"repo": repo()}, LogPage, LogCeiling)),
		Output: object(pagedResult(props{
			"commits": array("The commits, the newest first.", object(props{
				"commit":  str("The commit's hash."),
				"author":  str("Who made it, as `name <email>`."),
				"date":    str("When, RFC 3339."),
				"subject": str("The first line of its message."),
			}, "commit", "author", "date", "subject")),
		}), "commits", "cut"),
		Hints: readOnly,
	}
}

// GitCommit is the definition of `git_commit` (§6.5).
func GitCommit() tool.Def {
	return tool.Def{
		Name: ToolGitCommit,
		Input: object(props{
			"repo":    repo(),
			"message": str("The commit's message: a first line that says what it does, then why."),
			"paths":   array("Only these files or directories, relative to the repository. Default everything that differs.", str("A path.")),
		}, "message"),
		Output: object(props{
			"committed": boolean("True when a commit was made. False when nothing differed: the head is as it was."),
			"commit":    str("The commit the branch is at now."),
			"branch":    str("The branch it is on."),
			"files":     array(fmt.Sprintf("The files the commit changed, at most %d.", CommitFiles), changedFile()),
			"total":     integer("How many files the commit changed in all.", 0),
		}, "committed", "commit", "branch", "files", "total"),
		Hints: tool.Hints{},
	}
}

// GitReset is the definition of `git_reset` (§6.5). Arbor's module calls the
// same operation `checkout`.
func GitReset() tool.Def {
	return tool.Def{
		Name: ToolGitReset,
		Input: object(props{
			"repo": repo(),
			"ref":  str("The commit, branch, tag or checkpoint to move the branch to. A snapshot is not one: put a snapshot back with `restore_files`."),
		}, "ref"),
		Output: object(props{
			"repo":       str("The repository, as a path in the workspace."),
			"branch":     str("The branch the tree is on. It is the same branch as before: only where it points moved."),
			"head":       str("The commit the branch and the tree are at now: the one `ref` names."),
			"previous":   str("The commit the branch was at before the call."),
			"checkpoint": str("The commit that kept the work the tree held that no commit had, made first; left out when the tree was clean."),
			"saved":      str("The ref that keeps the commits the branch moved off, `refs/workspace/saved/...`, which no commit of the branch reaches any more; left out when `ref` is a descendant of where the branch was."),
			"dirty":      boolean("True when the tree still differs from the head: a path the workspace's configuration hides or protects that git does not carry."),
		}, "repo", "branch", "head", "previous", "dirty"),
		Hints: tool.Hints{Destructive: true},
	}
}

// The gated tools of §6.5: the server uses a credential the caller never
// holds. `git_push_plan` reads what a push would send with the push's
// credential and sends nothing.
const (
	ToolGitFetch    = "git_fetch"
	ToolGitPush     = "git_push"
	ToolGitPushPlan = "git_push_plan"
)

// The bounds of `git_push_plan`'s lists (§6.5).
const (
	PushPlanCommits = 50
	PushPlanFiles   = 100
)

// GitOperations are the git operations a `git` secret is used for, named by
// the tools that make them (§6.1): whoever makes them, one of these two.
func GitOperations() []string { return []string{ToolGitFetch, ToolGitPush} }

// FetchRefs is how many moved refs a `git_fetch` result carries.
const FetchRefs = 500

// reaches are the hints of a tool that talks to a remote and may be called
// again.
var reaches = tool.Hints{Idempotent: true, OpenWorld: true}

// GitFetch is the definition of `git_fetch` (§6.5).
func GitFetch() tool.Def {
	return tool.Def{
		Name:  ToolGitFetch,
		Input: object(props{"repo": repo()}),
		Output: object(props{
			"remote": str("The remote that was fetched from, as the workspace's owner named it."),
			"moved": array(fmt.Sprintf("The refs the fetch moved, at most %d.", FetchRefs), object(props{
				"ref": str("The ref, `refs/remotes/origin/<branch>`."),
				"old": str("The commit it was at; empty for a ref that is new."),
				"new": str("The commit it is at now."),
			}, "ref", "old", "new")),
			"total": integer("How many refs the fetch moved in all.", 0),
		}, "remote", "moved", "total"),
		Hints:           reaches,
		TakesCredential: true,
	}
}

// GitPush is the definition of `git_push` (§6.5).
func GitPush() tool.Def {
	return tool.Def{
		Name:  ToolGitPush,
		Input: object(props{"repo": repo()}),
		Output: object(props{
			"remote":          str("The remote that was pushed to, as the workspace's owner named it."),
			"branch":          str("The branch that was pushed, to the branch of the same name."),
			"head":            str("The commit the remote's branch is at now."),
			"pushed":          boolean("True when the push moved the remote's branch. False when it was at `head` already."),
			"save_branch":     str("The ref the workspace's saves go to, where its owner set one: a push also moves it to `head`. Left out where there is none."),
			"save_moved":      boolean("True when this push moved that ref to `head`. Left out when it did not (it was there already, or it was left alone)."),
			"save_left_alone": str("Why that ref was not moved: it had diverged from `head`, or the push to it could not be made. The push of the branch succeeded either way. Left out when it was moved or was there already."),
		}, "remote", "branch", "head", "pushed"),
		Hints:           reaches,
		TakesCredential: true,
	}
}

// GitPushPlan is the definition of `git_push_plan` (§6.5).
func GitPushPlan() tool.Def {
	return tool.Def{
		Name:  ToolGitPushPlan,
		Input: object(props{"repo": repo()}),
		Output: object(props{
			"remote":      str("The remote the push would go to, as the workspace's owner named it."),
			"branch":      str("The branch that would be pushed, to the branch of the same name."),
			"head":        str("The commit that would be pushed."),
			"remote_head": str("The commit the remote's branch is at; left out when the remote has no such branch."),
			"up_to_date":  boolean("True when the remote's branch is at `head` already: nothing would be sent."),
			"would_push":  boolean("True when `git_push` would send these commits. False when it would be refused (`refused` says why) or when there is nothing to send."),
			"commits": array(fmt.Sprintf("The commits the push would send, the newest first, at most %d. Empty when `refused` says the remote has commits this branch lacks (no base is known to count from, though commits may be pending), and when `up_to_date`.", PushPlanCommits), object(props{
				"commit":  str("The commit's hash."),
				"subject": str("The first line of its message."),
			}, "commit", "subject")),
			"commit_total": integer("How many commits the push would send in all.", 0),
			"files": array(fmt.Sprintf("The files the push would change on the remote, those the push would be refused for first, at most %d. A path the workspace's configuration hides is never listed.", PushPlanFiles), object(props{
				"path":      str("The file, relative to the repository."),
				"change":    enum("What the push does to it.", "added", "changed", "deleted"),
				"protected": boolean("True when it is a protected path the push would be refused for."),
				"why":       str("Why it is protected; left out for a path that is not."),
			}, "path", "change", "protected")),
			"file_total": integer("How many files the push would change in all, the hidden ones included.", 0),
			"hidden":     integer("How many of them the workspace's configuration hides from every tool: they are not in `files`, and no name is given. Left out when none.", 1),
			"refused": described("Present when `git_push` would be refused for these commits: what it would answer, in its own words. Left out otherwise.", object(props{
				"code":   str("The refusal's code, as `git_push` would answer it."),
				"reason": str("Why the push would be refused."),
				"now":    str("What is true now."),
				"next":   str("The call that works next."),
			}, "code", "reason", "now", "next")),
		}, "remote", "branch", "head", "up_to_date", "would_push", "commits", "commit_total", "files", "file_total"),
		Hints:           tool.Hints{ReadOnly: true, Idempotent: true, OpenWorld: true},
		TakesCredential: true,
	}
}
