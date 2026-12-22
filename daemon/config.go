// Package daemon is the Workspace daemon: one workspace on a machine its
// owner controls, served over MCP to the sessions that hold its token.
// It is one engine, the tools of workspace/1 over
// it, and the MCP binding behind a check of the caller. It makes no clock
// and no randomness: main hands them in.
package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
)

// Config is the daemon's configuration file. It is read strictly: a key it
// does not know is an error, so that a misspelt setting is never a setting
// silently left at its default.
type Config struct {
	// Platform is where the daemon runs: empty, the default, a machine a
	// person owns; or `agentcore`, Amazon Bedrock AgentCore Runtime, with
	// nothing in front of the daemon. Only this setting makes what is
	// AgentCore's come into play: the default listen address and a
	// non-loopback one, GET /ping, the default token_header, and the MCP
	// handler's Host check (docs/serve.md).
	//
	// `container` is the daemon in a container whose port Docker publishes
	// to the host's loopback: a non-loopback address, with the token and a
	// Host check of its own (allowed_hosts) in place of AgentCore's front
	// door. It brings nothing else of AgentCore's.
	Platform string `yaml:"platform"`
	// IdleGrace is, with platform agentcore only, how long GET /ping keeps
	// saying HealthyBusy after the last tool call, so that an agent that is
	// thinking between two calls is not taken for idle by a host that ends
	// a session it finds idle (docs/serve.md, "Platform agentcore"). Empty,
	// the default: 2m. A negative time (-1s) turns the grace off. At most
	// 8h, the longest idle time the host allows. Without the platform it is
	// a fault.
	IdleGrace time.Duration `yaml:"idle_grace"`
	// AllowedHosts is, with platform container only, the host names a
	// request's Host may carry, whatever the port: the published port is the
	// host's and not the container's. Names, never a pattern. Left out, it is
	// localhost, 127.0.0.1 and [::1], what a client on the host's loopback
	// sends. Without the platform it is a fault.
	AllowedHosts []string `yaml:"allowed_hosts"`
	// Setup is when the workspace is placed. Empty, the default: it is there
	// when the daemon starts, a directory holding one git repository its
	// owner put there. `first_call`: the directory is empty, and the
	// workspace is placed by the first call of the embedder that holds the
	// token, PUT /control/setup, which says the remote, the branch, the
	// author and the rest (docs/serve.md, "Setup at first use"). Under it a
	// git: block and an author here are faults: the spec supplies them.
	Setup string `yaml:"setup"`
	// Root is the workspace: a directory holding one git repository, which
	// its owner put there.
	Root string `yaml:"root"`
	// Data is the daemon's own directory: the workspace's state, the
	// token's hash and git's home. It is never inside Root, and no command
	// of the workspace reads it.
	Data string `yaml:"data"`
	// Listen is where the daemon serves: a loopback address
	// (`127.0.0.1:7443`), or a Unix socket (`unix:/run/workspace/mcp.sock`)
	// in a directory of its own. It is reached through a tunnel, and nothing
	// of it is on the network. Loopback is shared by every user of a
	// machine; a socket is reached only by who may enter its directory, and
	// its directory is empty to every command. With platform agentcore it
	// is an address of any host (default 0.0.0.0:8000), never a socket.
	Listen string `yaml:"listen"`
	// TokenHeader names an HTTP header that may carry the token itself, with
	// no "Bearer " before it, beside Authorization, which always may. For a
	// host whose request signing occupies Authorization, such as Amazon
	// Bedrock AgentCore Runtime with AWS SigV4. Empty, the default: only
	// Authorization is read. With platform agentcore the default is
	// X-Workspace-Token.
	TokenHeader string `yaml:"token_header"`
	// Author is who the workspace's commits are by.
	Author Author `yaml:"author"`
	// hosted sandbox is how a command is confined: bubblewrap (Linux), seatbelt
	// (macOS) or none. It is said, never guessed: a confinement that is
	// asked for and is not available stops the daemon at its start.
	Sandbox string `yaml:"sandbox"`
	// Allow is the hosts a confined command may reach, through the
	// daemon's proxy. Empty: none.
	Allow []string `yaml:"allow"`
	// Env is variables every command is given, as written here.
	Env map[string]string `yaml:"env"`
	// DenyRead are patterns of paths no tool and no command reads.
	DenyRead []string `yaml:"deny_read"`
	// Protect are names of files and directories that no tool and no
	// confined command writes, at any depth, beside the ones the engine
	// protects itself (git's own, editors' and agents' configuration, shell
	// start-up files, CI pipelines, `.env*`).
	Protect []string `yaml:"protect"`
	// Hide are directories no command of the workspace reads: each is an
	// empty directory to a command, whatever its permissions are. For the
	// homes of the machine's other users.
	Hide []string `yaml:"hide"`
	// Snapshots is how snapshots of the repository's files are taken
	// around a command. They are on unless turned off.
	Snapshots SnapshotsConfig `yaml:"snapshots"`
	// Secrets is where the daemon's secrets are kept: the git token, named
	// by git.credential and set with `workspace secret set`.
	Secrets SecretsConfig `yaml:"secrets"`
	// Git is the one remote the gated git tools talk to, and the
	// credential for it.
	Git GitConfig `yaml:"git"`
	// HeldCommands is what becomes of a command the engine would hold for a
	// person's approval (a recursive rm outside build directories,
	// destructive git or SQL, a download piped into a shell, a command it
	// cannot read): `run`, the default, runs it, since the daemon has nobody
	// to ask and the confinement is the boundary; `refuse` refuses it.
	HeldCommands string `yaml:"held_commands"`
	// CallBound is how long a call that waits may take before it answers
	// (default 90s, under the two minutes after which a common client moves
	// a call into a background task of its own). A command still running
	// then runs on.
	CallBound time.Duration `yaml:"call_bound"`
	// Shell is the limits of commands.
	Shell Shell `yaml:"shell"`
	// Path is the PATH a command and git are given (default
	// /usr/local/bin:/usr/bin:/bin).
	Path string `yaml:"path"`

	// source is the file the configuration was read from, "" when it was
	// not read from one: no command reads it.
	source string
	// quota is the bytes the tree may hold, from a spec's limits (0: the
	// engine's default). It is no setting of the file.
	quota int64
	// saveBranch is the ref a save pushes to, from a spec (""): the workspace's
	// own branch is then never written by a save.
	saveBranch string
}

