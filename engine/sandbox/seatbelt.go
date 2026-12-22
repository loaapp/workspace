package sandbox

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// seatbelt is macOS's sandbox: a profile generated for each command (deny
// by default; the shape of Anthropic's sandbox-runtime, read, not
// vendored) applied by sandbox-exec -p, which execs the command in place
// (its pid is the command's, so its process group is the command's).
type seatbelt struct{ bin string }

// SeatbeltStrategy is the Seatbelt strategy over the sandbox-exec binary.
func SeatbeltStrategy(bin string) Strategy { return seatbelt{bin: bin} }

func (seatbelt) Name() string { return Seatbelt }

// machServices are the services a sandboxed process may look up: name
// resolution of users and groups, logging, notifications, the certificate
// trust daemon (TLS), the temporary directory helper. Nothing that opens
// an application, reads the pasteboard or sends Apple events.
var machServices = []string{
	"com.apple.system.opendirectoryd.libinfo",
	"com.apple.system.opendirectoryd.membership",
	"com.apple.system.logger",
	"com.apple.logd",
	"com.apple.system.notification_center",
	"com.apple.distributed_notifications@Uv3",
	"com.apple.trustd",
	"com.apple.trustd.agent",
	"com.apple.SecurityServer",
	"com.apple.securityd.xpc",
	"com.apple.bsd.dirhelper",
	"com.apple.diagnosticd",
	"com.apple.analyticsd",
	"com.apple.lsd.mapdb",
	"com.apple.FontObjectsServer",
	"com.apple.fonts",
	"com.apple.coreservices.quarantine-resolver",
}

func quote(p string) (string, error) {
	if strings.ContainsAny(p, "\"\\") || hasControl(p) {
		return "", invalid(fmt.Sprintf("the path %q holds a character a Seatbelt profile cannot quote", p))
	}
	return `"` + p + `"`, nil
}

