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

// The gated tools of §6.5: the server uses a credential the caller never
// holds.
const (
	ToolGitFetch = "git_fetch"
	ToolGitPush  = "git_push"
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
			"remote": str("The remote that was pushed to, as the workspace's owner named it."),
			"branch": str("The branch that was pushed, to the branch of the same name."),
			"head":   str("The commit the remote's branch is at now."),
			"pushed": boolean("True when the push moved the remote's branch. False when it was at `head` already."),
		}, "remote", "branch", "head", "pushed"),
		Hints:           reaches,
		TakesCredential: true,
	}
}
