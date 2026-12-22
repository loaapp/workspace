package daemon

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/tool"
	"golang.org/x/text/unicode/norm"
)

// Setup at first use (docs/serve.md, "Setup at first use"). With
// `setup: first_call` the daemon starts with an empty root and no engine, and
// the embedder that holds its token places the workspace with one call, PUT
// /control/setup, whose body is the spec: the remote, where to begin, the
// branch, the author, what a command may reach, and the credential to clone
// with. The daemon clones the remote into the root, builds the engine over
// the clone, proves its confinement and opens its MCP route. GET
// /control/status says where it is; it never calls out.
//
//	unplaced   nothing was asked of it yet
//	placing    the clone is being made (or, after a restart, waits for the
//	           spec to be sent again with a credential: need: credential)
//	proving    the clone is there and the confinement is being tried
//	ready      the MCP route is open
//	failed     the placement or the proof failed; refusal says why, and the
//	           same spec sent again tries again
//
// What the spec may set is the work, its limits and a policy that only
// tightens: paths nobody reads (deny_read) and names nobody writes (protect).
// What it may not is the confinement, which the daemon proves and the image's owner decides:
// a spec that names any of it is refused whole.

// The states of a workspace that is placed by the first call.
const (
	stateUnplaced = "unplaced"
	statePlacing  = "placing"
	stateProving  = "proving"
	stateReady    = "ready"
	stateFailed   = "failed"
)

// The states a record of a setup holds: the clone was begun, or it was made.
const (
	recordPlacing = "placing"
	recordPlaced  = "placed"
)

const (
	// setupFile is the record of the setup under the data directory.
	setupFile = "setup.json"
	// SpecVersion is the version of the spec this daemon takes.
	SpecVersion = 1
	// maxStatusWait is the longest wait a status takes: the bound of
	// docs/workspace-1.md §3.9, past which a silent response is not safe.
	maxStatusWait = 25 * time.Second
	// placeBound bounds a clone.
	placeBound = 15 * time.Minute
)

// The bounds of the policy a spec carries. A description prints none of it,
// but a spec is a caller's word and is bounded as one.
const (
	// maxPolicyEntries bounds the patterns of deny_read and the names of protect.
	maxPolicyEntries = 128
	// maxPolicyChars bounds one pattern or name.
	maxPolicyChars = 256
)

// The values of existing_branch.
const (
	ExistingRefuse = "refuse"
	ExistingOpen   = "open"
)

// Spec is what places a workspace: the body of PUT /control/setup, less the
// credential, which is never kept. A spec that is the same one again is the
// same setup.
type Spec struct {
	Version int    `json:"version"`
	Remote  string `json:"remote"`
	// Ref is where the branch begins when the remote has none of its name
	// (the remote's default branch when empty).
	Ref    string     `json:"ref,omitempty"`
	Branch string     `json:"branch"`
	Author specAuthor `json:"author"`
	// Allow and Limits replace the configuration's where the spec gives them.
	Allow  []string    `json:"allow"`
	Limits *specLimits `json:"limits,omitempty"`
	Push   string      `json:"push,omitempty"`
	// SaveBranch is the ref a save (POST /control/save) pushes to, where it is
	// set, instead of Branch: a save is not reviewed work, and the branch is
	// written only by a push the policy allows. A branch name of its own, not
	// Branch and not Ref. Empty: a save pushes Branch. It is part of the spec's
	// identity, and a rebuild that opens the branch again begins from it first.
	SaveBranch string `json:"save_branch,omitempty"`
	// DenyRead and Protect are added to the configuration's own, never in
	// place of them: patterns of paths no tool and no command reads, and names
	// of files and directories no tool and no command writes. Both are part of
	// the spec's identity.
	DenyRead []string `json:"deny_read,omitempty"`
	Protect  []string `json:"protect,omitempty"`
	// ExistingBranch is what is done where the remote already has the branch:
	// refuse (the default), which fails the placement, or open, which opens the
	// tree at its head. It is an instruction for a placement, read at each, and
	// no part of the spec's identity; the record keeps the last one used.
	ExistingBranch string `json:"existing_branch,omitempty"`
	// TokenSHA256 is no part of the spec's identity, as the credential is none:
	// the same spec with another hash rotates the token.
	TokenSHA256 string `json:"token_sha256,omitempty"`
}

type specAuthor struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type specLimits struct {
	QuotaBytes int64      `json:"quota_bytes,omitempty"`
	Shell      *specShell `json:"shell,omitempty"`
}

type specShell struct {
	KillAfter  string `json:"kill_after,omitempty"`
	MaxTimeout string `json:"max_timeout,omitempty"`
}

// specBody is the body as it arrives: the spec, and the credential.
type specBody struct {
	Spec
	Credential json.RawMessage `json:"credential,omitempty"`
}

// specFields are what a spec may name; confinement are what it may not, said
// apart so that the refusal says why.
var (
	specFields  = []string{"version", "remote", "ref", "branch", "author", "allow", "limits", "push", "save_branch", "deny_read", "protect", "existing_branch", "token_sha256", "credential"}
	confinement = []string{"sandbox", "listen", "data", "root", "hide", "held_commands", "secrets", "platform"}
)

// specFault is what is wrong with a spec: the field, and in words what and
// what would fit. It never holds a value of the spec.
type specFault struct{ field, reason, next string }

func (f *specFault) refusal() *tool.Refusal {
	return controlRefusal(contract.CodeParams, f.reason, "nothing was done", f.next, tool.RetryNo, map[string]any{"field": f.field})
}

func faultOf(field, reason, next string) *specFault { return &specFault{field, reason, next} }

// parseSpecBody reads the request's body: one JSON object of the spec's
// fields and nothing else, each of its kind.
func parseSpecBody(raw []byte) (specBody, *specFault) {
	var out specBody
	dec := json.NewDecoder(bytes.NewReader(raw))
	var fields map[string]json.RawMessage
	if err := dec.Decode(&fields); err != nil || dec.More() || fields == nil {
		return out, faultOf("body", "the body is not one JSON object holding the spec", "send the spec as one JSON object: {version, remote, branch, author, ...}")
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch {
		case slices.Contains(specFields, name):
		case slices.Contains(confinement, name):
			return out, faultOf(name, "the spec does not set the confinement: "+name+" is the daemon's own, proved at its start and decided by whoever runs it",
				"send the spec without it; the spec's own parts are "+strings.Join(specFields, ", "))
		default:
			return out, faultOf(name, "the spec has a part that is not one of its own: "+name, "send the spec with only "+strings.Join(specFields, ", "))
		}
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		var typed *json.UnmarshalTypeError
		if errors.As(err, &typed) && typed.Field != "" {
			return specBody{}, faultOf(typed.Field, "the spec's "+typed.Field+" is not of the kind the spec says", "send it as docs/serve.md says")
		}
		return specBody{}, faultOf("body", "the spec has a part that is not of the kind the spec says", "send the spec as docs/serve.md says")
	}
	if f := out.Spec.check(); f != nil {
		return specBody{}, f
	}
	return out, nil
}

// unreadable says a name git would read as an option or cannot hold.
func unreadable(name string) bool {
	return name == "" || len(name) > 255 || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t\r\n\x00")
}

