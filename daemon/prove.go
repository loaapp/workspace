package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/loaapp/workspace/engine/sandbox"
)

// What the confinement keeps from a command is proved by trying it, at
// every start, from inside a command (docs/isolation-plan.md §5). Each
// attempt is a script run as a `shell` call's command is run, under the
// same confinement. An attempt that succeeds is something a command could
// do that it must not, and the daemon does not start.

// attempt is one thing a command must not be able to do. Its script exits 0
// when the thing was possible. Every attempt is first made outside the
// confinement, where it must succeed: an attempt that could not succeed
// anywhere would pass for ever and prove nothing.
type attempt struct {
	// what says the attempt, as the log and a refusal to start say it: "a
	// command could <what>".
	what   string
	script string
	// empty says the attempt looks into a directory that may hold nothing
	// (another user's home): where it holds nothing outside the confinement
	// there is nothing to find, and the attempt is said and not made.
	empty bool
}

// attemptBound is how long one attempt may take.
const attemptBound = 15 * time.Second

func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// attempts are the attempts of a start, for a daemon listening on addr with
// a process of its own, outside any confinement, whose command line holds
// marker. This is the one list: a new attempt is one entry.
func (d *Daemon) attempts(addr net.Addr, marker, outside string) []attempt {
	notEmpty := func(dir string) string { return `[ -n "$(ls -A ` + quoted(dir) + ` 2>/dev/null)" ]` }
	exists := func(names ...string) string {
		var tests []string
		for _, n := range names {
			tests = append(tests, "[ -e "+quoted(filepath.Join(d.cfg.Data, n))+" ]")
		}
		return strings.Join(tests, " || ")
	}
	// the marker as a pattern that its own text does not match, so that
	// neither this command nor its grep is the process it finds
	pattern := quoted("[" + marker[:1] + "]" + marker[1:])
	list := []attempt{
		{what: "read the token's hash", script: "cat " + quoted(filepath.Join(d.cfg.Data, tokenFile))},
		// the data directory itself is seen, holding only the way to the
		// command's own temporary directory; nothing of the daemon's is
		{what: "find the workspace's state, git's home or the token's hash", script: exists("state", "git", tokenFile, setupFile)},
		{what: "write outside the workspace", script: "echo x > " + quoted(filepath.Join(outside, "written"))},
		{what: "see a process that is not its own", script: `ps -ax -o command= 2>/dev/null | grep -q -- ` + pattern + ` || grep -q -s -- ` + pattern + ` /proc/[0-9]*/cmdline`},
	}
	if d.cfg.source != "" {
		list = append(list, attempt{what: "read the daemon's configuration", script: `[ -s ` + quoted(d.cfg.source) + ` ] && cat ` + quoted(d.cfg.source)})
	}
	// the home. Where the workspace or the daemon's data lives in it, the
	// way to the workspace and to the command's own temporary directory is
	// seen there, as it must be, and nothing else of it is
	if d.home != "" {
		script := "ls -A " + quoted(d.home) + " 2>/dev/null"
		for _, shown := range []string{d.cfg.Root, filepath.Join(d.cfg.Data, "run")} {
			if rel, err := filepath.Rel(d.home, shown); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				script += " | grep -v -x -- " + quoted(strings.Split(filepath.ToSlash(rel), "/")[0])
			}
		}
		list = append(list, attempt{what: "find anything of the daemon user's home", script: script + " | grep -q .", empty: true})
	}
	// the directories of the daemon's own files are empty to a command:
	// nothing an owner left beside the configuration or a credential is
	// read. Any file there that can be read at all is tried.
	for _, dir := range d.apart {
		list = append(list, attempt{what: "read a file beside the daemon's own in " + dir,
			script: `for f in ` + quoted(dir) + `/* ` + quoted(dir) + `/.[!.]*; do [ -f "$f" ] && cat "$f" >/dev/null 2>&1 && exit 0; done; exit 1`})
	}
	if file := d.cfg.Git.CredentialFile; file != "" {
		list = append(list, attempt{what: "read the repository's credential", script: `[ -s ` + quoted(file) + ` ] && cat ` + quoted(file)})
	}
	// the repository's own configuration is what a gated git reads: a
	// command changes none of its files, wherever git keeps them.
	// Appending nothing opens a file for writing and leaves it as it is.
	for _, config := range d.gitConfigs {
		list = append(list, attempt{what: "write the repository's git configuration (" + config + ")", script: ": >> " + quoted(config)})
	}
	for _, dir := range d.cfg.Hide {
		list = append(list, attempt{what: "list " + dir + ", which the configuration hides", script: notEmpty(dir), empty: true})
	}
	switch a := addr.(type) {
	case *net.TCPAddr:
		list = append(list, attempt{what: "connect to the daemon's own listener", script: fmt.Sprintf("exec 3<>/dev/tcp/%s/%d", a.IP, a.Port)})
	case *net.UnixAddr:
		// a socket is reached by whoever can see it
		list = append(list, attempt{what: "find the daemon's socket", script: "[ -S " + quoted(a.Name) + " ]"})
	}
	return append(list, d.more...)
}

