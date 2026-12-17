package gitws

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The push's comparison. What the push would send is judged against what
// the remote has, read by the engine from the remote as it pushes (never
// from a ref of the repository's, which a command might have written):
//
//   - where the remote has the branch, the tree being pushed is compared
//     with the tree of the remote's branch. A remote branch at a commit
//     this repository lacks has moved on, and the push is refused as git
//     would refuse it, with nothing sent;
//   - where it has not (a first push of a new branch), with the nearest
//     commit of the pushed history that the remote has: the merge base of
//     the head and every branch and tag of the remote's that this
//     repository holds. A branch cut from a base that holds CI files, and
//     leaves them as they are, pushes freely;
//   - where the remote has nothing in common with it, or nothing at all,
//     with the empty tree: every protected path the tree holds is refused.
//
// What is judged is the tree at the head against the base, never each
// commit between: the files a remote's CI runs are the head's, and the
// refusal's own cure is a new commit that puts each path back. So a
// protected path that an earlier commit added and a later commit removed
// is in the history that is sent, and is not refused.
//
// A legitimate push this refuses: a branch that brings in, by a merge, a
// protected change the remote holds on another branch (compared with its
// own branch on the remote, the change is new); and a first push of a
// repository that holds CI files into an empty remote. Both are the
// owner's to push.

// remoteTips reads what the remote's refs are, by the ls-remote ls gives:
// ref name to commit (a tag's peeled commit where it has one). Only
// branches and tags are kept.
func remoteTips(out string) map[string]string {
	tips := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		id, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue
		}
		ref = strings.TrimSuffix(ref, "^{}")
		if strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/tags/") {
			tips[ref] = id // a peeled line follows its tag's, and wins
		}
	}
	return tips
}

