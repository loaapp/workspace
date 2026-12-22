package toolset

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/tool"
)

// The git tools (docs/workspace-1.md §6.5). The engine runs git itself,
// outside the confinement, with hooks off and nobody's configuration read.
// This workspace has one repository, at its root.

// repoPath is how the one repository is named in a result.
const repoPath = "."

// repo is the repository a call names: the one at the root. Any other
// path, and a root that is no repository, is refused with where the
// repository is, or that there is none yet.
func (s *server) repo(ctx context.Context, name, arg string) (*gitws.Git, error) {
	g, err := s.e.GitOrRefusal()
	if err != nil {
		return nil, err
	}
	is, err := g.IsClone(ctx, s.root)
	if err != nil {
		return nil, err
	}
	none := &tool.Refusal{Code: contract.CodeNoRepository, Retry: tool.RetryNo, Details: map[string]any{"field": "repo"}}
	switch {
	case !is:
		none.Reason = "the workspace has no git repository"
		none.Now = "its root, " + s.root + ", is not a repository"
		none.Next = "ask the workspace's owner to put a repository there"
		if s.lists(contract.ToolShell) {
			none.Next = "make one with shell {\"command\": \"git init\"}, then call " + name + " again"
		}
		return nil, none
	case arg != "" && strings.Trim(arg, "/") != repoPath && arg != "./":
		none.Reason = fmt.Sprintf("there is no repository at %s", cut(oneLine(arg), 120))
		none.Now = "the workspace has one repository, at `.` (its root)"
		none.Next = "call " + name + " again without repo"
		return nil, none
	}
	return g, nil
}

type gitFile struct {
	Path  string `json:"path"`
	State string `json:"state"`
	From  string `json:"from,omitempty"`
}

func gitFiles(in []gitws.FileStatus) []gitFile {
	out := make([]gitFile, len(in))
	for i, f := range in {
		out[i] = gitFile{Path: f.Path, State: f.State, From: f.From}
	}
	return out
}

// ---- git_status ---------------------------------------------------------------------------------

type gitStatusResult struct {
	Repo       string    `json:"repo"`
	Branch     string    `json:"branch"`
	Head       string    `json:"head"`
	Upstream   string    `json:"upstream,omitempty"`
	Ahead      *int      `json:"ahead,omitempty"`
	Behind     *int      `json:"behind,omitempty"`
	Files      []gitFile `json:"files"`
	Hidden     int       `json:"hidden,omitempty"`
	Total      int       `json:"total"`
	Cut        bool      `json:"cut"`
	NextCursor string    `json:"next_cursor,omitempty"`
}

