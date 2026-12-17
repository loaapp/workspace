package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenRefusesARootThatIsNotAnAbsoluteDirectory(t *testing.T) {
	_, err := Open(Options{Root: "relative/dir"})
	requireCode(t, err, "req.invalid.params")
	_, err = Open(Options{Root: filepath.Join(tempRoot(t), "missing")})
	requireCode(t, err, "req.invalid.params")
	root := tempRoot(t)
	file := put(t, root, "f.txt", "x")
	_, err = Open(Options{Root: file})
	requireCode(t, err, "req.invalid.params")
}

func TestOpenDetectsCaseFolding(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "probe", "x")
	_, err := os.Stat(filepath.Join(root, "PROBE"))
	assert.Equal(t, err == nil, tr.fold, "the tree's fold must match the volume")
}

func TestResolveRelativeAndAbsolute(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "src/a.go", "package a\n")
	abs, rel, err := tr.Resolve("src/a.go", false)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "src", "a.go"), abs)
	assert.Equal(t, "src/a.go", rel)

	abs2, rel2, err := tr.Resolve(filepath.Join(root, "src", "a.go"), false)
	require.NoError(t, err)
	assert.Equal(t, abs, abs2)
	assert.Equal(t, rel, rel2)

	_, rel, err = tr.Resolve("", false)
	require.NoError(t, err)
	assert.Equal(t, ".", rel)

	// A create's missing parents resolve through the deepest existing ancestor.
	_, rel, err = tr.Resolve("new/deep/file.go", true)
	require.NoError(t, err)
	assert.Equal(t, "new/deep/file.go", rel)
}

func TestResolveRefusesOutsideTheRoot(t *testing.T) {
	tr, root := newTree(t, Options{})
	outside := tempRoot(t)
	put(t, outside, "secret.txt", "s")
	sibling := root + "2"
	require.NoError(t, os.MkdirAll(sibling, 0o755))
	t.Cleanup(func() { os.RemoveAll(sibling) })
	put(t, sibling, "x.txt", "x")

	require.NoError(t, os.Symlink(outside, filepath.Join(root, "linkdir")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "linkfile")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "nothing-yet"), filepath.Join(root, "dangling")))

	cases := map[string]string{
		"dotdot":             "../" + filepath.Base(outside) + "/secret.txt",
		"dotdot inside":      "src/../../x",
		"absolute":           filepath.Join(outside, "secret.txt"),
		"symlinked parent":   "linkdir/secret.txt",
		"symlink last":       "linkfile",
		"dangling last":      "dangling",
		"string-prefix root": filepath.Join(sibling, "x.txt"),
	}
	for name, p := range cases {
		for _, write := range []bool{false, true} {
			_, _, err := tr.Resolve(p, write)
			de := requireCode(t, err, "req.invalid.path")
			assert.Contains(t, de.Reason, root, "%s: the reason names the root", name)
			assert.Contains(t, de.Reason, "relative to the workspace's root", name)
		}
	}
	// And the operations refuse them the same way.
	_, err := tr.Read(bg, ReadArgs{Path: "linkfile"})
	requireCode(t, err, "req.invalid.path")
	_, err = tr.Write(bg, WriteArgs{Path: "linkdir/new.txt", Content: "x"})
	requireCode(t, err, "req.invalid.path")
	_, err = tr.Write(bg, WriteArgs{Path: "dangling", Content: "x"})
	requireCode(t, err, "req.invalid.path")
	_, err = os.Stat(filepath.Join(outside, "nothing-yet"))
	assert.True(t, os.IsNotExist(err), "nothing written outside")
}

func TestResolveFollowsASymlinkInsideTheRoot(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "real/target.txt", "hello\n")
	require.NoError(t, os.Symlink(filepath.Join(root, "real", "target.txt"), filepath.Join(root, "alias.txt")))
	require.NoError(t, os.Symlink("real", filepath.Join(root, "reallink")))
	abs, rel, err := tr.Resolve("alias.txt", false)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "real", "target.txt"), abs)
	assert.Equal(t, "real/target.txt", rel)
	_, rel, err = tr.Resolve("reallink/target.txt", false)
	require.NoError(t, err)
	assert.Equal(t, "real/target.txt", rel)
	r, err := tr.Read(bg, ReadArgs{Path: "alias.txt"})
	require.NoError(t, err)
	assert.Contains(t, r.Text, "1: hello")
}

