package sandbox

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freePorts are n TCP ports nothing listens on, sorted.
func freePorts(t *testing.T, n int) []int {
	t.Helper()
	var lns []net.Listener
	var ports []int
	for range n {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		lns = append(lns, ln)
		ports = append(ports, ln.Addr().(*net.TCPAddr).Port)
	}
	for _, ln := range lns {
		ln.Close()
	}
	slices.Sort(ports)
	return ports
}

// publishAt serves a socket named for port in a command's directory under
// parent, as a command's helper publishes a port, and answers its path.
func publishAt(t *testing.T, parent, command string, port int) string {
	t.Helper()
	dir := filepath.Join(parent, command)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	sock := filepath.Join(dir, strconv.Itoa(port)+".sock")
	ul, err := net.Listen("unix", sock)
	require.NoError(t, err)
	t.Cleanup(func() { ul.Close() })
	go serve(ul)
	return sock
}

// greeting is what a connection to 127.0.0.1:port reads, and whether it
// connected at all.
func greeting(port int) (string, bool) {
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return "", false
	}
	defer c.Close()
	b, _ := io.ReadAll(c)
	return string(b), true
}

// The helper puts the other commands' servers on a command's loopback:
// each port another command published is listened on and passed to that
// command's socket; this command's own are not; and a port that is gone is
// let go of.
func TestTheMirrorPutsOtherCommandsServersOnLoopback(t *testing.T) {
	parent := shortDir(t)
	own := filepath.Join(parent, "c2")
	require.NoError(t, os.MkdirAll(own, 0o700))
	ports := freePorts(t, 4)
	theirs, alsoTheirs, mine, proxy := ports[0], ports[1], ports[2], ports[3]
	sock := publishAt(t, parent, "c1", theirs)
	publishAt(t, parent, "c3", alsoTheirs)
	publishAt(t, parent, "c2", mine) // this command's own
	publishAt(t, parent, "c1", proxy)

	m := newMirrored()
	defer m.close()
	m.pass(parent, own, proxy)
	got, ok := greeting(theirs)
	assert.True(t, ok)
	assert.Equal(t, "hello\n", got, "another command's server answers on this command's loopback")
	_, ok = greeting(alsoTheirs)
	assert.True(t, ok, "whichever command published it")
	assert.True(t, m.holds(theirs), "and the helper knows the port is not this command's to publish")
	_, ok = greeting(mine)
	assert.False(t, ok, "a port this command published is its own program's to listen on")
	assert.False(t, m.holds(mine))
	_, ok = greeting(proxy)
	assert.False(t, ok, "the proxy's port is never taken")

	// the other command ends: its socket goes. Until the next look a
	// connection is accepted and closed with nothing sent; after it, refused
	require.NoError(t, os.Remove(sock))
	got, ok = greeting(theirs)
	assert.True(t, ok, "in the moment before the next look the connection is taken")
	assert.Empty(t, got, "and closed with nothing sent")
	m.pass(parent, own, proxy)
	_, ok = greeting(theirs)
	assert.False(t, ok, "after the look it is refused, as on any machine")
	assert.False(t, m.holds(theirs))
	_, ok = greeting(alsoTheirs)
	assert.True(t, ok, "the others are as they were")

	// a port this command's own program holds is left to it
	held, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(theirs)))
	require.NoError(t, err)
	defer held.Close()
	publishAt(t, parent, "c4", theirs)
	m.pass(parent, own, proxy)
	assert.False(t, m.holds(theirs), "the command had the port first, and keeps it")
}

// One command's network holds listeners for at most MirrorCeiling ports of
// the others: past it the lowest-numbered are kept. And a look costs a
// command's start next to nothing in the ordinary case of none or one.
func TestTheMirrorIsBoundedAndCheap(t *testing.T) {
	parent := shortDir(t)
	own := filepath.Join(parent, "c0")
	require.NoError(t, os.MkdirAll(own, 0o700))

	look := func() time.Duration {
		m := newMirrored()
		defer m.close()
		began := time.Now()
		m.pass(parent, own, 0)
		return time.Since(began)
	}
	none := look()
	ports := freePorts(t, MirrorCeiling+6)
	publishAt(t, parent, "c1", ports[0])
	one := look()
	for i, port := range ports[1:] {
		publishAt(t, parent, "c"+strconv.Itoa(2+i%5), port)
	}
	m := newMirrored()
	defer m.close()
	began := time.Now()
	m.pass(parent, own, 0)
	all := time.Since(began)
	t.Logf("a look with no port published: %s; with one: %s; with %d (the ceiling and six more): %s", none, one, len(ports), all)
	assert.Less(t, none, 20*time.Millisecond, "with nothing published a command's start is not held up")
	assert.Less(t, one, 20*time.Millisecond, "nor with one")
	assert.Less(t, all, 500*time.Millisecond)

	held := 0
	for _, port := range ports {
		if m.holds(port) {
			held++
		}
	}
	assert.Equal(t, MirrorCeiling, held, "at most the ceiling")
	assert.True(t, m.holds(ports[0]) && m.holds(ports[MirrorCeiling-1]), "the lowest-numbered are the ones kept")
	assert.False(t, m.holds(ports[MirrorCeiling]), "and the rest are reached through the proxy, as before")
}
