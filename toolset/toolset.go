// Package toolset is the tools of workspace/1 over one engine: each a
// definition from package contract, a description computed from this
// workspace's configuration, and a handler that calls the engine's typed
// operations and answers the contract's result or a refusal with what is
// true now and the call that works next (docs/workspace-1.md,
// docs/tool-layer-plan.md).
//
// New answers a tool.Registry. A daemon mounts the MCP binding over it; an
// embedder in process calls it directly and meets the same checks. The list
// and the descriptions are computed once and do not change for the engine's
// life.
//
// It is being built tool by tool. What it lists today is what New's result
// says, and `workspace` reports the same list to a caller.
package toolset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/tool"
)

// Config is what the tools are built over.
type Config struct {
	// Engine is the workspace's engine. The tools are its only callers'
	// way in, and the list is fixed for its life.
	Engine *engine.Engine
	// Tools are added beside the contract's: an embedder's own. Their names
	// may not be one of the contract's, and they keep its rules.
	Tools []tool.Tool
	// CallBound is how long a call that waits (shell, process_wait) may
	// take before it answers; a command still running then runs on as a
	// process. Zero: 120 seconds, for a transport that keeps a silent
	// response alive; 25 seconds suits one that cannot
	// (docs/workspace-1.md §3.9).
	CallBound time.Duration
	// Timer is the timer a held call waits on, with a name that says which
	// call armed it and for what ("shell p3 bound", "process_wait p3 exit
	// progress"). Nil: the engine's own timer. A test hands one in and fires
	// a timer by its name, so that two timers of one length are never
	// taken for each other.
	Timer func(name string, d time.Duration) <-chan time.Time
	// NoApprover says nobody can approve a command the engine holds: a
	// refusal for approval then says so, and names another way, and never
	// tells a caller to ask a person who is not there.
	NoApprover bool
	// CallEnv says this workspace takes environment values the caller
	// supplies for one call, in the call's `_meta` (docs/workspace-1.md
	// §3.7, §6.4), for shell. Off, the key is refused, saying so.
	CallEnv bool
	// Revert names one of Tools that reverts a change by its receipt, as
	// the hosted sandbox service's undo does; "" where none does. The changing tools'
	// descriptions then say that it reverts a receipt, and a change that
	// could not be put back names it, with the change's receipt, as the way
	// back in place of restore_files. The contract's tools revert nothing
	// (docs/workspace-1.md §6.3).
	Revert string
}

// MaxToolName is the most characters of an added tool's name that a
// description of the contract's tools says (Config.Revert): it is held to
// it when the tools are made, so that no description is past its bound.
const MaxToolName = 64

// server is the tools' shared state: the engine, and what was computed
// from its configuration when the tools were made.
type server struct {
	e     *engine.Engine
	root  string
	names []string
	// changes is what write, edit and patch share, cmd what the command
	// tools do.
	changes changes
	cmd     *commands
	// noApprover says nobody can approve a held command here.
	noApprover bool
	// callEnv says shell takes environment values with a call (Config.CallEnv).
	callEnv bool
	// timer is the timer a held call waits on, by name.
	timer func(name string, d time.Duration) <-chan time.Time
	// programs are the programs of contract.Programs found on a command's
	// path when the tools were made.
	programs []string
	// revert is the added tool that reverts a receipt, "" for none.
	revert string
	// checks says a change may carry a check here: where shell is listed,
	// since a check is a command as shell runs one (check.go).
	checks bool
	// looked, when set, is told that a write or a change has made its look at
	// its files and is about to hand its change to the engine: for a test
	// that makes another change in between.
	looked func(name string)
}

