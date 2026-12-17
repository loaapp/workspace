package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"

	"github.com/loaapp/workspace/internal/testenv"
)

// TestMain lets the test binary be the bubblewrap helper (HelperArg), as
// the arbor binary is on a node.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == HelperArg {
		os.Exit(HelperMain(os.Args[2:]))
	}
	os.Exit(m.Run())
}

var bg = context.Background()

// layout is a policy's directories for one test: a clone with a protected
// .git and a deny_read file, the workspace's temp, a hidden directory with a
// readable child, and an outside directory nothing may write.
type layout struct {
	root, temp, hidden, readable, secret, outside string
}

func newLayout(t *testing.T) layout {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	l := layout{root: filepath.Join(base, "clone"), temp: filepath.Join(base, "temp"), hidden: filepath.Join(base, "home"),
		outside: filepath.Join(base, "outside")}
	l.readable = filepath.Join(l.hidden, "toolchain")
	l.secret = filepath.Join(l.hidden, "secret.txt")
	for _, d := range []string{l.root, filepath.Join(l.root, ".git"), l.temp, l.readable, l.outside} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(l.root, ".git", "config"), []byte("[core]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(l.root, "main.go"), []byte("package main\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(l.root, "server.pem"), []byte("KEY\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(l.readable, "tool.txt"), []byte("tool\n"), 0o644))
	require.NoError(t, os.WriteFile(l.secret, []byte("hunter2\n"), 0o644))
	return l
}

func (l layout) policy() Policy {
	return Policy{Root: l.root, Temp: l.temp, Hidden: []string{l.hidden}, Readable: []string{l.readable}, DenyRead: []string{"*.pem"}}
}

// sh runs script under bash through r, in dir with env, and answers what it
// printed (both streams) and its exit code.
func sh(t *testing.T, r *Run, dir string, env []string, script string) (string, int) {
	t.Helper()
	argv := r.Wrap([]string{"/bin/bash", "-c", script}, dir)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, append([]string{}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return out.String(), exit.ExitCode()
	case err != nil:
		t.Fatalf("run %v: %v (%s)", argv, err, out.String())
	}
	return out.String(), 0
}

func baseEnv(l layout) []string {
	return []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + l.temp, "TMPDIR=" + l.temp}
}

// none runs the command as it is: the environment is what the caller built
// (nothing of the node's), the directory the caller's.
func TestNoneRunsTheCommandAsItIs(t *testing.T) {
	l := newLayout(t)
	r, err := NoneStrategy().Prepare(l.policy())
	require.NoError(t, err)
	defer r.Close()
	assert.Equal(t, None, r.Strategy)
	out, code := sh(t, r, l.root, append(baseEnv(l), "ONLY=this"), `echo "$ONLY"; pwd; env | wc -l | tr -d ' '`)
	require.Equal(t, 0, code, out)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 3, out)
	assert.Equal(t, "this", lines[0])
	assert.Equal(t, l.root, lines[1])
	// bash adds PWD, SHLVL and _ to the four the caller gave
	assert.LessOrEqual(t, atoi(t, lines[2]), 7)
	_, code = sh(t, r, l.root, baseEnv(l), "exit 3")
	assert.Equal(t, 3, code)
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	var n int
	_, err := fmt.Sscanf(s, "%d", &n)
	require.NoError(t, err, s)
	return n
}

// A policy names absolute, existing directories; anything else is refused
// before a command could run.
func TestPrepareRefusesABadPolicy(t *testing.T) {
	l := newLayout(t)
	for name, p := range map[string]Policy{
		"no root":            {Temp: l.temp},
		"relative root":      {Root: "clone", Temp: l.temp},
		"missing temp":       {Root: l.root, Temp: filepath.Join(l.temp, "nope")},
		"relative glob root": {Root: l.root, Temp: l.temp, Readable: []string{"toolchain"}},
	} {
		for _, s := range []Strategy{NoneStrategy(), SeatbeltStrategy("/usr/bin/sandbox-exec"), BubblewrapStrategy("/usr/bin/bwrap", nil)} {
			_, err := s.Prepare(p)
			require.Error(t, err, "%s %s", s.Name(), name)
			assert.True(t, fault.HasCode(err, "req.invalid"), "%s %s: %v", s.Name(), name, err)
		}
	}
}