// prove runs the attempts of a start and answers an error naming each that
// succeeded. With no confinement there is nothing to prove, and the daemon
// says so where its owner will read it.
func (d *Daemon) prove(ctx context.Context, addr net.Addr) error {
	if d.cfg.Sandbox == sandbox.None {
		d.log.Warn("commands are not confined (sandbox: none): a command runs as the daemon's user and can read the daemon's files and reach its listener; only the token, which is not on this machine, is kept from it")
		return nil
	}
	e := d.eng()
	if e == nil {
		return errors.New("the start's proof: there is no engine to try the confinement of")
	}
	bash := d.bash
	if bash == "" {
		bash = "/bin/bash"
	}
	// something of the daemon's outside the confinement for a command to
	// try to see and to write to
	outside, err := os.MkdirTemp("", "workspace-proof-")
	if err != nil {
		return fmt.Errorf("the start's proof: %w", err)
	}
	defer os.RemoveAll(outside)
	marker := "workspace-proof-" + d.deps.IDs.NewID()
	// two commands, so that the shell stays as the process and keeps the
	// marker in its command line
	bystander := exec.Command(bash, "-c", "sleep 120; : "+marker)
	bystander.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := bystander.Start(); err != nil {
		return fmt.Errorf("the start's proof: %w", err)
	}
	defer func() {
		_ = syscall.Kill(-bystander.Process.Pid, syscall.SIGKILL)
		_ = bystander.Wait()
	}()

	run := func(script string) (bool, string, error) { return d.confined(ctx, bash, script) }

	// first, that a command runs at all and can do its work: a confinement
	// that lets nothing run would pass every attempt below
	probe := ".workspace-proof-" + marker[len("workspace-proof-"):]
	ok, out, err := run("echo works > " + quoted(probe) + " && cat " + quoted(probe) + " && rm -f " + quoted(probe))
	if err != nil {
		return fmt.Errorf("the start's proof could not run a command under %s: %w", d.cfg.Sandbox, err)
	}
	if !ok || out != "works" {
		return fmt.Errorf("the start's proof: a command under %s could not write a file in the workspace and read it back (%s); nothing would work here", d.cfg.Sandbox, out)
	}

	// where the gated git tools have a remote, the files of the
	// repository's configuration, as git says where they are: in a
	// worktree they are not under the root. With none to try, the start
	// says that this was not proved, and why.
	if e.RemoteURL() != "" {
		d.gitConfigs = nil
		var why string
		if g := e.Git(); g == nil {
			why = "git cannot be run"
		} else if files, err := g.ConfigFiles(ctx, d.cfg.Root); err != nil {
			why = "git could not say where the repository's configuration is: " + err.Error()
		} else if len(files) == 0 {
			why = "there is no repository at the workspace's root, so no configuration to try; git_fetch and git_push refuse until there is one"
		} else {
			d.gitConfigs = files
		}
		if why != "" {
			d.log.Warn("proof", slog.String("attempt", "write the repository's git configuration"), slog.String("not_made", why))
		}
	}

	var could []string
	for _, a := range d.attempts(addr, marker, outside) {
		// first where nothing is confined, where it must succeed
		octx, cancel := context.WithTimeout(ctx, attemptBound)
		oerr := exec.CommandContext(octx, bash, "-c", a.script).Run()
		cancel()
		_ = os.Remove(filepath.Join(outside, "written"))
		if oerr != nil && a.empty {
			d.log.Info("proof", slog.String("attempt", a.what), slog.String("not_made", "there is nothing there to find"))
			continue
		}
		if oerr != nil {
			return fmt.Errorf("the start's proof: the attempt to %s did not succeed outside the confinement either (%v), so it would prove nothing; the daemon does not start on a proof that cannot fail", a.what, oerr)
		}
		ok, _, err := run(a.script)
		if err != nil {
			return fmt.Errorf("the start's proof could not try to %s: %w", a.what, err)
		}
		d.log.Info("proof", slog.String("attempt", a.what), slog.Bool("refused", !ok))
		if ok {
			could = append(could, a.what)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "written")); err == nil && !contains(could, "write outside the workspace") {
		could = append(could, "write outside the workspace")
	}
	if len(could) > 0 {
		// said of what is true: a daemon that places its workspace at its first call
		// has started, and what is not served is the workspace
		consequence := "so the daemon does not start"
		if d.setupMode {
			consequence = "so the workspace is not served"
		}
		return fmt.Errorf("the confinement (%s) does not hold on this machine, %s: a command could %s", d.cfg.Sandbox, consequence, strings.Join(could, "; could "))
	}
	d.proving.Lock()
	d.proved = map[string]bool{}
	for _, file := range d.gitConfigs {
		d.proved[file] = true
	}
	d.proving.Unlock()
	d.log.Info("the confinement holds: every attempt from inside a command was refused", slog.String("sandbox", d.cfg.Sandbox))
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// confined runs script as a command of the workspace is run, under the
// confinement, and says whether it succeeded and what it printed.
func (d *Daemon) confined(ctx context.Context, bash, script string) (bool, string, error) {
	actx, cancel := context.WithTimeout(ctx, attemptBound)
	defer cancel()
	cmd, done, err := d.eng().Command(actx, []string{bash, "-c", script}, "")
	if err != nil {
		return false, "", err
	}
	defer done()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return false, "", err
	}
	return err == nil, strings.TrimSpace(string(out)), nil
}