// found are the names of contract.Programs that are programs on path, the
// PATH a command is given: looked for once, when the tools are made. It is
// what is there at the start and no promise of what a program is.
func found(path string) []string {
	out := []string{}
	for _, name := range contract.Programs() {
		for _, dir := range filepath.SplitList(path) {
			if dir == "" || !filepath.IsAbs(dir) {
				continue
			}
			if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// lists says the server lists a tool of that name.
func (s *server) lists(name string) bool { return slices.Contains(s.names, name) }

// oneOf names the first of the tools that this server lists, for a refusal's
// next step; the last one when it lists none of them.
func (s *server) oneOf(names ...string) string {
	for _, n := range names {
		if s.lists(n) {
			return n
		}
	}
	return names[len(names)-1]
}

// New makes the tools of the workspace cfg.Engine is of.
func New(cfg Config) (*tool.Registry, error) {
	reg, _, err := build(cfg)
	return reg, err
}

// build is New, with the server the tools share, for a test that looks
// inside it.
func build(cfg Config) (*tool.Registry, *server, error) {
	if cfg.Engine == nil {
		return nil, nil, errors.New("toolset: no engine")
	}
	if len(cfg.Engine.Policy().Check) > 0 {
		// the engine's configured check runs on a copy beside the file, which
		// is not the contract's check (§6.3); the tools neither run it nor
		// pass it by in silence
		return nil, nil, fmt.Errorf("toolset: the workspace's policy sets `check` (for %s), a command the engine runs on a copy of an edited file. The tools of workspace/1 do not run it, "+
			"and will not start over a policy that asks for it: remove `check` from the policy, and run the command with shell after a change",
			strings.Join(slices.Sorted(maps.Keys(cfg.Engine.Policy().Check)), ", "))
	}
	s := &server{e: cfg.Engine, root: cfg.Engine.Root(), cmd: newCommands(cfg.CallBound), noApprover: cfg.NoApprover, callEnv: cfg.CallEnv, timer: cfg.Timer,
		programs: found(cfg.Engine.CommandPath()), revert: cfg.Revert}
	if utf8.RuneCountInString(cfg.Revert) > MaxToolName {
		// the changing tools' descriptions say it, and every description has
		// a bound
		return nil, nil, fmt.Errorf("toolset: the tool that reverts a receipt is named in %d characters, and a name the descriptions say is at most %d", utf8.RuneCountInString(cfg.Revert), MaxToolName)
	}
	if cfg.Revert != "" && !slices.ContainsFunc(cfg.Tools, func(t tool.Tool) bool { return t.Def.Name == cfg.Revert }) {
		return nil, nil, fmt.Errorf("toolset: the configuration names %q as the tool that reverts a receipt, and no tool of that name is added", cfg.Revert)
	}
	if s.timer == nil {
		s.timer = func(_ string, d time.Duration) <-chan time.Time { return cfg.Engine.After(d) }
	}
	// the names first: a description says what the other tools make possible
	s.names = []string{contract.ToolWorkspace, contract.ToolStat, contract.ToolRead, contract.ToolList, contract.ToolGlob, contract.ToolGrep, contract.ToolOutline,
		contract.ToolWrite, contract.ToolEdit, contract.ToolPatch, contract.ToolChange}
	// a tool that cannot work is not listed: commands are, where a
	// confinement is available or the owner chose none (§6.4)
	_, noStrategy := cfg.Engine.Strategy()
	if noStrategy == nil {
		s.names = append(s.names, contract.ToolShell, contract.ToolProcessList, contract.ToolProcessOutput, contract.ToolProcessWait, contract.ToolProcessKill)
		s.checks = true
	}
	// the git tools, where git is installed (§6.5)
	git := cfg.Engine.Git() != nil
	if git {
		s.names = append(s.names, contract.ToolGitStatus, contract.ToolGitDiff, contract.ToolGitLog, contract.ToolGitCommit, contract.ToolGitReset)
	}
	// the gated git tools, where the workspace was given a remote, and for
	// a push a credential and leave to push (§6.5)
	fetch, push := git && cfg.Engine.RemoteURL() != "", git && cfg.Engine.MayPush()
	if fetch {
		s.names = append(s.names, contract.ToolGitFetch)
	}
	if push {
		s.names = append(s.names, contract.ToolGitPush, contract.ToolGitPushPlan)
	}
	// the snapshot tools, where snapshots are on (§6.6)
	snapshots := cfg.Engine.SnapshotsOn()
	if snapshots {
		s.names = append(s.names, contract.ToolFileSnapshots, contract.ToolRestoreFiles)
	}
	tools := []tool.Tool{s.workspaceTool(), s.statTool(), s.readTool(), s.listTool(), s.globTool(), s.grepTool(), s.outlineTool(), s.writeTool(), s.editTool(), s.patchTool(), s.changeTool()}
	if noStrategy == nil {
		tools = append(tools, s.shellTool(), s.processListTool(), s.processOutputTool(), s.processWaitTool(), s.processKillTool())
	}
	if git {
		tools = append(tools, s.gitStatusTool(), s.gitDiffTool(), s.gitLogTool(), s.gitCommitTool(), s.gitResetTool())
	}
	if fetch {
		tools = append(tools, s.gitFetchTool())
	}
	if push {
		tools = append(tools, s.gitPushTool(), s.gitPushPlanTool())
	}
	if snapshots {
		tools = append(tools, s.fileSnapshotsTool(), s.restoreFilesTool())
	}
	for i, t := range tools {
		if t.Def.Name != s.names[i] {
			return nil, nil, fmt.Errorf("toolset: the tool %q is named %q in the list", t.Def.Name, s.names[i])
		}
	}
	for _, t := range cfg.Tools {
		if slices.Contains(s.names, t.Def.Name) {
			return nil, nil, fmt.Errorf("toolset: an added tool is named %q, which is a tool of the contract", t.Def.Name)
		}
		s.names = append(s.names, t.Def.Name)
		tools = append(tools, t)
	}
	slices.Sort(s.names)
	reg := tool.NewRegistry()
	for _, t := range tools {
		if err := reg.Add(t); err != nil {
			return nil, nil, err
		}
	}
	return reg, s, nil
}

// handle wraps a typed handler: the arguments decoded, and an engine's
// error said as a refusal.
func handle[A, R any](s *server, name string, fn func(ctx context.Context, a A) (R, error)) tool.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var a A
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		r, err := fn(ctx, a)
		if err != nil {
			return nil, s.refuse(ctx, name, err)
		}
		return r, nil
	}
}

// ---- workspace ----------------------------------------------------------------------------------

type repository struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Remote string `json:"remote"`
	Push   bool   `json:"push"`
	// CommandsWrite says a command can change the repository's metadata.
	CommandsWrite bool `json:"commands_write"`
	// PastGuard is said where the workspace takes snapshots.
	PastGuard *bool `json:"past_guard,omitempty"`
}

