package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/internal/testenv"
)

// What making loopback plain under bubblewrap rests on, tried before the
// rest is written (docs/notes/first-sessions-report.md, the server story).
// Bubblewrap is Linux's: on another system there is nothing to try.

// A Unix socket under a read-only bind can be connected to. Each command
// is to be given the workspace's other commands' published sockets
// read-only, and its helper connects to them.
func TestASocketUnderAReadOnlyBindIsConnectedTo(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	s := strategyUnderTest(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		testenv.Skip(t, "python3 is not on this machine's PATH: the test's client is a python one-liner")
	}
	l := newLayout(t)
	dir := shortDir(t)
	_, sock := listen(t, dir, "other.sock")
	p := l.policy()
	p.Readable = append(p.Readable, dir) // bound read-only, under the hidden /tmp
	r, err := s.Prepare(p)
	require.NoError(t, err)
	defer r.Close()
	client := fmt.Sprintf(`import socket
s = socket.socket(socket.AF_UNIX)
s.connect(%q)
print("got", s.recv(16).decode().strip())`, sock)
	out, code := sh(t, r, l.root, baseEnv(l), py+" -c '"+client+"'")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "got hello", "the socket was connected to and answered")
	// and the bind is read-only: nothing is made or removed beside it
	out, code = sh(t, r, l.root, baseEnv(l), "touch "+dir+"/made; rm -f "+sock+"; ls "+dir)
	t.Log(strings.TrimSpace(out), code)
	assert.NotContains(t, out, "made\n")
	assert.Contains(t, out, "other.sock", "the socket is still there")
}

// Inside a command's network, where a server listens on 127.0.0.1 alone,
// a client that asks for `localhost` reaches it and does not hang, though
// localhost may resolve to ::1 first.
func TestLocalhostReachesAServerOnTheFourAddress(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	s := strategyUnderTest(t)
	for _, program := range []string{"python3", "curl"} {
		if _, err := exec.LookPath(program); err != nil {
			testenv.Skip(t, "%s is not on this machine's PATH: the test serves with python3 and fetches with curl and python3", program)
		}
	}
	l := newLayout(t)
	proxy, proxySock := listen(t, shortDir(t), "proxy.sock")
	p := l.policy()
	p.Network = Network{Proxy: fmt.Sprintf("127.0.0.1:%d", proxy), Socket: proxySock}
	r, err := s.Prepare(p)
	require.NoError(t, err)
	defer r.Close()
	script := `
python3 -u -m http.server 18080 --bind 127.0.0.1 >/dev/null 2>&1 &
server=$!
for i in $(seq 200); do curl -s -o /dev/null http://127.0.0.1:18080/ && break; sleep 0.05; done
echo "hosts: $(grep -i localhost /etc/hosts | tr '\n' ';')"
echo "resolves: $(getent ahosts localhost | awk '{print $1}' | sort -u | tr '\n' ' ')"
echo "six on lo: $(grep -c ' lo$' /proc/net/if_inet6 2>/dev/null)"
curl -s -m 5 -o /dev/null -w 'curl four=%{http_code} seconds=%{time_total}\n' http://127.0.0.1:18080/
curl -s -m 5 -o /dev/null -w 'curl localhost=%{http_code} seconds=%{time_total}\n' http://localhost:18080/
python3 -c "
import urllib.request, time
t = time.time()
r = urllib.request.urlopen('http://localhost:18080/', timeout=5)
print('urllib localhost=%d seconds=%.3f' % (r.status, time.time() - t))"
curl -s -m 5 -o /dev/null -w 'curl six=%{http_code} exit=' 'http://[::1]:18080/'; echo $?
kill $server
`
	out, code := sh(t, r, l.root, baseEnv(l), script)
	t.Log("\n" + out)
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "curl four=200")
	assert.Contains(t, out, "curl localhost=200", "curl falls back from ::1, or never tried it")
	assert.Contains(t, out, "urllib localhost=200", "python's urllib does too")
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, "seconds="); i >= 0 {
			var secs float64
			_, err := fmt.Sscanf(line[i:], "seconds=%f", &secs)
			require.NoError(t, err, line)
			assert.Less(t, secs, 1.0, "no client waited on an address nobody listens on: %s", line)
		}
	}
}

// mirroredRun is a command's Run in the workspace whose commands publish under
// parent, with a directory of its own named name.
func mirroredRun(t *testing.T, s Strategy, l layout, proxy int, proxySock, parent, name string) *Run {
	t.Helper()
	own := filepath.Join(parent, name)
	require.NoError(t, os.MkdirAll(own, 0o700))
	p := l.policy()
	p.Network = Network{Proxy: fmt.Sprintf("127.0.0.1:%d", proxy), Socket: proxySock, Ports: own, Mirror: parent}
	r, err := s.Prepare(p)
	require.NoError(t, err)
	t.Cleanup(func() { r.Close() })
	return r
}

// there waits, without sleeping, until path exists.
func there(t *testing.T, path string) {
	t.Helper()
	guard := time.After(30 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-guard:
			t.Fatalf("%s never appeared", path)
		default:
			runtime.Gosched()
		}
	}
}

