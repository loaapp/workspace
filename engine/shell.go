package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
)

// The shell (docs/coding-tools-design.md §2.7): one command under bash -c
// (the node's bash, never a login shell) in the workspace's sandbox, in a
// process group of its own, its stdout and stderr merged in order into one
// pipe, the output kept as a head and a tail of coding.shell.output_chars
// with the whole spilled to a file and kept in the state when it did
// not fit, killed past MaxOutputBytes, its group killed on a timeout (or
// made a background process, coding.shell.on_timeout: background).

// The shell's defaults and ceilings.
const (
	DefaultShellTimeout   = 120 * time.Second
	DefaultMaxTimeout     = 600 * time.Second
	DefaultOutputChars    = 30_000
	DefaultMaxOutputBytes = 64 << 20
	// outputGrace is how long the output's reader may outlive the
	// command's group (a descendant that left the group and kept the pipe).
	outputGrace = 2 * time.Second
	// factTail is the most of a command's output its fact carries.
	factTail = 2 << 10
)

// The values of coding.shell.on_timeout.
const (
	OnTimeoutBackground = "background"
	OnTimeoutKill       = "kill"
)

// limits are a command's: its timeout, the characters returned inline, the
// bytes it may print.
type limits struct {
	timeout   time.Duration
	chars     int
	maxBytes  int64
	onTimeout string
}

// limitsOf are the policy's shell limits, held to the node's ceilings; asked
// is the command's own timeout in seconds (0: the default).
func (e *Engine) limitsOf(p Policy, asked float64) limits {
	l := limits{timeout: DefaultShellTimeout, chars: DefaultOutputChars, maxBytes: e.d.MaxOutputBytes, onTimeout: OnTimeoutBackground}
	ceiling := DefaultMaxTimeout
	if s := p.Shell; s != nil {
		if s.Timeout > 0 {
			l.timeout = time.Duration(s.Timeout)
		}
		if s.MaxTimeout > 0 {
			ceiling = time.Duration(s.MaxTimeout)
		}
		if s.OutputChars > 0 {
			l.chars = s.OutputChars
		}
		if s.OnTimeout == OnTimeoutKill {
			l.onTimeout = OnTimeoutKill
		}
	}
	if e.d.MaxTimeout > 0 && ceiling > e.d.MaxTimeout {
		ceiling = e.d.MaxTimeout
	}
	if e.d.MaxOutputChars > 0 && l.chars > e.d.MaxOutputChars {
		l.chars = e.d.MaxOutputChars
	}
	if asked > 0 {
		l.timeout = time.Duration(asked * float64(time.Second))
	}
	if l.timeout > ceiling {
		l.timeout = ceiling
	}
	if l.maxBytes <= 0 {
		l.maxBytes = DefaultMaxOutputBytes
	}
	return l
}

// capture keeps a command's output: all of it while it fits in chars, then
// its first half and a ring of its last half, the total, and every byte (up
// to max) in a spill file; over closes when the total passes max.
type capture struct {
	mu     sync.Mutex
	chars  int
	buf    []byte // everything, while it fits
	head   []byte
	tail   []byte
	total  int64
	max    int64
	spill  *os.File
	over   chan struct{}
	closed bool
	// line is called with each complete line as it arrives and the byte at
	// which it begins in the output (a process's watches); nil: none.
	// partial is the line under way and lineOff where it begins.
	line    func(string, int64)
	partial []byte
	lineOff int64
}

// hook sets the line hook on a capture that may already have taken output:
// the line under way, if any, is kept so that the hook is handed it whole.
func (c *capture) hook(fn func(string, int64)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	recent := c.buf
	if c.head != nil {
		recent = c.tail
	}
	c.partial = append([]byte(nil), recent[bytes.LastIndexByte(recent, '\n')+1:]...)
	c.lineOff = c.total - int64(len(c.partial))
	c.line = fn
}

