package engine

import (
	"bytes"
	"encoding/binary"
	"os"

	"golang.org/x/sys/unix"
)

// lookingHow says the look runs on macOS, and how good it is.
func lookingHow() (bool, string) {
	return true, sandboxHow
}

// lookMarked answers the processes of the engine's user that the selector
// wants, by two looks joined. The first reads the environment of each
// (sysctl kern.procargs2) and answers those whose MarkVar the selector's
// match accepts; the kernel answers a platform binary's arguments without
// its environment, so such a process is never found by it. The second
// (askSandbox, built with cgo only) asks each one's sandbox about the
// probe files, which finds what runs under a profile of the engine
// whatever its program is; probes is the directory they are in.
func lookMarked(sel selector, probes string) ([]marked, error) {
	match := sel.match
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	key := []byte(MarkVar + "=")
	var out []marked
	for i := range procs {
		p := &procs[i]
		if p.Eproc.Ucred.Uid != uid || p.Proc.P_stat == sZomb {
			continue
		}
		pid := int(p.Proc.P_pid)
		name := unix.ByteSliceToString(p.Proc.P_comm[:])
		if raw, err := unix.SysctlRaw("kern.procargs2", pid); err == nil {
			if v, ok := envOf(raw, key); ok && match(v) {
				out = append(out, marked{pid: pid, pgid: int(p.Eproc.Pgid), name: name, mark: v})
				continue
			}
		}
		if v, ok := askSandbox(pid, sel.probes); ok {
			out = append(out, marked{pid: pid, pgid: int(p.Eproc.Pgid), name: name, mark: v})
		}
	}
	return out, nil
}

// sZomb is a zombie's p_stat (sys/proc.h).
const sZomb = 5

// envOf is the value of the variable key names in a kern.procargs2 answer:
// argc, the executable's path, padding, argc arguments, then the
// environment, each ending in a zero byte.
func envOf(raw, key []byte) (string, bool) {
	if len(raw) < 4 {
		return "", false
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	rest := raw[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return "", false
	}
	rest = rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	for n := 0; n < argc; n++ {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			return "", false
		}
		rest = rest[i+1:]
	}
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, 0)
		if i <= 0 {
			return "", false
		}
		if kv := rest[:i]; bytes.HasPrefix(kv, key) {
			return string(kv[len(key):]), true
		}
		rest = rest[i+1:]
	}
	return "", false
}

func zombie(pid int) bool {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || p.Proc.P_stat == sZomb
}
