package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/loaapp/workspace/cli"
	"github.com/loaapp/workspace/engine/enginetest"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func daemonDeps() cli.Deps {
	n := 0
	return cli.Deps{
		NewID: func() string { n++; return fmt.Sprintf("t%d", n) }, Version: "0.0.0", Commit: "abc", Date: "2026-11-12",
		Clock: enginetest.NewClock(enginetest.T0), GOOS: runtime.GOOS,
		Random: func(b []byte) error {
			for i := range b {
				b[i] = byte(i * 7)
			}
			return nil
		},
	}
}

// workspaceOnDisk is a repository and a configuration for a daemon over it.
func workspaceOnDisk(t *testing.T) (config string) {
	t.Helper()
	base := enginetest.ShortDir(t)
	root := filepath.Join(base, "repo")
	enginetest.Git(t, base, "clone", "-q", enginetest.BareRemote(t), root)
	config = filepath.Join(base, "workspace.yaml")
	// a snapshot's guard that no load on the machine trips
	body := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: none\nsnapshots: {guard: 40s}\nauthor:\n  name: Owner\n  email: owner@example.test\n", root, filepath.Join(base, "data"))
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return config
}

// The whole of it, as its owner runs it: a token is made and printed once,
// the daemon serves, the checker passes against it with the token from a
// file, and an interrupt stops it cleanly with exit 0.
func TestServeFromATokenToAStop(t *testing.T) {
	config := workspaceOnDisk(t)
	deps := daemonDeps()

	// without a token the daemon does not start, and says what to run
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), []string{"serve", "--config", config}, &out, &errOut, deps)
	if code != cli.ExitFailed || !strings.Contains(errOut.String(), "workspace token new") {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = cli.Main(context.Background(), []string{"token", "new", "--config", config}, &out, &errOut, deps)
	token := strings.TrimSpace(out.String())
	if code != cli.ExitOK || !strings.HasPrefix(token, "wst_") || strings.Contains(token, "\n") || errOut.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, interrupt := context.WithCancel(context.Background())
	var serveOut bytes.Buffer
	log := &lockedBuffer{}
	done := make(chan int, 1)
	go func() { done <- cli.Main(ctx, []string{"serve", "--config", config}, &serveOut, log, deps) }()
	addr := regexp.MustCompile(`msg=serving on=(127\.0\.0\.1:\d+)`)
	var endpoint string
	guard := time.After(30 * time.Second)
	for endpoint == "" {
		if m := addr.FindStringSubmatch(log.String()); m != nil {
			endpoint = "http://" + m[1]
			break
		}
		select {
		case code := <-done:
			t.Fatalf("serve ended with exit %d: %s", code, log.String())
		case <-guard:
			t.Fatalf("serve never said where it serves: %s", log.String())
		default:
			runtime.Gosched()
		}
	}

	// the checker without the token cannot reach it; with it, it passes
	// each run with a directory of its own, as main gives it
	run := func(t *testing.T, args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := cli.Main(context.Background(), args, &out, &errOut, deps)
		return code, out.String(), errOut.String()
	}
	code, _, stderr := run(t, "conformance", "--endpoint", endpoint)
	if code != cli.ExitUnavailable {
		t.Errorf("without the token: exit %d, stderr %q", code, stderr)
	}
	code, stdout, stderr := run(t, "conformance", "--endpoint", endpoint, "--token-file", tokenFile)
	// the daemon exposes no secret to its commands (`env` is literals), and
	// the run is given none: SecretsAreRedacted is skipped, saying so
	noSecret := "skip  SecretsAreRedacted: workspace reports no secret exposed to commands, and the run was given no test secret to look for"
	if code != cli.ExitOK || !strings.Contains(stdout, "19 passed, 0 failed, 10 skipped") || !strings.Contains(stdout, noSecret) ||
		!strings.Contains(stdout, "skip  CommitsAreMade: it leaves two commits in the workspace's repository; run it where that is wanted (--commit)") {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	// where the owner says the run may commit, every check runs but that one
	code, stdout, stderr = run(t, "conformance", "--endpoint", endpoint, "--token-file", tokenFile, "--commit")
	if code != cli.ExitOK || !strings.Contains(stdout, "22 passed, 0 failed, 7 skipped") || !strings.Contains(stdout, noSecret) {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "left behind") {
		t.Errorf("the run left something behind:\n%s", stdout)
	}
	if !strings.Contains(stdout, "also not offered: dropped output") {
		t.Errorf("what the daemon leaves out is not said:\n%s", stdout)
	}

	interrupt()
	select {
	case code := <-done:
		if code != cli.ExitOK {
			t.Errorf("a stop that was asked for exits %d: %s", code, log.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
	if serveOut.Len() != 0 {
		t.Errorf("serve printed on stdout: %q", serveOut.String())
	}
	if strings.Contains(log.String(), token) {
		t.Error("the token is in the daemon's log")
	}
}

func TestServeAndTokenUsage(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("root: relative\nnonsense: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"serve without a configuration":      {"serve"},
		"serve with one that is not there":   {"serve", "--config", "/no/such/file.yaml"},
		"serve with one that does not read":  {"serve", "--config", bad},
		"token new without a configuration":  {"token", "new"},
		"token with an unknown command":      {"token", "burn"},
		"conformance with no file of tokens": {"conformance", "--endpoint", "http://127.0.0.1:1/", "--token-file", "/no/such/token"},
	} {
		code, stdout, stderr := run(t, args...)
		if code != cli.ExitUsage || stdout != "" || !strings.HasPrefix(stderr, "error: ") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
	}
}