func newCapture(chars int, max int64, spill *os.File) *capture {
	return &capture{chars: chars, max: max, spill: spill, over: make(chan struct{})}
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.spill != nil && c.total < c.max {
		n := int64(len(p))
		if c.total+n > c.max {
			n = c.max - c.total
		}
		_, _ = c.spill.Write(p[:n])
	}
	c.total += int64(len(p))
	half := c.chars / 2
	switch {
	case c.head == nil && len(c.buf)+len(p) <= c.chars:
		c.buf = append(c.buf, p...)
	default:
		if c.head == nil {
			all := append(c.buf, p...)
			c.head = append([]byte{}, all[:half]...)
			c.tail = append([]byte{}, all[len(all)-min(half, len(all)-half):]...)
			c.buf = nil
		} else {
			c.tail = append(c.tail, p...)
			if len(c.tail) > 2*half {
				c.tail = append([]byte{}, c.tail[len(c.tail)-half:]...)
			}
		}
	}
	if c.line != nil {
		c.partial = append(c.partial, p...)
		for {
			i := bytes.IndexByte(c.partial, '\n')
			if i < 0 {
				break
			}
			c.line(string(c.partial[:i]), c.lineOff)
			c.partial = c.partial[i+1:]
			c.lineOff += int64(i + 1)
		}
		if drop := len(c.partial) - (8 << 10); drop > 0 {
			c.partial = c.partial[drop:]
			c.lineOff += int64(drop)
		}
	}
	if c.total > c.max && !c.closed {
		c.closed = true
		close(c.over)
	}
	return len(p), nil
}

// fits says the whole output is in the inline text.
func (c *capture) fits() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.head == nil
}

// render is the inline output and the bytes elided from it.
func (c *capture) render() (string, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.head == nil {
		return string(c.buf), 0
	}
	half := c.chars / 2
	tail := c.tail
	if len(tail) > half {
		tail = tail[len(tail)-half:]
	}
	elided := c.total - int64(len(c.head)) - int64(len(tail))
	return validUTF8(c.head, false) + "\n[… " + fmt.Sprint(elided) + " characters elided …]\n" + validUTF8(tail, true), elided
}

// whole is the output in full when it fit.
func (c *capture) whole() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.head != nil {
		return nil, false
	}
	return append([]byte{}, c.buf...), true
}

// tailOf is the last n bytes of the output.
func (c *capture) tailOf(n int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.buf
	if c.head != nil {
		src = c.tail
	}
	if len(src) > n {
		src = src[len(src)-n:]
	}
	return validUTF8(src, true)
}

// validUTF8 is b with a rune cut at its edge dropped (fromEnd: b is a
// tail, cut at its start).
func validUTF8(b []byte, fromEnd bool) string {
	if fromEnd {
		for i := 0; i < 4 && i < len(b) && !utf8.RuneStart(b[i]); i++ {
			b = b[1:]
		}
	}
	return strings.ToValidUTF8(string(b), "")
}

// ran is how a command ended.
type ran struct {
	exit     int
	timedOut bool
	flooded  bool
	signal   string
	elapsed  time.Duration
	// limit is the timeout the command ran under.
	limit time.Duration
	// detached is what its end ended of what it had detached from its
	// group (detach.go).
	detached []Detached
}

