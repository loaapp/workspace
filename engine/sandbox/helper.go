package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// HelperArg is the argument that makes the arbor binary bubblewrap's
// helper inside a sandbox (cli.Main and a test's TestMain check it first):
//
//	<binary> sandbox-helper bridge --listen 127.0.0.1:<port> --to <socket> [--ports <dir> [--mirror <parent>]] -- <argv...>
//
// It listens on the proxy's port inside the sandbox's network namespace
// (whose only device is loopback) and forwards each connection to the
// proxy endpoint's Unix socket; publishes each port a process inside binds
// on loopback as <dir>/<port>.sock (forwarded to it), so that the proxy and
// the workspace's other commands reach a server it starts; listens on each
// port the workspace's other commands have published under <parent>
// (mirror.go), so that this command reaches theirs on its own loopback;
// runs the command and exits with its status.
const HelperArg = "sandbox-helper"

// portsEvery is how often the helper looks for newly bound ports.
const portsEvery = 250 * time.Millisecond

// SpareThreads is how many OS threads the helper has made before it starts
// the command, to keep. The helper is a Go program in the command's own
// process group, under the same limit on processes (a container's pids limit,
// the user's), and the Go runtime makes a thread when it needs one and dies,
// with a stack, when the kernel refuses: a command that fills the limit, a
// fork loop, leaves the helper unable to start the thread its next goroutine
// switch asks for. A thread the runtime has made stays and is reused, so the
// helper makes the few it will need while it can: it waits on the command
// (one), reads /proc for ports (one at a time), and the runtime's own are
// a handful more.
const SpareThreads = 10

// prewarmThreads makes SpareThreads threads at once: as many goroutines each
// hold a thread of their own (LockOSThread: the runtime makes one for each,
// and no two share) until every one has it, then let go; the threads are
// kept, idle, for the runtime to reuse. It makes what it can: a helper
// started with no room left has nothing to spare.
func prewarmThreads() {
	held, release := make(chan struct{}), make(chan struct{})
	for i := 0; i < SpareThreads; i++ {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			held <- struct{}{}
			<-release
		}()
	}
	for i := 0; i < SpareThreads; i++ {
		<-held
	}
	close(release)
}

// HelperMain is the helper's main over its arguments (after HelperArg): its
// exit status.
func HelperMain(args []string) int {
	if len(args) == 0 || args[0] != "bridge" {
		fmt.Fprintln(os.Stderr, HelperArg+": usage: bridge --listen <addr> --to <socket> [--ports <dir>] -- <argv...>")
		return 2
	}
	var listen, to, ports, parent string
	rest := args[1:]
	for len(rest) > 0 && rest[0] != "--" {
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, HelperArg+": a flag without its value")
			return 2
		}
		switch rest[0] {
		case "--listen":
			listen = rest[1]
		case "--to":
			to = rest[1]
		case "--ports":
			ports = rest[1]
		case "--mirror":
			parent = rest[1]
		default:
			fmt.Fprintln(os.Stderr, HelperArg+": unknown flag "+rest[0])
			return 2
		}
		rest = rest[2:]
	}
	if len(rest) < 2 || listen == "" || to == "" {
		fmt.Fprintln(os.Stderr, HelperArg+": bridge needs --listen, --to and a command after --")
		return 2
	}
	argv := rest[1:]
	prewarmThreads()
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, HelperArg+": listen on the proxy's port:", err)
		return 125
	}
	defer ln.Close()
	go forward(ln, func() (net.Conn, error) { return net.Dial("unix", to) })
	stop := make(chan struct{})
	defer close(stop)
	if ports != "" {
		self := 0
		if a, ok := ln.Addr().(*net.TCPAddr); ok {
			self = a.Port
		}
		var others *mirrored
		if parent != "" {
			// the other commands' servers, before this command starts: one
			// that listens already is reachable from its first instruction
			others = newMirrored()
			others.pass(parent, ports, self)
			go others.mirror(parent, ports, self, stop)
		}
		go publish(ports, self, others, stop)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, HelperArg+":", err)
		return 127
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for s := range sigs {
			_ = cmd.Process.Signal(s)
		}
	}()
	err = cmd.Wait()
	signal.Stop(sigs)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return exit.ExitCode()
	}
	if err != nil {
		return 125
	}
	return 0
}

// forward serves ln, piping each connection to a fresh dial.
func forward(ln net.Listener, dial func() (net.Conn, error)) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			up, err := dial()
			if err != nil {
				return
			}
			defer up.Close()
			pipe(c, up)
		}()
	}
}

// pipe copies both ways until either side ends.
func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}

// publish watches the namespace's loopback listeners and serves each new
// port as dir/<port>.sock: but the helper's own, and the ones it listens on
// for the workspace's other commands, which are theirs and not this
// command's.
func publish(dir string, self int, others *mirrored, stop <-chan struct{}) {
	served := map[int]net.Listener{}
	defer func() {
		for _, l := range served {
			l.Close()
		}
	}()
	tick := time.NewTicker(portsEvery)
	defer tick.Stop()
	for {
		for _, port := range ListeningInNamespace() {
			if port == self || served[port] != nil || others.holds(port) {
				continue
			}
			sock := filepath.Join(dir, strconv.Itoa(port)+".sock")
			_ = os.Remove(sock)
			l, err := net.Listen("unix", sock)
			if err != nil {
				continue
			}
			served[port] = l
			port := port
			go forward(l, func() (net.Conn, error) { return net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))) })
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// ListeningInNamespace are the TCP ports listening on loopback or every
// address in the calling process's network namespace (/proc/net/tcp and
// tcp6, Linux); none elsewhere.
func ListeningInNamespace() []int {
	var out []int
	seen := map[int]bool{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		for _, e := range readProcNet(f) {
			if e.listen && e.local && !seen[e.port] {
				seen[e.port] = true
				out = append(out, e.port)
			}
		}
	}
	return out
}

// procEntry is one row of /proc/<pid>/net/tcp: the local port, whether it
// listens, on a local address (loopback or any), and its socket's inode.
type procEntry struct {
	port   int
	listen bool
	local  bool
	inode  string
}

func readProcNet(path string) []procEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []procEntry
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		addr, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseInt(portHex, 16, 32)
		if err != nil {
			continue
		}
		out = append(out, procEntry{port: int(port), listen: fields[3] == "0A", local: localHex(addr), inode: fields[9]})
	}
	return out
}

// localHex says a /proc/net address (hex, host byte order per 32-bit word)
// is loopback or unspecified.
func localHex(a string) bool {
	switch strings.ToUpper(a) {
	case "0100007F", "00000000", "00000000000000000000000000000000", "00000000000000000000000001000000":
		return true
	}
	return false
}