type secret struct {
	Name     string `json:"name"`
	How      string `json:"how"`
	Variable string `json:"variable,omitempty"`
	// Operations are, for a git secret, the tools listed that use it. No
	// server of this repository reports a gated secret, with its hosts: the
	// engine attaches nothing to a request.
	Operations []string `json:"operations,omitempty"`
}

type confinement struct {
	Strategy string   `json:"strategy"`
	Reason   string   `json:"reason,omitempty"`
	Network  bool     `json:"network"`
	Outside  string   `json:"outside"`
	Hosts    []string `json:"hosts"`
	// Refused are the hosts refused since the server started, said by a
	// server that lists shell.
	Refused []refusedCount `json:"refused,omitempty"`
}

type refusedCount struct {
	Host  string `json:"host"`
	Port  int    `json:"port"`
	Count int    `json:"count"`
}

type limits struct {
	TextBytes        int   `json:"text_bytes"`
	ReadLines        int   `json:"read_lines"`
	ReadBytes        int   `json:"read_bytes"`
	LineChars        int   `json:"line_chars"`
	CallBoundSeconds int   `json:"call_bound_seconds,omitempty"`
	Commands         int   `json:"commands,omitempty"`
	Processes        int   `json:"processes,omitempty"`
	OutputBytes      int64 `json:"output_bytes,omitempty"`
	TimeoutSeconds   int   `json:"timeout_seconds,omitempty"`
}

type restored struct {
	From        string   `json:"from"`
	At          string   `json:"at"`
	SavedAt     string   `json:"saved_at"`
	NotRestored []string `json:"not_restored"`
}

type workspaceResult struct {
	Contract      string       `json:"contract"`
	Root          string       `json:"root"`
	Repositories  []repository `json:"repositories"`
	Secrets       []secret     `json:"secrets"`
	Confinement   confinement  `json:"confinement"`
	Programs      []string     `json:"programs"`
	FileSnapshots struct {
		On           bool     `json:"on"`
		GuardSeconds *float64 `json:"guard_seconds,omitempty"`
		Ignored      *bool    `json:"ignored,omitempty"`
		Kept         int      `json:"kept,omitempty"`
	} `json:"file_snapshots"`
	// Restored is said where the tree was built again from a saved branch.
	Restored *restored `json:"restored,omitempty"`
	Receipts bool      `json:"receipts"`
	Checks   bool      `json:"checks"`
	// DropsOutput is said by a server that lists shell: this one kills a
	// process at the output ceiling and drops nothing (§10a).
	DropsOutput *bool `json:"drops_output,omitempty"`
	// Now is the time, UTC: a model has no clock of its own.
	Now    string   `json:"now"`
	Tools  []string `json:"tools"`
	Limits limits   `json:"limits"`
}