// Author is who the workspace's commits are by.
type Author struct {
	Name  string `yaml:"name"`
	Email string `yaml:"email"`
}

// Shell is the limits of commands.
type Shell struct {
	// KillAfter kills a command that has run this long and named no
	// timeout of its own. Zero, the default: a command is not killed for
	// running long.
	KillAfter time.Duration `yaml:"kill_after"`
	// MaxTimeout is the longest timeout a caller may name (default 600s).
	MaxTimeout time.Duration `yaml:"max_timeout"`
	// CallerEnv says a call to shell may bring environment values for that
	// call alone, in its `_meta` (docs/workspace-1.md §3.7, §6.4): the host
	// that calls resolves a secret on its side and sends the value, which the
	// command has, its output is redacted of, and the daemon keeps nowhere.
	// Off, the key is refused. Refused with sandbox: none, where a command
	// reads what the daemon holds while a call has the values.
	CallerEnv bool `yaml:"caller_env"`
}

// SnapshotsConfig is the snapshots' settings.
type SnapshotsConfig struct {
	// Off turns snapshots off: a command's file changes are then neither
	// listed nor restorable, and the tools say so.
	Off bool `yaml:"off"`
	// Guard is how long a snapshot before a command may take before it is
	// given up (default 2s).
	Guard time.Duration `yaml:"guard"`
	// WhenNone is what becomes of a command, or a change with a check, that
	// can have no snapshot: `run` (the default), and its result says none was
	// taken; or `refuse`.
	WhenNone string `yaml:"when_none"`
	// Ignored takes what git ignores too. It costs the first snapshot, in
	// time and in disk.
	Ignored bool `yaml:"ignored"`
}

// PlatformAgentCore is the value of platform for Amazon Bedrock AgentCore
// Runtime.
const PlatformAgentCore = "agentcore"

// AgentCore's settings, where they are not given: the port it reaches an MCP
// server on, and the header its request header allowlist can carry a token in.
const (
	agentCoreListen      = "0.0.0.0:8000"
	agentCoreTokenHeader = "X-Workspace-Token"
)

// SetupFirstCall is the value of setup for a workspace that is placed by the
// embedder's first call.
const SetupFirstCall = "first_call"

// PlatformContainer is the value of platform for a daemon in a container
// whose port is published (docs/serve.md, "Platform container").
const PlatformContainer = "container"

