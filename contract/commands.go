package contract

import (
	"fmt"

	"github.com/loaapp/workspace/tool"
)

// The bounds of commands and processes (§6.4).
const (
	OutputBytes      = 30_000
	MaxCommands      = 4
	MaxProcesses     = 8
	Watches          = 4
	WatchPattern     = 256
	CommandChars     = 200
	ProcessPage      = 50
	TimeoutCeiling   = 600
	DefaultKill      = 120
	CallBoundSeconds = 90
	// FirstOutputSeconds is how long a background command's call waits for
	// what it prints first.
	FirstOutputSeconds = 1
	// ProgressSeconds is how often a call that waits says so to a caller
	// that asked for progress (§3.9).
	ProgressSeconds = 10
	// CallMemory is how many ids of calls that make neither a process nor a
	// receipt a server remembers the answers of (§3.7).
	CallMemory = 1024
)

// The tools of §6.4.
const (
	ToolProcessList   = "process_list"
	ToolProcessOutput = "process_output"
	ToolProcessWait   = "process_wait"
	ToolProcessKill   = "process_kill"
)

// The states of a process, and what a wait waits until.
const (
	StateRunning = "running"
	StateExited  = "exited"
	StateKilled  = "killed"
	StateLost    = "lost"

	UntilExit      = "exit"
	UntilListening = "listening"
	UntilWatch     = "watch"
	UntilOutput    = "output"

	KindUser    = "user"
	KindService = "service"
)

// ChangedUnknown is what `changed` says where the workspace cannot say what
// a command changed: it takes no snapshot, or the repository is past the
// guard (§6.4, §6.6).
const ChangedUnknown = "unknown (stat a file before you edit it)"

// processFacts are the fields every result about one process has.
func processFacts(p props) props {
	p["process"] = str("The process's id.")
	p["state"] = enum("What the process is doing: running; exited, by itself; killed; or lost, found gone when the workspace's engine started.", StateRunning, StateExited, StateKilled, StateLost)
	p["exit"] = integer("Its exit code, once it has exited or been killed.", -1)
	p["reason"] = str("Why it was killed or lost.")
	return p
}

// MaxDetachedNames is the most names a result's `detached` gives.
const MaxDetachedNames = 8

// detached adds the programs a process detached from itself to a process's
// facts (§6.4): said only where there are any.
func detached(p props) props {
	p["detached"] = described("Programs it started that detached themselves from it, as a daemon does. They end with it: start a program meant to keep running with shell's `background`. "+
		"On macOS a detached program that is one of the system's own is not seen.", object(props{
		"running": integer("How many run beside it now; killing it ends them.", 0),
		"ended":   integer("How many its end ended.", 0),
		"names":   array(fmt.Sprintf("Their programs' names, at most %d.", MaxDetachedNames), str("A name.")),
		"note":    str("When its end ended some: which, why, and the call that keeps one running."),
	}, "names"))
	return p
}

// Shell is the definition of `shell` (§6.4).
func Shell() tool.Def {
	watch := array(fmt.Sprintf("At most %d: the first line of output that matches each is noted, and process_wait waits on one by its name. A program that buffers its output prints nothing a watch can match until it flushes: run it unbuffered (python3 -u).", Watches), object(props{
		"name":    str("The watch's name: letters, digits, `.`, `_`, `:` and `-`."),
		"pattern": str(fmt.Sprintf("A regular expression (RE2) a line must match, at most %d characters.", WatchPattern)),
	}, "name", "pattern"))
	watch["maxItems"] = Watches
	return tool.Def{
		Name:     ToolShell,
		TakesEnv: true,
		Input: object(props{
			"command":    str("One command line, as `bash -c` takes it."),
			"cwd":        str("Where it runs, relative to the workspace's root. Default the root."),
			"timeout":    integer("Seconds after which the command is killed; the description says the most, and any default.", 1),
			"background": boolean("Answer at once with the process's id and what it printed first, and let it run. For a server, or anything that does not end."),
			"watch":      watch,
		}, "command"),
		Output: object(changedFiles(detached(processFacts(props{
			"output_bytes":    integer("How many bytes the command has printed.", 0),
			"elapsed_seconds": integer("How long it ran, or has run so far.", 0),
			"cut":             boolean("True when the middle of the output was left out of `output`."),
			"next_offset":     integer("Where the part left out begins: read it with process_output from this offset.", 0),
			"next":            str("What to call next, where the result has something to say: for a command still running, the call that waits for it; for a git command that could not change the repository, the tool that does; for a port in use, the process that holds it; for hosts the proxy refused, what to do about them."),
			"output":          str(fmt.Sprintf("Standard output and error as they came, at most %d bytes: all of it, or its head and its tail with a line between saying how much was left out.", OutputBytes)),
		}))), "process", "state", "changed", "output_bytes", "elapsed_seconds", "cut", "output"),
		Text:  TextForm(ToolShell),
		Hints: tool.Hints{Destructive: true, OpenWorld: true},
	}
}

