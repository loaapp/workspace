// Package scripts holds the tests of the scripts that stamp a build with the version it is built
// from (stamp.sh and ldflags.sh): the tag from a clean tree at exactly a tag, which commit
// otherwise, and a refusal, not a warning, where a release is asked of any other tree.
package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/loaapp/workspace/internal/testenv"
)

func here(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}

// repo is a git repository with the two scripts in it, one commit made.
func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		testenv.Skip(t, "git is not on the PATH")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stamp.sh", "ldflags.sh"} {
		b, err := os.ReadFile(filepath.Join(here(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "scripts", name), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "init", "-q", "-b", "main")
	commit(t, dir, "one")
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", name)
	return git(t, dir, "rev-parse", "--short=12", "HEAD")
}

// stamp runs stamp.sh in the repository and answers its three fields, its exit code and its stderr.
func stamp(t *testing.T, dir string, args ...string) (fields []string, code int, stderr string) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(dir, "scripts", "stamp.sh")}, args...)...)
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out)), code, errBuf.String()
}

func TestATagsTreeSaysTheTagExactly(t *testing.T) {
	dir := repo(t)
	for _, annotated := range []bool{false, true} {
		tag := "v0.13.2"
		if annotated {
			tag = "v0.13.3"
			git(t, dir, "tag", "-a", tag, "-m", "notes")
		} else {
			git(t, dir, "tag", tag)
		}
		sha := git(t, dir, "rev-parse", "--short=12", "HEAD")
		for _, args := range [][]string{nil, {"--release"}} {
			f, code, stderr := stamp(t, dir, args...)
			if code != 0 || len(f) != 3 || f[0] != git(t, dir, "describe", "--tags", "--exact-match", "--match", "v[0-9]*", "HEAD") || f[1] != sha {
				t.Errorf("annotated %v, %v: exit %d, %q, %s", annotated, args, code, f, stderr)
			}
		}
		commit(t, dir, "after-"+tag) // the next case begins from a commit with no tag
	}
}

func TestAnUntaggedCommitSaysWhichCommitItIsAndIsNeverAVersion(t *testing.T) {
	dir := repo(t)
	git(t, dir, "tag", "v0.13.2")
	sha := commit(t, dir, "two")
	f, code, _ := stamp(t, dir)
	if code != 0 || len(f) != 3 || f[0] != "dryrun-"+sha || f[1] != sha {
		t.Errorf("exit %d, %q, want dryrun-%s", code, f, sha)
	}
	// a tag that is no release's name does not make a version
	git(t, dir, "tag", "not-a-release")
	if f, _, _ := stamp(t, dir); f[0] != "dryrun-"+sha {
		t.Errorf("a tag that is no version gave %q", f)
	}
}

func TestADirtyTreeIsNeverTheTag(t *testing.T) {
	dir := repo(t)
	git(t, dir, "tag", "v0.13.2")
	sha := git(t, dir, "rev-parse", "--short=12", "HEAD")
	for what, change := range map[string]func(){
		"a changed file":   func() { os.WriteFile(filepath.Join(dir, "one.txt"), []byte("changed\n"), 0o644) },
		"a file not added": func() { os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("x\n"), 0o644) },
	} {
		change()
		f, code, _ := stamp(t, dir)
		if code != 0 || f[0] != "dryrun-"+sha+"-dirty" {
			t.Errorf("%s: exit %d, %q", what, code, f)
		}
		_, code, stderr := stamp(t, dir, "--release")
		if code == 0 || !strings.Contains(stderr, "changes of its own") {
			t.Errorf("%s: a release was not refused (exit %d): %s", what, code, stderr)
		}
		git(t, dir, "checkout", "-q", ".")
		os.Remove(filepath.Join(dir, "stray.txt"))
	}
}

