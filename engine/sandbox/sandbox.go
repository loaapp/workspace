// Package sandbox is the coding module's OS sandbox around every process a
// workspace runs (docs/coding-tools-design.md §3 "The sandbox"): a Strategy
// prepares a Run for one policy, and the Run wraps a command's argv so that
// it executes under that policy. The strategies are none (a plain exec,
// for a dev box a person chose), seatbelt (macOS: a profile generated per
// call, sandbox-exec -f), and bubblewrap (Linux: bind mounts, the network
// namespace removed, the proxy reached through a Unix socket by the
// helper). A Node holds what the machine has (Detect, at boot) and what
// the operator allows (--coding-sandbox), and Choose answers an
// environment's coding.sandbox with a strategy or unavailable.sandbox,
// naming what is missing: there is no silent fallback.
//
// The policy is the same for both OS strategies, and mirrors the file
// operations' rules (engine/files): the clone and the workspace's
// temp directory writable; the protected list (files.ProtectedNames) and
// the deny_read globs not writable inside the clone; the deny_read globs
// not readable either; the hidden directories (the node's home, the coding
// home) unreadable but for the readable paths inside them (the workspace's
// mirror, the toolchains on the PATH); every other path of the system
// readable and nothing else writable; the network only to the workspace's
// proxy endpoint and the loopback ports its own processes bound, or none.
//
// It imports domain and the coding module's files package only.
package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
)

// The strategies (coding.sandbox, --coding-sandbox).
const (
	Auto       = "auto"
	Seatbelt   = "seatbelt"
	Bubblewrap = "bubblewrap"
	None       = "none"
)

// CodeUnavailable is a command refused because the sandbox the environment
// asks for cannot be set up on this node.
const CodeUnavailable = "unavailable.sandbox"

// Strategies are the strategies an environment may name, strongest first.
func Strategies() []string { return []string{Seatbelt, Bubblewrap, None} }

// DefaultAllowed is what a node allows when --coding-sandbox is not given:
// both OS sandboxes, never none (a person lists none for a dev box).
func DefaultAllowed() []string { return []string{Seatbelt, Bubblewrap} }

// ParseAllowed reads --coding-sandbox: a comma-separated list of
// strategies (auto is a request an environment makes, not an entry); empty
// is DefaultAllowed.
func ParseAllowed(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return DefaultAllowed(), nil
	}
	var out []string
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !slices.Contains(Strategies(), f) {
			return nil, fmt.Errorf("--coding-sandbox: %q is not a strategy (seatbelt, bubblewrap, none)", f)
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, nil
}

// Policy is what one command may touch. Every path is absolute; Prepare
// resolves the symbolic links of each (macOS's /var is /private/var).
type Policy struct {
	// Root is the clone: writable, but for the protected list and the
	// deny_read globs.
	Root string
	// Temp is the workspace's own directory outside the clone (HOME,
	// TMPDIR, the proxy's socket, the helper's ports): writable.
	Temp string
	// Readable are paths readable even inside a hidden directory (the
	// workspace's mirror, a toolchain's directory on the PATH); never
	// writable.
	Readable []string
	// Hidden are directories whose content no process reads (the node's
	// home, the coding home with the other workspaces' clones), and files
	// no process reads (an embedder's configuration).
	Hidden []string
	// DenyRead are globs relative to Root (files.DefaultDenyRead and
	// coding.paths.deny_read) no process reads or writes; a glob without
	// a `/` matches a name at any depth.
	DenyRead []string
	// Protected are names no process writes, at any depth, beside the
	// protected list (files.ProtectedNames): the embedder's own.
	Protected []string
	// Fold matches the protected names and the globs case-folded (a
	// case-insensitive volume).
	Fold    bool
	Network Network
	// Browser is a browser's policy (the workspace's playwright-mcp and its
	// Chromium): Seatbelt lets it register and look up the system's
	// services (but the pasteboard, Apple events and the Dock), read other
	// processes' information, bind its own Unix sockets; Writable are the
	// paths beside the temp it writes (globs of absolute paths: Chromium's
	// directories under the user's Darwin temp).
	Browser  bool
	Writable []string
	// Probes are existing files (real paths) that the Seatbelt profile
	// allows one operation on, file-write-flags, and nothing else does:
	// the engine asks a process's sandbox, from outside and with no side
	// effect, whether it may, and so learns whose it is (a process
	// inherits its sandbox, across fork, exec and setsid). Other
	// strategies ignore them.
	Probes []string
}

// Network is a policy's network: none (the zero value), or the
// workspace's proxy endpoint.
type Network struct {
	// Proxy is the endpoint's loopback address (127.0.0.1:<port>), what
	// HTTP_PROXY names in the child; "" is no network.
	Proxy string
	// Socket is the endpoint's Unix socket, under Temp: bubblewrap's
	// helper forwards Proxy's port inside the sandbox to it.
	Socket string
	// Loopback are loopback ports a process may connect to directly (the
	// ports the workspace's own background processes bound).
	Loopback []int
	// Ports is a directory under Temp where bubblewrap's helper publishes
	// the ports bound inside the sandbox, one Unix socket per port named
	// <port>.sock, through which the proxy reaches them; "" publishes none.
	// It is this command's own: what is in it is what this command listens
	// on.
	Ports string
	// Mirror is the directory that holds the Ports directory of every
	// command of the workspace, this one's among them. Bubblewrap's helper
	// listens, inside this command's network, on each port another
	// command has published there, so that a server one command started is
	// on another's loopback; "" mirrors none. The command is given it
	// read-only.
	Mirror string
}