// hasControl says s holds a control character (a newline, a NUL, ...): none
// is written into a profile.
func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// regexLiteral is the regular expression body re as a Seatbelt regex literal,
// #"...": every pattern of a policy that is written into the profile goes
// through it. A `"` would end the literal and what follows would be profile
// text (a rule the policy never asked for: the escape this refuses), and a
// control character has no business in one. So a body that holds either is
// refused, never repaired: a backslash is the regular expression's own (the
// body is built by regexp.QuoteMeta and the glob compiler) and cannot end the
// literal without a `"` after it.
func regexLiteral(what, re string) (string, error) {
	trailing := len(re) - len(strings.TrimRight(re, `\`))
	if strings.Contains(re, `"`) || hasControl(re) || trailing%2 == 1 {
		return "", invalid(fmt.Sprintf("%s holds a quote or a control character, which a Seatbelt profile cannot hold in a pattern", what))
	}
	return `#"` + re + `"`, nil
}

// Profile is the Seatbelt profile of a policy (exported for the tests and
// for a person reading what a command ran under).
func Profile(p Policy) (string, error) {
	r, err := resolve(p)
	if err != nil {
		return "", err
	}
	return profile(r)
}

func profile(r resolved) (string, error) {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	paths := map[string]string{}
	for _, p := range append(append(append([]string{r.Root, r.Temp}, r.Readable...), r.Hidden...), r.Network.Socket) {
		if p == "" {
			continue
		}
		q, err := quote(p)
		if err != nil {
			return "", err
		}
		paths[p] = q
	}
	w("(version 1)")
	w("(deny default)")
	w("(allow process-exec)")
	w("(allow process-fork)")
	w("(allow process-info* (target same-sandbox))")
	w("(allow signal (target same-sandbox))")
	w("(allow sysctl-read)")
	w("(allow ipc-posix-shm*)")
	w("(allow ipc-posix-sem)")
	w("(allow pseudo-tty)")
	w("(allow file-ioctl (literal \"/dev/null\") (literal \"/dev/tty\") (regex #\"^/dev/ttys[0-9]+$\"))")
	b.WriteString("(allow mach-lookup")
	for _, s := range machServices {
		fmt.Fprintf(&b, " (global-name %q)", s)
	}
	b.WriteString(")\n")

	// reads: the system, but the hidden directories, but what is readable
	// in them and the workspace's own; the deny_read globs last (the last
	// matching rule decides)
	w("(allow file-read*)")
	for _, h := range r.Hidden {
		w("(deny file-read* (subpath %s))", paths[h])
	}
	b.WriteString("(allow file-read* (subpath " + paths[r.Root] + ") (subpath " + paths[r.Temp] + ")")
	for _, p := range r.Readable {
		b.WriteString(" (subpath " + paths[p] + ")")
	}
	b.WriteString(")\n")
	// the directories between a hidden one and what is shown inside it
	// may be stat'ed (a tool that resolves its path walks them), never
	// listed or read
	var ancestors []string
	for _, p := range append([]string{r.Root, r.Temp}, r.Readable...) {
		for _, h := range r.Hidden {
			if !strings.HasPrefix(p, h+"/") {
				continue
			}
			for d := filepath.Dir(p); len(d) >= len(h); d = filepath.Dir(d) {
				if q, err := quote(d); err == nil && !slices.Contains(ancestors, q) {
					ancestors = append(ancestors, q)
				}
				if d == h {
					break
				}
			}
		}
	}
	if len(ancestors) > 0 {
		b.WriteString("(allow file-read-metadata")
		for _, a := range ancestors {
			b.WriteString(" (literal " + a + ")")
		}
		b.WriteString(")\n")
	}

	// writes: the clone and the temp, the terminals and the null device
	w("(allow file-write* (subpath %s) (subpath %s) (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/tty\") (regex #\"^/dev/ttys[0-9]+$\") (regex #\"^/dev/fd/\"))",
		paths[r.Root], paths[r.Temp])
	prules, err := protectedRules(r.Protected)
	if err != nil {
		return "", invalid(err.Error())
	}
	for _, pr := range prules {
		lit, err := regexLiteral("a protected name", pathERE(r.Root, pr, r.Fold))
		if err != nil {
			return "", err
		}
		w("(deny file-write* (regex %s))", lit)
	}
	deny, err := denyRules(r.DenyRead)
	if err != nil {
		return "", invalid(err.Error())
	}
	for _, d := range deny {
		lit, err := regexLiteral("a deny_read pattern", pathERE(r.Root, d, r.Fold))
		if err != nil {
			return "", err
		}
		w("(deny file-read* file-write* (regex %s))", lit)
	}

	// the probes: the one operation the engine asks of a process's sandbox
	// (engine/detach_darwin_cgo.go), allowed on these files alone
	if len(r.Probes) > 0 {
		b.WriteString("(allow file-write-flags")
		for _, p := range r.Probes {
			q, err := quote(p)
			if err != nil {
				return "", err
			}
			b.WriteString(" (literal " + q + ")")
		}
		b.WriteString(")\n")
	}

	if r.Browser {
		w("(allow mach-lookup)")
		w("(allow mach-register)")
		w("(allow process-info*)")
		w("(allow network-bind (local unix-socket))")
		w("(deny mach-lookup (global-name \"com.apple.pasteboard.1\") (global-name \"com.apple.coreservices.appleevents\") (global-name \"com.apple.dock.server\"))")
		// its own Unix sockets, connected to: under the temp and its
		// writable paths, never another's (a container engine's)
		w("(allow network-outbound (remote unix-socket (subpath %s)))", paths[r.Temp])
		for _, g := range r.Writable {
			body, err := globAbs(g)
			if err != nil {
				return "", invalid("a writable glob does not parse: " + err.Error())
			}
			lit, err := regexLiteral("a writable path", body)
			if err != nil {
				return "", err
			}
			w("(allow file-write* (regex %s))", lit)
			w("(allow network-outbound (remote unix-socket (path-regex %s)))", lit)
		}
	}

	// the network: binding and accepting on loopback (a dev server), and
	// out only to the proxy's port and the workspace's own ports
	w("(allow network-bind (local ip \"localhost:*\"))")
	w("(allow network-inbound (local ip \"localhost:*\"))")
	if port := r.proxyPort(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", invalid(fmt.Sprintf("the proxy's port %q is not a port number", port))
		}
		w("(allow network-outbound (remote ip \"localhost:%s\"))", port)
	}
	for _, port := range r.Network.Loopback {
		w("(allow network-outbound (remote ip \"localhost:%d\"))", port)
	}
	return b.String(), nil
}

func (s seatbelt) Prepare(p Policy) (*Run, error) {
	r, err := resolve(p)
	if err != nil {
		return nil, err
	}
	prof, err := profile(r)
	if err != nil {
		return nil, err
	}
	// the profile travels in the argv (-p), never a file: a file under a
	// writable directory could be rewritten by a sandboxed process between
	// its write and sandbox-exec's read
	bin := s.bin
	return &Run{Strategy: Seatbelt, wrap: func(argv []string, _ string) []string {
		return append([]string{bin, "-p", prof}, argv...)
	}}, nil
}

// globAbs is an absolute glob as an ERE over the path and what is below it.
func globAbs(g string) (string, error) {
	if !strings.HasPrefix(g, "/") {
		return "", fmt.Errorf("not an absolute path")
	}
	r, err := compileRule(strings.TrimPrefix(g, "/"), false)
	if err != nil {
		return "", err
	}
	return "^/" + ere(r.body, false) + "(/.*)?$", nil
}
