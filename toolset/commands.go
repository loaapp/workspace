package toolset

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/tool"
)

// Commands and processes (docs/workspace-1.md §6.4). Every command is a
// process of the engine's from its start (engine.Start). The call is held
// here: it waits on the engine's signal for the process and on the bound's
// timer, and asks the engine again what is true (docs/tool-layer-plan.md
// §4). Nothing sleeps, and the timer is the engine's.

// commands is what the command tools share.
type commands struct {
	// bound is how long a call may take before it answers (§3.9).
	bound time.Duration
	// held counts the commands calls are waiting on, at most
	// contract.MaxCommands.
	held chan struct{}
	// answers are the answers to the calls that carried an id and made
	// neither a process nor a receipt (a kill, a commit), the last
	// contract.CallMemory of them, by tool and id (§3.7).
	mu      sync.Mutex
	answers map[string]any
	order   []string
}

func newCommands(bound time.Duration) *commands {
	if bound <= 0 {
		bound = contract.CallBoundSeconds * time.Second
	}
	return &commands{bound: bound, held: make(chan struct{}, contract.MaxCommands), answers: map[string]any{}}
}

// remember keeps a tool's answer to a call that carried an id.
func (c *commands) remember(name, id string, r any) {
	key := name + "\x00" + id
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, has := c.answers[key]; !has {
		c.order = append(c.order, key)
	}
	c.answers[key] = r
	if len(c.order) > contract.CallMemory {
		delete(c.answers, c.order[0])
		c.order = c.order[1:]
	}
}

// recall is the answer a tool gave a call of that id, nil when it is not
// remembered.
func (c *commands) recall(name, id string) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.answers[name+"\x00"+id]
}

// seconds is a duration as whole seconds, for a result and a sentence.
func seconds(d time.Duration) int { return int(d / time.Second) }

// elapsed is how long a process ran, or has run so far.
func (s *server) elapsed(p engine.Process) int {
	end := p.EndedAt
	if !p.Ended() || end.IsZero() {
		end = s.e.Clock().Now()
	}
	return max(0, seconds(end.Sub(p.StartedAt)))
}

// exitOf is a process's exit code where it has one to give.
func exitOf(p engine.Process) *int {
	if p.State != engine.ProcessExited && p.State != engine.ProcessKilled {
		return nil
	}
	exit := p.Exit
	return &exit
}

// held is what one wait came to.
type held struct {
	engine.Awaited
	// timedOut says the bound passed, or the caller went, before the
	// condition held or could no longer hold.
	timedOut bool
}

// hold waits until a condition holds on a process, can no longer hold, or
// the bound passes. It tells a caller that asked for progress that it is
// still waiting, every contract.ProgressSeconds. name says whose wait it
// is, for the timers it arms.
func (s *server) hold(ctx context.Context, name, id string, c engine.Condition, bound time.Duration) (held, error) {
	limit := s.timer(name+" bound", bound)
	call := tool.CallOf(ctx)
	var tick <-chan time.Time
	if call.Progress != nil {
		tick = s.timer(name+" progress", contract.ProgressSeconds*time.Second)
	}
	lines := c.Until == engine.UntilOutput && c.Name == ""
	for {
		// the signal first, then the question: nothing falls between
		signal := s.e.Changed(id)
		if lines {
			signal = s.e.Printed(id)
		}
		got, err := s.e.Await(ctx, id, c)
		if err != nil {
			return held{}, err
		}
		if got.Met || got.Over {
			return held{Awaited: got}, nil
		}
		select {
		case <-signal:
		case <-limit:
			return held{Awaited: got, timedOut: true}, nil
		case <-ctx.Done():
			// the caller went: what it started runs on, as at the bound
			return held{Awaited: got, timedOut: true}, nil
		case <-tick:
			call.Tell(fmt.Sprintf("process %s is still running after %d seconds", id, s.elapsed(got.Process)))
			tick = s.timer(name+" progress", contract.ProgressSeconds*time.Second)
		}
	}
}

// running says the processes that run now, for a refusal that a caller can
// tidy from: each with how long it has run and been silent, and the one
// silent longest.
func (s *server) running(ctx context.Context) (now, longest string) {
	rows, err := s.e.ProcessRows(ctx)
	if err != nil {
		return "the processes could not be listed", ""
	}
	at := s.e.Clock().Now()
	var parts []string
	most := time.Duration(-1)
	for _, p := range rows {
		if p.Ended() {
			continue
		}
		silent := time.Duration(0)
		if last, ok := s.e.LastOutput(p.ID); ok {
			silent = at.Sub(last)
		}
		if silent > most {
			most, longest = silent, p.ID
		}
		parts = append(parts, fmt.Sprintf("%s `%s` running %ds, silent %ds", p.ID, cut(oneLine(p.Command), 60), s.elapsed(p), max(0, seconds(silent))))
	}
	if len(parts) == 0 {
		return "no process is running", ""
	}
	return "running: " + strings.Join(parts, "; "), longest
}