// Strategy prepares a Run for a policy.
type Strategy interface {
	// Name is the strategy's name (Seatbelt, Bubblewrap, None).
	Name() string
	// Prepare checks the policy and makes what the wrapped command needs
	// (a profile file); the Run is closed after the command.
	Prepare(p Policy) (*Run, error)
}

// Run is one prepared policy: Wrap turns a command's argv into the argv
// to execute (the caller sets its environment and its directory, and runs
// it in a process group of its own).
type Run struct {
	// Strategy is the strategy that prepared it.
	Strategy string
	wrap     func(argv []string, dir string) []string
	files    []string
}

// Wrap is argv under the policy, run in dir.
func (r *Run) Wrap(argv []string, dir string) []string {
	if r.wrap == nil {
		return append([]string{}, argv...)
	}
	return r.wrap(argv, dir)
}

// Close removes what Prepare made.
func (r *Run) Close() error {
	var first error
	for _, f := range r.files {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	return first
}

// resolved is a policy with every path real and checked.
type resolved struct {
	Policy
}

func invalid(reason string) error {
	return fault.Invalid("the sandbox's policy: " + reason)
}

// realDir is p's real path, which must be an existing directory.
func realDir(field, p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", invalid(fmt.Sprintf("%s %q is not an absolute path", field, p))
	}
	r, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", invalid(fmt.Sprintf("%s %s does not exist", field, p))
	}
	fi, err := os.Stat(r)
	if err != nil || !fi.IsDir() {
		return "", invalid(fmt.Sprintf("%s %s is not a directory", field, p))
	}
	return r, nil
}

// realPaths are the paths of ps that exist, resolved, sorted; a relative
// one is refused.
func realPaths(field string, ps []string) ([]string, error) {
	var out []string
	for _, p := range ps {
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			return nil, invalid(fmt.Sprintf("%s %q is not an absolute path", field, p))
		}
		r, err := filepath.EvalSymlinks(filepath.Clean(p))
		if err != nil {
			continue // a path that is not there hides or shows nothing
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out, nil
}

// resolve checks p: the root and the temp existing directories, every path
// absolute, every glob one that parses.
func resolve(p Policy) (resolved, error) {
	var err error
	out := p
	if out.Root, err = realDir("the root", p.Root); err != nil {
		return resolved{}, err
	}
	if out.Temp, err = realDir("the temp directory", p.Temp); err != nil {
		return resolved{}, err
	}
	if out.Readable, err = realPaths("a readable path", p.Readable); err != nil {
		return resolved{}, err
	}
	if out.Hidden, err = realPaths("a hidden directory", p.Hidden); err != nil {
		return resolved{}, err
	}
	for _, g := range p.DenyRead {
		if _, err := globERE(g, false); err != nil {
			return resolved{}, invalid("a deny_read glob does not parse: " + err.Error())
		}
	}
	for _, field := range []struct{ name, path string }{{"the proxy's socket", p.Network.Socket}, {"the ports' directory", p.Network.Ports}, {"the ports' mirror", p.Network.Mirror}} {
		// each is a value of an argument or a path of the profile: absolute, and
		// never one a flag could be taken for or a line could end in
		if field.path != "" && (!filepath.IsAbs(field.path) || strings.ContainsAny(field.path, "\"\\") || strings.IndexFunc(field.path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0) {
			return resolved{}, invalid(fmt.Sprintf("%s is an absolute path with no quote, backslash or control character in it", field.name))
		}
	}
	for _, n := range p.Protected {
		if !files.ProtectedName(n) {
			return resolved{}, invalid("a protected name is the name of a file or a directory, with no quote and no control character in it")
		}
	}
	if p.Network.Proxy != "" && !strings.HasPrefix(p.Network.Proxy, "127.0.0.1:") {
		return resolved{}, invalid(fmt.Sprintf("the proxy %q is not on loopback (127.0.0.1:<port>)", p.Network.Proxy))
	}
	if p.Network.Proxy != "" {
		port := resolved{out}.proxyPort()
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return resolved{}, invalid("the proxy's port is not a port number")
		}
	}
	return resolved{out}, nil
}

// proxyPort is the port of the policy's proxy endpoint, "" for none.
func (r resolved) proxyPort() string {
	_, port, ok := strings.Cut(r.Network.Proxy, ":")
	if !ok {
		return ""
	}
	return port
}

// ---- none ------------------------------------------------------------------------------------

type none struct{}

// NoneStrategy runs a command as it is, with the environment its caller
// built: no isolation (coding.sandbox: none, which a node must allow).
func NoneStrategy() Strategy { return none{} }

func (none) Name() string { return None }

func (none) Prepare(p Policy) (*Run, error) {
	if _, err := resolve(p); err != nil {
		return nil, err
	}
	return &Run{Strategy: None}, nil
}