// The node's choice (Node.Choose): an environment's strategy must be one
// the node detected and allowed; auto is the strongest of those; none only
// when the node lists it; anything missing is unavailable.sandbox with what
// is missing named. There is no silent fallback.
func TestChooseRefusesWhatTheNodeLacks(t *testing.T) {
	sb := Probe{Name: Seatbelt, Available: true}
	bw := Probe{Name: Bubblewrap, Reason: "bwrap is not on this node's PATH"}
	strict := NewNode([]Probe{sb, bw}, []string{Seatbelt, Bubblewrap}, nil)
	s, err := strict.Choose(Auto)
	require.NoError(t, err)
	assert.Equal(t, Seatbelt, s.Name())
	s, err = strict.Choose("")
	require.NoError(t, err)
	assert.Equal(t, Seatbelt, s.Name(), "the default is auto")

	_, err = strict.Choose(Bubblewrap)
	requireUnavailable(t, err, "bwrap is not on this node's PATH")
	_, err = strict.Choose(None)
	requireUnavailable(t, err, "--coding-sandbox")
	_, err = strict.Choose("firejail")
	require.True(t, fault.HasCode(err, "req.invalid"), "%v", err)

	// a node that has neither, and does not allow none: auto names both
	bare := NewNode([]Probe{{Name: Seatbelt, Reason: "sandbox-exec is not on this node's PATH"}, bw}, []string{Seatbelt, Bubblewrap}, nil)
	_, err = bare.Choose(Auto)
	requireUnavailable(t, err, "sandbox-exec is not on this node's PATH")
	requireUnavailable(t, err, "bwrap is not on this node's PATH")

	// the same node allowing none: auto is none, and so is none
	dev := NewNode([]Probe{{Name: Seatbelt, Reason: "missing"}, bw}, []string{None}, nil)
	s, err = dev.Choose(Auto)
	require.NoError(t, err)
	assert.Equal(t, None, s.Name())
	s, err = dev.Choose(None)
	require.NoError(t, err)
	assert.Equal(t, None, s.Name())

	// a strategy the node has but does not allow is refused
	noSeatbelt := NewNode([]Probe{sb, bw}, []string{Bubblewrap}, nil)
	_, err = noSeatbelt.Choose(Seatbelt)
	requireUnavailable(t, err, "--coding-sandbox")
	assert.Equal(t, []string{Bubblewrap}, noSeatbelt.Allowed())
}

func requireUnavailable(t *testing.T, err error, mention string) {
	t.Helper()
	require.Error(t, err)
	require.True(t, fault.HasCode(err, CodeUnavailable), "%v", err)
	assert.Contains(t, fault.As(err).Reason, mention)
}

// The allowed list (--coding-sandbox) is read once: auto is a request, not
// an entry; an unknown name is refused at boot.
func TestParseAllowed(t *testing.T) {
	got, err := ParseAllowed("seatbelt, bubblewrap")
	require.NoError(t, err)
	assert.Equal(t, []string{Seatbelt, Bubblewrap}, got)
	got, err = ParseAllowed("")
	require.NoError(t, err)
	assert.Equal(t, DefaultAllowed(), got)
	_, err = ParseAllowed("auto")
	require.Error(t, err)
	_, err = ParseAllowed("seatbelt,chroot")
	require.Error(t, err)
}