// containerListen is where a daemon in a container listens where listen is
// not given: every interface of the container, on the port to publish.
const containerListen = "0.0.0.0:8000"

// defaultAllowedHosts are the Host names of a client on the host's loopback.
func defaultAllowedHosts() []string { return []string{"localhost", "127.0.0.1", "::1"} }

// Container says the configuration is for a daemon in a container.
func (c Config) Container() bool { return c.Platform == PlatformContainer }

// HostAllowed says whether a request's Host header names a host that
// allowed_hosts holds, whatever its port.
func (c Config) HostAllowed(hostHeader string) bool {
	return slices.Contains(c.AllowedHosts, hostName(hostHeader))
}

// hostName is a Host header's name: no port, no brackets, no trailing dot, in
// lower case.
func hostName(h string) string {
	if name, _, err := net.SplitHostPort(h); err == nil {
		h = name
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// allowedHostFault says what is wrong with an entry of allowed_hosts, "" when
// it is a host name or an address.
func allowedHostFault(name string) string {
	switch {
	case name == "":
		return "an empty name"
	case strings.ContainsAny(name, "*?%/@ \t\n"):
		return "not a name: a pattern, a scheme, a path or a space is not taken; give the host name alone, without a port"
	case strings.Contains(name, ":") && net.ParseIP(name) == nil:
		return "has a port or is not an address; give the host name alone, without a port"
	}
	if ip := net.ParseIP(name); ip != nil && ip.IsUnspecified() {
		return "an unspecified address is no name a caller sends"
	}
	return ""
}

// AgentCore says the configuration is for Amazon Bedrock AgentCore Runtime.
func (c Config) AgentCore() bool { return c.Platform == PlatformAgentCore }

// DefaultIdleGrace is how long after its last tool call the daemon on
// platform agentcore still says it is busy, where idle_grace is not given.
const DefaultIdleGrace = 2 * time.Minute

// maxIdleGrace is the longest idle_grace: the longest idle time the host
// allows a session.
const maxIdleGrace = 8 * time.Hour

// Grace is the time GET /ping keeps saying HealthyBusy after the last tool
// call: idle_grace, its default where it is not given, none where it is
// negative.
func (c Config) Grace() time.Duration {
	switch {
	case c.IdleGrace == 0:
		return DefaultIdleGrace
	case c.IdleGrace < 0:
		return 0
	}
	return c.IdleGrace
}

// The values of held_commands.
const (
	HeldRun    = "run"
	HeldRefuse = "refuse"
)

// DefaultPath is the PATH of a command where the configuration names none.
const DefaultPath = "/usr/local/bin:/usr/bin:/bin"

// LoadConfig reads the configuration at path and checks it. Every fault is
// said, each on a line naming its setting.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("the configuration could not be read: %w", err)
	}
	c, err := ParseConfig(raw)
	if err != nil {
		return Config{}, err
	}
	if c.source, err = filepath.Abs(path); err != nil {
		return Config{}, fmt.Errorf("the configuration's path: %w", err)
	}
	if real, err := filepath.EvalSymlinks(c.source); err == nil {
		c.source = real
	}
	if filepath.IsAbs(c.Root) && within(c.source, c.Root) {
		return Config{}, fmt.Errorf("the configuration is inside the workspace (%s): a command works there and would read it; keep it apart", c.Root)
	}
	return c, nil
}

// ParseConfig is LoadConfig over the file's content.
func ParseConfig(raw []byte) (Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("the configuration does not read: %w", err)
	}
	var extra any
	if dec.Decode(&extra) == nil {
		return Config{}, errors.New("the configuration is one document, with nothing after it")
	}
	if c.Container() {
		if c.Listen == "" {
			c.Listen = containerListen
		}
		if c.AllowedHosts == nil {
			c.AllowedHosts = defaultAllowedHosts()
		}
		for i, h := range c.AllowedHosts {
			c.AllowedHosts[i] = strings.ToLower(strings.TrimSuffix(h, "."))
		}
	}
	if c.AgentCore() {
		if c.Listen == "" {
			c.Listen = agentCoreListen
		}
		if c.TokenHeader == "" {
			c.TokenHeader = agentCoreTokenHeader
		}
	}
	c.TokenHeader = http.CanonicalHeaderKey(c.TokenHeader)
	if c.CallBound == 0 {
		c.CallBound = contract.CallBoundSeconds * time.Second
	}
	if c.Path == "" {
		c.Path = DefaultPath
	}
	if c.HeldCommands == "" {
		c.HeldCommands = HeldRun
	}
	if c.Git.CallerCredential && c.Git.CallerCredentialMaxLife == 0 {
		c.Git.CallerCredentialMaxLife = DefaultCallerCredentialMaxLife
	}
	if c.Secrets.Source == "" {
		c.Secrets.Source = DefaultSecretsSource()
	}
	if c.Secrets.Dir == "" && c.Secrets.Source != SourceKeychain {
		home, _ := os.UserHomeDir()
		c.Secrets.Dir = DefaultSecretsDir(runtime.GOOS, home)
	}
	if c.Snapshots.WhenNone == "" {
		c.Snapshots.WhenNone = HeldRun
	}
	return c, c.validate()
}