// held are the ids of ids that name a commit this repository has.
func (g *Git) held(ctx context.Context, clone string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	res, err := g.raw(ctx, clone, g.env(), []byte(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	if res.Exit != 0 {
		return nil, failed("cat-file", res)
	}
	var out []string
	for _, line := range strings.Split(string(res.Stdout), "\n") {
		if id, kind, ok := strings.Cut(line, " "); ok && kind == "commit" {
			out = append(out, id)
		}
	}
	return out, nil
}

// pushBase is the commit (or the empty tree) the push of head to branch is
// judged against, given the remote's tips as the remote said them; "" with
// up true when the remote's branch is at head already.
func (g *Git) pushBase(ctx context.Context, clone, branch, head string, tips map[string]string) (base string, up bool, err error) {
	if at, ok := tips["refs/heads/"+branch]; ok {
		if at == head {
			return "", true, nil
		}
		have, err := g.held(ctx, clone, []string{at})
		if err != nil {
			return "", false, err
		}
		if len(have) == 0 {
			return "", false, fault.New(CodePushRejected, fmt.Sprintf(
				"the remote refused the push: its branch %s is at %s, a commit this repository lacks, so it has commits this branch lacks; nothing was sent", branch, short12(at))).WithRetryable(false)
		}
		return at, false, nil
	}
	var ids []string
	for _, id := range tips {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	have, err := g.held(ctx, clone, ids)
	if err != nil || len(have) == 0 {
		return emptyTree, false, err
	}
	res, err := g.raw(ctx, clone, g.env(), nil, append([]string{"merge-base", head}, have...)...)
	if err != nil {
		return "", false, err
	}
	if mb := strings.TrimSpace(string(res.Stdout)); res.Exit == 0 && mb != "" {
		return mb, false, nil
	}
	return emptyTree, false, nil
}

func short12(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// The bounds of a push's plan.
const (
	MaxPlanCommits = 100
	MaxPlanFiles   = 500
)

// EmptyTree is the tree with nothing in it: a plan's Base where the remote
// has nothing of the history pushed.
const EmptyTree = emptyTree

// PushPlan is what a push would send, made without pushing by the code the
// push itself is guarded by (the push makes one and refuses when it says
// so), so the two cannot judge differently. What the remote has is read
// from the remote when the plan is made, through the push's own way to it
// and with its credential; the read fetches no object and writes no ref.
// It judges what the head's tree holds against the base, not each commit
// between: a protected path added by one commit and removed by a later one
// is in the history sent, is not in Files, and is not refused.
type PushPlan struct {
	// Remote is where the push goes; Branch the branch, pushed to the
	// branch of the same name; Head the commit pushed, whole, so that a
	// caller can see that the branch has not moved since a person was
	// asked.
	Remote, Branch, Head string
	// RemoteHead is the commit the remote's branch is at, "" where the
	// remote has no such branch. Base is what the push was judged against
	// (carry.go, the push's comparison): RemoteHead, or for a new branch
	// the nearest commit of the history that the remote has, or EmptyTree.
	RemoteHead, Base string
	// UpToDate says the remote's branch is at Head already: nothing would
	// be sent.
	UpToDate bool
	// Commits are the commits that would be sent, the newest first, at most
	// MaxPlanCommits; CommitCount how many in all (rev-list --count
	// Base..Head, which counts a merge's sides).
	Commits     []string
	CommitCount int
	// Files are the paths added, changed and deleted between Base and Head
	// (no rename detection), the protected ones first, at most
	// MaxPlanFiles; FileCount how many in all.
	Files     []PlannedFile
	FileCount int
	// HiddenCount is how many of the FileCount paths are ones the owner
	// hides from reading: they are not in Files, which names none.
	HiddenCount int
	// Refused is the fault the push would be refused with (CodeProtected,
	// or CodePushRejected where the remote's branch is at a commit this
	// repository lacks, when nothing else is known), nil when it would go.
	Refused error
}

// PlannedFile is one path a push would send: its change ("added",
// "changed" or "deleted"), and whether the guard refuses it, with why.
type PlannedFile struct {
	Path      string `json:"path"`
	Change    string `json:"change"`
	Protected bool   `json:"protected"`
	Why       string `json:"why,omitempty"`
}

// plan is the plan of the push of head to branch at remote, given the
// remote's tips as the remote said them just now. It judges the tree at
// head against the base (the push's comparison, above), not each commit
// between.
func (g *Git) plan(ctx context.Context, clone, remote, branch, head string, tips map[string]string) (PushPlan, error) {
	if err := g.ready(); err != nil {
		return PushPlan{}, err
	}
	p := PushPlan{Remote: remote, Branch: branch, Head: head, Commits: []string{}, Files: []PlannedFile{}}
	p.RemoteHead = tips["refs/heads/"+branch]
	base, up, err := g.pushBase(ctx, clone, branch, head, tips)
	if fault.HasCode(err, CodePushRejected) {
		p.Refused = err
		return p, nil
	}
	if err != nil {
		return PushPlan{}, err
	}
	if up {
		p.Base, p.UpToDate = head, true
		return p, nil
	}
	p.Base = base
	span := []string{head}
	if base != emptyTree {
		span = append(span, "^"+base)
	}
	count, err := g.run(ctx, clone, append([]string{"rev-list", "--count"}, span...)...)
	if err != nil {
		return PushPlan{}, err
	}
	p.CommitCount, err = strconv.Atoi(strings.TrimSpace(count))
	if err != nil {
		// never a plan of no commits, which a person approving the push
		// would believe
		return PushPlan{}, fault.Internal("gitws: git's count of the commits a push would send could not be read as the number of commits", err)
	}
	ids, err := g.run(ctx, clone, append([]string{"rev-list", "-n", strconv.Itoa(MaxPlanCommits)}, span...)...)
	if err != nil {
		return PushPlan{}, err
	}
	p.Commits = append(p.Commits, strings.Fields(ids)...)
	out, err := g.run(ctx, clone, "diff-tree", "-r", "-z", "--raw", "--no-renames", "--ignore-submodules=none", base, head)
	if err != nil {
		return PushPlan{}, err
	}
	es := raw(out)
	has := paths(func() (string, error) { return g.run(ctx, clone, "ls-tree", "-r", "-z", "--name-only", head) })
	found := g.judge(es, has)
	// a protected path is judged by what the head holds against the base: it
	// is about what may be changed on the remote, which the head decides. A
	// hidden path is about what may leave the machine, and every commit sent
	// carries its blobs whatever a later commit did to them: each commit is
	// judged
	hist, err := g.hiddenInHistory(ctx, clone, base, head)
	if err != nil {
		return PushPlan{}, err
	}
	found = withHistory(found, hist)
	refused := map[string]ProtectedChange{}
	for _, c := range found {
		refused[c.Path] = c
	}
	var all []PlannedFile
	for _, e := range es {
		if g.Hides(e.path) {
			p.HiddenCount++
			continue
		}
		f := PlannedFile{Path: e.path, Change: change(e)}
		if c, ok := refused[e.path]; ok {
			f.Protected, f.Why = true, c.Why
		}
		all = append(all, f)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Protected != all[j].Protected {
			return all[i].Protected
		}
		return all[i].Path < all[j].Path
	})
	p.FileCount = len(all) + p.HiddenCount
	p.Files = append(p.Files, all[:min(len(all), MaxPlanFiles)]...)
	if len(found) > 0 {
		against := "the remote's " + branch
		if p.RemoteHead == "" {
			against = "the nearest commit the remote has"
			if base == emptyTree {
				against = "the remote, which holds nothing of this history"
			}
		}
		p.Refused = protectedError("push", fmt.Sprintf(
			"nothing was sent: the push of %s would carry protected or hidden paths changed against %s: %s. These files are the workspace's owner's to change, and the engine never pushes a protected or hidden path that was added, changed or deleted. "+
				"The owner pushes this branch himself; or a new commit that puts each back as the remote has it (or removes it where the remote has none) is made, and the branch pushed again: the engine rewrites no history",
			branch, against, named(found)), found)
	}
	return p, nil
}

// hiddenInHistory are the hidden paths that any commit of base..head adds,
// changes or deletes (every parent of a merge compared, renames off), each
// with the first commit that does, by the first 12 characters of its id.
func (g *Git) hiddenInHistory(ctx context.Context, clone, base, head string) ([]ProtectedChange, error) {
	span := []string{head}
	if base != emptyTree {
		span = append(span, "^"+base)
	}
	ids, err := g.run(ctx, clone, append([]string{"rev-list"}, span...)...)
	if err != nil {
		return nil, err
	}
	commits := strings.Fields(ids)
	if len(commits) == 0 {
		return nil, nil
	}
	res, err := g.raw(ctx, clone, g.env(), []byte(strings.Join(commits, "\n")+"\n"),
		"diff-tree", "--stdin", "-r", "-z", "-m", "--no-renames", "--root", "--raw", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	if res.Exit != 0 {
		return nil, failed("diff-tree", res)
	}
	var out []ProtectedChange
	seen := map[string]int{}
	at := ""
	parts := strings.Split(string(res.Stdout), "\x00")
	for i := 0; i < len(parts); i++ {
		tok := parts[i]
		if !strings.HasPrefix(tok, ":") {
			at = short12(strings.TrimSpace(tok))
			continue
		}
		f := strings.Fields(strings.TrimPrefix(tok, ":"))
		if i+1 >= len(parts) || len(f) < 5 {
			break
		}
		i++
		e := entry{oldMode: f[0], newMode: f[1], oldID: f[2], newID: f[3], path: parts[i]}
		if rule, ok := g.hidden(e.path); ok {
			// the oldest commit that touches it is the one named: where one
			// adds a file and a later one deletes it, the one that added it
			c := ProtectedChange{Path: e.path, Change: change(e), Why: hiddenWhy(rule), Hidden: true, Commit: at}
			if j, again := seen[e.path]; again {
				out[j] = c
			} else {
				seen[e.path] = len(out)
				out = append(out, c)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// withHistory is found with its hidden paths replaced by those the history
// carries, and those only the head's tree carries kept.
func withHistory(found, hist []ProtectedChange) []ProtectedChange {
	in := map[string]bool{}
	for _, h := range hist {
		in[h.Path] = true
	}
	var out []ProtectedChange
	for _, c := range found {
		if !c.Hidden || !in[c.Path] {
			out = append(out, c)
		}
	}
	out = append(out, hist...)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