// ProcessList is the definition of `process_list` (§6.4).
func ProcessList() tool.Def {
	one := object(detached(processFacts(props{
		"kind":            enum("`user` for a process a caller started; `service` for one the workspace runs itself, which process_kill does not kill.", KindUser, KindService),
		"command":         str(fmt.Sprintf("Its command line, at most %d characters.", CommandChars)),
		"ports":           array("Every port it listens on.", integer("A port.", 1)),
		"started":         str("When it started, RFC 3339."),
		"elapsed_seconds": integer("How long it ran, or has run so far.", 0),
	})), "process", "kind", "command", "state", "ports", "started", "elapsed_seconds")
	return tool.Def{
		Name: ToolProcessList,
		Input: object(paged(props{
			"ended": boolean("List the processes that have ended too. Default false: only what is running."),
		}, ProcessPage, ProcessPage)),
		Output: object(pagedResult(props{
			"processes": array("The processes, the newest first: the running ones, and the ended ones where they were asked for.", one),
			"total":     integer("How many processes are listed in all, over every page.", 0),
			"ended":     integer("How many processes have ended, whether they are listed or not.", 0),
		}), "processes", "total", "ended", "cut"),
		Hints: readOnly,
	}
}

// ProcessOutput is the definition of `process_output` (§6.4).
func ProcessOutput() tool.Def {
	return tool.Def{
		Name: ToolProcessOutput,
		Input: object(props{
			"process": str("The process's id."),
			"offset":  integer(fmt.Sprintf("The byte to read from. Default: the last %d bytes.", OutputBytes), 0),
			"limit":   integer(fmt.Sprintf("The most bytes to return. Default and ceiling %d.", OutputBytes), 1),
		}, "process"),
		Output: object(processFacts(props{
			"offset":        integer("The byte `output` begins at.", 0),
			"output":        str("The output from `offset`."),
			"next_offset":   integer("The byte after `output`: where the next read begins.", 0),
			"total_bytes":   integer("How many bytes the process has printed that are kept.", 0),
			"dropped_bytes": integer("How many bytes from the start are no longer kept.", 0),
			"cut":           boolean("True when output follows `next_offset`."),
		}), "process", "state", "offset", "output", "next_offset", "total_bytes", "dropped_bytes", "cut"),
		Hints: readOnly,
	}
}

// ProcessWait is the definition of `process_wait` (§6.4).
func ProcessWait() tool.Def {
	return tool.Def{
		Name: ToolProcessWait,
		Input: object(props{
			"process": str("The process's id."),
			"until":   enum("What to wait for: `exit`; `listening`, a port; `watch`, the line its watch `name` matched; `output`, a line matching `pattern`.", UntilExit, UntilListening, UntilWatch, UntilOutput),
			"name":    str("With `watch`: the watch's name."),
			"pattern": str("With `output`: a regular expression (RE2) a line must match."),
			"offset":  integer("The `next_offset` of your last result for this process. `output` is then only what was printed since, and a pattern is looked for from there.", 0),
		}, "process", "until"),
		Output: object(changedFiles(detached(processFacts(props{
			"met":             boolean("True when what was waited for holds. False with `timed_out` false means it can no longer hold: the process ended first."),
			"timed_out":       boolean("True when the call's bound passed first. The process runs on; `next` is the call that goes on waiting."),
			"port":            integer("With `listening`: the first port it listens on.", 1),
			"ports":           array("With `listening`: every port it listens on.", integer("A port.", 1)),
			"line":            str("With `watch` and `output`: the line that matched."),
			"line_offset":     integer("Where that line begins in the output.", 0),
			"elapsed_seconds": integer("How long the process ran, or has run so far.", 0),
			"output":          str(fmt.Sprintf("What the process printed since `offset`, at most %d bytes; without `offset`, the last of its output.", OutputBytes)),
			"next_offset":     integer("The byte after `output`: pass it as `offset` to the next wait or to process_output.", 0),
			"total_bytes":     integer("How many bytes the process has printed that are kept.", 0),
			"cut":             boolean("True when output follows `next_offset`."),
			"next":            str("When the bound passed first: the call that goes on waiting. When the process has ended and hosts were refused: what to do about them."),
		}))), "process", "state", "met", "timed_out", "elapsed_seconds", "output", "next_offset", "total_bytes", "cut"),
		Hints: readOnly,
	}
}

// ProcessKill is the definition of `process_kill` (§6.4).
func ProcessKill() tool.Def {
	return tool.Def{
		Name: ToolProcessKill,
		Input: object(props{
			"process": str("The process's id."),
		}, "process"),
		Output: object(detached(processFacts(props{
			"elapsed_seconds": integer("How long it ran.", 0),
			"output_bytes":    integer("How many bytes of its output are kept, for process_output.", 0),
		})), "process", "state", "elapsed_seconds", "output_bytes"),
		Hints: tool.Hints{Destructive: true, Idempotent: true},
	}
}