// tooMany refuses a command past a limit, saying what runs.
func (s *server) tooMany(ctx context.Context, reason string) *tool.Refusal {
	now, longest := s.running(ctx)
	next := "wait for a command to end, then call again"
	if longest != "" {
		next = fmt.Sprintf("end one with process_kill {\"process\": %q} (it has been silent longest), or wait for one with process_wait, then call again", longest)
	}
	return &tool.Refusal{Code: contract.CodeLimitProcesses, Reason: reason, Now: now, Next: next, Retry: tool.RetryNo}
}

// ---- shell --------------------------------------------------------------------------------------

// detachedFacts is what a process detached from itself, as a result says it
// (contract `detached`): nil where there is nothing to say.
type detachedFacts struct {
	Running int      `json:"running,omitempty"`
	Ended   int      `json:"ended,omitempty"`
	Names   []string `json:"names"`
	// Note says which were ended, why, and the call that keeps one
	// running: only when some were ended.
	Note string `json:"note,omitempty"`
}

func detachedFrom(d engine.DetachedOf, running []engine.Detached) *detachedFacts {
	if len(running) == 0 && d.EndedTotal == 0 {
		return nil
	}
	out := &detachedFacts{Running: len(running), Ended: d.EndedTotal, Names: []string{}}
	for _, x := range append(append([]engine.Detached{}, running...), d.Ended...) {
		if len(out.Names) < contract.MaxDetachedNames {
			out.Names = append(out.Names, x.Name)
		}
	}
	out.Note = engine.DetachedSentence(d.Ended, d.EndedTotal)
	return out
}

// detachedOf is what the process id detached, from a look made now while
// it runs.
func (s *server) detachedOf(id string) *detachedFacts {
	d := s.e.Detached(id)
	return detachedFrom(d, d.Running)
}

