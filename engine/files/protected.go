package files

import (
	"fmt"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// ProtectedPath is the protected list's rule for one path of a work tree,
// and it is part of the engine's face: the file tools refuse to write a path
// it names, the confinement closes the same names (ProtectedNames), and the
// engine's commit, checkpoint, checkout and push will not carry such a path
// that was added, changed or deleted (engine/gitws). An embedder that marks
// protected paths (where a person approves a push) asks it, and gets the
// answer the engine gets. It answers why the path is protected, in words a
// refusal can carry.
//
// rel is relative to the tree's root, with `/` between its parts. fold
// compares names case-folded: true where the tree is on a case-insensitive
// volume (Tree.Folds), and always for a path that is to leave the machine,
// since another machine's checkout of it may fold. extra are the embedder's
// own names (Options.Protected), each with why ("": the owner protects it).
// has says whether a path of the same tree is there, as a file or a
// directory, for the shape of a bare repository (HEAD beside objects); nil
// judges on rel alone.
//
// A file whose content begins `gitdir:` (a worktree's or a submodule's
// link to its repository) is protected by its content too, which a path
// alone cannot show: GitdirPointer says it of a content.
func ProtectedPath(rel string, fold bool, extra map[string]string, has func(rel string) bool) (string, bool) {
	if why, ok := protectedName(rel, fold, extra); ok {
		return why, true
	}
	if has == nil {
		has = func(string) bool { return false }
	}
	return bareShape(rel, fold, has)
}

// GitdirPointer says a file's content, or its first bytes, is a gitdir:
// pointer file's.
func GitdirPointer(content []byte) bool {
	return strings.HasPrefix(string(content), "gitdir:")
}

// same compares two names composed (NFC: a name written in the decomposed
// form, as a volume may keep it, is the same name), case-folded when fold.
func same(fold bool, a, b string) bool {
	a, b = norm.NFC.String(a), norm.NFC.String(b)
	if fold {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// protectedName names the rule a root-relative path breaks: a segment
// anywhere in it, case-folded when fold.
func protectedName(rel string, fold bool, extra map[string]string) (string, bool) {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		if fold {
			s = strings.ToLower(s)
		}
		switch s {
		case ".git":
			return "`.git` is the repository's own metadata; commit, checkout and push change it", true
		case ".gitconfig", ".gitmodules":
			return fmt.Sprintf("`%s` configures git itself (it can run commands)", s), true
		case ".vscode", ".idea", ".claude", ".cursor", ".codex", ".gemini", ".mcp.json":
			return fmt.Sprintf("`%s` configures an editor or an agent (it can run commands or grant tools)", s), true
		case ".bashrc", ".zshrc", ".profile", ".bash_profile", ".zprofile", ".zshenv":
			return fmt.Sprintf("`%s` is a shell start-up file (it runs in every shell)", s), true
		case ".npmrc", ".yarnrc", ".yarnrc.yml", ".pypirc":
			return fmt.Sprintf("`%s` configures a package manager (registries and their tokens)", s), true
		case ".husky", ".pre-commit-config.yaml", "lefthook.yml":
			return fmt.Sprintf("`%s` defines git hooks (they run on commit)", s), true
		case ".gitlab-ci.yml":
			return "`.gitlab-ci.yml` is a CI pipeline (it runs with the repository's credentials)", true
		case ".github":
			if i+1 < len(segs) && same(fold, segs[i+1], "workflows") {
				return "`.github/workflows` holds CI pipelines (they run with the repository's credentials)", true
			}
		}
		if strings.HasPrefix(s, ".env") {
			return "`.env*` files hold environment secrets", true
		}
		// the embedder's own names, beside the list above
		for name, why := range extra {
			if same(fold, s, name) {
				if why == "" {
					why = "the workspace's owner protects it"
				}
				return fmt.Sprintf("`%s`: %s", name, why), true
			}
		}
	}
	return "", false
}

// bareShape refuses the shape of a bare repository: a top-level HEAD,
// objects/ or refs/, or a directory that would hold both HEAD and objects;
// has says what else the tree holds.
func bareShape(rel string, fold bool, has func(rel string) bool) (string, bool) {
	segs := strings.Split(rel, "/")
	const why = "it would give the work tree a git repository's shape (HEAD beside objects), which git would then run"
	if len(segs) == 1 && same(fold, segs[0], "HEAD") {
		return why, true
	}
	if len(segs) > 1 && (same(fold, segs[0], "objects") || same(fold, segs[0], "refs")) {
		return why, true
	}
	for i := 1; i < len(segs); i++ {
		dir := strings.Join(segs[:i], "/")
		if i == len(segs)-1 && same(fold, segs[i], "HEAD") && has(dir+"/objects") {
			return why, true
		}
		if i < len(segs)-1 && same(fold, segs[i], "objects") && has(dir+"/HEAD") {
			return why, true
		}
	}
	return "", false
}
