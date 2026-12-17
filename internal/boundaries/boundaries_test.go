package boundaries

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Every Go file git tracks in this repository keeps the rules.
func TestTheRepositoryKeepsItsBoundaries(t *testing.T) {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("finding the repository's root: %v", err)
	}
	dir := strings.TrimSpace(string(root))
	listed, err := exec.Command("git", "-C", dir, "ls-files", "*.go").Output()
	if err != nil {
		t.Fatalf("listing the Go files: %v", err)
	}
	var files []File
	for _, path := range strings.Fields(string(listed)) {
		src, err := os.ReadFile(dir + "/" + path)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, File{Path: path, Source: string(src)})
	}
	if len(files) < 10 {
		t.Fatalf("only %d Go files were found; the test is not looking at the repository", len(files))
	}
	violations, err := Check(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

// The check fails a file that breaks each rule, and passes what the rules allow.
func TestCheckFindsEachBrokenRule(t *testing.T) {
	cases := []struct {
		name, path, src, want string
	}{
		{"an import of Arbor", "engine/x.go", `package engine
import "github.com/loaapp/arbor/domain"
var _ = domain.X`, "engine/x.go:2: imports github.com/loaapp/arbor/domain"},
		{"an import of Arbor, in a test", "engine/x_test.go", `package engine
import _ "github.com/loaapp/arbor/module/coding"`, "engine/x_test.go:2: imports github.com/loaapp/arbor/module/coding"},
		{"a sleep in a test", "engine/x_test.go", `package engine
import "time"
func f() { time.Sleep(time.Second) }`, "engine/x_test.go:3: time.Sleep"},
		{"a sleep in main", "cmd/workspace/main.go", `package main
import "time"
func main() { time.Sleep(1) }`, "cmd/workspace/main.go:3: time.Sleep"},
		{"a sleep under another name", "engine/x.go", `package engine
import clock "time"
func f() { clock.Sleep(1) }`, "engine/x.go:3: time.Sleep"},
		{"the clock read in a library", "engine/x.go", `package engine
import "time"
var t = time.Now()`, "engine/x.go:3: time.Now"},
		{"time since, in a library", "engine/x.go", `package engine
import "time"
func f(t time.Time) time.Duration { return time.Since(t) }`, "engine/x.go:3: time.Since"},
		{"randomness in a library", "engine/x.go", `package engine
import "math/rand/v2"
var n = rand.Int()`, "engine/x.go:2: imports math/rand/v2"},
		{"a skip the runner cannot see", "engine/x_test.go", `package engine
import "testing"
func TestX(t *testing.T) { t.Skip("no bwrap") }`, "engine/x_test.go:3: t.Skip"},
		{"a formatted skip", "engine/x_test.go", `package engine
import "testing"
func TestX(tb *testing.T) { tb.Skipf("no %s", "bwrap") }`, "engine/x_test.go:3: tb.Skipf"},
		{"the system's randomness in a library", "seal/x.go", `package seal
import "crypto/rand"
var r = rand.Reader`, "seal/x.go:2: imports crypto/rand"},
	}
	for _, c := range cases {
		got, err := Check([]File{{Path: c.path, Source: c.src}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(got) != 1 || !strings.HasPrefix(got[0], c.want) {
			t.Errorf("%s: want one violation beginning %q, got %q", c.name, c.want, got)
		}
	}
}

func TestCheckAllowsWhatTheRulesAllow(t *testing.T) {
	allowed := []File{
		{"cmd/workspace/main.go", `package main
import ("crypto/rand"; "time")
var _, _ = rand.Reader, time.Now()`},
		{"engine/x_test.go", `package engine
import ("math/rand"; "time")
var _, _ = rand.Int(), time.Now()`},
		{"mcp/keepalive.go", `package mcp
import "time"
func tick(d time.Duration) *time.Ticker { return time.NewTicker(d) }
func guard() <-chan time.Time { return time.After(time.Second) }`},
		{"engine/x.go", `package engine
type clock struct{}
func (clock) Now() int { return 0 }
var time clock
var _ = time.Now()`}, // a value named time is not the package
		{"engine/z_test.go", `package engine
import ("testing"; "github.com/loaapp/workspace/internal/testenv")
func TestZ(t *testing.T) { testenv.Skip(t, "no bwrap") }`}, // the one way to skip
		{"internal/testenv/testenv_test.go", `package testenv
import "testing"
func TestS(t *testing.T) { t.Skip("inside the package that owns skipping") }`},
		{"engine/y.go", `package engine
import "github.com/loaapp/arbors/x"
var _ = x.X`}, // a module whose name only begins the same
	}
	got, err := Check(allowed)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("violations where there are none: %q", got)
	}
}