type shellResult struct {
	Process  string         `json:"process"`
	State    string         `json:"state"`
	Exit     *int           `json:"exit,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Detached *detachedFacts `json:"detached,omitempty"`
	commandChanges
	OutputBytes    int64  `json:"output_bytes"`
	ElapsedSeconds int    `json:"elapsed_seconds"`
	Cut            bool   `json:"cut"`
	NextOffset     *int64 `json:"next_offset,omitempty"`
	Next           string `json:"next,omitempty"`
	Output         string `json:"output"`
}

// headAndTail is a process's output as one result carries it: all of it, or
// its head and its tail with a line between saying what was left out.
func (s *server) headAndTail(ctx context.Context, id string) (text string, total int64, next *int64, err error) {
	half := contract.OutputBytes / 2
	head, err := s.e.Output(ctx, id, 0, contract.OutputBytes)
	if err != nil {
		return "", 0, nil, err
	}
	if head.Total <= contract.OutputBytes {
		return strings.ToValidUTF8(string(head.Bytes), ""), head.Total, nil, nil
	}
	tail, err := s.e.Output(ctx, id, -1, half)
	if err != nil {
		return "", 0, nil, err
	}
	first := wholeRunes(head.Bytes[:half], false)
	last := wholeRunes(tail.Bytes, true)
	at := int64(len(first))
	left := tail.Total - at - int64(len(last))
	text = string(first) + fmt.Sprintf("\n[… %d bytes left out: read them with process_output {\"process\": %q, \"offset\": %d} …]\n", left, id, at) + string(last)
	return text, tail.Total, &at, nil
}

// wholeRunes is b without a rune cut at its end (or, for a tail, at its
// start).
func wholeRunes(b []byte, tail bool) []byte {
	if tail {
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.RuneStart(b[0]); i++ {
			b = b[1:]
		}
		return b
	}
	for i := 0; i < utf8.UTFMax && len(b) > 0; i++ {
		r, size := utf8.DecodeLastRune(b)
		if r != utf8.RuneError || size != 1 {
			break
		}
		b = b[:len(b)-1]
	}
	return b
}

func (s *server) waitNext(id string) string {
	return fmt.Sprintf("it is still running: wait for it with process_wait {\"process\": %q, \"until\": \"exit\"}; do not run the command again", id)
}

// backgroundNext is what a background start's result says to call next.
// A command started in the background is most often a server, which does
// not end: the wait that helps is for it to listen, or for a line it
// prints, and a wait for its exit would only time out.
func backgroundNext(id string, watches []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "it runs on as process %s. For a server, wait until it listens with process_wait {\"process\": %q, \"until\": \"listening\"}", id, id)
	if len(watches) > 0 {
		fmt.Fprintf(&b, ", or for its watch with process_wait {\"process\": %q, \"until\": \"watch\", \"name\": %q}", id, watches[0])
	} else {
		fmt.Fprintf(&b, ", or for a line it prints with process_wait {\"process\": %q, \"until\": \"output\", \"pattern\": \"...\"}", id)
	}
	b.WriteString("; `until: exit` is for a command that ends. Do not start it again")
	return b.String()
}

// inUse are the words programs use for a port something else holds.
var inUse = regexp.MustCompile(`(?i)address already in use|EADDRINUSE|address in use`)

// portHeld is the line a shell result carries when a command failed to
// bind a port that another running process of the workspace is listening
// on: which process holds it, and what to do. One command's server is on
// every command's loopback, so a second server on the same port fails, as
// on any machine. "" when the failure is not that.
func (s *server) portHeld(ctx context.Context, self, command string, exit *int, output string) string {
	if exit == nil || *exit == 0 || !inUse.MatchString(output) {
		return ""
	}
	rows, err := s.e.ProcessRows(ctx)
	if err != nil {
		return ""
	}
	holders := map[int]string{}
	for _, row := range rows {
		if row.ID == self || row.Ended() {
			continue
		}
		for _, port := range row.Ports {
			holders[port] = row.ID
		}
	}
	return heldPort(command, output, holders)
}

// heldPort is portHeld's judgement: a port the command or its output
// names that a process of the workspace holds.
func heldPort(command, output string, holders map[int]string) string {
	if !inUse.MatchString(output) {
		return ""
	}
	said := command + "\n" + output
	ports := make([]int, 0, len(holders))
	for port := range holders {
		ports = append(ports, port)
	}
	slices.Sort(ports)
	for _, port := range ports {
		if !regexp.MustCompile(`(^|[^0-9])` + strconv.Itoa(port) + `($|[^0-9])`).MatchString(said) {
			continue
		}
		id := holders[port]
		return fmt.Sprintf("port %d is in use by process %s, a command of this workspace that is still running: another command's server is on every command's loopback. "+
			"Stop it with process_kill {\"process\": %q} if it is yours to stop, or use another port", port, id, id)
	}
	return ""
}

func watchNames(ws []engine.WatchSpec) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.Name
	}
	return out
}

// shellFacts are what the description of shell is said from: the
// workspace as it is configured.
type shellFacts struct {
	// Confined says commands run under a confinement; GitWays names the
	// tools that change the repository, which a confined command cannot.
	Confined       bool
	GitWays        string
	Network        bool
	Hosts, Secrets []string
	// Bound is the call bound, Kill the default life of a command (0:
	// none) and Ceiling the longest timeout, in seconds.
	Bound, Kill, Ceiling int
	Holds                bool
	OutputMiB            int64
	Snapshots, Ignored   bool
	Guard                time.Duration
	// Detach is what becomes of a program a command detaches from itself,
	// as a clause ("": nothing can be said).
	Detach string
	// CallEnv says the host that runs the caller may supply environment
	// values for one call.
	CallEnv bool
}

// descriptionChars is the most a description holds
// (the MCP standard).
const descriptionChars = 1500

// shellDescription says what shell does in this workspace. It is at most
// descriptionChars: when what the workspace has to say is long (many
// hosts, many secrets), the lists are said by their count and the
// workspace tool has them whole.
func shellDescription(f shellFacts) string {
	for _, list := range []int{120, 60, 0} {
		if d := shellDescriptionWith(f, list, false); len(d) <= descriptionChars {
			return d
		}
	}
	// the most a workspace can have to say: the shorter sentences, and the
	// lists cut as far as it takes
	for _, list := range []int{120, 60} {
		if d := shellDescriptionWith(f, list, true); len(d) <= descriptionChars {
			return d
		}
	}
	return shellDescriptionWith(f, 0, true)
}

// shellDescriptionWith is shellDescription with each list cut at list
// characters; at 0 a list is said by its count. brief says the snapshots
// in one short sentence, and the call's standing alone and the change lock
// in fewer words.
func shellDescriptionWith(f shellFacts, list int, brief bool) string {
	names := func(all []string, what string) string {
		if list == 0 {
			return fmt.Sprintf("%d %s (see workspace)", len(all), what)
		}
		return cut(strings.Join(all, ", "), list)
	}
	var d strings.Builder
	d.WriteString("Runs one command under `bash -c` in the workspace (in `cwd`, default the root), standard output and error together. ")
	if brief {
		d.WriteString("Each call stands alone and is not interactive. For files use the file tools; a command is not held by their change lock. ")
	} else {
		d.WriteString("Each call stands alone: a `cd` or an export means nothing to the next, and nothing is interactive. " +
			"For files use the file tools; a command is not held by their change lock, so it may write a file while a change is being made. ")
	}
	if f.Confined {
		d.WriteString("It is confined to the workspace, and `.git` is closed to it: git there reads the repository and cannot change it. " + f.GitWays + " ")
		d.WriteString("A server another command started is at 127.0.0.1 on its port, as on any machine. ")
	} else {
		d.WriteString("It is not confined: it can read and reach whatever this machine's user can. ")
	}
	switch {
	case !f.Confined && f.Network && len(f.Hosts) > 0:
		// the machine's own network, with a proxy in the environment that
		// a well-behaved tool uses and nothing holds it to
		fmt.Fprintf(&d, "The proxy in its environment reaches only %s; a tool that ignores the proxy is not held to that. ", names(f.Hosts, "hosts"))
	case !f.Confined:
		// nothing more to say of its network: it is the machine's
	case !f.Network:
		d.WriteString("It has no network. ")
	case len(f.Hosts) == 0:
		d.WriteString("It reaches no outside host. ")
	default:
		fmt.Fprintf(&d, "Outside, it reaches only %s, through a proxy a tool must honour. ", names(f.Hosts, "hosts"))
	}
	if len(f.Secrets) > 0 {
		fmt.Fprintf(&d, "Secrets are in %s; a value printed whole shows as its name in brackets, an encoded or split one does not. ", names(f.Secrets, "variables"))
	}
	fmt.Fprintf(&d, "The call answers when the command ends or after %d seconds; one still running goes on as a process: wait for it with process_wait, do not run it again. ", f.Bound)
	if f.Kill > 0 {
		fmt.Fprintf(&d, "A command is killed after %d seconds, or after `timeout` (at most %d). ", f.Kill, f.Ceiling)
	} else {
		fmt.Fprintf(&d, "It is not killed for running long unless you give `timeout` (at most %d seconds). ", f.Ceiling)
	}
	if f.Holds {
		d.WriteString("A recursive rm, destructive git or SQL, and a download piped into a shell need approval and are refused. ")
	}
	if f.Detach != "" {
		fmt.Fprintf(&d, "Start a server with `background`: %s. ", f.Detach)
	} else {
		d.WriteString("Start a server with `background`. ")
	}
	fmt.Fprintf(&d, "Output past %d MiB kills the process: send long output to a file. "+
		"The result is a header of facts, a line of `---`, then at most %d bytes of output (a head and a tail)", f.OutputMiB, contract.OutputBytes)
	if brief {
		d.WriteString(". ")
	} else {
		d.WriteString("; `exit` is the last command's of the line. ")
	}
	if f.Snapshots && brief {
		d.WriteString("The repository's files are snapshotted around the command: `changed_files` is what it changed, and restore_files puts it back.")
	} else if f.Snapshots {
		what := "not what git ignores"
		if f.Ignored {
			what = "ignored files too"
		}
		fmt.Fprintf(&d, "The repository's files (%s) are snapshotted before and after the command: `changed_files` is what it changed, "+
			"and restore_files with `snapshot` puts it back. A snapshot not taken within %s, or while the files keep changing, is given up, and the result says why and that what changed is unknown.", what, f.Guard)
	} else {
		d.WriteString("This workspace takes no snapshot: what a command changes is neither listed nor restorable, so `changed` says unknown.")
	}
	if f.CallEnv && brief {
		d.WriteString(" The host may set variables for this call alone; a value in output shows as [NAME].")
	} else if f.CallEnv {
		d.WriteString(" The host that runs you may set environment variables for this call alone: the command has them, and a value that appears in its output shows as [NAME], whose value you are not shown.")
	}
	switch {
	case !f.Network || !f.Confined:
	case brief:
		d.WriteString(" Hosts the proxy refused are in `refused_hosts`.")
	default:
		d.WriteString(" A host the proxy refused while the command ran is in `refused_hosts`, whatever its exit code.")
	}
	return d.String()
}

// detachClause says what becomes of a program a command detaches from
// itself (it leaves the command's process group, as a daemon does): it ends
// with the command under bubblewrap, by its PID namespace, and where the
// engine's look finds it, which on macOS is only when it is not one of the
// system's own programs.
func detachClause(e *engine.Engine) string {
	looks, _ := e.Looks()
	if strat, err := e.Strategy(); err == nil && strat.Name() == sandbox.Bubblewrap {
		looks = true
	}
	switch {
	case !looks:
		return ""
	case runtime.GOOS == "darwin":
		return "a program a command detaches from itself ends with it, unless it is one of the system's own"
	}
	return "a program a command detaches from itself ends with it"
}

func (s *server) shellTool() tool.Tool {
	def := contract.Shell()
	e := s.e
	facts := shellFacts{Hosts: e.Policy().Allow, Network: e.HasNetwork(), Secrets: e.ExposedSecrets(), Bound: seconds(s.cmd.bound),
		Kill: seconds(e.DefaultKill()), Ceiling: seconds(e.TimeoutCeiling()), Holds: e.Holds(), OutputMiB: e.OutputCeiling() >> 20,
		Snapshots: e.SnapshotsOn(), Ignored: e.SnapshotsIgnored(), Guard: e.SnapshotGuard()}
	if strat, err := e.Strategy(); err == nil && strat.Name() != "none" {
		facts.Confined, facts.GitWays = true, s.gitTools()
	}
	facts.Detach = detachClause(e)
	facts.CallEnv = s.callEnv
	def.Description = shellDescription(facts)

	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Command    string `json:"command"`
		Cwd        string `json:"cwd"`
		Timeout    int    `json:"timeout"`
		Background bool   `json:"background"`
		Watch      []struct {
			Name    string `json:"name"`
			Pattern string `json:"pattern"`
		} `json:"watch"`
	}) (*shellResult, error) {
		ceiling := seconds(e.TimeoutCeiling())
		if a.Timeout > ceiling {
			return nil, badArgument(def.Name, "timeout", fmt.Sprintf("a timeout of %d seconds is past the ceiling of %d", a.Timeout, ceiling),
				fmt.Sprintf("call shell with a timeout of at most %d, or with none and wait for the command with process_wait", ceiling))
		}
		c := engine.Command{Command: a.Command, Cwd: a.Cwd, KillAfter: time.Duration(a.Timeout) * time.Second}
		if a.Timeout == 0 {
			c.KillAfter = e.DefaultKill()
		}
		for _, w := range a.Watch {
			c.Watches = append(c.Watches, engine.WatchSpec{Name: w.Name, Pattern: w.Pattern})
		}
		wait := s.cmd.bound
		if a.Background {
			wait = contract.FirstOutputSeconds * time.Second
		} else {
			// a command a call waits on takes one of the places for those
			select {
			case s.cmd.held <- struct{}{}:
				defer func() { <-s.cmd.held }()
			default:
				return nil, s.tooMany(ctx, fmt.Sprintf("%d commands are being waited on already, the most at once here", contract.MaxCommands))
			}
		}
		call := tool.CallOf(ctx)
		env, err := s.callEnvOf(def.Name, call)
		if err != nil {
			return nil, err
		}
		row, repeated, err := e.Start(ctx, engine.Call{ID: call.ID, Env: env}, c)
		if fault.HasCode(err, engine.CodeTooMany) {
			return nil, s.tooMany(ctx, fmt.Sprintf("%d processes are running already, the most at once here", contract.MaxProcesses))
		}
		if err != nil {
			return nil, err
		}
		if repeated {
			call.Repeat() // the process the first call made answers; nothing ran twice
		}
		got, err := s.hold(ctx, def.Name+" "+row.ID, row.ID, engine.Condition{Until: engine.UntilExit}, wait)
		if err != nil {
			return nil, err
		}
		p := got.Process
		if !a.Background && p.State == engine.ProcessKilled && strings.HasPrefix(p.Reason, engine.KilledForOutput) {
			return nil, s.flooded(ctx, p)
		}
		if p.State == engine.ProcessKilled && strings.HasPrefix(p.Reason, engine.KilledForProcessLimit) {
			return nil, s.limited(p)
		}
		text, total, next, err := s.headAndTail(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		changed, err := s.changedBy(ctx, p)
		if err != nil {
			return nil, err
		}
		out := &shellResult{Process: p.ID, State: p.State, Exit: exitOf(p), Reason: p.Reason, commandChanges: changed,
			OutputBytes: total, ElapsedSeconds: s.elapsed(p), Cut: next != nil, NextOffset: next, Output: text, Detached: s.detachedOf(p.ID)}
		switch {
		case !p.Ended() && a.Background:
			out.Next = backgroundNext(p.ID, watchNames(c.Watches))
		case !p.Ended():
			out.Next = s.waitNext(p.ID)
		default:
			if out.Next = s.gitInShell(text); out.Next == "" {
				out.Next = s.portHeld(ctx, p.ID, a.Command, out.Exit, text)
			}
			// a host the proxy refused is said whether the command failed
			// or not: a build can swallow the failure
			if refused := s.refusedNext(changed); refused != "" {
				if out.Next != "" {
					out.Next += ". Also: "
				}
				out.Next += refused
			}
		}
		return out, nil
	})}
}

// flooded refuses a command that was killed for its output while its call
// waited on it, with the last of what it printed so that the reason is not
// a mystery.
func (s *server) flooded(ctx context.Context, p engine.Process) *tool.Refusal {
	last := ""
	if tail, err := s.e.Output(ctx, p.ID, -1, 400); err == nil {
		text := strings.ToValidUTF8(string(wholeRunes(tail.Bytes, true)), "")
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if !strings.HasSuffix(text, "\n") && len(lines) > 1 {
			lines = lines[:len(lines)-1] // the ceiling fell inside a line: the last whole one
		}
		last = cut(lines[len(lines)-1], 200)
	}
	return &tool.Refusal{Code: contract.CodeLimitOutput,
		Reason: fmt.Sprintf("the command printed more than %d bytes and was killed", s.e.OutputCeiling()),
		Now:    fmt.Sprintf("process %s is killed; its output up to the ceiling is kept, and its last line was %s", p.ID, strconv.Quote(last)),
		Next:   fmt.Sprintf("read the end of it with process_output {\"process\": %q}, then run the command with its output sent to a file or made quieter", p.ID),
		Retry:  tool.RetryNo}
}

// limited refuses a command that the workspace's limit on processes stopped
// (a fork loop, a build with no bound on its jobs): the command's own exit is
// not known, what it printed before is kept, and the way on is to run fewer
// processes at once.
func (s *server) limited(p engine.Process) *tool.Refusal {
	return &tool.Refusal{Code: contract.CodeLimitProcesses,
		Reason: "the command was stopped: " + engine.KilledForProcessLimit + ", so it could start no more processes",
		Now:    fmt.Sprintf("process %s is stopped and has no exit code of its own; what it printed before the limit is kept", p.ID),
		Next:   fmt.Sprintf("read it with process_output {\"process\": %q}, then run the command again with fewer processes at once, for example a build with its job count set low (make -j2) or a loop that waits for each process", p.ID),
		Retry:  tool.RetryNo}
}

// ---- process_list -------------------------------------------------------------------------------

type processEntry struct {
	Process        string         `json:"process"`
	Kind           string         `json:"kind"`
	Command        string         `json:"command"`
	State          string         `json:"state"`
	Exit           *int           `json:"exit,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Ports          []int          `json:"ports"`
	Started        string         `json:"started"`
	ElapsedSeconds int            `json:"elapsed_seconds"`
	Detached       *detachedFacts `json:"detached,omitempty"`
}

