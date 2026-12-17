package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// Environment values for one call (docs/workspace-1.md §3.7, §6.4). An
// embedder resolves a secret on its side and sends the value with the call; the
// engine runs that command with it in its environment, redacts it from the
// command's output as the output is taken in (the same redaction as the
// secrets a workspace's own configuration references, with the same label,
// `[NAME]`), and keeps it nowhere: not in a row, a fact, a reply, a log or a
// file, and not past the end of the command's output. It never asks for one.

// The bounds of a call's environment.
const (
	// MaxCallEnvVars is how many variables one call may carry.
	MaxCallEnvVars = 32
	// MaxCallEnvName is the longest name.
	MaxCallEnvName = 128
	// MaxCallEnvValue is the longest value: a private key in PEM is under it.
	MaxCallEnvValue = 16 << 10
	// MaxCallEnvBytes is the most the names and values of one call hold.
	MaxCallEnvBytes = 64 << 10
)

// CallEnv is the environment values the embedder supplies for one call. It
// prints and marshals its names and never a value, so that nothing that logs
// or records a call by mistake can hold one.
type CallEnv map[string]string

func (e CallEnv) names() []string {
	names := make([]string, 0, len(e))
	for n := range e {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// String names the variables and says nothing of their values.
func (e CallEnv) String() string {
	return fmt.Sprintf("%d variables for one call: %s", len(e), strings.Join(e.names(), ", "))
}

// GoString is String: %#v prints no value either.
func (e CallEnv) GoString() string { return e.String() }

// MarshalJSON writes the names alone.
func (e CallEnv) MarshalJSON() ([]byte, error) { return json.Marshal(e.String()) }

// A refused name is refused for a reason, and the reasons are this table's: the
// docs' table says the same. Names are case-sensitive (an environment is), except
// the proxy family, which the engine's own variables spell both ways.
type envRule struct {
	// what the rule matches, as it is written in the docs
	names string
	match func(name string) bool
	why   string
}

func prefix(p string) func(string) bool {
	return func(n string) bool { return strings.HasPrefix(n, p) }
}

func oneOf(names ...string) func(string) bool {
	return func(n string) bool { return slices.Contains(names, n) }
}

// callEnvRules are what a call may not set.
var callEnvRules = []envRule{
	{"PATH, HOME, TMPDIR, the engine's marker", func(n string) bool { return reserved(n) && !strings.Contains(strings.ToUpper(n), "PROXY") },
		"the engine sets it for every command itself: where the command's programs, home and temp are, and what its detached programs are found by"},
	{"every *_PROXY and NO_PROXY, in either case", func(n string) bool { return strings.HasSuffix(strings.ToUpper(n), "_PROXY") },
		"the egress proxy's settings are the daemon's: how a command reaches the network is decided by the workspace's owner, not by a call"},
	{"LD_*, DYLD_*", func(n string) bool { return strings.HasPrefix(n, "LD_") || strings.HasPrefix(n, "DYLD_") },
		"the dynamic loader reads it, in the confinement's own helper too (this binary, run under the command's environment), before the confinement stands"},
	{"GODEBUG, GOGC, GOMEMLIMIT, GOMAXPROCS, GOTRACEBACK, GORACE, GOCOVERDIR", oneOf("GODEBUG", "GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOTRACEBACK", "GORACE", "GOCOVERDIR"),
		"the Go runtime of the confinement's helper reads it (it can crash it, starve it or write a core); the toolchain's own GOPATH, GOFLAGS, GOPROXY and the like are not refused"},
	{"GLIBC_TUNABLES, MALLOC_*, GCONV_PATH, LOCPATH, NLSPATH, RESOLV_*, RES_OPTIONS, HOSTALIASES, TZDIR", func(n string) bool {
		return strings.HasPrefix(n, "MALLOC_") || strings.HasPrefix(n, "RESOLV_") || oneOf("GLIBC_TUNABLES", "GCONV_PATH", "LOCPATH", "NLSPATH", "RES_OPTIONS", "HOSTALIASES", "TZDIR")(n)
	}, "the C library reads it before any program's own code: it loads converters, locale and zone data from where the call says, and changes how names resolve"},
	{"GIT_*", prefix("GIT_"), "git reads it, and it would move the repository, the configuration or the programs git runs, which the engine fixes"},
	{"SSH_*", prefix("SSH_"), "it points ssh at an agent socket or a program to ask for a passphrase: a way to a credential that the workspace's owner did not give"},
	{"XDG_*", prefix("XDG_"), "it moves where programs, git among them, read their configuration and data from"},
	{"BASH_*, ENV, SHELLOPTS, BASHOPTS, PS4, IFS, CDPATH, GLOBIGNORE, PROMPT_COMMAND",
		func(n string) bool {
			return strings.HasPrefix(n, "BASH_") || oneOf("ENV", "SHELLOPTS", "BASHOPTS", "PS4", "IFS", "CDPATH", "GLOBIGNORE", "PROMPT_COMMAND")(n)
		}, "the shell reads it before the command, so that something else than the command the engine judged would run or parse differently"},
	{"PYTHONSTARTUP, PYTHONPATH, PYTHONHOME, NODE_OPTIONS, NODE_PATH, RUBYOPT, RUBYLIB, PERL5OPT, PERL5LIB, JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, _JAVA_OPTIONS",
		oneOf("PYTHONSTARTUP", "PYTHONPATH", "PYTHONHOME", "NODE_OPTIONS", "NODE_PATH", "RUBYOPT", "RUBYLIB", "PERL5OPT", "PERL5LIB", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"),
		"an interpreter reads it at start-up and runs or loads code it names, before the program the command runs: a hook beside the command the engine judged"},
}

// CallEnvRules says each rule of what a call's environment may not set, as
// the names it matches and why: what the docs' table says.
func CallEnvRules() [][2]string {
	out := make([][2]string, len(callEnvRules))
	for i, r := range callEnvRules {
		out[i] = [2]string{r.names, r.why}
	}
	return out
}

// callEnvRefused says why a name may not be set for a call, "" when it may.
// Beside CallEnvRules, a name the workspace's configuration sets (`env`) is
// refused: the maintainer's word is not overridden by a call. The defaults the
// engine fixes (LANG, TERM, PAGER, CI and the like) may be set by a call, as
// the owner's configuration may.
func (e *Engine) callEnvRefused(name string) string {
	for _, r := range callEnvRules {
		if r.match(name) {
			return r.why
		}
	}
	if _, set := e.policy.Env[name]; set {
		return "the workspace's configuration sets it, and a call does not override the owner"
	}
	return ""
}

// CheckCallEnv judges the values an embedder supplies for one call: how many
// and how long, that each name is a variable's name the engine may set (see
// callEnvRefused), that no value holds a NUL, which no environment can. A
// refusal is req.invalid.params, names the variable by its field (`env.NAME`,
// and `env` for a name that is no name) and what would fit, and repeats no
// value. The engine makes this check itself before it runs anything with
// them; an embedder may make it earlier to refuse a call at its door.
func (e *Engine) CheckCallEnv(env CallEnv) error {
	if len(env) == 0 {
		return nil
	}
	refuse := func(field, code, reason, mustBe string) error {
		return fault.Invalid(reason, fault.FieldDetail(field, code, mustBe))
	}
	if len(env) > MaxCallEnvVars {
		return refuse("env", "too_many", fmt.Sprintf("a call carries at most %d environment variables, and this one carries %d", MaxCallEnvVars, len(env)),
			fmt.Sprintf("at most %d variables", MaxCallEnvVars))
	}
	total := 0
	for _, name := range env.names() {
		value := env[name]
		field := "env." + name
		if !envName.MatchString(name) || len(name) > MaxCallEnvName {
			// a name that is no name is never said back: it may be anything
			return refuse("env", "name", "a name in the call's environment is not a variable's name: letters, digits and underscores, not starting with a digit, at most 128 characters",
				"names of letters, digits and underscores, not starting with a digit")
		}
		if why := e.callEnvRefused(name); why != "" {
			return refuse(field, "refused", fmt.Sprintf("the call's environment may not set %s: %s", name, why), "another name")
		}
		if value != "" && len(value) < minSecret {
			return refuse(field, "too_short", fmt.Sprintf("the value of %s is shorter than %d bytes, which no output is redacted of: it would come back in clear, so it is not sent", name, minSecret),
				fmt.Sprintf("a value of at least %d bytes, or none", minSecret))
		}
		if len(value) > MaxCallEnvValue {
			return refuse(field, "too_long", fmt.Sprintf("the value of %s is longer than %d bytes", name, MaxCallEnvValue), fmt.Sprintf("a value of at most %d bytes", MaxCallEnvValue))
		}
		if strings.ContainsRune(value, 0) {
			return refuse(field, "nul", fmt.Sprintf("the value of %s holds a NUL byte, which no process environment can hold", name), "a value with no NUL byte")
		}
		total += len(name) + len(value)
	}
	if total > MaxCallEnvBytes {
		return refuse("env", "too_large", fmt.Sprintf("the call's environment holds more than %d bytes in all", MaxCallEnvBytes), fmt.Sprintf("at most %d bytes of names and values", MaxCallEnvBytes))
	}
	return nil
}