func TestHardLinkIsOutside(t *testing.T) {
	tr, root := newTree(t, Options{})
	outside := tempRoot(t)
	src := put(t, outside, "passwd", "root:x\n")
	require.NoError(t, os.Link(src, filepath.Join(root, "hl")))
	_, err := tr.Read(bg, ReadArgs{Path: "hl"})
	de := requireCode(t, err, "req.invalid.path")
	assert.Contains(t, de.Reason, "hard link")
	_, err = tr.Write(bg, WriteArgs{Path: "hl", Content: "x", Shown: Hash([]byte("root:x\n"))})
	requireCode(t, err, "req.invalid.path")
	_, err = tr.Edit(bg, EditArgs{Path: "hl", Old: "root", New: "toor", Shown: Hash([]byte("root:x\n"))})
	requireCode(t, err, "req.invalid.path")
	assert.Equal(t, "root:x\n", content(t, outside, "passwd"))
}

func TestProtectedWritesAreRefused(t *testing.T) {
	tr, root := newTree(t, Options{})
	paths := []string{
		".git", ".git/config", ".git/hooks/pre-commit", "sub/.git/HEAD",
		".gitconfig", "a/.gitmodules", ".gitmodules",
		".env", ".env.local", "deploy/.env.production",
		".vscode/settings.json", ".idea/workspace.xml", ".claude/settings.json",
		".cursor/rules", ".codex/config.toml", ".gemini/settings.json", ".mcp.json",
		".bashrc", ".zshrc", ".profile", ".bash_profile", ".zprofile", ".zshenv",
		".npmrc", "web/.npmrc", ".yarnrc", ".yarnrc.yml", ".pypirc",
		".husky/pre-commit", ".pre-commit-config.yaml", "lefthook.yml",
		".github/workflows/ci.yml", "pkg/.github/workflows/x.yml", ".gitlab-ci.yml",
	}
	for _, p := range paths {
		// `.env*` is hidden as well as protected, and hidden wins: the refusal
		// is the hidden one, which says the path the caller gave and nothing more
		want := "auth.forbidden.protected_path"
		if strings.Contains(p, ".env") {
			want = "auth.forbidden.deny_read"
		}
		_, _, err := tr.Resolve(p, true)
		de := requireCode(t, err, want)
		assert.NotEmpty(t, de.Reason, p)
		_, err = tr.Write(bg, WriteArgs{Path: p, Content: "x\n"})
		requireCode(t, err, want)
	}
	// Reads of protected paths are fine (but .env* is deny_read, below).
	put(t, root, ".gitmodules", "[submodule]\n")
	_, err := tr.Read(bg, ReadArgs{Path: ".gitmodules"})
	require.NoError(t, err)
	// .github outside workflows is not protected.
	_, _, err = tr.Resolve(".github/CODEOWNERS", true)
	require.NoError(t, err)
	// an embedder's own configuration is not in the engine's list
	_, _, err = tr.Resolve("arbor.yaml", true)
	require.NoError(t, err)
}

// An embedder adds its own names to the protected list, each with why: they
// are refused at any depth, as the engine's own are, and the refusal says
// the embedder's reason.
func TestAnEmbeddersOwnNamesAreProtected(t *testing.T) {
	tr, _ := newTree(t, Options{Protected: map[string]string{"arbor.yaml": "it holds the project's secrets block", ".deploy": ""}})
	for _, p := range []string{"arbor.yaml", "apps/arbor.yaml", ".deploy/prod.sh", "a/.deploy/x"} {
		_, _, err := tr.Resolve(p, true)
		requireCode(t, err, "auth.forbidden.protected_path")
		_, err = tr.Write(bg, WriteArgs{Path: p, Content: "x\n"})
		requireCode(t, err, "auth.forbidden.protected_path")
	}
	_, _, err := tr.Resolve("arbor.yaml", true)
	assert.Contains(t, requireCode(t, err, "auth.forbidden.protected_path").Reason, "secrets block")
	_, _, err = tr.Resolve(".deploy/x", true)
	assert.Contains(t, requireCode(t, err, "auth.forbidden.protected_path").Reason, "the workspace's owner protects it")
	_, _, err = tr.Resolve("deploy.yaml", true)
	require.NoError(t, err, "a name that only resembles one")
	assert.True(t, ProtectedName("arbor.yaml"))
	for _, bad := range []string{"", "a/b", "*.yaml", "..", "x[1]"} {
		assert.False(t, ProtectedName(bad), bad)
	}
}

func TestGitdirPointerIsProtected(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "vendor/lib/pointer", "gitdir: /elsewhere/.git/worktrees/x\n")
	_, _, err := tr.Resolve("vendor/lib/pointer", true)
	de := requireCode(t, err, "auth.forbidden.protected_path")
	assert.Contains(t, de.Reason, "gitdir:")
	_, err = tr.Write(bg, WriteArgs{Path: "vendor/new", Content: "gitdir: /x/.git\n"})
	requireCode(t, err, "auth.forbidden.protected_path")
}