func (c Config) validate() error {
	var faults []string
	bad := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	if c.Platform != "" && !c.AgentCore() && !c.Container() {
		bad("platform: %q is not known; leave it out, or %s or %s", c.Platform, PlatformAgentCore, PlatformContainer)
	}
	if c.IdleGrace != 0 && !c.AgentCore() {
		bad("idle_grace: it is for platform %s, which is the one that is pinged", PlatformAgentCore)
	}
	if c.IdleGrace > maxIdleGrace {
		bad("idle_grace: at most %s", maxIdleGrace)
	}
	switch c.Setup {
	case "":
	case SetupFirstCall:
		if c.Git != (GitConfig{}) {
			bad("git: setup: %s takes the remote, the push and the credential from the spec that places the workspace; leave the git block out", SetupFirstCall)
		}
		if c.Author != (Author{}) {
			bad("author: setup: %s takes the author from the spec that places the workspace; leave it out", SetupFirstCall)
		}
		if c.Sandbox == sandbox.None {
			bad("setup: %s is refused with sandbox: none. The credential the spec carries is the caller's, which an unconfined command runs as the daemon's user and could read; choose a confinement", SetupFirstCall)
		}
	default:
		bad("setup: %q is not known; leave it out for a workspace that is there, or %s", c.Setup, SetupFirstCall)
	}
	if c.Container() {
		if len(c.AllowedHosts) == 0 {
			bad("allowed_hosts: an empty list takes no request; leave it out for the loopback names, or name the hosts a request may carry")
		}
		for _, h := range c.AllowedHosts {
			if f := allowedHostFault(h); f != "" {
				bad("allowed_hosts: %q is %s", h, f)
			}
		}
	} else if c.AllowedHosts != nil {
		bad("allowed_hosts: is for platform %s, whose daemon listens on an interface and checks the Host of a request itself", PlatformContainer)
	}
	if !filepath.IsAbs(c.Root) {
		bad("root: an absolute path to the workspace's directory is required")
	} else if fi, err := os.Stat(c.Root); err != nil || !fi.IsDir() {
		bad("root: %s is not a directory that is there", c.Root)
	}
	switch {
	case !filepath.IsAbs(c.Data):
		bad("data: an absolute path to a directory of the daemon's own is required")
	case filepath.IsAbs(c.Root) && (within(c.Data, c.Root) || within(c.Root, c.Data)):
		bad("data: %s and the workspace's root %s must be apart, neither inside the other: a command works in the root and must not read the daemon's own files", c.Data, c.Root)
	}
	if filepath.IsAbs(c.Data) {
		// the daemon's sockets live under <data>/run, and a Unix socket's
		// path is short: a data directory that is too long would fail
		// every command, later, with nothing to say why
		if over := engine.SocketRoom(filepath.Join(c.Data, "run")); over > 0 {
			bad("data: %s is %d characters too long. The daemon keeps its sockets under it, and a Unix socket's path holds at most %d characters on this system: use a path of at most %d characters",
				c.Data, over, engine.SocketPathMax(), len(c.Data)-over)
		}
	}
	if sock := c.Socket(); sock != "" && (c.AgentCore() || c.Container()) {
		bad("listen: a Unix socket is no use on platform %s, which reaches the daemon by a port; give an address as host:port", c.Platform)
	} else if sock != "" {
		dir := filepath.Dir(sock)
		if len(sock) > engine.SocketPathMax() {
			bad("listen: the socket's path, %s, is %d characters, and a Unix socket's path holds at most %d on this system", sock, len(sock), engine.SocketPathMax())
		}
		switch {
		case !filepath.IsAbs(sock):
			bad("listen: a Unix socket is named by an absolute path, such as unix:/run/workspace/mcp.sock")
		case dir == "/" || (filepath.IsAbs(c.Root) && within(c.Root, dir)) || (filepath.IsAbs(c.Data) && within(c.Data, dir) && dir != c.Data):
			bad("listen: the socket's directory, %s, holds the workspace or the daemon's data; give the socket a directory of its own, which is then empty to every command", dir)
		case filepath.IsAbs(c.Root) && within(sock, c.Root):
			bad("listen: the socket is inside the workspace; a command works there and could call the daemon")
		}
	} else if host, _, err := net.SplitHostPort(c.Listen); err != nil {
		bad("listen: an address as host:port is required, such as 127.0.0.1:7443, or a Unix socket as unix:<path>")
	} else if ip, err := netip.ParseAddr(host); err != nil || (!ip.IsLoopback() && !c.AgentCore() && !c.Container()) {
		bad("listen: %s is not a loopback address; the daemon listens on loopback only and is reached through a tunnel (platform: %s and platform: %s are the exceptions)", host, PlatformAgentCore, PlatformContainer)
	}
	for _, f := range c.Secrets.faults(keychainBuilt) {
		bad("%s", f)
	}
	if c.Secrets.Source == SourceKeychain {
		// no directory: nothing to place apart
	} else if dir := c.Secrets.Dir; dir != "" {
		switch {
		case !filepath.IsAbs(dir):
			bad("secrets.dir: an absolute path to a directory of the daemon's own is required")
		case filepath.IsAbs(c.Root) && (within(dir, c.Root) || within(c.Root, dir)):
			bad("secrets.dir: %s and the workspace's root %s must be apart, neither inside the other: a command works in the root and must not read a secret", dir, c.Root)
		case filepath.IsAbs(c.Data) && (within(dir, c.Data) || within(c.Data, dir)):
			bad("secrets.dir: %s and the daemon's data %s must be apart, neither inside the other: the daemon writes in its data and never writes a secret there", dir, c.Data)
		}
	} else if c.Git.Credential != "" {
		bad("secrets.dir: git.credential names a secret, and the machine has no default directory for secrets; name an absolute path")
	}
	if c.Setup == "" && (strings.TrimSpace(c.Author.Name) == "" || !strings.Contains(c.Author.Email, "@")) {
		bad("author: a name and an email are required; the workspace's commits are by them")
	}
	// what a tool's description says is bounded, so that every description is
	if n := utf8.RuneCountInString(c.Author.Name); n > engine.MaxAuthorName {
		bad("author.name: %d characters, and at most %d: git_commit's description says it", n, engine.MaxAuthorName)
	}
	if n := utf8.RuneCountInString(c.Author.Email); n > engine.MaxAuthorEmail {
		bad("author.email: %d characters, and at most %d: git_commit's description says it", n, engine.MaxAuthorEmail)
	}
	if n := utf8.RuneCountInString(c.Git.Remote); n > engine.MaxRemoteURL {
		bad("git.remote: %d characters, and at most %d: git_fetch's and git_push's descriptions say it", n, engine.MaxRemoteURL)
	}
	switch c.Sandbox {
	case sandbox.Bubblewrap, sandbox.Seatbelt, sandbox.None:
	default:
		bad("sandbox: one of %s, %s or %s is required; it is said and never guessed", sandbox.Bubblewrap, sandbox.Seatbelt, sandbox.None)
	}
	for _, dir := range c.Hide {
		switch {
		case !filepath.IsAbs(dir):
			bad("hide: %q is not an absolute path to a directory", dir)
		case filepath.IsAbs(c.Root) && (within(c.Root, dir) || within(dir, c.Root)):
			bad("hide: %s holds the workspace or is inside it; hide what is apart from the workspace, and use deny_read for paths inside it", dir)
		}
	}
	if c.Snapshots.WhenNone != HeldRun && c.Snapshots.WhenNone != HeldRefuse {
		bad("snapshots.when_none: %s or %s", HeldRun, HeldRefuse)
	}
	if c.Snapshots.Guard < 0 || c.Snapshots.Guard > c.CallBound/2 {
		bad("snapshots.guard: a time from 0 (the default, 2s) to half the call bound, since a command waits on it")
	}
	if c.HeldCommands != HeldRun && c.HeldCommands != HeldRefuse {
		bad("held_commands: %s or %s", HeldRun, HeldRefuse)
	}
	if c.CallBound < time.Second || c.CallBound > 10*time.Minute {
		bad("call_bound: between 1s and 10m")
	}
	if c.Shell.KillAfter < 0 || c.Shell.MaxTimeout < 0 {
		bad("shell: a duration is not negative")
	}
	if c.Shell.CallerEnv && c.Sandbox == sandbox.None {
		bad("shell.caller_env: environment values for a call are refused with sandbox: none. An unconfined command runs as the daemon's user and reads whatever the daemon reads, " +
			"so nothing would keep a call's values from a command while the call holds them; choose a confinement, or remove the setting")
	}
	for _, name := range c.Protect {
		if !files.ProtectedName(name) {
			bad("protect: %q is not the name of a file or a directory (a name, not a path or a pattern)", name)
		}
	}
	if f := tokenHeaderFault(c.TokenHeader); f != "" {
		bad("token_header: %s", f)
	}
	if c.Setup == "" {
		faults = append(faults, c.Git.faults(c)...)
	}
	if err := c.policy().Validate(); err != nil {
		bad("%v", err)
	}
	if len(faults) == 0 {
		return nil
	}
	return errors.New("the configuration is not valid:\n  " + strings.Join(faults, "\n  "))
}