type processListResult struct {
	Processes []processEntry `json:"processes"`
	Total     int            `json:"total"`
	// Ended is how many processes have ended, listed or not.
	Ended      int    `json:"ended"`
	Cut        bool   `json:"cut"`
	NextCursor string `json:"next_cursor,omitempty"`
}

func (s *server) processListTool() tool.Tool {
	def := contract.ProcessList()
	def.Description = fmt.Sprintf("Lists the workspace's running processes, the newest first: each with its id, its command, the ports it listens on, when it started and how long it has run (`elapsed_seconds`). "+
		"Use it to find a server you started, or what is running before you start more: at most %d processes run at once. "+
		"The processes that have ended are left out, and `ended` says how many there are: pass `ended` true to list them too, each with its state "+
		"(`exited`, `killed`, or `lost` for one found gone when the workspace's engine started), its exit code and how long it ran. "+
		"The list is every caller's: this server cannot tell its callers apart, so it does not say whose a process is. Yours are the ids your own calls returned. "+
		"At most %d to a page; when `cut` is true, call again with `cursor` set to `next_cursor`.", contract.MaxProcesses, contract.ProcessPage)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
		Ended  bool   `json:"ended"`
	}) (*processListResult, error) {
		from, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		all, err := s.e.ProcessRows(ctx)
		if err != nil {
			return nil, err
		}
		// what is alive, unless the ended are asked for: by the end of a
		// day a workspace's processes are mostly the dead
		ended := 0
		rows := all[:0:0]
		for _, p := range all {
			if p.Ended() {
				ended++
				if !a.Ended {
					continue
				}
			}
			rows = append(rows, p)
		}
		limit := a.Limit
		if limit <= 0 || limit > contract.ProcessPage {
			limit = contract.ProcessPage
		}
		out := &processListResult{Processes: []processEntry{}, Total: len(rows), Ended: ended}
		// one look for every running process, when the list is asked for
		running := s.e.RunningDetached()
		for i := len(rows) - 1 - from; i >= 0 && len(out.Processes) < limit; i-- {
			p := rows[i]
			ports := p.Ports
			if ports == nil {
				ports = []int{}
			}
			out.Processes = append(out.Processes, processEntry{Process: p.ID, Kind: contract.KindUser, Command: cut(oneLine(p.Command), contract.CommandChars),
				State: p.State, Exit: exitOf(p), Reason: p.Reason, Ports: ports, Started: p.StartedAt.UTC().Format(time.RFC3339), ElapsedSeconds: s.elapsed(p),
				Detached: detachedFrom(s.e.EndedDetached(p.ID), running[p.ID])})
		}
		if next := from + len(out.Processes); next < len(rows) {
			out.Cut, out.NextCursor = true, s.cursor(next)
		}
		return out, nil
	})}
}