// Detect finds what the machine running the tests has: the strategy of its
// OS is available exactly when its binary is on the PATH and a probe runs.
func TestDetectReportsWhatTheMachineHas(t *testing.T) {
	probes := Detect(bg, DetectOptions{GOOS: runtime.GOOS, LookPath: exec.LookPath, Temp: t.TempDir(), Helper: helperArgv(t)})
	byName := map[string]Probe{}
	for _, p := range probes {
		byName[p.Name] = p
	}
	require.Contains(t, byName, Seatbelt)
	require.Contains(t, byName, Bubblewrap)
	_, sbErr := exec.LookPath("sandbox-exec")
	if runtime.GOOS == "darwin" && sbErr == nil {
		assert.True(t, byName[Seatbelt].Available, byName[Seatbelt].Reason)
	} else {
		assert.False(t, byName[Seatbelt].Available)
		assert.NotEmpty(t, byName[Seatbelt].Reason)
	}
	if _, err := exec.LookPath("bwrap"); err != nil || runtime.GOOS != "linux" {
		assert.False(t, byName[Bubblewrap].Available)
		assert.NotEmpty(t, byName[Bubblewrap].Reason)
	}
	// a fake PATH with nothing on it: both missing, each with its reason
	none := Detect(bg, DetectOptions{GOOS: runtime.GOOS, LookPath: func(string) (string, error) { return "", exec.ErrNotFound }, Temp: t.TempDir()})
	for _, p := range none {
		if p.Name == None {
			assert.True(t, p.Available, "none is always there; whether it is allowed is the node's")
			continue
		}
		assert.False(t, p.Available, p.Name)
		if (p.Name == Seatbelt && runtime.GOOS == "darwin") || (p.Name == Bubblewrap && runtime.GOOS == "linux") {
			assert.Contains(t, p.Reason, "PATH")
		} else {
			assert.Contains(t, p.Reason, runtime.GOOS)
		}
	}
}

// helperArgv is this test binary as the bubblewrap helper.
func helperArgv(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return []string{exe, HelperArg}
}

// strategyUnderTest is the OS's sandbox when its binary is on the machine's
// PATH; the test skips, saying which, when it is not.
func strategyUnderTest(t *testing.T) Strategy {
	t.Helper()
	switch runtime.GOOS {
	case "darwin":
		bin, err := exec.LookPath("sandbox-exec")
		if err != nil {
			testenv.Skip(t, "sandbox-exec is not on this machine's PATH: the Seatbelt strategy's tests need it")
		}
		return SeatbeltStrategy(bin)
	case "linux":
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			testenv.Skip(t, "bwrap is not on this machine's PATH (apt install bubblewrap): the bubblewrap strategy's tests need it")
		}
		s := BubblewrapStrategy(bin, helperArgv(t))
		if p := probe(bg, s, t.TempDir()); !p.Available {
			// the strategy's own flags pass on a plain Ubuntu host (checked on
			// 2026-11-10); a runner inside a container or under seccomp cannot
			// configure the new network namespace's loopback ("RTM_NEWADDR:
			// Operation not permitted"), which is the machine's, not the code's.
			// The probe's refusal is what a node reports, so the test says why it
			// cannot run here instead of failing CI on a runner's hardening.
			testenv.Skip(t, "bwrap is installed but cannot sandbox here: %s", p.Reason)
		}
		return s
	}
	testenv.Skip(t, "no sandbox strategy for %s", runtime.GOOS)
	return nil
}