// maxTokenHeader is the longest name token_header may have.
const maxTokenHeader = 64

// tokenHeaderFault says what is wrong with a name for token_header, "" when
// it is fit. The name is canonical already.
func tokenHeaderFault(name string) string {
	switch {
	case name == "":
		return ""
	case strings.TrimSpace(name) == "":
		return "the name is empty; leave the setting out to read the token from Authorization only"
	case len(name) > maxTokenHeader:
		return fmt.Sprintf("%d characters, and at most %d", len(name), maxTokenHeader)
	}
	for i := 0; i < len(name); i++ {
		if !tokenChar(name[i]) {
			return fmt.Sprintf("%q is not an HTTP header's name: it has letters, digits and the marks ! # $ %% & ' * + - . ^ _ ` | ~ only, with no space or colon", name)
		}
	}
	lower := strings.ToLower(name)
	switch {
	case lower == "authorization":
		return "Authorization is read already, with Bearer before the token; name another header"
	case strings.HasPrefix(lower, "x-amzn-"), strings.HasPrefix(lower, "x-amz-"):
		return fmt.Sprintf("%s is a header of AWS's own (X-Amz-, X-Amzn-); name another, such as X-Workspace-Token", name)
	}
	return ""
}

// tokenChar is a character of an HTTP field name (RFC 9110, a token).
func tokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// Socket is the path of the Unix socket the configuration listens on, ""
// when it listens on a loopback address.
func (c Config) Socket() string {
	path, ok := strings.CutPrefix(c.Listen, "unix:")
	if !ok {
		return ""
	}
	return path
}

