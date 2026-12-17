package engine

import (
	"context"
	"io"
	"maps"
	"os"
	"os/exec"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
)

// What a caller that extends the engine uses to run a program of its own
// under a workspace's confinement (the module's browser): the sandbox the
// workspace's policy chooses, its proxy endpoint, its environment, its
// short directories.

// Prepared is one command of a workspace made ready: Command builds it
// with the exposed secrets, CommandBare without them, Redactor redacts a
// stream of their values, and Close ends what readying it took.
type Prepared = prepared

// Prepare readies a command of the workspace: the sandbox the engine
// chooses for its policy (or unavailable.sandbox: nothing runs), its
// endpoint of the proxy, its environment. edit, when set, changes the
// sandbox's policy before the strategy prepares it (what the program may
// read and write beside the root). It resolves the exposed secrets here
// (a reference that does not resolve is refused, unavailable.coding_env),
// whether the caller then builds with Command or only with CommandBare, and
// the Prepared holds their values until its Close.
func (e *Engine) Prepare(ctx context.Context, edit func(*sandbox.Policy)) (*Prepared, error) {
	return e.prepareWith(ctx, nil, edit)
}

// Command is argv under the prepared sandbox in dir ("": the clone's
// root), in a process group of its own, with the workspace's whole
// environment: the exposed secrets among it, resolved. A caller that keeps
// what the command prints puts a Redactor in front of it. After DropSecrets
// or Close there are no values to give it, and it builds the bare
// environment, as CommandBare does.
func (pr *prepared) Command(argv []string, dir string) *exec.Cmd { return pr.command(argv, dir) }

// CommandBare is Command without the policy's exposed secrets: the same
// confinement, the same directory, the same process group, and an
// environment that is Command's less every variable of the policy's env
// whose value is a reference (those ExposedSecrets names), which is not set
// at all. It is for a program that needs none of them: with no value in it,
// there is nothing in its output to redact.
//
// What a bare command's environment carries, and nothing else (none of the
// embedder's own process's environment):
//
//   - the fixed variables LANG (C.UTF-8; en_US.UTF-8 on macOS), TERM=dumb,
//     PAGER=cat, GIT_PAGER=cat, LESS=-R, PIP_PROGRESS_BAR=off,
//     TQDM_DISABLE=1, NO_COLOR=1, CI=1 and GIT_TERMINAL_PROMPT=0, each as
//     the policy's env sets it where it sets it;
//   - PATH (Config.PATH, or /usr/bin:/bin:/usr/sbin:/sbin where that is
//     empty), HOME and TMPDIR (the workspace's own, under Temp);
//   - LOA_WORKSPACE_MARK (MarkVar): the workspace's part, sixteen
//     hexadecimal digits, a dot, and the preparation's number in the
//     workspace, by which what the program detaches from its group is found
//     (detach.go);
//   - every variable of the policy's env whose value is a literal, as it is
//     written;
//   - where the engine has a proxy, HTTP_PROXY, HTTPS_PROXY, http_proxy and
//     https_proxy (http:// and ProxyAddr), ALL_PROXY and all_proxy
//     (socks5h:// and ProxyAddr), and NO_PROXY and no_proxy, empty.
//
// The confinement adds one variable under bubblewrap, PWD, which bubblewrap
// sets to the directory it runs the command in (dir, or the clone's root);
// under Seatbelt and under none it adds nothing. Left out: each variable of
// the policy's env whose value is a reference, whatever it resolved to.
func (pr *prepared) CommandBare(argv []string, dir string) *exec.Cmd {
	return pr.commandIn(argv, dir, pr.bare)
}

// Redactor is a writer that redacts what is written to it of the
// preparation's exposed values as the engine redacts its own commands'
// output, and writes the rest on to w: each value is replaced by the text
// that stands for it (Config.SecretLabel of its variable's name, "[NAME]"
// unless the embedder says otherwise), values that overlap are replaced as
// one run, a value under four characters is let through, and what may be
// the start of a value is held back until the next bytes, or Close, judge
// it. It is for a program built with Command whose output the caller keeps;
// a program built with CommandBare needs none.
//
// Each redactor holds a copy of the values of its own, from here until its
// Close, so it may outlive the preparation's Close; one is asked for before
// that Close, and is refused after it or after DropSecrets
// (conflict.values_dropped): with the
// values let go of there is nothing to redact with, and a writer that let
// the bytes through would leak them. Close writes what was held back,
// judged as the end of the stream, and lets go of the redactor's values; it
// does not close w. A write after Close is refused (conflict.redactor_closed)
// and writes nothing. Writes from several goroutines are safe: each is taken
// whole, in turn. An error of w's is not returned: what cannot be written on
// is dropped, as for the engine's own output.
func (pr *prepared) Redactor(w io.Writer) (io.WriteCloser, error) {
	if pr.dropped {
		return nil, fault.Conflict(CodeValuesDropped, "the preparation has let go of its values (DropSecrets or Close): a redactor is asked for before either").WithRetryable(false)
	}
	return &outputRedactor{r: newRedactor(w, maps.Clone(pr.secrets))}, nil
}