// check says what is wrong with the spec, and puts it in its one form: a
// push that is left out is none, a hash is in lower case.
func (s *Spec) check() *specFault {
	switch {
	case s.Version == 0:
		return faultOf("version", "the spec has no version", fmt.Sprintf("send version %d", SpecVersion))
	case s.Version != SpecVersion:
		return faultOf("version", fmt.Sprintf("this workspace takes version %d of the spec", SpecVersion), fmt.Sprintf("send version %d", SpecVersion))
	case s.Remote == "":
		return faultOf("remote", "the spec has no remote", "send the remote the workspace is cloned from, an https URL with no user in it")
	case len(s.Remote) > engine.MaxRemoteURL:
		return faultOf("remote", fmt.Sprintf("the remote is longer than %d characters: git_fetch's description says it", engine.MaxRemoteURL), "send a shorter remote")
	}
	if err := (gitws.Remote{URL: s.Remote}).Valid(); err != nil {
		return faultOf("remote", "the remote is not an https URL with no user, query or fragment in it", "send the remote the workspace is cloned from, an https URL with no user in it")
	}
	if s.Ref != "" && unreadable(s.Ref) {
		return faultOf("ref", "the ref is not a branch, a tag or a commit git can be given", "send a ref, or none for the remote's default branch")
	}
	switch {
	case s.Branch == "":
		return faultOf("branch", "the spec has no branch", "send the branch the workspace works on, a branch of its own")
	case unreadable(s.Branch):
		return faultOf("branch", "the branch is not a branch name git can be given", "send the branch the workspace works on")
	case s.Ref != "" && (s.Branch == s.Ref || s.Branch == strings.TrimPrefix(s.Ref, "refs/heads/")):
		return faultOf("branch", "a workspace works on a branch of its own, not on the ref it begins from", "send a branch that is not the ref")
	}
	switch {
	case s.Author == (specAuthor{}):
		return faultOf("author", "the spec has no author", "send the author of the workspace's commits as {name, email}")
	case strings.TrimSpace(s.Author.Name) == "" || len([]rune(s.Author.Name)) > engine.MaxAuthorName:
		return faultOf("author.name", fmt.Sprintf("the author's name is a name of at most %d characters", engine.MaxAuthorName), "send the author's name")
	case !strings.Contains(s.Author.Email, "@") || len([]rune(s.Author.Email)) > engine.MaxAuthorEmail:
		return faultOf("author.email", fmt.Sprintf("the author's email is an address of at most %d characters", engine.MaxAuthorEmail), "send the author's email")
	}
	switch {
	case s.SaveBranch == "":
	case unreadable(s.SaveBranch) || strings.Contains(s.SaveBranch, "..") || strings.HasPrefix(s.SaveBranch, "refs/") || strings.HasSuffix(s.SaveBranch, "/") || strings.HasSuffix(s.SaveBranch, ".lock"):
		return faultOf("save_branch", "the save branch is not a branch name git can be given", "send the ref saves go to as a plain branch name such as arbor/save/s_12/api, or leave it out")
	case s.SaveBranch == s.Branch || strings.TrimPrefix(s.SaveBranch, "heads/") == s.Branch:
		return faultOf("save_branch", "the save branch is the branch itself: a save must not write the branch the work is delivered on", "send a ref of its own for saves, or leave it out")
	case s.Ref != "" && (s.SaveBranch == s.Ref || s.SaveBranch == strings.TrimPrefix(s.Ref, "refs/heads/")):
		return faultOf("save_branch", "the save branch is the ref the branch begins from: a save must not write it", "send a ref of its own for saves, or leave it out")
	}
	switch s.Push {
	case "":
		s.Push = PushNone
	case PushBranch, PushNone:
	default:
		return faultOf("push", "push is branch or none", "send push as branch, or leave it out for none")
	}
	switch s.ExistingBranch {
	case "":
		s.ExistingBranch = ExistingRefuse
	case ExistingRefuse, ExistingOpen:
	default:
		return faultOf("existing_branch", "existing_branch is refuse or open", "send existing_branch as open to resume a branch the remote has, or leave it out")
	}
	if s.TokenSHA256 != "" {
		raw, err := hex.DecodeString(s.TokenSHA256)
		if err != nil || len(raw) != 32 {
			return faultOf("token_sha256", "token_sha256 is the SHA-256 of the token, as 64 hexadecimal characters", "send the hash of the token callers are to present, or none")
		}
		s.TokenSHA256 = hex.EncodeToString(raw)
	}
	for _, host := range s.Allow {
		if strings.TrimSpace(host) == "" || len(host) > engine.MaxHost {
			return faultOf("allow", fmt.Sprintf("a host in allow is a name of at most %d characters", engine.MaxHost), "send the hosts a command may reach")
		}
	}
	if l := s.Limits; l != nil {
		if l.QuotaBytes < 0 {
			return faultOf("limits.quota_bytes", "the quota is not negative", "send the bytes the tree may hold, or 0 for the engine's default")
		}
		if sh := l.Shell; sh != nil {
			for field, v := range map[string]string{"limits.shell.kill_after": sh.KillAfter, "limits.shell.max_timeout": sh.MaxTimeout} {
				if _, err := parseSpanOf(v); err != nil {
					return faultOf(field, "a time limit is a duration such as 600s, not negative", "send a duration such as 600s")
				}
			}
		}
	}
	return s.checkPolicy()
}

// checkPolicy says what is wrong with the policy the spec adds, and puts it
// in its one form: the lists sorted and each name once, so that the same
// policy in another order is the same setup, and none left out is none. A
// fault names the field and never says a value.
func (s *Spec) checkPolicy() *specFault {
	var f *specFault
	if s.DenyRead, f = policyList("deny_read", "a pattern of a path no tool reads", s.DenyRead, true); f != nil {
		return f
	}
	if _, err := files.HiddenMatcher(s.DenyRead); err != nil {
		return faultOf("deny_read", "a deny_read pattern is not a glob the engine reads", "send patterns such as secrets/** or *.pem")
	}
	if s.Protect, f = policyList("protect", "the name of a file or a directory", s.Protect, false); f != nil {
		return f
	}
	for _, name := range s.Protect {
		if !files.ProtectedName(name) {
			return faultOf("protect", "a protect entry is the name of a file or a directory: not a path and not a pattern", "send names such as deploy.yaml or .release")
		}
	}
	return nil
}