func (s *server) gitStatusTool() tool.Tool {
	def := contract.GitStatus()
	def.Description = fmt.Sprintf("Says where the repository stands: the branch and the commit it is at, the branch it tracks with how many commits each is ahead of the other (`ahead` and `behind` are given only when the branch tracks one), "+
		"and every file that differs from the head, with what happened to it (`modified`, `added`, `deleted`, `renamed`, `untracked`); a path the workspace's configuration hides from every tool is never listed, only counted in `hidden`. "+
		"Use it in place of git status in the shell: it reads nobody's git configuration and changes nothing, the index included. "+
		"At most %d files to a page; when `cut` is true, call again with `cursor` set to `next_cursor`.", contract.StatusPage)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo   string `json:"repo"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}) (*gitStatusResult, error) {
		from, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		g, err := s.repo(ctx, def.Name, a.Repo)
		if err != nil {
			return nil, err
		}
		st, err := g.Status(ctx, s.root)
		if err != nil {
			// a repository with no commit yet has a branch and no head
			if _, rerr := g.Resolve(ctx, s.root, "HEAD"); rerr == nil {
				return nil, err
			}
			st = gitws.Status{Files: []gitws.FileStatus{}}
		}
		limit := a.Limit
		if limit <= 0 || limit > contract.StatusPage {
			limit = contract.StatusPage
		}
		// a path the workspace hides is counted and never named
		shown, hidden := g.Reveal(st.Files)
		st.Files = shown
		out := &gitStatusResult{Repo: repoPath, Branch: st.Branch, Head: st.Head, Upstream: st.Upstream, Total: len(st.Files), Hidden: hidden}
		// no upstream is no count: a zero there would read as level with a remote
		if st.Upstream != "" {
			out.Ahead, out.Behind = &st.Ahead, &st.Behind
		}
		from = min(from, len(st.Files))
		end := min(from+limit, len(st.Files))
		out.Files = gitFiles(st.Files[from:end])
		if end < len(st.Files) {
			out.Cut, out.NextCursor = true, s.cursor(end)
		}
		return out, nil
	})}
}

// ---- git_diff -----------------------------------------------------------------------------------

type gitDiffResult struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Files      int    `json:"files"`
	Insertions int    `json:"insertions"`
	Deletions  int    `json:"deletions"`
	Hidden     int    `json:"hidden,omitempty"`
	TotalLines int    `json:"total_lines"`
	Cut        bool   `json:"cut"`
	NextOffset int    `json:"next_offset,omitempty"`
	Diff       string `json:"diff"`
}

// diffBytes is the most of a diff one result carries, within the text one
// call may hold.
const diffBytes = 48 << 10

func (s *server) gitDiffTool() tool.Tool {
	def := contract.GitDiff()
	def.Description = fmt.Sprintf("Shows what changed, as git's unified diff: by default the files as they are against the head, untracked files included; "+
		"with `from` and `to`, one commit against another; with `from` alone, the files as they are against that commit. `path` narrows it to a file or a directory. "+
		"Use it in place of git diff in the shell: it changes nothing, the index included. The answer is a header of facts, a line holding only `---`, then the diff. "+
		"The facts count the whole diff (`files`, `insertions`, `deletions`, `total_lines`); the diff itself comes at most %d lines and %d KiB at a time, a longer line cut at %d characters: "+
		"when `cut` is true, call again with `offset` set to `next_offset`.", contract.DiffLines, diffBytes>>10, files.MaxLineChars)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo   string `json:"repo"`
		From   string `json:"from"`
		To     string `json:"to"`
		Path   string `json:"path"`
		Offset int    `json:"offset"`
	}) (*gitDiffResult, error) {
		g, err := s.repo(ctx, def.Name, a.Repo)
		if err != nil {
			return nil, err
		}
		if a.From == "" && a.To != "" {
			a.From = "HEAD" // a commit against the head, said plainly
		}
		c, err := g.Compare(ctx, s.root, a.From, a.To, a.Path)
		if err != nil {
			return nil, err
		}
		out := &gitDiffResult{From: a.From, To: a.To, Files: c.Files, Insertions: c.Insertions, Deletions: c.Deletions, Hidden: c.Hidden}
		if out.From == "" {
			out.From = "HEAD"
		}
		if out.To == "" {
			out.To = contract.WorkingTree
		}
		lines := strings.SplitAfter(c.Text, "\n")
		if n := len(lines); n > 0 && lines[n-1] == "" {
			lines = lines[:n-1]
		}
		out.TotalLines = len(lines)
		first := max(a.Offset, 1)
		if first > len(lines) && len(lines) > 0 {
			return nil, &tool.Refusal{Code: contract.CodeParams, Reason: fmt.Sprintf("offset %d is past the end of the diff", a.Offset),
				Now: fmt.Sprintf("the diff has %d lines", len(lines)), Next: fmt.Sprintf("call git_diff with an offset from 1 to %d", len(lines)),
				Retry: tool.RetryNo, Details: map[string]any{"field": "offset"}}
		}
		var b strings.Builder
		at := first
		for ; at <= len(lines) && at < first+contract.DiffLines; at++ {
			line := lines[at-1]
			if body := strings.TrimSuffix(line, "\n"); len(body) > files.MaxLineChars {
				line = cut(body, files.MaxLineChars) + " [line cut]\n"
			}
			if b.Len()+len(line) > diffBytes && at > first {
				break
			}
			b.WriteString(line)
		}
		out.Diff = strings.ToValidUTF8(b.String(), "�")
		if at <= len(lines) {
			out.Cut, out.NextOffset = true, at
		}
		return out, nil
	})}
}

// ---- git_log ------------------------------------------------------------------------------------

type gitCommit struct {
	Commit  string `json:"commit"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

type gitLogResult struct {
	Commits    []gitCommit `json:"commits"`
	Cut        bool        `json:"cut"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

func (s *server) gitLogTool() tool.Tool {
	def := contract.GitLog()
	def.Description = fmt.Sprintf("Lists the commits the branch holds, the newest first: each one's hash, its author, its date and the first line of its message. "+
		"Use it in place of git log in the shell, to see what was done lately or to find a commit to compare with git_diff. "+
		"%d to a page, at most %d with `limit`; when `cut` is true, call again with `cursor` set to `next_cursor`. A repository with no commit yet answers none.",
		contract.LogPage, contract.LogCeiling)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo   string `json:"repo"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}) (*gitLogResult, error) {
		from, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		g, err := s.repo(ctx, def.Name, a.Repo)
		if err != nil {
			return nil, err
		}
		limit := a.Limit
		if limit <= 0 {
			limit = contract.LogPage
		}
		limit = min(limit, contract.LogCeiling)
		log, err := g.LogFrom(ctx, s.root, from, limit+1) // one more, to know whether more follow
		if err != nil {
			return nil, err
		}
		out := &gitLogResult{Commits: []gitCommit{}}
		if len(log) > limit {
			log = log[:limit]
			out.Cut, out.NextCursor = true, s.cursor(from+limit)
		}
		for _, c := range log {
			out.Commits = append(out.Commits, gitCommit{Commit: c.Hash, Author: oneLine(c.Author + " <" + c.Email + ">"), Date: c.At.UTC().Format(time.RFC3339),
				Subject: cut(oneLine(c.Subject), 300)})
		}
		return out, nil
	})}
}

// ---- git_commit ---------------------------------------------------------------------------------

type gitCommitResult struct {
	Committed bool      `json:"committed"`
	Commit    string    `json:"commit"`
	Branch    string    `json:"branch"`
	Files     []gitFile `json:"files"`
	Total     int       `json:"total"`
}

