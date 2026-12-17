package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/loaapp/workspace/engine/fault"
)

// Probe is what Detect found of one strategy on this node: whether it can
// sandbox a command here, and if not, why (the reason an environment
// asking for it is refused with).
type Probe struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Binary is the strategy's binary when found.
	Binary string `json:"binary,omitempty"`

	strategy Strategy
}

// DetectOptions are what Detect looks with.
type DetectOptions struct {
	// GOOS is the node's OS (runtime.GOOS): Seatbelt is macOS's,
	// bubblewrap Linux's.
	GOOS string
	// LookPath finds a binary on the node's PATH (exec.LookPath).
	LookPath func(string) (string, error)
	// Temp is a directory the probes may run in.
	Temp string
	// Helper is bubblewrap's helper (the arbor binary and HelperArg).
	Helper []string
}

// Detect looks for each OS strategy at boot: its binary on the PATH, then a
// probe that runs `true` under a policy over Temp. None is always there
// (whether a node allows it is the operator's: NewNode).
func Detect(ctx context.Context, o DetectOptions) []Probe {
	look := o.LookPath
	if look == nil {
		look = exec.LookPath
	}
	sb := Probe{Name: Seatbelt}
	switch bin, err := look("sandbox-exec"); {
	case o.GOOS != "darwin":
		sb.Reason = "Seatbelt is macOS's sandbox; this node runs " + o.GOOS
	case err != nil:
		sb.Reason = "sandbox-exec is not on this node's PATH"
	default:
		sb.Binary = bin
		sb.strategy = SeatbeltStrategy(bin)
		sb = probed(ctx, sb, o.Temp)
	}
	bw := Probe{Name: Bubblewrap}
	switch bin, err := look("bwrap"); {
	case o.GOOS != "linux":
		bw.Reason = "bubblewrap is Linux's sandbox; this node runs " + o.GOOS
	case err != nil:
		bw.Reason = "bwrap is not on this node's PATH (install bubblewrap 0.8 or newer)"
	default:
		bw.Binary = bin
		var help bytes.Buffer
		cmd := exec.CommandContext(ctx, bin, "--help")
		cmd.Env, cmd.Stdout, cmd.Stderr = []string{}, &help, &help
		_ = cmd.Run()
		if !bwrapSupports(help.String(), "--disable-userns") {
			bw.Reason = "this bwrap has no --disable-userns (bubblewrap 0.8 or newer refuses nested user namespaces)"
			break
		}
		bw.strategy = BubblewrapStrategy(bin, o.Helper)
		bw = probed(ctx, bw, o.Temp)
	}
	return []Probe{sb, bw, {Name: None, Available: true, strategy: NoneStrategy()}}
}

func probed(ctx context.Context, p Probe, temp string) Probe {
	got := probe(ctx, p.strategy, temp)
	got.Name, got.Binary = p.Name, p.Binary
	return got
}

// probe runs `true` under s over a fresh directory of temp: a strategy that
// cannot is unavailable, with what it printed.
func probe(ctx context.Context, s Strategy, temp string) Probe {
	out := Probe{Name: s.Name(), strategy: s}
	dir, err := os.MkdirTemp(temp, "probe-")
	if err != nil {
		out.Reason = "the probe could not make a directory: " + err.Error()
		return out
	}
	defer os.RemoveAll(dir)
	root, tmp := filepath.Join(dir, "root"), filepath.Join(dir, "temp")
	_ = os.MkdirAll(root, 0o755)
	_ = os.MkdirAll(tmp, 0o755)
	r, err := s.Prepare(Policy{Root: root, Temp: tmp})
	if err != nil {
		out.Reason = "the probe's policy: " + fault.As(err).Reason
		return out
	}
	defer r.Close()
	truth := "/usr/bin/true"
	if _, err := os.Stat(truth); err != nil {
		truth = "/bin/true"
	}
	argv := r.Wrap([]string{truth}, root)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var msg bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = root, []string{"PATH=/usr/bin:/bin"}, &msg, &msg
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		out.Reason = fmt.Sprintf("%s cannot sandbox a command here: %v %s", s.Name(), err, strings.TrimSpace(msg.String()))
		return out
	}
	out.Available = true
	return out
}