// killGroup kills a process group; a group already gone is no error, any
// other answer of the kill is returned for the caller to log.
func killGroup(pgid int) error {
	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// started is a command running: its process, the capture its output goes
// to, and the channels that say it ended.
type started struct {
	cmd *exec.Cmd
	cap *capture
	// red redacts the output on its way from the pipe to the capture, and
	// holds the values of the command's references until the pipe ends.
	red    *redactor
	waited chan error
	read   chan struct{}
	spill  string
	start  time.Time
	// ports is the directory the command's ports are published into
	// (prepared.ports), removed when the command has ended.
	ports string
	// probe is the command's probe file under Seatbelt (prepared.probe), removed
	// when the command has ended.
	probe string
	// log is where a probe file that could not be removed is said
	log *slog.Logger
	// mark is the value of MarkVar it carries, and strategy its
	// confinement's name (detach.go).
	mark, strategy string
}

// forget removes what a command that has ended left on disk: the file its
// output spilled into, and the directory its ports were published into.
func (s *started) forget() {
	_ = os.Remove(s.spill)
	if s.ports != "" {
		_ = os.RemoveAll(s.ports)
	}
	removeProbe(s.log, s.probe, false)
}

// start runs argv under pr in dir with its output merged into one pipe
// read into a capture (and the spill file under the workspace's run
// directory).
func (e *Engine) start(pr *prepared, argv []string, dir string, l limits) (*started, error) {
	return e.startWith(pr, argv, dir, l, nil)
}

// startWith is start with line called on each line of the output as it
// comes.
func (e *Engine) startWith(pr *prepared, argv []string, dir string, l limits, line func(string)) (*started, error) {
	out := filepath.Join(pr.dirs.run, "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		return nil, fault.Unavailable("coding: the output's directory", err)
	}
	spill, err := os.CreateTemp(out, "cmd-*.log")
	if err != nil {
		return nil, fault.Unavailable("coding: the output's spill file", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		spill.Close()
		return nil, fault.Unavailable("coding: the output's pipe", err)
	}
	cmd := pr.command(argv, dir)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Stdin = nil
	s := &started{cmd: cmd, cap: newCapture(l.chars, l.maxBytes, spill), waited: make(chan error, 1), read: make(chan struct{}), spill: spill.Name(), start: e.d.Clock.Now(), ports: pr.ports, probe: pr.probe, log: e.d.Logger}
	if line != nil {
		s.cap.line = func(l string, _ int64) { line(l) }
	}
	if err := cmd.Start(); err != nil {
		w.Close()
		r.Close()
		spill.Close()
		return nil, fault.New("unavailable.coding_exec", "the command could not start: "+err.Error()).WithRetryable(false)
	}
	w.Close() // the child holds its own
	// The child has its environment: the values are held from here on by
	// the redactor alone, and let go of when the pipe ends.
	clear(cmd.Env)
	cmd.Env = nil
	s.red = newRedactor(s.cap, pr.takeValues())
	if s.red.holding() {
		s.red.done = e.redacting()
	}
	go func() {
		_, _ = io.Copy(s.red, r)
		r.Close()
		// the output's last bytes are written before anything that waits
		// for its end (settle) reads it
		s.red.end()
		close(s.read)
	}()
	e.track(s, pr)
	go func() {
		err := cmd.Wait()
		e.reaped(s)
		s.waited <- err
	}()
	return s, nil
}

// pgid is the command's process group (its own pid: Setpgid).
func (s *started) pgid() int {
	if s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// settle is what the command ended as once its leader exited: the group's
// leftovers killed, the output read to its end (or the grace passed).
func (e *Engine) settle(s *started, err error, r ran) ran {
	killGroup(s.pgid())
	r.detached = e.endCommandsDetached(s)
	select {
	case <-s.read:
	default:
		select {
		case <-s.read:
		case <-e.d.After(outputGrace):
		}
	}
	r.elapsed = e.d.Clock.Now().Sub(s.start)
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		r.exit = exit.ExitCode()
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			r.exit, r.signal = 128+int(ws.Signal()), ws.Signal().String()
		}
	case err != nil:
		r.exit = -1
	}
	return r
}

// wait waits for s until it exits, its timeout, its flood or ctx; a
// timeout under on_timeout background leaves it running (handed is true).
func (e *Engine) wait(ctx context.Context, s *started, l limits) (r ran, handed bool, err error) {
	r, handed, err = e.waitFor(ctx, s, l)
	r.limit = l.timeout
	return r, handed, err
}

func (e *Engine) waitFor(ctx context.Context, s *started, l limits) (r ran, handed bool, err error) {
	timer := e.d.After(l.timeout)
	select {
	case werr := <-s.waited:
		return e.settle(s, werr, ran{}), false, nil
	case <-s.cap.over:
		killGroup(s.pgid())
		return e.settle(s, <-s.waited, ran{flooded: true}), false, nil
	case <-timer:
		if l.onTimeout == OnTimeoutBackground {
			return ran{timedOut: true, elapsed: e.d.Clock.Now().Sub(s.start)}, true, nil
		}
		killGroup(s.pgid())
		return e.settle(s, <-s.waited, ran{timedOut: true}), false, nil
	case <-ctx.Done():
		killGroup(s.pgid())
		<-s.waited
		return ran{}, false, fault.Unavailable("the command was cancelled with its step", ctx.Err())
	}
}

// keepSpill keeps a command's whole output in the state, as it was taken in
// (redacted), and answers its reference ("" when it printed nothing).
func (e *Engine) keepSpill(ctx context.Context, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return "", nil
	}
	return e.d.State.PutBlob(ctx, b)
}