// ---- process_output -----------------------------------------------------------------------------

type processOutputResult struct {
	Process      string `json:"process"`
	State        string `json:"state"`
	Exit         *int   `json:"exit,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Offset       int64  `json:"offset"`
	Output       string `json:"output"`
	NextOffset   int64  `json:"next_offset"`
	TotalBytes   int64  `json:"total_bytes"`
	DroppedBytes int64  `json:"dropped_bytes"`
	Cut          bool   `json:"cut"`
}

// page reads a part of a process's output as text: from offset (negative:
// the last limit bytes), whole runes only, with where the next part begins.
func (s *server) page(ctx context.Context, id string, offset int64, limit int) (text string, at, next, total int64, err error) {
	read, err := s.e.Output(ctx, id, offset, limit)
	if err != nil {
		return "", 0, 0, 0, err
	}
	b := read.Bytes
	at = read.Offset
	whole := wholeRunes(b, true) // a read that begins inside a rune begins after it
	at += int64(len(b) - len(whole))
	b = whole
	if at+int64(len(b)) < read.Total {
		b = wholeRunes(b, false) // and one cut inside a rune ends before it
	}
	return string(bytes.ToValidUTF8(b, nil)), at, at + int64(len(b)), read.Total, nil
}

func (s *server) processOutputTool() tool.Tool {
	def := contract.ProcessOutput()
	def.Description = fmt.Sprintf("Reads what a process printed, standard output and error together, running or ended. Without `offset` it returns the last %d bytes; "+
		"with `offset` it reads from that byte, at most %d bytes a call. `next_offset` is where the next read begins and `cut` says more follows it; `total_bytes` is how much there is. "+
		"Use it to read the part shell left out of a long output, or to follow a running process (process_wait does that without polling). "+
		"`dropped_bytes` is always 0 here: this workspace kills a process whose output passes %d MiB and drops nothing.",
		contract.OutputBytes, contract.OutputBytes, s.e.OutputCeiling()>>20)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Process string `json:"process"`
		Offset  *int64 `json:"offset"`
		Limit   int    `json:"limit"`
	}) (*processOutputResult, error) {
		limit := a.Limit
		if limit <= 0 || limit > contract.OutputBytes {
			limit = contract.OutputBytes
		}
		offset := int64(-1)
		if a.Offset != nil {
			offset = *a.Offset
		}
		text, at, next, total, err := s.page(ctx, a.Process, offset, limit)
		if err != nil {
			return nil, err
		}
		rows, err := s.e.Await(ctx, a.Process, engine.Condition{Until: engine.UntilExit})
		if err != nil {
			return nil, err
		}
		p := rows.Process
		return &processOutputResult{Process: p.ID, State: p.State, Exit: exitOf(p), Reason: p.Reason, Offset: at, Output: text, NextOffset: next,
			TotalBytes: total, Cut: next < total}, nil
	})}
}

// ---- process_wait -------------------------------------------------------------------------------

type processWaitResult struct {
	Process  string         `json:"process"`
	State    string         `json:"state"`
	Exit     *int           `json:"exit,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Detached *detachedFacts `json:"detached,omitempty"`
	*commandChanges
	Met            bool   `json:"met"`
	TimedOut       bool   `json:"timed_out"`
	Port           int    `json:"port,omitempty"`
	Ports          []int  `json:"ports,omitempty"`
	Line           string `json:"line,omitempty"`
	LineOffset     *int64 `json:"line_offset,omitempty"`
	ElapsedSeconds int    `json:"elapsed_seconds"`
	Output         string `json:"output"`
	NextOffset     int64  `json:"next_offset"`
	TotalBytes     int64  `json:"total_bytes"`
	Cut            bool   `json:"cut"`
	Next           string `json:"next,omitempty"`
}