func TestAReleaseOfAnUntaggedCommitIsRefusedAndPrintsNothing(t *testing.T) {
	dir := repo(t)
	cmd := exec.Command("bash", filepath.Join(dir, "scripts", "stamp.sh"), "--release")
	out, err := cmd.Output()
	if err == nil || len(out) != 0 {
		t.Errorf("err %v, stdout %q", err, out)
	}
	if _, code, stderr := stamp(t, dir, "--release"); code != 1 || !strings.Contains(stderr, "no v<major>.<minor>.<patch> tag") {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestNoCheckoutIsRefusedNotGuessed(t *testing.T) {
	dir := repo(t)
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, code, stderr := stamp(t, dir); code == 0 || !strings.Contains(stderr, "not a git checkout") {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestLdflagsAreInOnePlaceAndRefuseWhatIsNotAVersion(t *testing.T) {
	dir := repo(t)
	run := func(args ...string) (string, error) {
		out, err := exec.Command("bash", append([]string{filepath.Join(dir, "scripts", "ldflags.sh")}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	got, err := run("v0.13.2", "abc123def456", "2026-12-17")
	want := "-s -w -X main.version=v0.13.2 -X main.commit=abc123def456 -X main.date=2026-12-17"
	if err != nil || got != want {
		t.Errorf("%q, %v", got, err)
	}
	for _, bad := range [][]string{{"v1", "a"}, {"v1 -X main.x=y", "a", "b"}, {"", "a", "b"}, {`v1"`, "a", "b"}, {"v1", "a;b", "c"}} {
		if _, err := run(bad...); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// The binary built with the flags says what it was stamped with, in its own words: a stamped daemon
// is not a "dev" build, which a node that requires the Workspace version it links refuses.
func TestABinaryBuiltWithTheFlagsSaysItsVersion(t *testing.T) {
	root := filepath.Join(here(t), "..")
	flags, err := exec.Command("bash", filepath.Join(here(t), "ldflags.sh"), "v0.13.2", "abc123def456", "2026-12-17").Output()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "workspace")
	build := exec.Command("go", "build", "-trimpath", "-ldflags", strings.TrimSpace(string(flags)), "-o", bin, "./cmd/workspace")
	build.Dir = root
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "workspace version v0.13.2 (commit abc123def456, built 2026-12-17)" {
		t.Errorf("%q, %v", out, err)
	}
}

// A tag is a version only as v<major>.<minor>.<patch>, with an optional pre-release and build metadata.
func TestOnlyARealVersionPatternIsATag(t *testing.T) {
	for tag, ok := range map[string]bool{
		"v0.13.2": true, "v1.0.0-rc.1": true, "v1.2.3+b2": true, "v10.20.30-alpha.1+b3": true,
		"v1garbage": false, "v1": false, "v1.2": false, "v1.2.3.4": false, "v1.2.x": false, "version-1.2.3": false, "1.2.3": false, "v1.2.3-": false,
	} {
		dir := repo(t)
		git(t, dir, "tag", tag)
		sha := git(t, dir, "rev-parse", "--short=12", "HEAD")
		f, code, _ := stamp(t, dir, "--release")
		if ok && (code != 0 || len(f) != 3 || f[0] != tag) {
			t.Errorf("%s is a version and gave exit %d, %q", tag, code, f)
		}
		if !ok {
			if code == 0 {
				t.Errorf("%s is no version and a release was made of it: %q", tag, f)
			}
			if f, _, _ := stamp(t, dir); len(f) != 3 || f[0] != "dryrun-"+sha {
				t.Errorf("%s is no version and gave %q", tag, f)
			}
		}
	}
}

// Two version tags on one commit are ambiguous: a release is refused, naming both; a build for a person is not a version.
func TestSeveralVersionTagsOnOneCommitAreRefusedByARelease(t *testing.T) {
	dir := repo(t)
	git(t, dir, "tag", "-a", "v0.13.2", "-m", "notes")
	git(t, dir, "tag", "-a", "v0.13.2-rc1", "-m", "notes")
	sha := git(t, dir, "rev-parse", "--short=12", "HEAD")
	f, code, stderr := stamp(t, dir, "--release")
	if code != 1 || len(f) != 0 || !strings.Contains(stderr, "v0.13.2") || !strings.Contains(stderr, "v0.13.2-rc1") || !strings.Contains(stderr, "several version tags") {
		t.Errorf("exit %d, %q: %s", code, f, stderr)
	}
	if f, code, _ := stamp(t, dir); code != 0 || f[0] != "dryrun-"+sha {
		t.Errorf("exit %d, %q: with two tags git would pick one by its own rule, and the script does not", code, f)
	}
	// a tag that is no version beside one version is not a second
	git(t, dir, "tag", "-d", "v0.13.2-rc1")
	git(t, dir, "tag", "backup-of-the-branch")
	if f, code, _ := stamp(t, dir, "--release"); code != 0 || f[0] != "v0.13.2" {
		t.Errorf("exit %d, %q", code, f)
	}
}