// keepOutput keeps an ended process's whole output in the state as that
// process's output: what its output action reads from then on. The output
// was redacted as it was taken in, so nothing written there holds a value.
func (e *Engine) keepOutput(ctx context.Context, p *process) error {
	b, err := os.ReadFile(p.s.spill)
	if err != nil || len(b) == 0 {
		return nil
	}
	// the store is made even when the engine is being closed (the service context
	// is cancelled then), and tried again once or twice: until the whole output is
	// stored the spill must stay (the monitor removes it only after this succeeds)
	ctx = context.WithoutCancel(ctx)
	for try := 0; try < keepTries; try++ {
		// a put that failed after writing part of the output left that part in the
		// state: only what it lacks is appended, so a retry never duplicates
		have := int64(0)
		if _, size, rerr := e.d.State.ReadOutput(ctx, p.id, 0, 0); rerr == nil {
			have = min(size, int64(len(b)))
		}
		if err = e.d.State.AppendOutput(ctx, p.id, b[have:]); err == nil {
			return nil
		}
	}
	return err
}

// keepTries is how many times a process's output is offered to the state at its end.
const keepTries = 3

// maxOutputBytes is what a command may print before it is killed.
func (e *Engine) maxOutputBytes() int64 {
	if e.d.MaxOutputBytes > 0 {
		return e.d.MaxOutputBytes
	}
	return DefaultMaxOutputBytes
}

// cwdOf is a command's directory: the clone's root, or a directory inside
// it (the file operations' path rule).
func (e *Engine) cwdOf(cwd string) (string, error) {
	if strings.TrimSpace(cwd) == "" || cwd == "." {
		return e.root, nil
	}
	t, err := e.tree()
	if err != nil {
		return "", err
	}
	abs, rel, err := t.Resolve(cwd, false)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", fault.New("not_found.file", fmt.Sprintf("cwd %s does not exist in the workspace; list the directory above it to see what is there", rel))
	}
	if !fi.IsDir() {
		return "", fault.New("req.invalid.path", fmt.Sprintf("cwd %s is a file, not a directory", rel))
	}
	return abs, nil
}

// bash is the node's bash.
func (e *Engine) bash() string {
	if e.d.Bash != "" {
		return e.d.Bash
	}
	return "/bin/bash"
}

type shellArgs struct {
	Command    string  `json:"command"`
	Cwd        string  `json:"cwd"`
	Timeout    float64 `json:"timeout"`
	Background bool    `json:"background"`
	// Watch are patterns to watch in a background command's output from its
	// start, at most MaxDeclaredWatches (events.go).
	Watch []watchArg `json:"watch"`
	// before is the snapshot taken before the command, for a command
	// started with Start on an engine that takes them.
	before *Taken
}

type watchArg struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// CodeNeedsApproval is a command the approval rule holds: a person's
// approval would let it through. The engine never holds a call and does not
// know who is asked. It refuses, with the command's ApprovalKey and the
// rule's reason as details, and whoever stands in front asks a person and
// sends the call again with Call.Approved set to that key.
const CodeNeedsApproval = "needs.approval"

// The details of a CodeNeedsApproval refusal, by their Code.
const (
	// DetailApprovalKey's Value is the key an approval of the command is for.
	DetailApprovalKey = "approval_key"
	// DetailApprovalReason's Message is why the rule holds the command.
	DetailApprovalReason = "approval_reason"
	// DetailApprovalInstead's Value, where there is one, is a form of the
	// command that does what it asks and that the rule does not hold
	// (Instead).
	DetailApprovalInstead = "approval_instead"
)

