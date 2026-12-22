package sandbox

import (
	"path/filepath"
	"strings"
)

// bubblewrap is Linux's sandbox: bwrap with the system bound read-only,
// the hidden directories replaced by empty ones and what is readable in
// them bound back, the clone and the temp bound writable, the existing
// protected and deny_read paths covered (a read-only bind, or /dev/null
// and an empty directory for a deny_read path), and every namespace new:
// the user's (with nested user namespaces refused, --disable-userns, so a
// process cannot undo a mount), the pid's (the command dies with the
// sandbox's init when bwrap is killed), the network's (no route out). A
// command with a proxy runs under the helper (HelperArg), which listens on
// the proxy's port inside and forwards each connection to the endpoint's
// Unix socket, and publishes the ports bound inside under Network.Ports.
// --new-session keeps the command off the node's terminal; --die-with-parent
// ends it with bwrap.
//
// A mount names a path that exists, so a protected or deny_read path the
// command creates later is not covered (the research's caveat of
// sandbox-runtime on Linux): a command can create a protected file, such as
// an editor's tasks or a shell's start-up file, where none was, and it then
// lies on disk in the tree. The file tools refuse it, the engine's git
// never runs a hook, and the engine's commit, checkpoint and push never
// carry it (engine/gitws, carry.go); from the next command on it exists
// and is bound read-only, so no command can remove it either.
type bubblewrap struct {
	bin    string
	helper []string
}

// BubblewrapStrategy is the bubblewrap strategy over the bwrap binary, with
// the helper's argv (the arbor binary and HelperArg; nil: a command may
// have no network).
func BubblewrapStrategy(bin string, helper []string) Strategy {
	return bubblewrap{bin: bin, helper: append([]string{}, helper...)}
}

func (bubblewrap) Name() string { return Bubblewrap }

func (s bubblewrap) Prepare(p Policy) (*Run, error) {
	r, err := resolve(p)
	if err != nil {
		return nil, err
	}
	if r.Network.Proxy != "" && (len(s.helper) == 0 || r.Network.Socket == "") {
		return nil, unavailable("bubblewrap reaches the proxy through its helper and the endpoint's socket, and this node has none")
	}
	args := []string{s.bin, "--die-with-parent", "--new-session", "--unshare-user", "--disable-userns", "--unshare-pid", "--unshare-ipc",
		"--unshare-uts", "--unshare-cgroup-try", "--unshare-net",
		"--ro-bind", "/", "/", "--dev", "/dev", "--tmpfs", "/dev/shm", "--proc", "/proc", "--tmpfs", "/tmp"}
	for _, h := range r.Hidden {
		if isDir(h) {
			args = append(args, "--tmpfs", h)
		} else {
			args = append(args, "--ro-bind", "/dev/null", h) // a file: an empty one in its place
		}
	}
	for _, p := range r.Readable {
		args = append(args, "--ro-bind-try", p, p)
	}
	if len(s.helper) > 0 {
		if bin, err := filepath.EvalSymlinks(s.helper[0]); err == nil {
			args = append(args, "--ro-bind-try", bin, bin)
		}
	}
	args = append(args, "--bind", r.Root, r.Root, "--bind", r.Temp, r.Temp)
	// the endpoint's socket and the ports' directory live where a socket's
	// path fits (108 bytes), maybe under the hidden /tmp: bound back
	if r.Network.Socket != "" {
		args = append(args, "--bind", r.Network.Socket, r.Network.Socket)
	}
	if r.Network.Ports != "" {
		if r.Network.Mirror != "" {
			// the other commands' published ports, read-only: this command's
			// helper connects to them, and nothing is made or removed there
			args = append(args, "--ro-bind", r.Network.Mirror, r.Network.Mirror)
		}
		args = append(args, "--bind", r.Network.Ports, r.Network.Ports)
	}
	prules, err := protectedRules(r.Protected)
	if err != nil {
		return nil, invalid(err.Error())
	}
	for _, pth := range existing(r.Root, prules, r.Fold) {
		args = append(args, "--ro-bind", pth, pth)
	}
	deny, err := denyRules(r.DenyRead)
	if err != nil {
		return nil, invalid(err.Error())
	}
	for _, pth := range existing(r.Root, deny, r.Fold) {
		if isDir(pth) {
			args = append(args, "--tmpfs", pth, "--remount-ro", pth)
		} else {
			args = append(args, "--ro-bind", "/dev/null", pth)
		}
	}
	var helper []string
	if r.Network.Proxy != "" {
		helper = append(append([]string{}, s.helper...), "bridge", "--listen", r.Network.Proxy, "--to", r.Network.Socket)
		if r.Network.Ports != "" {
			helper = append(helper, "--ports", r.Network.Ports)
			if r.Network.Mirror != "" {
				helper = append(helper, "--mirror", r.Network.Mirror)
			}
		}
		helper = append(helper, "--")
	}
	return &Run{Strategy: Bubblewrap, wrap: func(argv []string, dir string) []string {
		out := append([]string{}, args...)
		if dir != "" {
			out = append(out, "--chdir", dir)
		}
		out = append(out, "--")
		out = append(out, helper...)
		return append(out, argv...)
	}}, nil
}

// bwrapSupports says the bwrap's help names a flag (--disable-userns came
// with 0.8).
func bwrapSupports(help, flag string) bool { return strings.Contains(help, flag) }