func TestBareRepositoryShapeIsRefused(t *testing.T) {
	tr, root := newTree(t, Options{})
	for _, p := range []string{"HEAD", "objects/ab/cdef", "refs/heads/main"} {
		_, _, err := tr.Resolve(p, true)
		requireCode(t, err, "auth.forbidden.protected_path")
	}
	require.NoError(t, os.MkdirAll(filepath.Join(root, "x", "objects"), 0o755))
	_, _, err := tr.Resolve("x/HEAD", true)
	requireCode(t, err, "auth.forbidden.protected_path")
	put(t, root, "y/HEAD", "ref: refs/heads/main\n")
	_, _, err = tr.Resolve("y/objects/pack/p", true)
	requireCode(t, err, "auth.forbidden.protected_path")
	// HEAD alone in a subdirectory is fine.
	_, _, err = tr.Resolve("z/HEAD", true)
	require.NoError(t, err)
}

func TestCaseSwappedGitConfigOnACaseInsensitiveVolume(t *testing.T) {
	probe, root := newTree(t, Options{})
	put(t, root, ".git/config", "[core]\n")
	// the rule under test is the fold, whatever the volume does (the
	// detection is tested above): a tree built as if the volume folded, its
	// deny rules compiled with it, since a flag flipped after Open would
	// leave them case-sensitive on a case-sensitive volume (CI's Linux)
	tr, err := build(probe.o, probe.root, true)
	require.NoError(t, err)
	_, _, err = tr.Resolve(".GIT/config", true)
	requireCode(t, err, "auth.forbidden.protected_path")
	_, _, err = tr.Resolve(".ENV", false)
	requireCode(t, err, "auth.forbidden.deny_read")
	_, _, err = tr.Resolve(".Git/Hooks/pre-commit", true)
	requireCode(t, err, "auth.forbidden.protected_path")
	_, _, err = tr.Resolve(".GitHub/Workflows/ci.yml", true)
	requireCode(t, err, "auth.forbidden.protected_path")
	_, _, err = tr.Resolve(strings.ToUpper("readme.md"), true)
	require.NoError(t, err)
}

func TestDenyReadForReadWriteAndCreate(t *testing.T) {
	tr, root := newTree(t, Options{DenyRead: []string{"secrets/**", "*.sqlite", "/config/prod.json"}})
	put(t, root, "secrets/api.txt", "k")
	put(t, root, "data/db.sqlite", "d")
	put(t, root, "config/prod.json", "{}")
	put(t, root, "keys/server.pem", "pem")
	put(t, root, "keys/server.key", "key")
	put(t, root, "home/id_rsa", "rsa")
	put(t, root, ".env.local", "A=1")
	for _, p := range []string{"secrets/api.txt", "data/db.sqlite", "config/prod.json", "keys/server.pem", "keys/server.key", "home/id_rsa", ".env.local"} {
		_, err := tr.Read(bg, ReadArgs{Path: p})
		de := requireCode(t, err, "auth.forbidden.deny_read")
		assert.Contains(t, de.Reason, "deny_read", p)
	}
	_, err := tr.Read(bg, ReadArgs{Path: "secrets/api.txt"})
	assert.NotContains(t, domainReason(err), "secrets/**", "the rule is named to no one")
	_, err = tr.Write(bg, WriteArgs{Path: "secrets/new.txt", Content: "x"})
	requireCode(t, err, "auth.forbidden.deny_read")
	_, err = tr.Write(bg, WriteArgs{Path: "other/new.pem", Content: "x"})
	requireCode(t, err, "auth.forbidden.deny_read")
	_, err = tr.Edit(bg, EditArgs{Path: "data/db.sqlite", Old: "d", New: "e", Shown: Hash([]byte("d"))})
	requireCode(t, err, "auth.forbidden.deny_read")
	// config/other.json is not denied: the slash rule is anchored to the root.
	put(t, root, "sub/config/prod.json", "{}")
	_, err = tr.Read(bg, ReadArgs{Path: "sub/config/prod.json"})
	require.NoError(t, err)
	assert.Equal(t, []string{".env*", "*.pem", "*.key", "id_*"}, DefaultDenyRead())
}

func TestResolveRefusesWritingTheRootItself(t *testing.T) {
	tr, _ := newTree(t, Options{})
	_, _, err := tr.Resolve(".", true)
	requireCode(t, err, "req.invalid.path")
}

func domainReason(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