func (s *server) gitCommitTool() tool.Tool {
	def := contract.GitCommit()
	author := s.e.Author()
	def.Description = fmt.Sprintf("Commits to the branch the tree is on: everything that differs from the head, or only `paths`. "+
		"The commit is by %s, the workspace's author, whatever git configuration the repository has. "+
		"Hooks do not run: a formatter or a check in a pre-commit hook is not applied, so run it yourself first. "+
		"The result says the commit and the files it changed (at most %d of them, with `total`). "+
		"When nothing differs the result is `committed` false with the head as it is: that is a result, not a failure. "+
		"The message is taken whole, as it is given: its first line, its body and any trailer lines. "+
		"It pushes nothing, and nothing in this workspace commits for you. "+
		"A protected file (a CI workflow, `.env*`, an editor's, a shell's or a package manager's configuration) that differs from the head is the owner's: the commit is refused, naming it, and `paths` leaves it out.", cut(oneLine(author.Name+" <"+author.Email+">"), 120), contract.CommitFiles)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo    string   `json:"repo"`
		Message string   `json:"message"`
		Paths   []string `json:"paths"`
	}) (*gitCommitResult, error) {
		call := tool.CallOf(ctx)
		if call.ID != "" {
			if was, ok := s.cmd.recall(def.Name, call.ID).(*gitCommitResult); ok {
				call.Repeat()
				return was, nil
			}
		}
		g, err := s.repo(ctx, def.Name, a.Repo)
		if err != nil {
			return nil, err
		}
		if len(a.Message) > contract.TextBytes {
			return nil, tooLarge("message", len(a.Message), "call git_commit with a shorter message")
		}
		h, committed, err := g.Commit(ctx, s.root, author, a.Message, a.Paths)
		if err != nil {
			return nil, err
		}
		out := &gitCommitResult{Committed: committed, Commit: h, Files: []gitFile{}}
		if st, err := g.Status(ctx, s.root); err == nil {
			out.Branch = st.Branch
		}
		if committed {
			changed, err := g.Committed(ctx, s.root, h)
			if err != nil {
				return nil, err
			}
			out.Total = len(changed)
			out.Files = gitFiles(changed[:min(len(changed), contract.CommitFiles)])
		}
		if call.ID != "" {
			s.cmd.remember(def.Name, call.ID, out)
		}
		return out, nil
	})}
}

// ---- git_reset ----------------------------------------------------------------------------------

type gitResetResult struct {
	Repo       string `json:"repo"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	Previous   string `json:"previous"`
	Checkpoint string `json:"checkpoint,omitempty"`
	Saved      string `json:"saved,omitempty"`
	Dirty      bool   `json:"dirty"`
}

func (s *server) gitResetTool() tool.Tool {
	def := contract.GitReset()
	restore := ""
	if s.lists(contract.ToolRestoreFiles) {
		restore = " A snapshot is not a ref: put one back with restore_files."
	}
	switch_ := ""
	if s.lists(contract.ToolShell) && s.writesGit() {
		switch_ = " To switch to another branch, use `git switch` in the shell."
	}
	def.Description = "Moves the branch the tree is on to `ref` (a commit, branch, tag or checkpoint) and puts the files there, as git reset --hard does: it moves the branch and does not switch to another. " +
		"Nothing is lost: uncommitted work is committed first as a `checkpoint`, and the commits the branch leaves are kept under `refs/workspace/saved/...` (`saved`), which `ref` may name to come back." + restore +
		" Refused, with nothing moved: a protected file that differs from the head, a snapshot as `ref`, a hidden file the move would overwrite, a running process, a tree on another branch. " +
		"`dirty` says hidden paths still differ, naming none. Hooks do not run." + switch_
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Repo string `json:"repo"`
		Ref  string `json:"ref"`
	}) (*gitResetResult, error) {
		call := tool.CallOf(ctx)
		if call.ID != "" {
			if was, ok := s.cmd.recall(def.Name, call.ID).(*gitResetResult); ok {
				call.Repeat()
				return was, nil
			}
		}
		g, err := s.repo(ctx, def.Name, a.Repo)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(a.Ref) == "" {
			return nil, &tool.Refusal{Code: contract.CodeParams, Reason: "ref is empty", Now: "nothing was moved",
				Next: "call git_reset with the commit, branch, tag or checkpoint to move the branch to; git_log lists the commits", Retry: tool.RetryNo, Details: map[string]any{"field": "ref"}}
		}
		res, err := s.e.Checkout(ctx, a.Ref)
		if err != nil {
			return nil, err
		}
		out := &gitResetResult{Repo: repoPath, Head: res.Head, Previous: res.Previous, Checkpoint: res.Checkpoint, Saved: res.Saved}
		if st, err := g.Status(ctx, s.root); err == nil {
			out.Branch, out.Dirty = st.Branch, st.Dirty()
		}
		if call.ID != "" {
			s.cmd.remember(def.Name, call.ID, out)
		}
		return out, nil
	})}
}