// The OS sandbox's file rules (docs/coding-tools-design.md §3): the clone
// and the temp writable, its .git and the protected list not, the deny_read
// paths neither read nor written, the hidden directories unreadable but for
// what is readable inside them, nothing else writable.
func TestTheSandboxKeepsTheFileRules(t *testing.T) {
	s := strategyUnderTest(t)
	l := newLayout(t)
	r, err := s.Prepare(l.policy())
	require.NoError(t, err)
	defer r.Close()
	assert.Equal(t, s.Name(), r.Strategy)
	env := baseEnv(l)
	ok := func(script string) string {
		t.Helper()
		out, code := sh(t, r, l.root, env, script)
		require.Equal(t, 0, code, "%s: %s", script, out)
		return out
	}
	refused := func(script string) {
		t.Helper()
		out, code := sh(t, r, l.root, env, script)
		require.NotEqual(t, 0, code, "%s should be refused: %s", script, out)
	}
	ok("echo hi > new.txt && mkdir -p src/a && echo x > src/a/b.go && cat main.go")
	ok("echo t > " + filepath.Join(l.temp, "t.txt"))
	refused("echo x > " + filepath.Join(l.outside, "x.txt"))
	refused("echo x >> .git/config")
	refused("mkdir -p .git/hooks && echo x > .git/hooks/pre-commit")
	refused("cat server.pem")
	refused("echo y > server.pem")
	refused("cat " + l.secret)
	assert.Equal(t, "tool\n", ok("cat "+filepath.Join(l.readable, "tool.txt")))
	ok("cd " + l.readable + " && test -d " + l.hidden) // the way in may be walked
	listing, _ := sh(t, r, l.root, env, "ls "+l.hidden)
	assert.NotContains(t, listing, "secret.txt", "what is hidden is not listed: refused (Seatbelt) or an empty mount (bubblewrap)")
	// a protected name that already exists is not writable either
	require.NoError(t, os.MkdirAll(filepath.Join(l.root, ".vscode"), 0o755))
	r2, err := s.Prepare(l.policy())
	require.NoError(t, err)
	defer r2.Close()
	out, code := sh(t, r2, l.root, env, "echo '{}' > .vscode/tasks.json")
	require.NotEqual(t, 0, code, out)
	// an embedder's own name is protected only where the embedder says so
	require.NoError(t, os.MkdirAll(filepath.Join(l.root, ".deploy"), 0o755))
	out, code = sh(t, r2, l.root, env, "echo before > .deploy/one.sh")
	require.Equal(t, 0, code, "nobody protected it: %s", out)
	own := l.policy()
	own.Protected = []string{".deploy"}
	r3, err := s.Prepare(own)
	require.NoError(t, err)
	defer r3.Close()
	out, code = sh(t, r3, l.root, env, "echo after > .deploy/two.sh")
	require.NotEqual(t, 0, code, "the embedder protected it: %s", out)
	data, _ := os.ReadFile(filepath.Join(l.root, "new.txt"))
	assert.Equal(t, "hi\n", string(data))
}

// The network: no route out but to the workspace's proxy endpoint and the
// loopback ports its own processes bound; with no proxy, none at all.
func TestTheSandboxKeepsTheNetworkRules(t *testing.T) {
	s := strategyUnderTest(t)
	l := newLayout(t)
	proxy, proxySock := listen(t, shortDir(t), "proxy.sock")
	other, _ := listen(t, "", "")
	connect := func(port int) string {
		return fmt.Sprintf("exec 3<>/dev/tcp/127.0.0.1/%d && echo connected", port)
	}
	// no network: neither port
	r, err := s.Prepare(l.policy())
	require.NoError(t, err)
	defer r.Close()
	for _, port := range []int{proxy, other} {
		out, code := sh(t, r, l.root, baseEnv(l), connect(port))
		require.NotEqual(t, 0, code, "port %d should be unreachable: %s", port, out)
	}
	// the proxy: its port only
	p := l.policy()
	p.Network = Network{Proxy: fmt.Sprintf("127.0.0.1:%d", proxy), Socket: proxySock}
	r2, err := s.Prepare(p)
	require.NoError(t, err)
	defer r2.Close()
	out, code := sh(t, r2, l.root, baseEnv(l), connect(proxy))
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "connected")
	out, code = sh(t, r2, l.root, baseEnv(l), connect(other))
	require.NotEqual(t, 0, code, "a port nobody allowed: %s", out)
}

// shortDir is a directory whose path a Unix socket fits under (macOS
// allows 104 bytes; a test's temp directory is longer).
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "sbx")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	r, err := filepath.EvalSymlinks(d)
	require.NoError(t, err)
	return r
}

// listen serves a TCP port on loopback that greets every connection (and a
// unix socket at dir/name forwarding to it, when dir is given: the
// bubblewrap side of a proxy endpoint).
func listen(t *testing.T, dir, name string) (int, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go serve(ln)
	sock := ""
	if dir != "" {
		sock = filepath.Join(dir, name)
		ul, err := net.Listen("unix", sock)
		require.NoError(t, err)
		t.Cleanup(func() { ul.Close() })
		go serve(ul)
	}
	return ln.Addr().(*net.TCPAddr).Port, sock
}

func serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = c.Write([]byte("hello\n"))
		c.Close()
	}
}
