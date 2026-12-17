package engine

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

// lookingHow says the look runs on Linux, and how good it is.
func lookingHow() (bool, string) {
	return true, "on Linux the engine finds a detached process by the marker in its environment, unless it executed a program again with an environment that leaves the marker out"
}

// lookMarked reads the environment of every process the engine's user may
// read (/proc/<pid>/environ) and answers those whose MarkVar match accepts.
func lookMarked(sel selector, _ string) ([]marked, error) {
	match := sel.match
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return nil, err
	}
	key := []byte(MarkVar + "=")
	var out []marked
	for _, n := range names {
		pid, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		env, err := os.ReadFile("/proc/" + n + "/environ")
		if err != nil || len(env) == 0 {
			continue // another user's, gone, or a zombie
		}
		for _, kv := range bytes.Split(env, []byte{0}) {
			if !bytes.HasPrefix(kv, key) {
				continue
			}
			v := string(kv[len(key):])
			if !match(v) {
				break
			}
			pgid, name, _ := stat(pid)
			if pgid == 0 {
				break
			}
			out = append(out, marked{pid: pid, pgid: pgid, name: name, mark: v})
			break
		}
	}
	return out, nil
}

// stat is a process's group, its program's name and its state, from
// /proc/<pid>/stat (0 when it is gone).
func stat(pid int) (pgid int, name string, state byte) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", 0
	}
	s := string(b)
	open, close := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || close < open {
		return 0, "", 0
	}
	name = s[open+1 : close]
	f := strings.Fields(s[close+1:])
	if len(f) < 3 {
		return 0, "", 0
	}
	pgid, _ = strconv.Atoi(f[2])
	return pgid, name, f[0][0]
}

func zombie(pid int) bool {
	_, _, st := stat(pid)
	return st == 'Z' || st == 'X'
}