// Node is the node's sandboxes: what Detect found and what the operator
// allows (--coding-sandbox).
type Node struct {
	probes  []Probe
	allowed []string
}

// NewNode is the node over its probes and its allowed list; the strategies
// of probes that carry none (a test's) are made from their names.
func NewNode(probes []Probe, allowed []string, helper []string) *Node {
	n := &Node{allowed: append([]string{}, allowed...)}
	for _, p := range probes {
		if p.strategy == nil && p.Available {
			switch p.Name {
			case Seatbelt:
				p.strategy = SeatbeltStrategy(orDefault(p.Binary, "sandbox-exec"))
			case Bubblewrap:
				p.strategy = BubblewrapStrategy(orDefault(p.Binary, "bwrap"), helper)
			case None:
				p.strategy = NoneStrategy()
			}
		}
		n.probes = append(n.probes, p)
	}
	if !slices.ContainsFunc(n.probes, func(p Probe) bool { return p.Name == None }) {
		n.probes = append(n.probes, Probe{Name: None, Available: true, strategy: NoneStrategy()})
	}
	return n
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Probes are what Detect found, each strategy once.
func (n *Node) Probes() []Probe { return append([]Probe{}, n.probes...) }

// Allowed is the operator's list.
func (n *Node) Allowed() []string { return append([]string{}, n.allowed...) }

func (n *Node) probe(name string) Probe {
	for _, p := range n.probes {
		if p.Name == name {
			return p
		}
	}
	return Probe{Name: name, Reason: name + " was not looked for on this node"}
}

func unavailable(reason string) error {
	return fault.New(CodeUnavailable, reason).WithRetryable(false)
}

// Choose is the strategy for an environment's coding.sandbox ("" is
// auto): one the node allows and has, auto the strongest of those; none
// only when the node lists it. Anything else is unavailable.sandbox naming
// what is missing; an unknown name is req.invalid.
func (n *Node) Choose(want string) (Strategy, error) {
	if want == "" {
		want = Auto
	}
	if want != Auto && !slices.Contains(Strategies(), want) {
		return nil, fault.Invalid(fmt.Sprintf("coding.sandbox %q is not a strategy (auto, seatbelt, bubblewrap, none)", want))
	}
	allowedText := "--coding-sandbox lists " + listOr(n.allowed, "nothing")
	if want != Auto {
		if !slices.Contains(n.allowed, want) {
			return nil, unavailable(fmt.Sprintf("coding.sandbox is %s and this node does not allow it (%s)", want, allowedText))
		}
		p := n.probe(want)
		if !p.Available || p.strategy == nil {
			return nil, unavailable(fmt.Sprintf("coding.sandbox is %s and this node cannot run it: %s", want, p.Reason))
		}
		return p.strategy, nil
	}
	var missing []string
	for _, name := range []string{Seatbelt, Bubblewrap} {
		if !slices.Contains(n.allowed, name) {
			continue
		}
		p := n.probe(name)
		if p.Available && p.strategy != nil {
			return p.strategy, nil
		}
		missing = append(missing, name+": "+p.Reason)
	}
	if slices.Contains(n.allowed, None) {
		return NoneStrategy(), nil
	}
	if len(missing) == 0 {
		missing = append(missing, allowedText)
	}
	return nil, unavailable("coding.sandbox is auto and this node has no sandbox it allows (" + strings.Join(missing, "; ") +
		"); a command runs only under one, or under none where the node lists it in --coding-sandbox")
}

// Auto is what auto resolves to on this node, "" when nothing.
func (n *Node) Auto() string {
	s, err := n.Choose(Auto)
	if err != nil {
		return ""
	}
	return s.Name()
}

func listOr(xs []string, empty string) string {
	if len(xs) == 0 {
		return empty
	}
	return strings.Join(xs, ", ")
}