func (e *Engine) shell(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a shellArgs
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	if strings.TrimSpace(a.Command) == "" {
		return Reply{}, fault.Invalid("shell runs a command: give command", fault.FieldDetail("command", "required", "the command line"))
	}
	dir, err := e.cwdOf(a.Cwd)
	if err != nil {
		return Reply{}, err
	}
	p := e.policy
	// Every command is judged here, whoever asked and whatever judged it
	// before: an embedder that holds a call for a person judges first with
	// the same Judge and the same patterns, and this is the backstop.
	if err := e.judge(call, a.Command); err != nil {
		return Reply{}, err
	}
	l := e.limitsOf(p, a.Timeout)
	pr, err := e.prepare(ctx, call.Env)
	if err != nil {
		return Reply{}, err
	}
	defer pr.run.Close()
	if a.Background {
		return e.background(ctx, call, pr, a, dir, l)
	}
	out, err := e.enter()
	if err != nil {
		return Reply{}, err
	}
	defer out()
	var line func(string)
	if e.d.Output != nil {
		id := call.ID
		line = func(text string) { e.d.Output(id, []byte(text+"\n")) }
	}
	s, err := e.startWith(pr, []string{e.bash(), "-c", a.Command}, dir, l, line)
	if err != nil {
		return Reply{}, err
	}
	fin, ok := e.foreground(s)
	if !ok {
		killGroup(s.pgid())
		<-s.waited
		s.forget()
		return Reply{}, errClosed()
	}
	defer fin()
	r, handed, err := e.wait(ctx, s, l)
	if err != nil {
		s.forget()
		return Reply{}, err
	}
	if handed {
		return e.overran(ctx, call, pr, a, dir, s, r, l)
	}
	defer s.forget()
	return e.shellReply(ctx, call, pr, a, dir, s, r)
}

// shellReply is a finished command's reply: its exit, its output (head and
// tail, redacted as it was taken in), the whole stored when it did not fit, the file it
// printed whole shown, the tree's state.
func (e *Engine) shellReply(ctx context.Context, call Call, pr *prepared, a shellArgs, dir string, s *started, r ran) (Reply, error) {
	output, elided := s.cap.render()
	var ref string
	if elided > 0 || r.flooded {
		var err error
		if ref, err = e.keepSpill(ctx, s.spill); err != nil {
			return Reply{}, err
		}
	}
	rel := relOf(e.root, dir)
	var text strings.Builder
	text.WriteString(output)
	if output != "" && !strings.HasSuffix(output, "\n") {
		text.WriteByte('\n')
	}
	switch {
	case r.flooded:
		fmt.Fprintf(&text, "[killed: the output passed %d bytes]\n", s.cap.max)
	case r.timedOut:
		fmt.Fprintf(&text, "[timed out after %s: the process group was killed; the output so far is above]\n", r.limit)
	case r.signal != "":
		fmt.Fprintf(&text, "[killed by %s, exit code %d]\n", r.signal, r.exit)
	default:
		fmt.Fprintf(&text, "[exit code %d]\n", r.exit)
	}
	if ref != "" {
		fmt.Fprintf(&text, "[the whole output (%d characters) is kept as %s]\n", s.cap.total, ref)
	}
	if said := DetachedSentence(r.detached[:min(len(r.detached), MaxDetachedNames)], len(r.detached)); said != "" {
		fmt.Fprintf(&text, "[%s]\n", said)
	}
	refused := e.NetworkRefusals()
	for _, x := range refused {
		fmt.Fprintf(&text, "[the proxy refused: %s]\n", x)
	}
	result := map[string]any{"text": text.String(), "output": output, "exit": r.exit, "chars": s.cap.total, "cwd": rel, "sandbox": pr.run.Strategy}
	body := map[string]any{"command": a.Command, "cwd": rel, "exit": r.exit, "chars": s.cap.total, "tail": s.cap.tailOf(factTail), "sandbox": pr.run.Strategy}
	if r.timedOut {
		result["timed_out"], body["timed_out"] = true, true
	}
	if r.flooded {
		result["output_killed"], body["output_killed"] = true, true
	}
	if ref != "" {
		result["output_ref"], body["output_ref"] = ref, ref
	}
	if len(refused) > 0 {
		result["network_refused"], body["network_refused"] = refused, refused
	}
	if len(r.detached) > 0 {
		result["detached"], body["detached"] = r.detached[:min(len(r.detached), MaxDetachedNames)], len(r.detached)
	}
	st := StateDelta{}
	if whole, ok := s.cap.whole(); ok && !r.timedOut && !r.flooded && r.exit == 0 {
		if path, hash := e.printedWhole(a.Command, dir, whole); path != "" {
			st.Shown = map[string]string{path: hash}
		}
	}
	if g, err := e.GitOrRefusal(); err == nil {
		if status, err := g.Status(ctx, e.root); err == nil {
			st.Head, st.Dirty = status.Head, Yes(status.Dirty())
		}
	}
	return Reply{Result: mustJSON(result), Fact: &Fact{Kind: FactExec, Body: mustJSON(body)}, State: st}, nil
}