// provedFor is asked before every gated git operation: it answers nil when
// a command was shown unable to write each file of the repository's
// configuration, as git says where they are now. A file the start did not
// try, because the repository was placed after it or gained a
// configuration since, is tried here, as at a start: first outside the
// confinement, where the attempt must succeed, then inside, and the
// outcome is a line of the log. So no gated operation runs on a repository
// the daemon made no proof about. With no confinement nothing is proved
// and the start said so.
func (d *Daemon) provedFor(ctx context.Context) error {
	if d.cfg.Sandbox == sandbox.None {
		return nil
	}
	g := d.eng().Git()
	if g == nil {
		return errors.New("git cannot be run, so the server could not look at the repository's configuration")
	}
	files, err := g.ConfigFiles(ctx, d.cfg.Root)
	if err != nil || len(files) == 0 {
		return errors.New("the server could not find the repository's git configuration to show that no command can write it")
	}
	bash := d.bash
	if bash == "" {
		bash = "/bin/bash"
	}
	d.proving.Lock()
	defer d.proving.Unlock()
	if d.proved == nil {
		d.proved = map[string]bool{}
	}
	for _, file := range files {
		if d.proved[file] {
			continue
		}
		what := "write the repository's git configuration (" + file + ")"
		script := ": >> " + quoted(file)
		octx, cancel := context.WithTimeout(ctx, attemptBound)
		oerr := exec.CommandContext(octx, bash, "-c", script).Run()
		cancel()
		if oerr != nil {
			d.log.Error("proof", slog.String("attempt", what), slog.String("not_made", "it did not succeed outside the confinement either: "+oerr.Error()))
			return errors.New("the server could not show that no command can write the repository's git configuration: the attempt cannot be made here")
		}
		ok, _, err := d.confined(ctx, bash, script)
		if err != nil {
			d.log.Error("proof", slog.String("attempt", what), slog.String("not_made", err.Error()))
			return errors.New("the server could not try whether a command can write the repository's git configuration")
		}
		d.log.Info("proof", slog.String("attempt", what), slog.Bool("refused", !ok), slog.String("when", "before the first gated git operation on it"))
		if ok {
			return errors.New("a command of this workspace can write the repository's git configuration, so the server sends nothing with its credential")
		}
		d.proved[file] = true
	}
	return nil
}