func (s *server) workspaceTool() tool.Tool {
	def := contract.Workspace()
	def.Description = s.workspaceDescription()
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, _ struct{}) (*workspaceResult, error) {
		// every engine keeps a receipt of each change (engine.Receipts); a
		// change may carry a check where commands are run
		out := &workspaceResult{Contract: contract.Name, Root: s.root, Repositories: []repository{}, Secrets: []secret{}, Tools: s.names, Programs: s.programs, Now: s.e.Clock().Now().UTC().Format(time.RFC3339),
			Receipts: true, Checks: s.checks,
			Limits: limits{TextBytes: contract.TextBytes, ReadLines: files.MaxReadLines, ReadBytes: files.MaxReadBytes, LineChars: files.MaxLineChars}}
		if r := s.e.Restored(); r != nil {
			out.Restored = &restored{From: r.From, At: r.At, SavedAt: r.SavedAt.UTC().Format(time.RFC3339), NotRestored: engine.SaveNeverTravels()}
		}
		if s.e.SnapshotsOn() {
			guard, ignored := s.e.SnapshotGuard().Seconds(), s.e.SnapshotsIgnored()
			out.FileSnapshots.On, out.FileSnapshots.GuardSeconds, out.FileSnapshots.Ignored, out.FileSnapshots.Kept = true, &guard, &ignored, s.e.SnapshotsKept()
		}
		if s.lists(contract.ToolShell) {
			no := false
			out.DropsOutput = &no
			out.Limits.CallBoundSeconds, out.Limits.Commands, out.Limits.Processes = seconds(s.cmd.bound), contract.MaxCommands, contract.MaxProcesses
			out.Limits.OutputBytes, out.Limits.TimeoutSeconds = s.e.OutputCeiling(), seconds(s.e.TimeoutCeiling())
		}
		for _, name := range s.e.ExposedSecrets() {
			out.Secrets = append(out.Secrets, secret{Name: name, How: contract.WayExposed, Variable: name})
		}
		if g := s.gitSecret(); g != nil {
			out.Secrets = append(out.Secrets, *g)
		}
		pol := s.e.Policy()
		out.Confinement = confinement{Network: s.e.HasNetwork(), Outside: contract.OutsideNone, Hosts: []string{}}
		if out.Confinement.Network {
			out.Confinement.Hosts = append(out.Confinement.Hosts, pol.Allow...)
		}
		if len(out.Confinement.Hosts) > 0 {
			out.Confinement.Outside = contract.OutsideHosts
		}
		for _, r := range s.e.RefusedHosts(contract.RefusedCounted) {
			out.Confinement.Refused = append(out.Confinement.Refused, refusedCount{Host: r.Host, Port: r.Port, Count: r.Count})
		}
		if strat, err := s.e.Strategy(); err != nil {
			out.Confinement.Reason = oneLine(err.Error())
		} else {
			out.Confinement.Strategy = strat.Name()
			if strat.Name() == sandbox.None {
				// no confinement: a command has the machine's own network,
				// and the allow list binds nothing
				out.Confinement.Network, out.Confinement.Outside, out.Confinement.Hosts = true, contract.OutsideAny, []string{}
			}
		}
		// one repository, at the root, where there is one; a workspace with
		// none yet says so with an empty list
		if st, err := s.e.Standing(ctx); err == nil {
			repo := repository{Path: ".", Branch: st.Branch, Head: st.Head, Push: s.lists(contract.ToolGitPush), CommandsWrite: s.writesGit()}
			if s.e.SnapshotsOn() {
				past, _ := s.e.PastGuard()
				repo.PastGuard = &past
			}
			if remote := s.e.RemoteURL(); remote != "" {
				// the one the gated tools talk to, whatever the repository names
				repo.Remote = withoutCredential(remote)
			} else if g := s.e.Git(); g != nil {
				if remote, err := g.RemoteURL(ctx, s.root); err == nil {
					repo.Remote = withoutCredential(remote)
				}
			}
			out.Repositories = append(out.Repositories, repo)
		}
		return out, nil
	})}
}