func relOf(root, dir string) string {
	if dir == root {
		return "."
	}
	if r, err := filepath.Rel(root, dir); err == nil {
		return filepath.ToSlash(r)
	}
	return dir
}

// printers are the commands that print a file: cat, head, tail, sed -n.
var printers = map[string]bool{"cat": true, "head": true, "tail": true, "sed": true}

// printedWhole is the file a command printed whole and the hash of what it
// holds: one of printers over one file, no pipe, no redirection, no
// expansion, and its output exactly the file's content.
func (e *Engine) printedWhole(command, dir string, output []byte) (string, string) {
	if strings.ContainsAny(command, "|;&<>$`(){}*?[]'\"\\\n#~") {
		return "", ""
	}
	words := strings.Fields(command)
	if len(words) < 2 || !printers[words[0]] {
		return "", ""
	}
	var args []string
	skipNext, script := false, words[0] == "sed"
	for _, x := range words[1:] {
		switch {
		case skipNext:
			skipNext = false
		case strings.HasPrefix(x, "-"):
			if (words[0] == "head" || words[0] == "tail") && (x == "-n" || x == "-c") {
				skipNext = true
			}
		case script:
			script = false // sed's script (1,200p)
		default:
			args = append(args, x)
		}
	}
	if len(args) != 1 {
		return "", ""
	}
	t, err := e.tree()
	if err != nil {
		return "", ""
	}
	p := args[0]
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	abs, rel, err := t.Resolve(p, false)
	if err != nil {
		return "", ""
	}
	b, err := os.ReadFile(abs)
	if err != nil || !bytes.Equal(b, output) {
		return "", ""
	}
	return rel, files.Hash(b)
}

// checkRunner is the check gate over the shell: command run under the
// workspace's sandbox on the candidate's path, its exit deciding.
func (e *Engine) checkRunner() files.CheckRunner {
	return func(ctx context.Context, command, _ string, abs, _ string) (bool, string, error) {
		out, err := e.enter()
		if err != nil {
			return false, "", err
		}
		defer out()
		pr, err := e.prepare(ctx, nil)
		if err != nil {
			return false, "", err
		}
		defer pr.run.Close()
		l := e.limitsOf(e.policy, 0)
		l.onTimeout = OnTimeoutKill
		s, err := e.start(pr, []string{e.bash(), "-c", command + ` "$1"`, "workspace-check", abs}, e.root, l)
		if err != nil {
			return false, "", err
		}
		defer s.forget()
		fin, ok := e.foreground(s)
		if !ok {
			killGroup(s.pgid())
			<-s.waited
			return false, "", errClosed()
		}
		defer fin()
		r, _, err := e.wait(ctx, s, l)
		if err != nil {
			return false, "", err
		}
		text, _ := s.cap.render()
		if r.timedOut {
			return false, text + "\n[the check timed out]", nil
		}
		return r.exit == 0 && !r.flooded, text, nil
	}
}