// policyList is a list of the policy in its one form, or what is wrong with
// it: each entry composed (NFC, as the engine reads a rule), with no white
// space around it, none of what could end a pattern in the sandbox's profile
// (a quote, a control character: files.PatternFault), and, for a glob, with a
// leading slash dropped where the pattern is anchored by another slash and a
// trailing slash dropped, as the engine reads it; sorted, each once.
func policyList(field, what string, in []string, glob bool) ([]string, *specFault) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxPolicyEntries {
		return nil, faultOf(field, fmt.Sprintf("%s takes at most %d entries", field, maxPolicyEntries), "send fewer, or a pattern that covers them")
	}
	out := make([]string, 0, len(in))
	for _, x := range in {
		switch {
		case strings.TrimSpace(x) == "":
			return nil, faultOf(field, "an empty entry of "+field+" names nothing", "send "+what+" in each entry")
		case strings.TrimFunc(x, unicode.IsSpace) != x:
			return nil, faultOf(field, "an entry of "+field+" has white space before or after it, which would match nothing", "send each entry with none")
		case utf8.RuneCountInString(x) > maxPolicyChars:
			return nil, faultOf(field, fmt.Sprintf("an entry of %s is at most %d characters", field, maxPolicyChars), "send a shorter entry")
		case files.PatternFault(x) != "":
			return nil, faultOf(field, "an entry of "+field+" holds a quote or a control character, which no pattern or name may", "send "+what+" without one")
		}
		x = norm.NFC.String(x)
		if glob {
			x = strings.TrimSuffix(x, "/")
			if rest, ok := strings.CutPrefix(x, "/"); ok && strings.Contains(rest, "/") {
				x = rest
			}
			if x == "" {
				return nil, faultOf(field, "an entry of "+field+" names nothing", "send "+what+" in each entry")
			}
		}
		out = append(out, x)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// parseSpanOf is a duration as the spec writes one: empty is none.
func parseSpanOf(v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err == nil && d < 0 {
		err = errors.New("negative")
	}
	return d, err
}

// diff names the parts in which two specs differ, never their values. Two
// specs that differ in nothing are the same setup.
func (s Spec) diff(o Spec) []string {
	var out []string
	add := func(name string, differ bool) {
		if differ {
			out = append(out, name)
		}
	}
	add("version", s.Version != o.Version)
	add("remote", s.Remote != o.Remote)
	add("ref", s.Ref != o.Ref)
	add("branch", s.Branch != o.Branch)
	add("author", s.Author != o.Author)
	// an empty list is a list: it is not the configuration's own
	add("allow", !slices.Equal(s.Allow, o.Allow) || (s.Allow == nil) != (o.Allow == nil))
	add("limits", mustJSON(s.Limits) != mustJSON(o.Limits))
	add("push", s.Push != o.Push)
	add("save_branch", s.SaveBranch != o.SaveBranch)
	// the lists are in their one form (checkPolicy), so equal is the same policy
	add("deny_read", !slices.Equal(s.DenyRead, o.DenyRead))
	add("protect", !slices.Equal(s.Protect, o.Protect))
	return out
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// withSpec is the configuration of a workspace placed by the spec: the
// author, the remote and the push are the spec's, the credential is the
// caller's, and the hosts and the limits are the spec's where it gives them.
// What the spec cannot say is the file's.
func (c Config) withSpec(s Spec) Config {
	c.Author = Author{Name: s.Author.Name, Email: s.Author.Email}
	if s.Allow != nil {
		c.Allow = slices.Clone(s.Allow)
	}
	if l := s.Limits; l != nil {
		c.quota = l.QuotaBytes
		if sh := l.Shell; sh != nil {
			c.Shell.KillAfter, _ = parseSpanOf(sh.KillAfter)
			c.Shell.MaxTimeout, _ = parseSpanOf(sh.MaxTimeout)
		}
	}
	// the policy only adds: the configuration's own always applies
	c.DenyRead = mergeList(c.DenyRead, s.DenyRead)
	c.Protect = mergeList(c.Protect, s.Protect)
	c.Git = GitConfig{Remote: s.Remote, Push: s.Push, CallerCredential: true, CallerCredentialMaxLife: c.Git.CallerCredentialMaxLife}
	c.saveBranch = s.SaveBranch
	return c
}

// mergeList is the configuration's list and the spec's, the first untouched
// and nothing twice.
func mergeList(base, add []string) []string {
	out := slices.Clone(base)
	for _, x := range add {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// ---- the record --------------------------------------------------------------------------------

// setupRecord is what the daemon keeps of a setup, in the data directory: the
// spec less any credential, how far it got, and how the branch opened. It
// holds nothing a caller sent but the spec: a restart is told the rest again.
type setupRecord struct {
	State string `json:"state"`
	Spec  Spec   `json:"spec"`
	// Root is the directory the daemon placed the workspace in: the daemon
	// empties it only if the record names it and the tree is a clone's (mayEmpty).
	Root string `json:"root"`
	// PlacementID is the id of this placement, written into the marker the clone
	// leaves; Replaces the id of the placement whose tree this one may empty. A
	// marker that holds neither is another placement's, and its tree is not
	// the daemon's to empty.
	PlacementID string          `json:"placement_id"`
	Replaces    string          `json:"replaces,omitempty"`
	OpenedFrom  string          `json:"opened_from,omitempty"`
	Restored    *restoredRecord `json:"restored,omitempty"`
	// EverReady says the workspace was ready once: from then on a tool may have
	// run, and the workspace is never placed again.
	EverReady bool `json:"ever_ready,omitempty"`
}

// restoredRecord is what `workspace` says of a tree built again from a
// saved branch.
type restoredRecord struct {
	From    string    `json:"from"`
	At      string    `json:"at"`
	SavedAt time.Time `json:"saved_at"`
}

func (r *restoredRecord) engine() *engine.Restored {
	if r == nil {
		return nil
	}
	return &engine.Restored{From: r.From, At: r.At, SavedAt: r.SavedAt}
}

// readSetupRecord reads the record, nil where there is none.
func readSetupRecord(data string) (*setupRecord, error) {
	raw, err := os.ReadFile(filepath.Join(data, setupFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	invalid := func(why string) error {
		return fmt.Errorf("%s under the data directory is not valid (%s): it is the daemon's own record of the workspace it placed; remove it only if the tree at the root is not the daemon's", setupFile, why)
	}
	if err != nil {
		return nil, fmt.Errorf("the setup's record could not be read: %w", err)
	}
	var rec setupRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return nil, invalid("it does not read")
	}
	if rec.State != recordPlacing && rec.State != recordPlaced {
		return nil, invalid("its state is neither " + recordPlacing + " nor " + recordPlaced)
	}
	if f := rec.Spec.check(); f != nil {
		return nil, invalid("its spec: " + f.field)
	}
	if rec.Root == "" || rec.PlacementID == "" {
		return nil, invalid("it names no root, or no placement")
	}
	return &rec, nil
}

// writeSetupRecord keeps the record: private, beside the file and renamed
// over it, so that a reader never reads half of one.
func writeSetupRecord(data string, rec setupRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(data, ".setup-*")
	if err != nil {
		return fmt.Errorf("the setup's record could not be written: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(raw, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(data, setupFile))
	}
	if err != nil {
		return fmt.Errorf("the setup's record could not be written: %w", err)
	}
	return nil
}

// ---- the state ---------------------------------------------------------------------------------

// setupState is where the workspace stands. A workspace that is not placed
// by the first call is ready as it starts.
type setupState struct {
	mu      sync.Mutex
	enabled bool
	state   string
	// spec is the spec of the record or of the placement in flight, nil
	// where there is neither; placed says the clone was made.
	spec   *Spec
	placed bool
	// rec is the record as it is kept; everReady says the workspace was ready
	// once (the record says so too)
	rec       setupRecord
	everReady bool
	// active says a goroutine is at work: placing or proving.
	active bool
	// adopted says a placement an earlier run made was found at the start and
	// is to be proved when the daemon serves.
	adopted    bool
	openedFrom string
	restored   *restoredRecord
	refusal    *tool.Refusal
	changed    chan struct{}
	// denyRead and protect are how many entries the configuration's own lists
	// hold: what the status counts beside the spec's.
	denyRead, protect int
}

func (s *setupState) init(enabled bool, denyRead, protect int) {
	s.enabled = enabled
	s.denyRead, s.protect = denyRead, protect
	s.changed = make(chan struct{})
	s.state = stateReady
	if enabled {
		s.state = stateUnplaced
	}
}

// touch tells whoever waits that something changed. mu is held.
func (s *setupState) touch() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// statusView is the answer of GET /control/status.
type statusView struct {
	// EngineVersion is the build's own version: the tag of a release build,
	// "dev" for one that was not stamped. Contract is the contract it serves.
	EngineVersion string `json:"engine_version"`
	Contract      string `json:"contract"`
	State         string `json:"state"`
	Branch        string `json:"branch,omitempty"`
	OpenedFrom    string `json:"opened_from,omitempty"`
	// Restored names the ref the tree was opened at and where it was, where it was built
	// again from work an earlier host saved (opened_from remote_branch or save_branch).
	Restored *restoredView `json:"restored,omitempty"`
	Need     string        `json:"need,omitempty"`
	// ExistingBranch is, while a placement is in flight, the instruction it began with.
	ExistingBranch string        `json:"existing_branch,omitempty"`
	Refusal        *tool.Refusal `json:"refusal,omitempty"`
	// Policy is the shape of the policy the workspace is placed under, once a
	// spec is taken. It is counts and never a pattern or a name: what a hidden path is called is itself what is hidden, and the
	// status is read by whoever holds the token, which is not who the tools are
	// for. The caller knows what it sent; the status says that it is in force.
	Policy *policyView `json:"policy,omitempty"`
}

// restoredView is the ref a restored tree opened at, and its head.
type restoredView struct {
	From string `json:"from"`
	At   string `json:"at"`
}

// policyView is the shape of the policy in force: how many entries the
// configuration holds and how many the spec added to them.
type policyView struct {
	DenyRead listCount `json:"deny_read"`
	Protect  listCount `json:"protect"`
}

// listCount is how many entries of a list are the configuration's, and how
// many the spec's.
type listCount struct {
	Configured int `json:"configured"`
	Spec       int `json:"spec"`
}

func (s *setupState) viewLocked() statusView {
	v := statusView{State: s.state}
	if !s.enabled {
		return v
	}
	if s.spec != nil {
		v.Branch = s.spec.Branch
		v.Policy = &policyView{
			DenyRead: listCount{Configured: s.denyRead, Spec: len(s.spec.DenyRead)},
			Protect:  listCount{Configured: s.protect, Spec: len(s.spec.Protect)},
		}
	}
	if s.placed {
		v.OpenedFrom = s.openedFrom
		if s.restored != nil {
			v.Restored = &restoredView{From: s.restored.From, At: s.restored.At}
		}
	}
	if s.active && s.spec != nil {
		v.ExistingBranch = s.spec.ExistingBranch
	}
	if s.state == statePlacing && !s.active {
		// a restart in the middle of a placement: the credential was never kept
		v.Need = "credential"
	}
	if s.state == stateFailed {
		v.Refusal = s.refusal
	}
	return v
}

func (s *setupState) view() statusView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewLocked()
}

// watch is the status now, and a channel that is closed when it changes.
func (s *setupState) watch() (statusView, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewLocked(), s.changed
}

// working says a placement or a proof is in flight.
func (s *setupState) working() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// terminal says there is nothing to wait for: the state changes only if the
// embedder asks.
func terminal(state string) bool { return state == stateReady || state == stateFailed }

// ---- the routes --------------------------------------------------------------------------------

// statusRoute is GET /control/status: where the workspace stands. With
// ?wait=<duration> (at most 25s) it answers when the state changes, or when
// the time is up; one that is ready or failed answers at once, for there is
// nothing to wait for.
func (d *Daemon) statusRoute(ctx context.Context, w http.ResponseWriter, r *http.Request) (int, any, string) {
	var wait time.Duration
	if values := r.URL.Query(); values.Has("wait") {
		var err error
		if wait, err = time.ParseDuration(values.Get("wait")); err != nil || wait < 0 || wait > maxStatusWait {
			code := contract.CodeParams
			return http.StatusBadRequest, controlRefusal(code, "wait is a time from 0s to "+maxStatusWait.String()+", such as 25s", "nothing was done",
				"ask again with a wait in that range, or none", tool.RetryNo, map[string]any{"field": "wait"}), code
		}
	}
	view, changed := d.setup.watch()
	if wait > 0 && !terminal(view.State) {
		if h := d.deps.statusWaiting; h != nil {
			h()
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-changed:
		case <-timer.C:
		case <-ctx.Done():
		case <-d.base.Done():
		}
		view = d.setup.view()
	}
	return http.StatusOK, d.withBuild(view), ""
}

// devVersion is what a build with no stamped version says it is.
const devVersion = "dev"

// withBuild adds to a status the build that answers it and the contract it
// serves, which do not change while it runs.
func (d *Daemon) withBuild(v statusView) statusView {
	v.EngineVersion, v.Contract = d.deps.Version, contract.Name
	if v.EngineVersion == "" {
		v.EngineVersion = devVersion
	}
	return v
}

// begin says the daemon takes work, and counts it: the answer is what ends it,
// nil where the daemon is closing and takes none. It is the one place work is
// counted, under the lock Close takes before it waits, so that no work is
// begun after the wait began.
func (d *Daemon) begin() func() {
	d.lifeMu.Lock()
	defer d.lifeMu.Unlock()
	if d.closing {
		return nil
	}
	d.wg.Add(1)
	return d.wg.Done
}

// specFault is what is wrong with the spec for this daemon: what check says,
// and what the engine would refuse of the workspace it makes, said before
// anything is done and not after the clone.
func (c Config) specFault(s Spec) *specFault {
	if f := s.check(); f != nil {
		return f
	}
	if err := c.withSpec(s).policy().Validate(); err != nil {
		field := "limits"
		if e := fault.As(err); e != nil && len(e.Details) > 0 {
			switch f := e.Details[0].Field; {
			case strings.HasPrefix(f, "shell"):
				field = "limits.shell.kill_after"
			case strings.HasPrefix(f, "allow"):
				field = "allow"
			}
		}
		return faultOf(field, "the engine refuses the workspace this spec makes: its limits or its hosts do not fit together", "send the spec with limits that do")
	}
	return nil
}

// markerFile is the file the clone leaves inside .git, which says the daemon
// made this tree.
const markerFile = "workspace-setup"

// mayEmpty says the daemon may empty the root, which holds something: the
// record names this root, and the tree is one the daemon made, at any point of
// making it. A clone leaves .git alone, then the marker is written before the
// branch is checked out, so a crash at any point leaves a root whose only
// entry is .git or that holds the marker. Anything else is someone's.
func (d *Daemon) mayEmpty(rec setupRecord) bool {
	if rec.Root != d.cfg.Root {
		return false
	}
	if rec.State == recordPlaced && rec.EverReady {
		// a tree that was worked in is never emptied by the daemon, whatever
		// comes to be in the root later: a mount that was late, a snapshot restored
		return false
	}
	if id, err := os.ReadFile(filepath.Join(d.cfg.Root, ".git", markerFile)); err == nil {
		// a marker is some placement's: only this record's, or the one it replaces
		got := strings.TrimSpace(string(id))
		return got != "" && (got == rec.PlacementID || got == rec.Replaces)
	}
	entries, err := os.ReadDir(d.cfg.Root)
	return err == nil && len(entries) == 1 && entries[0].Name() == ".git" && entries[0].IsDir()
}

// saveRecord is the one place the record is written, with st.mu held by the
// caller, and the record it is handed is built from the state, never from a copy
// taken before the lock was let go. It keeps the hash of the token that is on
// the disk unless the write is itself a rotation (newHash): the owner's
// `workspace token new` is never reverted by the daemon. It answers the record
// as it was written, which is what the state then holds.
func (d *Daemon) saveRecord(rec setupRecord, newHash bool) (setupRecord, error) {
	if disk, err := readSetupRecord(d.cfg.Data); err == nil && disk != nil {
		if !newHash || rec.Spec.TokenSHA256 == "" {
			rec.Spec.TokenSHA256 = disk.Spec.TokenSHA256
		}
	}
	return rec, d.writeRecord(rec)
}

// writeRecord keeps the record, through the test's hook when it has one.
func (d *Daemon) writeRecord(rec setupRecord) error {
	if d.deps.failRecord != nil {
		if err := d.deps.failRecord(); err != nil {
			return err
		}
	}
	return writeSetupRecord(d.cfg.Data, rec)
}

// setupRoute is PUT /control/setup: place the workspace the spec names.
func (d *Daemon) setupRoute(ctx context.Context, w http.ResponseWriter, r *http.Request) (int, any, string) {
	if !d.setupMode {
		code := "conflict.setup_not_taken"
		return http.StatusConflict, controlRefusal(code, "this workspace is placed already and takes no setup: its configuration does not say setup: "+SetupFirstCall,
			"nothing was done", "use the workspace as it is: GET /control/status says it is ready", tool.RetryNo, nil), code
	}
	done := d.begin()
	if done == nil {
		code := contract.CodeBusy
		return http.StatusServiceUnavailable, controlRefusal(code, "the daemon is stopping", "nothing was done", "send the setup to the daemon that starts next", tool.RetryYes, nil), code
	}
	launched := false
	defer func() {
		if !launched {
			done()
		}
	}()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		f := faultOf("body", "the body could not be read, or is larger than a spec can be", "send the spec as one JSON object")
		return http.StatusBadRequest, f.refusal(), contract.CodeParams
	}
	body, f := parseSpecBody(raw)
	if f == nil {
		f = d.cfg.specFault(body.Spec)
	}
	if f != nil {
		return http.StatusBadRequest, f.refusal(), contract.CodeParams
	}
	spec := body.Spec
	eff := d.cfg.withSpec(spec)
	er := d.remote(eff, d.log)

	// the credential, judged as a call's is, before anything is done; the call
	// that holds it is let go of unless a placement takes it over
	var call *tool.Call
	handedOver := false
	defer func() {
		if call != nil && !handedOver {
			call.Release()
		}
	}()
	if present := len(bytes.TrimSpace(body.Credential)) > 0 && string(bytes.TrimSpace(body.Credential)) != "null"; present {
		var cred any
		if err := json.Unmarshal(body.Credential, &cred); err != nil {
			f := faultOf("credential", "the credential is not JSON", "send `credential` as an object {remote, token, operations, expires_at}")
			return http.StatusBadRequest, f.refusal(), contract.CodeParams
		}
		var ref *tool.Refusal
		if call, ref = tool.NewCall("setup", map[string]any{tool.MetaCredential: cred}); ref != nil {
			return d.credentialRefusal(ref, "the setup")
		}
		c, _ := call.CallerCredential()
		if !slices.Contains(c.Operations, gitws.OperationFetch) {
			f := faultOf("credential.operations", "the credential does not list git_fetch among its operations, and the clone is made as a fetch is", "send a credential whose operations include git_fetch")
			return http.StatusBadRequest, f.refusal(), contract.CodeParams
		}
		if err := d.checkCaller(gitws.WithOperation(ctx, gitws.OperationFetch), er, c); err != nil {
			e := fault.As(err)
			if e == nil {
				e = fault.Internal("the credential could not be judged", err)
			}
			ref := callerFault(e, "the setup")
			return statusOf(ref.Code), ref, ref.Code
		}
	}

	st := &d.setup
	// a tree the daemon placed is looked at with git before the lock is taken: status and
	// ping answer while it is
	st.mu.Lock()
	seen := st.rec
	mayReprove := st.placed && !st.active && !st.adopted && st.state == stateFailed
	st.mu.Unlock()
	var treeRefusal *tool.Refusal
	if mayReprove {
		treeRefusal = d.checkTree(ctx, seen)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.placed && !st.active && !st.adopted && st.state == stateFailed && rootEmpty(d.cfg.Root) {
		// the root was emptied: the tree is gone, whatever the state says it was
		st.placed = false
	}
	differs := func() (int, any, string) {
		code := "conflict.setup_differs"
		differ := st.spec.diff(spec)
		return http.StatusConflict, controlRefusal(code, "this workspace was set up with another spec, and a workspace that was ready, or is being placed, takes one setup",
			"the parts that differ from the spec it was set up with: "+strings.Join(differ, ", "),
			"send the spec the workspace was set up with, or ask for a new workspace", tool.RetryNo, map[string]any{"fields": differ}), code
	}
	treeExists := func() (int, any, string) {
		code := gitws.CodeTreeExists
		return http.StatusConflict, controlRefusal(code, "the workspace's root holds something that is not the daemon's: it is not a tree the daemon's record names, in the making or made",
			"nothing was cloned and nothing in the root was touched", "empty the root, or start the workspace with its own empty directory", tool.RetryNo, map[string]any{"field": "root"}), code
	}
	status := func() (int, any, string) { return http.StatusOK, st.viewLocked(), "" }
	// the same spec, with another token hash, rotates the token
	rotate := func() (int, any, string, bool) {
		if err := d.rotate(spec.TokenSHA256); err != nil {
			status, body, code := d.internalRoute(err)
			return status, body, code, true
		}
		return 0, nil, "", false
	}
	reprove := func() (int, any, string) {
		// the clone is there and the proof or the build failed: the same spec asks again,
		// over a tree that is still the one the daemon placed
		if !mayReprove || !(st.placed && !st.active && !st.adopted && st.state == stateFailed) {
			// the state changed while the tree was looked at: nothing is decided on
			// what was seen before
			code := contract.CodeBusy
			return http.StatusServiceUnavailable, controlRefusal(code, "the workspace's state changed while its tree was being looked at", "nothing was done",
				"send the same spec again", tool.RetryYes, nil), code
		}
		if treeRefusal != nil {
			st.state, st.refusal = stateFailed, treeRefusal
			st.touch()
			return statusOf(treeRefusal.Code), treeRefusal, treeRefusal.Code
		}
		if st, body, code, bad := rotate(); bad {
			return st, body, code
		}
		st.active, st.refusal = true, nil
		st.state = stateProving
		st.touch()
		launched = true
		go func() {
			defer done()
			d.buildAndProve(spec, eff)
		}()
		return http.StatusAccepted, st.viewLocked(), ""
	}
	switch {
	case st.active || st.adopted:
		// a setup is under way, or a placement an earlier run made is about to be
		// proved: the same spec is the status, another is refused
		if len(st.spec.diff(spec)) > 0 {
			return differs()
		}
		if st, body, code, bad := rotate(); bad {
			return st, body, code
		}
		return status()
	case st.everReady:
		// a tool may have run: the workspace is placed once
		if len(st.spec.diff(spec)) > 0 {
			return differs()
		}
		if st.state == stateReady {
			if status, body, code, bad := rotate(); bad {
				return status, body, code
			}
			return d.statusOnly()
		}
		if st.placed {
			return reprove()
		}
		// ready once, and its tree is gone with its volume: the same spec places it again
	case st.placed && st.spec != nil && len(st.spec.diff(spec)) == 0 && st.state == stateFailed:
		return reprove()
	}
	// not ready yet, or ready once and without its tree, and nothing at work: a
	// first setup, one begun again after a failure, a different one before the
	// workspace was ever ready, or one a restart interrupted. No tool has run
	// since the workspace was placed, so what the daemon made is placed again,
	// and only what it made: the root must be empty, or the record must name it
	// and its tree be a clone's, at any point of the making.
	switch {
	case rootEmpty(d.cfg.Root):
	case st.spec == nil || !d.mayEmpty(st.rec):
		return treeExists()
	}
	rec := setupRecord{State: recordPlacing, Spec: spec, Root: d.cfg.Root, EverReady: st.everReady, PlacementID: d.deps.IDs.NewID()}
	if st.spec != nil {
		// the placement whose tree is on the disk, not the last the record named: one that
		// failed before it emptied the root has left the tree of the one before it
		if id, err := os.ReadFile(filepath.Join(d.cfg.Root, ".git", markerFile)); err == nil {
			rec.Replaces = strings.TrimSpace(string(id))
		}
	}
	// the record first, then the token: a record that cannot be written leaves
	// the token that opens the daemon as it was
	asked := spec.TokenSHA256
	rec, err = d.saveRecord(rec, true)
	if err != nil {
		return d.internalRoute(err)
	}
	spec.TokenSHA256 = rec.Spec.TokenSHA256
	if err := d.replaceToken(asked); err != nil {
		d.rollBack(&spec, rec)
		return d.internalRoute(err)
	}
	st.spec, st.rec, st.placed, st.active, st.openedFrom, st.restored, st.refusal = &spec, rec, false, true, "", nil, nil
	st.state = statePlacing
	st.touch()
	handedOver, launched = true, true
	go func() {
		defer done()
		d.place(spec, eff, er, call)
	}()
	return http.StatusAccepted, st.viewLocked(), ""
}

// statusOnly answers the status as it is, with the lock held.
func (d *Daemon) statusOnly() (int, any, string) {
	return http.StatusOK, d.setup.viewLocked(), ""
}

// rollBack puts the record as it was after a write of rec that the token's
// swap did not follow. st.mu is held. Where it cannot be put back, what the
// state names is what the disk holds: the state never names a spec the
// record does not.
func (d *Daemon) rollBack(spec *Spec, rec setupRecord) {
	st := &d.setup
	var err error
	if st.spec != nil {
		err = d.writeRecord(st.rec)
	} else if rerr := os.Remove(filepath.Join(d.cfg.Data, setupFile)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		err = rerr
	}
	if err != nil {
		d.log.Error("the setup's record could not be put back as it was; the workspace is as the record says", slog.Any("error", err))
		st.spec, st.rec = spec, rec
		st.placed = false
		st.touch()
	}
}

// rotate makes the hash a request's spec carries the one callers present, when
// it is another than the setup's: the record first, then the token, and the
// state names what the record does. st.mu is held.
func (d *Daemon) rotate(hash string) error {
	st := &d.setup
	if hash == "" || hash == st.spec.TokenSHA256 {
		return nil
	}
	next := st.rec
	next.Spec.TokenSHA256 = hash
	next, err := d.saveRecord(next, true)
	if err != nil {
		return err
	}
	if err := d.replaceToken(hash); err != nil {
		if rerr := d.writeRecord(st.rec); rerr != nil {
			d.log.Error("the setup's record could not be put back as it was; it holds the new hash", slog.Any("error", rerr))
			st.rec = next
			spec := next.Spec
			st.spec = &spec
		}
		return err
	}
	st.rec = next
	spec := next.Spec
	st.spec = &spec
	return nil
}

// internalRoute is a route's failure of the daemon's own, in the words of a
// refusal and with nothing of the error but that it was.
func (d *Daemon) internalRoute(err error) (int, any, string) {
	d.log.Error("a setup could not be taken", slog.Any("error", err))
	code := contract.CodeInternal
	return http.StatusInternalServerError, controlRefusal(code, "the daemon could not keep what the setup needs kept", "nothing was placed", "ask the workspace's owner to read the daemon's log", tool.RetryYes, nil), code
}

// rootEmpty says the directory holds nothing.
func rootEmpty(root string) bool {
	entries, err := os.ReadDir(root)
	return err == nil && len(entries) == 0
}

// replaceToken makes the hash a spec gives the one callers present, kept
// where the start's was; none leaves the start's.
func (d *Daemon) replaceToken(hash string) error {
	if hash == "" {
		return nil
	}
	sum, err := hex.DecodeString(hash)
	if err != nil {
		return err
	}
	if d.deps.failToken != nil {
		if err := d.deps.failToken(); err != nil {
			return err
		}
	}
	if err := writeTokenHash(d.cfg.Data, sum); err != nil {
		return err
	}
	d.tokenMu.Lock()
	d.token = sum
	d.tokenMu.Unlock()
	return nil
}

// ---- the placement -----------------------------------------------------------------------------

// placeContext is the context a clone has: the daemon's, bounded.
func (d *Daemon) placeContext() (context.Context, context.CancelFunc) {
	if d.deps.placeCtx != nil {
		return d.deps.placeCtx(d.base)
	}
	return context.WithTimeout(d.base, placeBound)
}

// discardEngine closes an engine that was built over a clone that is to be
// made again. It was never ready: no tool ran and no process was started.
func (d *Daemon) discardEngine(ctx context.Context) {
	if b := d.built.Swap(nil); b != nil {
		_ = b.engine.Close(ctx, "the workspace is placed again")
	}
}

// place clones the remote into the root, then builds and proves. It runs on
// a goroutine the daemon's stop ends; a stop leaves the record as it was, and
// a restart is then told to send the spec again.
func (d *Daemon) place(spec Spec, eff Config, er *engine.Remote, call *tool.Call) {
	if call != nil {
		defer call.Release()
	}
	ctx, cancel := d.placeContext()
	defer cancel()
	d.discardEngine(ctx)
	if err := d.clone(ctx, spec, eff, er, call); err != nil {
		if d.base.Err() != nil {
			d.idle()
			return
		}
		ref := placeFailure(err)
		d.log.Warn("the setup's clone failed", slog.String("refused", ref.Code), slog.String("reason", ref.Reason))
		d.fail(ref)
		return
	}
	d.buildAndProve(spec, eff)
}

// clone makes the clone and keeps the record of it. The root is emptied
// first: it is the root the daemon verified empty, and it holds what an
// attempt that the daemon's record names left.
func (d *Daemon) clone(ctx context.Context, spec Spec, eff Config, er *engine.Remote, call *tool.Call) error {
	git, err := lookPath("git", eff.Path)
	if err != nil {
		return fault.New(gitws.CodeUnavailable, "git is not on the daemon's path ("+eff.Path+")").WithRetryable(false)
	}
	g, err := gitws.New(gitws.Options{Runner: gitws.Exec{Path: git}, Home: filepath.Join(eff.Data, "git"), Clock: d.deps.Clock, PATH: eff.Path, Hidden: gitws.HidesNothing})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		// its time is up, or the daemon is stopping: nothing is taken away for a clone that will not be made
		return fault.Unavailable("the clone's time was over before it began", err)
	}
	// the root is emptied only if it is empty, or is the clone the record names, at any
	// point of the making of it (decided when the setup was taken; looked at again here)
	d.setup.mu.Lock()
	rec := d.setup.rec
	d.setup.mu.Unlock()
	if !rootEmpty(eff.Root) && !d.mayEmpty(rec) {
		return fault.Conflict(gitws.CodeTreeExists, "the root holds something that is not a tree the daemon placed")
	}
	if err := gitws.EmptyOut(eff.Root); err != nil {
		return fault.Conflict(gitws.CodeTreeExists, "what an earlier attempt left in the root could not be taken away")
	}
	cctx := ctx
	if call != nil {
		cctx = tool.WithCall(ctx, call)
	}
	existing := gitws.ExistingRefuse
	if spec.ExistingBranch == ExistingOpen {
		existing = gitws.ExistingOpen
	}
	cloned, err := g.CloneFrom(cctx, gitws.Remote{URL: er.URL, PlainHTTP: er.Loopback, Credential: er.Credential},
		gitws.CloneRequest{Dir: eff.Root, Ref: spec.Ref, Branch: spec.Branch, SaveBranch: spec.SaveBranch, Existing: existing,
			// what says the daemon made this tree, written before the branch is
			// checked out: a crash at any point leaves .git alone or the marker
			AfterClone: func(dir string) error {
				if err := os.WriteFile(filepath.Join(dir, ".git", markerFile), []byte(rec.PlacementID+"\n"), 0o600); err != nil {
					return fault.Internal("the clone's marker could not be written", err)
				}
				return nil
			}})
	if err != nil {
		return err
	}
	if h := d.deps.afterClone; h != nil {
		h()
	}
	// the record is read, changed and written under the lock, from what the state
	// holds now: a rotation that came while the clone was finishing is in it
	d.setup.mu.Lock()
	defer d.setup.mu.Unlock()
	rec = d.setup.rec
	rec.State, rec.OpenedFrom = recordPlaced, cloned.OpenedFrom
	rec.Restored = nil
	if cloned.OpenedFrom == gitws.OpenedFromRemoteBranch || cloned.OpenedFrom == gitws.OpenedFromSaveBranch {
		// From is the ref the tree opened at: the branch, or the ref saves go to
		rec.Restored = &restoredRecord{From: cloned.From, At: cloned.Head, SavedAt: cloned.HeadTime}
	}
	rec, err = d.saveRecord(rec, false)
	if err != nil {
		return fault.Internal("the setup's record could not be written", err)
	}
	d.setup.rec, d.setup.placed, d.setup.openedFrom, d.setup.restored = rec, true, rec.OpenedFrom, rec.Restored
	return nil
}

// buildAndProve builds the engine over the clone, where it is not built, tries
// the confinement and opens the MCP route.
func (d *Daemon) buildAndProve(spec Spec, eff Config) {
	d.setup.mu.Lock()
	d.setup.state = stateProving
	restored := d.setup.restored.engine()
	d.setup.touch()
	d.setup.mu.Unlock()
	if d.eng() == nil {
		ctx, cancel := context.WithTimeout(d.base, buildBound)
		err := d.build(ctx, eff, restored)
		cancel()
		if err != nil {
			if d.base.Err() != nil {
				d.idle()
				return
			}
			d.log.Error("the engine could not be built over the clone", slog.String("error", err.Error()))
			d.fail(controlRefusal(contract.CodeInternal, oneLine("the engine could not be built over the clone: "+err.Error()), "the workspace is cloned and nothing is served",
				"ask the workspace's owner to read the daemon's log; the same spec sent again tries again", tool.RetryNo, nil))
			return
		}
	}
	if h := d.deps.proving; h != nil {
		h()
	}
	if err := d.prove(d.base, d.listenAddr()); err != nil {
		if d.base.Err() != nil {
			d.idle()
			return
		}
		d.fail(controlRefusal(contract.CodeNoSandbox, oneLine(err.Error()), "the workspace is cloned and nothing is served",
			"the machine's confinement does not hold, and nothing is served until it does: ask the workspace's owner; the same spec sent again tries again", tool.RetryNo, nil))
		return
	}
	// the record says the workspace was ready before it is: once the route is open a
	// tool may run, and a record that did not say so could be wiped by a different spec.
	// A record that cannot say it fails the placement, and the route stays closed.
	d.setup.mu.Lock()
	rec := d.setup.rec
	if !d.setup.everReady {
		rec.EverReady = true
		var werr error
		if rec, werr = d.saveRecord(rec, false); werr != nil {
			err := werr
			d.setup.mu.Unlock()
			d.log.Error("the setup's record could not say the workspace was ready", slog.Any("error", err))
			d.fail(controlRefusal(contract.CodeInternal, "the daemon could not keep the record that the workspace is ready", "the workspace is cloned and proved, and nothing is served",
				"ask the workspace's owner to read the daemon's log; the same spec sent again tries again", tool.RetryYes, nil))
			return
		}
		d.setup.everReady, d.setup.rec = true, rec
	}
	d.openMCP()
	d.setup.state, d.setup.active, d.setup.refusal = stateReady, false, nil
	d.setup.touch()
	d.setup.mu.Unlock()
	d.log.Info("the workspace is ready", slog.String("branch", spec.Branch), slog.String("tools", strings.Join(d.Tools(), " ")))
	d.firstSnapshot()
}

// fail leaves the workspace failed, with the refusal that says why.
func (d *Daemon) fail(ref *tool.Refusal) {
	d.setup.mu.Lock()
	defer d.setup.mu.Unlock()
	d.setup.state, d.setup.active, d.setup.refusal = stateFailed, false, ref
	d.setup.touch()
}

// idle leaves what a stop interrupted as it stood: the record says how far it
// got, and a restart takes it from there.
func (d *Daemon) idle() {
	d.setup.mu.Lock()
	defer d.setup.mu.Unlock()
	d.setup.active = false
	d.setup.touch()
}

// adopt takes up a placement an earlier run made: the engine is built over
// the tree that is there, and proved when the daemon serves. The token the
// accepted setup chose is the token again, whatever hash the start brought.
func (d *Daemon) adopt(ctx context.Context, rec setupRecord) error {
	st := &d.setup
	spec := rec.Spec
	st.spec, st.rec, st.everReady = &spec, rec, rec.EverReady
	if err := d.replaceToken(spec.TokenSHA256); err != nil {
		return err
	}
	if f := d.cfg.specFault(spec); f != nil {
		return fmt.Errorf("%s under the data directory holds a spec this daemon cannot place (%s): remove the record, and the root's tree if it is not wanted", setupFile, f.field)
	}
	// a placement not finished, or a tree that is gone with its volume: the
	// spec is sent again, with a credential made now
	if rec.State != recordPlaced || rootEmpty(d.cfg.Root) {
		st.state = statePlacing
		return nil
	}
	st.placed, st.openedFrom, st.restored = true, rec.OpenedFrom, rec.Restored
	st.state = stateProving
	if refusal := d.checkTree(ctx, rec); refusal != nil {
		st.state, st.refusal = stateFailed, refusal
		return nil
	}
	if err := d.build(ctx, d.cfg.withSpec(spec), rec.Restored.engine()); err != nil {
		d.log.Error("the engine could not be built over the tree an earlier run placed", slog.String("error", err.Error()))
		st.state, st.refusal = stateFailed, controlRefusal(contract.CodeInternal, oneLine("the engine could not be built over the tree that is there: "+err.Error()),
			"the workspace is placed and nothing is served", "ask the workspace's owner to read the daemon's log; the same spec sent again tries again", tool.RetryNo, nil)
		return nil
	}
	st.adopted = true
	return nil
}

// checkTree says whether the tree at the root is the one the record names: the
// daemon's marker is in it, its origin is the spec's remote and the workspace's
// branch is there. A refusal where it is not.
func (d *Daemon) checkTree(ctx context.Context, rec setupRecord) *tool.Refusal {
	wrong := func(why string) *tool.Refusal {
		return controlRefusal(gitws.CodeTreeExists, "the tree at the root is not the one the daemon placed for this spec: "+why, "nothing is served and nothing in the root was touched",
			"empty the root and send the spec again, or put the tree back as it was", tool.RetryNo, map[string]any{"field": "root"})
	}
	if rec.Root != d.cfg.Root {
		return wrong("the record names another root")
	}
	id, err := os.ReadFile(filepath.Join(d.cfg.Root, ".git", markerFile))
	if err != nil {
		return wrong("the daemon's marker is not in it")
	}
	if strings.TrimSpace(string(id)) != rec.PlacementID {
		return wrong("the marker in it is another placement's")
	}
	git, err := lookPath("git", d.cfg.Path)
	if err != nil {
		return nil // no git to look with: the engine says so when it is built
	}
	g, err := gitws.New(gitws.Options{Runner: gitws.Exec{Path: git}, Home: filepath.Join(d.cfg.Data, "git"), Clock: d.deps.Clock, PATH: d.cfg.Path, Hidden: gitws.HidesNothing})
	if err != nil {
		return nil
	}
	er := d.remote(d.cfg.withSpec(rec.Spec), d.log)
	if origin, err := g.RemoteURL(ctx, d.cfg.Root); err != nil || origin != er.URL {
		return wrong("its origin is not the spec's remote")
	}
	if _, err := g.Resolve(ctx, d.cfg.Root, "refs/heads/"+rec.Spec.Branch); err != nil {
		return wrong("the spec's branch is not in it")
	}
	return nil
}

// proveAdopted proves a workspace an earlier run placed, now that the daemon
// listens, and opens its MCP route.
func (d *Daemon) proveAdopted() {
	st := &d.setup
	st.mu.Lock()
	if !st.adopted {
		st.mu.Unlock()
		return
	}
	done := d.begin()
	if done == nil {
		st.mu.Unlock()
		return
	}
	spec := *st.spec
	st.adopted, st.active = false, true
	st.mu.Unlock()
	go func() {
		defer done()
		d.buildAndProve(spec, d.cfg.withSpec(spec))
	}()
}

// ---- what a caller is told ----------------------------------------------------------------------

// notReadyRefusal is the refusal of a route that needs the workspace and it
// is not ready: what state it is in and what to do about it.
func (d *Daemon) notReadyRefusal(v statusView) *tool.Refusal {
	retry, next := tool.RetryYes, "wait: GET /control/status?wait=25s answers when the state changes, and the workspace is ready when it says ready"
	switch v.State {
	case stateUnplaced:
		next = "send the spec: PUT /control/setup, then wait for GET /control/status to say ready"
	case stateFailed:
		retry, next = tool.RetryNo, "read why in GET /control/status, and send the same spec again to try again"
	case statePlacing:
		if v.Need == "credential" {
			next = "send the spec again with a credential made now: PUT /control/setup"
		}
	}
	return controlRefusal("unavailable.workspace_not_ready", "this workspace is not ready: it is "+v.State, "the workspace is "+v.State+", and lists no tools", next, retry, nil)
}

// notReady answers the MCP route while the workspace is not ready: 503, in
// JSON, with the state, a Retry-After and no tool.
func (d *Daemon) notReady(w http.ResponseWriter) {
	v := d.setup.view()
	raw, _ := json.Marshal(struct {
		*tool.Refusal
		State string `json:"state"`
	}{d.notReadyRefusal(v), v.State})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "2")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write(raw)
}

// oneLine is text on one line: a refusal's field spans no more.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// placeFailure is the refusal a failed clone is, by what failed: said as the
// embedder can act on it, and never with what a credential held.
func placeFailure(err error) *tool.Refusal {
	e := fault.As(err)
	if e == nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return controlRefusal(contract.CodeBusy, "the clone did not finish in the time it has", "nothing was cloned and the root is empty", "send the same spec again", tool.RetryYes, nil)
		}
		e = fault.Internal("the clone failed", err)
	}
	sendAgain := "send the same spec again with `credential` made for this workspace's remote, with git_fetch among its operations"
	detail := func(field string) string {
		for _, d := range e.Details {
			if d.Field == field {
				return d.Code
			}
		}
		return ""
	}
	switch e.Code {
	case gitws.CodeCredentialRefused, gitws.CodeCallerCredentialMissing:
		return controlRefusal(contract.CodeNeedsCredential, "the remote asked for a credential and the setup carried none that it accepts", "nothing was cloned and the root is empty", sendAgain, tool.RetryNo, nil)
	case gitws.CodeCallerCredentialInvalid, gitws.CodeCallerCredentialExpired:
		return callerFault(e, "the setup")
	case gitws.CodeTreeExists:
		return controlRefusal(gitws.CodeTreeExists, "the root holds something that could not be taken away", "nothing was cloned", "ask the workspace's owner to empty the root", tool.RetryNo, nil)
	case gitws.CodeBranchExists:
		return controlRefusal(gitws.CodeBranchExists, "the remote already has a branch of the spec's name, and the spec did not say to open it: existing_branch is refuse", "nothing was cloned and the root is empty",
			"send the same spec again with existing_branch: \"open\" to resume that branch, or with another branch to begin a new one", tool.RetryNo, map[string]any{"field": "branch"})
	case gitws.CodeBranchIsRef:
		return controlRefusal(contract.CodeParams, "a workspace works on a branch of its own, and the branch is the remote's default branch, which the work begins from", "nothing was cloned and the root is empty",
			"send the same spec again with a branch that is not the remote's default branch", tool.RetryNo, map[string]any{"field": "branch"})
	case gitws.CodeRefNotFound:
		if detail("ref") == "no_default" {
			return controlRefusal(contract.CodeNoRef, "the remote names no default branch, and the spec named no ref", "nothing was cloned and the root is empty", "send the same spec again with a ref the remote has", tool.RetryNo, map[string]any{"field": "ref"})
		}
		return controlRefusal(contract.CodeNoRef, "the ref the spec names is no branch, tag or commit the clone holds: a commit that no branch of the remote reaches is not fetched", "nothing was cloned and the root is empty",
			"send the same spec again with a ref the remote has", tool.RetryNo, map[string]any{"field": "ref"})
	case gitws.CodeFetch, gitws.CodePush:
		return controlRefusal(contract.CodeNoRemote, "the remote could not be reached", "nothing was cloned and the root is empty", "send the same spec again shortly", tool.RetryYes, nil)
	case gitws.CodeUnavailable:
		return controlRefusal(contract.CodeNoGit, "git cannot be run on this machine", "nothing was cloned", "ask the workspace's owner to install git", tool.RetryNo, nil)
	}
	if strings.HasPrefix(e.Code, "req.invalid") {
		details := map[string]any{}
		if len(e.Details) > 0 && e.Details[0].Field != "" {
			details["field"] = e.Details[0].Field
		}
		return controlRefusal(contract.CodeParams, "the clone refused a part of the spec as git cannot take it", "nothing was cloned and the root is empty", "send the same spec again, corrected", tool.RetryNo, details)
	}
	if (e.Code == fault.CodeUnavailable || strings.HasPrefix(e.Code, "unavailable.")) && e.Retryable {
		// a clone that ran out of its time, or whose context ended
		return controlRefusal(contract.CodeBusy, "the clone did not finish in the time it has", "nothing was cloned and the root is empty", "send the same spec again", tool.RetryYes, nil)
	}
	return controlRefusal(contract.CodeInternal, "the clone failed in a way the daemon does not say", "nothing was cloned and the root is empty", "ask the workspace's owner to read the daemon's log", tool.RetryYes, nil)
}
