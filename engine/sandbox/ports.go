package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Listening are the TCP ports a process group bound on loopback or every
// address: the sockets bubblewrap's helper published under ports when it
// is given (the group's network is its own), else the machine's process
// table (lsof -g on macOS, /proc on Linux). Sorted, each once.
func Listening(ctx context.Context, pgid int, ports string) ([]int, error) {
	if ports != "" {
		return published(ports)
	}
	if pgid <= 0 {
		return nil, nil
	}
	switch runtime.GOOS {
	case "darwin":
		return lsofListening(ctx, pgid)
	case "linux":
		return procListening(pgid), nil
	}
	return nil, nil
}

func published(dir string) ([]int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []int
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".sock")
		if !ok {
			continue
		}
		if p, err := strconv.Atoi(name); err == nil && p > 0 {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// lsofListening reads lsof's field output for the group's listening TCP
// sockets: n<address>:<port> lines.
func lsofListening(ctx context.Context, pgid int) ([]int, error) {
	bin, err := exec.LookPath("lsof")
	if err != nil {
		bin = "/usr/sbin/lsof"
	}
	cmd := exec.CommandContext(ctx, bin, "-nP", "-a", "-iTCP", "-sTCP:LISTEN", "-g", strconv.Itoa(pgid), "-Fn")
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run() // lsof exits 1 when it finds nothing
	var ports []int
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "n")
		if !ok {
			continue
		}
		i := strings.LastIndexByte(line, ':')
		if i < 0 {
			continue
		}
		host := strings.Trim(line[:i], "[]")
		if host != "*" && host != "127.0.0.1" && host != "::1" && host != "localhost" && host != "0.0.0.0" && host != "::" {
			continue
		}
		if p, err := strconv.Atoi(line[i+1:]); err == nil {
			ports = append(ports, p)
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

// procListening finds the group's processes (/proc/*/stat's pgrp), their
// sockets' inodes (/proc/<pid>/fd), and the listening entries of those
// inodes in their network namespace's /proc/<pid>/net/tcp and tcp6.
func procListening(pgid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	inodes := map[string]bool{}
	var pids []string
	for _, e := range entries {
		pid := e.Name()
		if _, err := strconv.Atoi(pid); err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
		if err != nil {
			continue
		}
		// the fields after the command's closing parenthesis: state ppid pgrp
		rest := stat[bytes.LastIndexByte(stat, ')')+1:]
		f := strings.Fields(string(rest))
		if len(f) < 3 || f[2] != strconv.Itoa(pgid) {
			continue
		}
		pids = append(pids, pid)
		fds, _ := os.ReadDir(filepath.Join("/proc", pid, "fd"))
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join("/proc", pid, "fd", fd.Name()))
			if err == nil && strings.HasPrefix(link, "socket:[") {
				inodes[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
			}
		}
	}
	var ports []int
	for _, pid := range pids {
		for _, f := range []string{"tcp", "tcp6"} {
			for _, e := range readProcNet(filepath.Join("/proc", pid, "net", f)) {
				if e.listen && e.local && inodes[e.inode] {
					ports = append(ports, e.port)
				}
			}
		}
		if len(ports) > 0 {
			break // one member's namespace is the group's
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}