// One command's server is on another command's loopback, under bubblewrap,
// where each command has a network of its own: the plain way, with no
// proxy. And nothing else is: not a listener of the machine's outside the
// workspace, not another workspace's server. A command cannot touch what
// another published; a port another command holds is in use; and a server
// that has ended is refused.
func TestACommandReachesAnotherCommandsServerOnItsLoopback(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	s := strategyUnderTest(t)
	for _, program := range []string{"python3", "curl"} {
		if _, err := exec.LookPath(program); err != nil {
			testenv.Skip(t, "%s is not on this machine's PATH: the test serves with python3 and fetches with curl", program)
		}
	}
	l := newLayout(t)
	short := shortDir(t)
	proxy, proxySock := listen(t, short, "proxy.sock")
	parent := filepath.Join(short, "ports")
	const port = 18081

	// the first command: a server, left running
	a := mirroredRun(t, s, l, proxy, proxySock, parent, "c1")
	argv := a.Wrap([]string{"/bin/bash", "-c", fmt.Sprintf("exec python3 -u -m http.server %d --bind 127.0.0.1", port)}, l.root)
	server := exec.Command(argv[0], argv[1:]...)
	server.Dir, server.Env = l.root, baseEnv(l)
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, server.Start())
	ended := false
	end := func() {
		if !ended {
			ended = true
			_ = syscall.Kill(-server.Process.Pid, syscall.SIGKILL)
			_ = server.Wait()
		}
	}
	t.Cleanup(end)
	sock := filepath.Join(parent, "c1", fmt.Sprintf("%d.sock", port))
	there(t, sock) // published: what the engine calls listening

	fetch := fmt.Sprintf("curl -s --noproxy '*' -m 5 -o /dev/null -w 'status=%%{http_code}' http://127.0.0.1:%d/", port)
	b := mirroredRun(t, s, l, proxy, proxySock, parent, "c2")

	// a command started once the port is published reaches it with its
	// first instruction, by the address as it is and with no proxy
	out, code := sh(t, b, l.root, baseEnv(l), fetch)
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "status=200", "another command's server is on this command's loopback")
	out, _ = sh(t, b, l.root, baseEnv(l), strings.Replace(fetch, "127.0.0.1", "localhost", 1))
	assert.Contains(t, out, "status=200", "by the name localhost too")

	// nothing else is reachable: a listener of the machine's own, and a
	// server published in another workspace
	outside, _ := listen(t, "", "")
	elsewhere := filepath.Join(shortDir(t), "ports")
	foreign := freePorts(t, 1)[0]
	publishAt(t, elsewhere, "c9", foreign)
	for what, p := range map[string]int{"a listener of the machine's outside the workspace": outside, "another workspace's server": foreign} {
		out, code := sh(t, b, l.root, baseEnv(l), fmt.Sprintf("exec 3<>/dev/tcp/127.0.0.1/%d && echo connected", p))
		assert.NotEqual(t, 0, code, "%s was reached: %s", what, out)
		assert.NotContains(t, out, "connected", what)
	}
	out, _ = sh(t, b, l.root, baseEnv(l), "ls "+elsewhere+" 2>&1")
	assert.NotContains(t, out, "c9", "another workspace's ports are not there to see")

	// a command cannot make or remove anything where another published
	out, _ = sh(t, b, l.root, baseEnv(l), fmt.Sprintf("touch %s/c1/made %s/made; rm -f %s; echo tried", parent, parent, sock))
	assert.Contains(t, out, "tried")
	_, err := os.Stat(sock)
	assert.NoError(t, err, "the first command's socket is still there")
	for _, made := range []string{filepath.Join(parent, "c1", "made"), filepath.Join(parent, "made")} {
		_, err := os.Stat(made)
		assert.True(t, os.IsNotExist(err), "%s was made", made)
	}

	// a port another running command holds is in use, as on any machine
	out, _ = sh(t, b, l.root, baseEnv(l), fmt.Sprintf(`python3 -c "
import socket
s = socket.socket()
s.bind(('127.0.0.1', %d))" 2>&1`, port))
	assert.Contains(t, out, "Address already in use")

	// what a command mirrors it does not publish as its own, and what it
	// binds itself it does
	out, _ = sh(t, b, l.root, baseEnv(l), fmt.Sprintf(`python3 -u -m http.server 18083 --bind 127.0.0.1 >/dev/null 2>&1 &
for i in $(seq 200); do [ -e %s/c2/18083.sock ] && break; sleep 0.05; done
sleep 0.6
ls %s/c2
kill %%1`, parent, parent))
	assert.Contains(t, out, "18083.sock", "its own server is published")
	assert.NotContains(t, out, fmt.Sprintf("%d.sock", port), "the first command's port is not published again as the second's")

	// a command that is running when the first ends is refused within a
	// moment; one started after is refused at once
	waiting := make(chan string, 1)
	go func() {
		out, _ := sh(t, b, l.root, baseEnv(l), fmt.Sprintf(`while [ ! -e go ]; do sleep 0.05; done
for i in $(seq 200); do %s >/dev/null || { echo refused; exit 0; }; sleep 0.05; done
echo never-refused`, fetch))
		waiting <- out
	}()
	end()
	require.NoError(t, os.RemoveAll(filepath.Join(parent, "c1"))) // as the engine does when a command has ended
	require.NoError(t, os.WriteFile(filepath.Join(l.root, "go"), nil, 0o644))
	assert.Contains(t, <-waiting, "refused", "the server ended, and the command that was running is refused")
	out, code = sh(t, b, l.root, baseEnv(l), fetch)
	assert.NotEqual(t, 0, code, "a command started after the server ended is refused: %s", out)
}
