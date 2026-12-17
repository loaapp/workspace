package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/internal/testenv"
)

// Listening reads the loopback ports a process group bound from the
// machine's process table (lsof on macOS, /proc on Linux), or from the
// sockets bubblewrap's helper published.
func TestListeningReadsTheGroupsPorts(t *testing.T) {
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("lsof"); err != nil {
			testenv.Skip(t, "lsof is not on this machine's PATH: macOS reads a group's ports with it")
		}
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		testenv.Skip(t, "python3 is not on this machine's PATH: the test's server is a python one-liner")
	}
	dir := t.TempDir()
	ready := filepath.Join(dir, "port")
	cmd := exec.Command(py, "-c", "import socket,sys,time\ns=socket.socket(); s.bind(('127.0.0.1',0)); s.listen(); open(sys.argv[1],'w').write(str(s.getsockname()[1])); time.sleep(60)", ready)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() }()
	var port int
	guard := time.After(10 * time.Second)
	for port == 0 {
		if b, err := os.ReadFile(ready); err == nil && len(b) > 0 {
			port, _ = strconv.Atoi(string(b))
			break
		}
		select {
		case <-guard:
			t.Fatal("the server never bound")
		default:
			runtime.Gosched()
		}
	}
	got, err := Listening(bg, cmd.Process.Pid, "")
	require.NoError(t, err)
	assert.Contains(t, got, port)

	// a group that bound nothing: none (this test's own listener is not its)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	idle := exec.Command("/bin/sh", "-c", "sleep 60")
	idle.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, idle.Start())
	defer func() { _ = syscall.Kill(-idle.Process.Pid, syscall.SIGKILL); _ = idle.Wait() }()
	got, err = Listening(bg, idle.Process.Pid, "")
	require.NoError(t, err)
	assert.Empty(t, got)

	// the helper's published sockets, for bubblewrap
	pub := shortDir(t)
	for _, p := range []string{"5173.sock", "8080.sock", "junk"} {
		require.NoError(t, os.WriteFile(filepath.Join(pub, p), nil, 0o600))
	}
	got, err = Listening(bg, 0, pub)
	require.NoError(t, err)
	assert.Equal(t, []int{5173, 8080}, got)
}