// CodeValuesDropped is a redactor asked for of a preparation that has let
// go of its values, by DropSecrets or by Close.
const CodeValuesDropped = "conflict.values_dropped"

// Close ends what readying the command took, and lets go of the
// preparation's values of its references: a caller's own command holds them
// until it closes what it prepared. What it built with Command is its own,
// and so is the environment of each exec.Cmd; each Redactor holds its own
// copy until its own Close. A Prepared's methods may be called from several
// goroutines, but not at once with its Close.
func (pr *prepared) Close() error {
	pr.forget()
	pr.DropSecrets()
	return pr.run.Close()
}

// DropSecrets lets go of the preparation's values of its references, and of
// nothing else: the sandbox's run, the ports directory and the proxy's
// endpoint stay, so a command built from it runs on, with the environment it
// was built with. After it Command builds the bare environment and Redactor
// is refused. Called again, or after Close, it does nothing.
func (pr *prepared) DropSecrets() {
	clear(pr.takeValues())
	pr.dropped = true
}

// forget removes the directory the command's ports were published into.
func (pr *prepared) forget() {
	if pr.ports != "" {
		_ = os.RemoveAll(pr.ports)
	}
	removeProbe(pr.log, pr.probe, false)
}

// Temp is the workspace's temporary directory, as its commands see it.
func (pr *prepared) Temp() string { return pr.dirs.temp }

// RunDir is the workspace's short directory for sockets and logs.
func (pr *prepared) RunDir() string { return pr.dirs.run }

// ProxyAddr is the address of the workspace's proxy endpoint, "" on an
// engine without a proxy.
func (pr *prepared) ProxyAddr() string {
	if pr.endpoint == nil {
		return ""
	}
	return pr.endpoint.Addr
}

// Files is the workspace's file operations, typed, under the policy's path
// rules: what the tool layer stands on, where Do answers a reply shaped for
// an embedder's own record. It is refused after Close.
func (e *Engine) Files() (*files.Tree, error) {
	if e.isClosed() {
		return nil, errClosed()
	}
	return e.tree()
}

// ExposedSecrets are the variables of the policy's env whose values are
// references: the secrets the workspace's owner exposed to its commands, by
// the name a command finds each under, sorted. Never a value.
func (e *Engine) ExposedSecrets() []string {
	out := []string{}
	if e.d.IsSecretRef == nil {
		return out
	}
	for _, n := range sortedKeys(e.policy.Env) {
		if e.d.IsSecretRef(e.policy.Env[n]) {
			out = append(out, n)
		}
	}
	return out
}

// Author is who the engine's commits are by.
func (e *Engine) Author() gitws.Identity { return e.d.Author }

// Epoch names this engine's life: it is the epoch of its events' numbering
// (Cursor), made when the engine was. Something a caller holds that is good
// for the engine's life only, such as a place in a list, carries it.
func (e *Engine) Epoch() string { return e.l.epoch }

// HasNetwork says a command of the workspace has a route out at all: the
// engine was given a proxy. Which hosts it admits is the policy's Allow.
func (e *Engine) HasNetwork() bool { return e.d.Proxy != nil }

// OutputChars is how many characters of output the policy shows, held to
// the embedder's ceiling.
func (e *Engine) OutputChars() int { return e.limitsOf(e.policy, 0).chars }

// Redact replaces each secret's value in text with its name.
func Redact(text string, secrets map[string]string) string {
	return RedactAs(text, secrets, PlainSecretLabel)
}

// RedactAs is Redact with the text that stands for each secret given by
// label, as Config.SecretLabel gives it to an engine.
func RedactAs(text string, secrets map[string]string, label func(name string) string) string {
	labelled := make(map[string]string, len(secrets))
	for n, v := range secrets {
		labelled[label(n)] = v
	}
	return redact(text, labelled)
}

// ValidUTF8 is b with a rune cut at its edge dropped (fromEnd: b is a
// tail, cut at its start).
func ValidUTF8(b []byte, fromEnd bool) string { return validUTF8(b, fromEnd) }

// EnvNameOK says name may be a variable of a policy's env: a letter or _,
// then letters, digits or _.
func EnvNameOK(name string) bool { return envName.MatchString(name) }

// EnvReserved says name is a variable the engine sets itself (the child's
// PATH, HOME, TMPDIR and proxy), which a policy's env may not.
func EnvReserved(name string) bool { return reserved(name) }

// Processes are the workspace's background processes as its projection
// shows them.
func (e *Engine) Processes(ctx context.Context) ([]ProcessView, error) {
	return e.views(ctx)
}

// Running is how many background processes are running in the workspace
// now, as the engine holds them: a count and nothing about them, for a
// daemon that says whether it is busy.
func (e *Engine) Running() int { return e.runningCount() }

// Stat is a path of the work tree under the policy's path rules: its kind,
// its size and its content hash.
func (e *Engine) Stat(ctx context.Context, path string) (files.StatResult, error) {
	t, err := e.tree()
	if err != nil {
		return files.StatResult{}, err
	}
	return t.Stat(ctx, path)
}