// gitSecret is the remote's credential as `workspace` says it, a git
// secret, nil where the workspace has none or no tool listed uses it: a
// credential reaches the work only through a tool that can work, and one
// that cannot is not listed. The owner gives it no name until the policy's
// format does, so it is named by the host it is for, as git keys a
// credential; never by its value or where it is kept.
func (s *server) gitSecret() *secret {
	// a credential the caller supplies with each call is not one the
	// workspace has: nothing is said of it among its secrets
	if !s.e.RemoteCredential() || s.e.RemoteFromCaller() || !s.lists(contract.ToolGitFetch) {
		return nil
	}
	ops := []string{contract.ToolGitFetch}
	if s.lists(contract.ToolGitPush) {
		ops = append(ops, contract.ToolGitPush)
	}
	host := withoutCredential(s.e.RemoteURL())
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	return &secret{Name: host, How: contract.WayGit, Operations: ops}
}

// workspaceDescription says what workspace answers, naming only the tools
// this server lists (rule 1.2): the sentences of shell and of git_commit are
// said where those are listed.
func (s *server) workspaceDescription() string {
	shell, git := s.lists(contract.ToolShell), s.lists(contract.ToolGitCommit)
	var d strings.Builder
	d.WriteString("Says what this workspace is, so that you need not probe: its root; the git repository in it with its branch and head")
	if shell {
		d.WriteString(", and whether a command can change it")
	}
	d.WriteString("; its secrets (by name, never a value) and how each is used")
	if s.gitSecret() != nil {
		// the one way whose word does not say it; said only where this
		// server's own tools carry the secret, through the engine's helper
		d.WriteString(" (`git`: by the tools in `operations` alone)")
	}
	d.WriteString("; how a command is confined and what it reaches outside this machine (`outside`: `none` means no download or install from a registry works); " +
		"which common programs were found on a command's path at the start (`programs`: one not listed is not installed); and the limits every tool is held to. " +
		"It also says what this server does not offer: `tools` is every tool it lists, `receipts` and `checks` say whether a change keeps a receipt and may carry a check")
	if shell {
		d.WriteString(", and `drops_output` false says a process that prints past the ceiling is killed")
	}
	d.WriteString(". The workspace is one place: its files, its repository and its processes are shared by every caller of this server")
	if git {
		d.WriteString(", so git_commit without `paths` commits whatever differs, whoever changed it")
	}
	d.WriteString(". Fields whose names do not say it: ")
	if shell && git {
		d.WriteString("a repository's `commands_write` false means git in the shell cannot change it (use the git tools), and ")
	}
	if s.e.SnapshotsOn() {
		d.WriteString("`past_guard` true that its last snapshot took longer than `file_snapshots.guard_seconds` and was given up, so commands run with none until one succeeds; ")
	}
	if shell {
		d.WriteString("`limits.commands` is how many shell calls may wait on a command at once (a background one does not count); ")
	}
	if s.e.Restored() != nil {
		d.WriteString("`restored` says this tree opened at the head of the remote's branch of this name, which the remote already had, and `not_restored` is what a save never carries, so what this tree lacks whatever was there before; ")
	}
	d.WriteString("`confinement.refused` are hosts asked for and refused; `now` is the time, UTC. Takes no arguments. Call it once, first.")
	return d.String()
}

// withoutCredential is a remote's URL with nothing a result may not carry:
// a password, or a user that is a token, is taken out. An address in git's
// own short form (`git@host:path`) names a user and no secret, and stays.
func withoutCredential(remote string) string {
	u, err := url.Parse(remote)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if i := strings.Index(remote, "://"); i >= 0 {
			if at := strings.LastIndex(remote, "@"); at > i {
				return remote[:i+3] + remote[at+1:] // a URL that does not parse still loses what is before its @
			}
		}
		return remote
	}
	if u.User == nil {
		return remote
	}
	if _, has := u.User.Password(); !has && (u.Scheme == "ssh" || u.Scheme == "git+ssh") {
		return remote
	}
	u.User = nil
	return u.String()
}

// ---- stat ---------------------------------------------------------------------------------------

type statResult struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Kind    string `json:"kind,omitempty"`
	Size    *int64 `json:"size,omitempty"`
	Version string `json:"version,omitempty"`
	Binary  *bool  `json:"binary,omitempty"`
	// Executable is said of a file.
	Executable *bool `json:"executable,omitempty"`
}

