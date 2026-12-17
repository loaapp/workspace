package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Under bubblewrap a command's network is its own, so a server another
// command of the workspace started is not on its loopback. The helper puts
// it there: it listens, inside the command's network, on each port the
// workspace's other commands have published, and passes each connection to
// that command's socket. A command then finds another's server at
// 127.0.0.1:<port> as on any machine. Nothing new is reachable by it: only
// what the workspace's own commands listen on, which the proxy already
// carried.

// MirrorCeiling is the most ports of other commands one command's network
// holds listeners for. Past it the lowest-numbered are kept, and the rest
// are reached through the proxy the environment names, as every port was
// before.
const MirrorCeiling = 64

// mirrored is the set of ports a helper holds listeners for on behalf of
// other commands. The helper's publisher reads it: a port that is there
// because another command listens on it is not this command's to publish.
type mirrored struct {
	mu    sync.Mutex
	ports map[int][]net.Listener
}

func newMirrored() *mirrored { return &mirrored{ports: map[int][]net.Listener{}} }

// holds says the port is one the helper listens on for another command.
func (m *mirrored) holds(port int) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.ports[port]
	return ok
}

// others are the ports the workspace's other commands have published under
// parent (each in a directory of its own, as <port>.sock), sorted, each
// once, and the socket of each. own is this command's directory, which is
// left out.
func others(parent, own string) ([]int, map[int]string) {
	socks, _ := filepath.Glob(filepath.Join(parent, "*", "*.sock"))
	found := map[int]string{}
	for _, sock := range socks {
		if filepath.Dir(sock) == own {
			continue
		}
		name := filepath.Base(sock)
		port, err := strconv.Atoi(name[:len(name)-len(".sock")])
		if err != nil || port <= 0 || port > 65535 {
			continue
		}
		if _, ok := found[port]; !ok {
			found[port] = sock
		}
	}
	ports := make([]int, 0, len(found))
	for p := range found {
		ports = append(ports, p)
	}
	slices.Sort(ports)
	return ports, found
}

// pass is one look at what the other commands have published: a listener
// is made for each port that has none (on the four address, and on the six
// address where there is one, so that `localhost` finds it either way), and
// closed for each that is gone. A port this command's own program holds
// cannot be listened on, and is left to it. except is a port never taken
// (the proxy's own).
func (m *mirrored) pass(parent, own string, except int) {
	ports, _ := others(parent, own)
	if len(ports) > MirrorCeiling {
		ports = ports[:MirrorCeiling]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for port, lns := range m.ports {
		if !slices.Contains(ports, port) {
			for _, ln := range lns {
				ln.Close()
			}
			delete(m.ports, port)
		}
	}
	for _, port := range ports {
		if port == except || m.ports[port] != nil {
			continue
		}
		var lns []net.Listener
		for _, host := range []string{"127.0.0.1", "::1"} {
			ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
			if err != nil {
				if host == "127.0.0.1" {
					break // this command's own program holds the port: it is left to it whole
				}
				continue // no six address here
			}
			lns = append(lns, ln)
			port := port
			go forward(ln, func() (net.Conn, error) {
				// the socket as it is now: the command that published the
				// port may have ended, and another may hold it
				_, socks := others(parent, own)
				sock, ok := socks[port]
				if !ok {
					return nil, os.ErrNotExist
				}
				return net.Dial("unix", sock)
			})
		}
		if len(lns) > 0 {
			m.ports[port] = lns
		}
	}
}

// close ends every listener.
func (m *mirrored) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for port, lns := range m.ports {
		for _, ln := range lns {
			ln.Close()
		}
		delete(m.ports, port)
	}
}

// mirror keeps m as the other commands' ports are, looking every
// portsEvery until stop. The first look is the caller's, made before the
// command starts, so that a server already listening is on the command's
// loopback from its first instruction.
func (m *mirrored) mirror(parent, own string, except int, stop <-chan struct{}) {
	tick := time.NewTicker(portsEvery)
	defer tick.Stop()
	defer m.close()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			m.pass(parent, own, except)
		}
	}
}