// Listen opens the listener the configuration names. A socket's file is
// readable and writable by the daemon's user and group and nobody else; who
// may reach it is who may enter its directory. A socket file a daemon left
// behind, which nobody listens on, is removed first.
func (c Config) Listener() (net.Listener, error) {
	sock := c.Socket()
	if sock == "" {
		return net.Listen("tcp", c.Listen)
	}
	if fi, err := os.Lstat(sock); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s is there and is not a socket", sock)
		}
		if conn, err := net.Dial("unix", sock); err == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("something is listening on %s already", sock)
		}
		if err := os.Remove(sock); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// within says path is dir or inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// policy is the engine's policy for the configuration. Nothing is pushed:
// the first daemon holds no credential.
func (c Config) policy() engine.Policy {
	p := engine.Policy{Push: engine.PushNone, Sandbox: c.Sandbox, Allow: c.Allow, Env: c.Env, DenyRead: c.DenyRead}
	if c.Shell.KillAfter > 0 || c.Shell.MaxTimeout > 0 {
		p.Shell = &engine.Shell{Timeout: engine.Duration(c.Shell.KillAfter), MaxTimeout: engine.Duration(c.Shell.MaxTimeout)}
		if c.Shell.KillAfter > 0 {
			p.Shell.OnTimeout = engine.OnTimeoutKill
		}
	}
	return p
}