func (s *server) processWaitTool() tool.Tool {
	def := contract.ProcessWait()
	def.Description = fmt.Sprintf("Waits, up to %d seconds, for something to be true of a process, without polling: `until` is `exit`; `listening` (answers the port); "+
		"`watch` with the `name` of a watch the command was started with (answers the first line that matched, as `line`, which begins at byte `line_offset` of the output); or `output` with a `pattern`, for a line nobody declared a watch for. "+
		"The result says `met`, the process's state, and what it printed: pass `next_offset` as `offset` to the next call for only what was printed since. When the time passes first, `timed_out` is true and `next` is the call that goes on waiting: that is a result, not a failure, and the process runs on. "+
		"`met` false with `timed_out` false means the process ended before what you waited for. Once the process has ended the result also says what it changed, as shell's does. "+
		"`state` and `exit` are the process as it is when the call answers: a command whose last line a watch matched may still be running, and a wait until `exit` gives its code. "+
		"`elapsed_seconds` is how long the process has run, not how long this call waited.", seconds(s.cmd.bound))
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Process string `json:"process"`
		Until   string `json:"until"`
		Name    string `json:"name"`
		Pattern string `json:"pattern"`
		Offset  *int64 `json:"offset"`
	}) (*processWaitResult, error) {
		c := engine.Condition{}
		switch a.Until {
		case contract.UntilExit:
			c.Until = engine.UntilExit
		case contract.UntilListening:
			c.Until = engine.UntilListen
		case contract.UntilWatch:
			if a.Name == "" {
				return nil, badArgument(def.Name, "name", "waiting until `watch` needs the watch's name", "call process_wait with `name` set to a watch the command was started with, or wait until `output` with a `pattern`")
			}
			c.Until, c.Name = engine.UntilOutput, a.Name
		case contract.UntilOutput:
			if a.Pattern == "" {
				return nil, badArgument(def.Name, "pattern", "waiting until `output` needs a pattern", "call process_wait with `pattern` set to a regular expression a line must match")
			}
			c.Until, c.Pattern = engine.UntilOutput, a.Pattern
			if a.Offset != nil {
				c.Offset = *a.Offset
			}
		}
		waited := def.Name + " " + a.Process + " " + a.Until
		if what := a.Name + a.Pattern; what != "" {
			waited += " " + what
		}
		got, err := s.hold(ctx, waited, a.Process, c, s.cmd.bound)
		if err != nil {
			return nil, err
		}
		p := got.Process
		out := &processWaitResult{Process: p.ID, State: p.State, Exit: exitOf(p), Reason: p.Reason, Met: got.Met, TimedOut: got.timedOut, ElapsedSeconds: s.elapsed(p),
			Detached: s.detachedOf(p.ID)}
		if got.Met {
			switch a.Until {
			case contract.UntilListening:
				out.Port, out.Ports = got.Port, p.Ports
			case contract.UntilWatch, contract.UntilOutput:
				at := got.Offset
				out.Line, out.LineOffset = cut(got.Line, 2000), &at
			}
		}
		offset := int64(-1)
		if a.Offset != nil {
			offset = *a.Offset
		}
		text, _, next, total, err := s.page(ctx, p.ID, offset, contract.OutputBytes)
		if err != nil {
			return nil, err
		}
		out.Output, out.NextOffset, out.TotalBytes, out.Cut = text, next, total, next < total
		if p.Ended() {
			// what the command changed, for a caller whose shell call
			// answered before it ended
			changed, err := s.changedBy(ctx, p)
			if err != nil {
				return nil, err
			}
			out.commandChanges = &changed
			out.Next = s.refusedNext(changed)
		}
		if got.timedOut {
			again := map[string]any{"process": p.ID, "until": a.Until, "offset": next}
			if a.Name != "" {
				again["name"] = a.Name
			}
			if a.Pattern != "" {
				again["pattern"] = a.Pattern
			}
			out.Next = "it is still running: call process_wait " + compact(again) + " to go on waiting, or process_kill to end it"
		}
		return out, nil
	})}
}