func (s *server) statTool() tool.Tool {
	def := contract.Stat()
	def.Description = "Says what is at a path without reading it: whether it exists, whether it is a file, a directory or a symbolic link, its size, and a file's `version` " +
		"(the first 12 hexadecimal characters of the SHA-256 of its content; `" + contract.Absent + "` when nothing is there). Use it in place of ls -l and test -e, " +
		"and to learn a file's version or whether it changed without paying for its content. `binary` true means read will refuse the file; `executable` says whether a file may be run. " +
		"A path that does not exist is a result (`exists` false), not a refusal."
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Path string `json:"path"`
	}) (*statResult, error) {
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		st, err := t.Stat(ctx, a.Path)
		if err != nil {
			return nil, err
		}
		out := &statResult{Path: st.Path, Exists: st.Exists, Version: contract.Absent}
		if !st.Exists {
			return out, nil
		}
		out.Size = &st.Size
		switch {
		case st.Link:
			out.Kind = "link"
		case st.Dir:
			out.Kind = "dir"
		default:
			out.Kind = "file"
		}
		out.Version = ""
		if !st.Dir {
			out.Version = contract.VersionOfHash(st.Hash)
			out.Binary, out.Executable = &st.Binary, &st.Executable
		}
		return out, nil
	})}
}

// ---- read ---------------------------------------------------------------------------------------

type readResult struct {
	Path       string `json:"path"`
	Version    string `json:"version"`
	Lines      string `json:"lines"`
	TotalLines int    `json:"total_lines"`
	Cut        bool   `json:"cut"`
	NextOffset int    `json:"next_offset,omitempty"`
	Content    string `json:"content"`
}

func (s *server) readTool() tool.Tool {
	def := contract.Read()
	def.Description = fmt.Sprintf("Reads a text file under the workspace's root as numbered lines (`N: text`); the number, the colon and the space are not part of the file. "+
		"Use it in place of cat, head and tail. Returns at most %d lines and %d KiB from `offset` (1-based, default 1); a longer line is cut at %d characters with a marker. "+
		"The answer is a header of facts, a line holding only `---`, then the lines. `version` is the file's version, which write needs to overwrite it. "+
		"When `cut` is true, call again with `offset` set to `next_offset`. A directory, a file that is not text and an offset past the end are refused, each saying what to call instead.",
		files.MaxReadLines, files.MaxReadBytes>>10, files.MaxLineChars)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}) (*readResult, error) {
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		if a.Limit > files.MaxReadLines {
			a.Limit = files.MaxReadLines
		}
		r, err := t.Read(ctx, files.ReadArgs{Path: a.Path, Offset: a.Offset, Limit: a.Limit})
		if err != nil {
			if e := fault.As(err); e != nil && len(e.Details) > 0 && e.Details[0].Field == "offset" && e.Details[0].Code == "max" {
				// past the end there is nothing to page to: the line count is
				// what the caller needs to choose its next call
				return nil, &tool.Refusal{Code: contract.CodeParams, Reason: fmt.Sprintf("offset %d is past the end of the file", a.Offset),
					Now: "the file has " + e.Details[0].Message + " lines", Next: "call read with an offset from 1 to " + e.Details[0].Message,
					Retry: tool.RetryNo, Details: map[string]any{"field": "offset"}}
			}
			return nil, err
		}
		if r.Dir {
			return nil, &tool.Refusal{Code: contract.CodeParams, Reason: r.Path + " is a directory, and read takes a file",
				Now: "nothing was read", Next: "call " + s.oneOf(contract.ToolList, contract.ToolGlob, contract.ToolStat) + " with this path to see what is in it",
				Retry: tool.RetryNo, Details: map[string]any{"field": "path"}}
		}
		out := &readResult{Path: r.Path, Version: contract.VersionOfHash(r.Hash), TotalLines: r.Lines, Lines: fmt.Sprintf("%d-%d", r.From, r.To)}
		if r.Lines == 0 {
			return out, nil // an empty file: no lines, and nothing standing in for them
		}
		out.Content = strings.TrimSuffix(r.Text, r.Notice)
		if r.Next > 0 {
			out.Cut, out.NextOffset = true, r.Next
		}
		return out, nil
	})}
}