// ---- process_kill -------------------------------------------------------------------------------

type processResult struct {
	Process        string         `json:"process"`
	State          string         `json:"state"`
	Exit           *int           `json:"exit,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	ElapsedSeconds int            `json:"elapsed_seconds"`
	OutputBytes    int64          `json:"output_bytes"`
	Detached       *detachedFacts `json:"detached,omitempty"`
}

func (s *server) processKillTool() tool.Tool {
	def := contract.ProcessKill()
	def.Description = "Ends a process and everything it started (its whole process group), and answers its state. Use it for a server you no longer need, " +
		"a command that hangs, or to make room when shell is refused for too many processes. What it printed is kept: read it with process_output. " +
		"Killing a process that has already ended changes nothing and answers the state it ended in."
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Process string `json:"process"`
	}) (*processResult, error) {
		call := tool.CallOf(ctx)
		if call.ID != "" {
			if was, ok := s.cmd.recall(def.Name, call.ID).(*processResult); ok {
				call.Repeat()
				return was, nil
			}
		}
		p, err := s.e.Kill(ctx, a.Process)
		if err != nil {
			return nil, err
		}
		out := &processResult{Process: p.ID, State: p.State, Exit: exitOf(p), Reason: p.Reason, ElapsedSeconds: s.elapsed(p), Detached: s.detachedOf(p.ID)}
		if read, err := s.e.Output(ctx, p.ID, 0, 0); err == nil {
			out.OutputBytes = read.Total
		}
		if call.ID != "" {
			s.cmd.remember(def.Name, call.ID, out)
		}
		return out, nil
	})}
}
