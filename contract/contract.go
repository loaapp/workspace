// Package contract is workspace/1 as data: the tools' names, their input and
// result schemas, their hints, the codes a refusal carries, the bounds as
// numbers and the closed list of tools whose result travels as text
// (docs/workspace-1.md). It holds no handler and knows no engine: package
// toolset puts the handlers behind these definitions, and the conformance
// checker reads the same data to hold a server to it.
//
// A definition here has no description. A description says what is true in
// one workspace, so it is computed from that workspace's configuration, by
// whoever constructs the tools.
package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/loaapp/workspace/tool"
)

// Name is the contract's name and version, as `workspace` reports it.
const Name = "workspace/1"

// The keys of a call's and a result's `_meta` (§3.7).
const (
	// MetaCall is where a caller puts an id of its own choosing for a call.
	MetaCall = tool.MetaCall
	// MetaRepeated marks the answer to a call whose id was seen before.
	MetaRepeated = tool.MetaRepeated
	// MetaCredential is where a caller supplies a git credential with a
	// call to git_fetch or git_push (§3.7, §6.5).
	MetaCredential = tool.MetaCredential
	// MetaEnv is where a caller supplies environment values for one call to
	// shell (§3.7, §6.4).
	MetaEnv = tool.MetaEnv
)

// Absent is the version of a path that does not exist (§3.3).
const Absent = "absent"

// versionLen is how many hexadecimal characters of the SHA-256 a version is.
const versionLen = 12

// Version is the version of a file holding content.
func Version(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])[:versionLen]
}

// VersionOfHash is the version of a file whose content has the engine's
// hash ("sha256:" and 64 hexadecimal characters), and Absent for "".
func VersionOfHash(hash string) string {
	h := strings.TrimPrefix(hash, "sha256:")
	if h == "" {
		return Absent
	}
	if len(h) > versionLen {
		h = h[:versionLen]
	}
	return h
}

// TextBytes is the most text one call carries, in an argument or in a
// result (§3.5).
const TextBytes = 64 << 10

// The codes (§4), matched by prefix.
const (
	CodeParams            = "req.invalid.params"
	CodePath              = "req.invalid.path"
	CodePatch             = "req.invalid.patch"
	CodePlaceholder       = "req.invalid.placeholder"
	CodeCursor            = "req.invalid.cursor"
	CodeBinary            = "req.invalid.binary"
	CodeTooLarge          = "req.too_large"
	CodeForbiddenRead     = "auth.forbidden.read"
	CodeForbiddenWrite    = "auth.forbidden.write"
	CodeForbiddenGrant    = "auth.forbidden.grant"
	CodeNoFile            = "not_found.file"
	CodeNoEditMatch       = "not_found.edit_match"
	CodeNoRepository      = "not_found.repository"
	CodeNoRef             = "not_found.ref"
	CodeNoProcess         = "not_found.process"
	CodeNoSnapshot        = "not_found.snapshot"
	CodeVersion           = "conflict.version"
	CodeVersionRequired   = "conflict.version_required"
	CodeExists            = "conflict.exists"
	CodeEditAmbiguous     = "conflict.edit_ambiguous"
	CodePatchVerification = "conflict.patch_verification"
	CodeCheckFailed       = "conflict.check_failed"
	CodeProcessRunning    = "conflict.process_running"
	CodeGit               = "conflict.git"
	// CodeNotPutBack: a change failed part way and could not be put back
	// whole; the paths named are not as they were. It is not retried by a
	// layer in front: the paths are for the caller to read.
	CodeNotPutBack      = "conflict.not_put_back"
	CodeNeedsApproval   = "needs.approval"
	CodeNeedsCredential = "needs.credential"
	CodeNoSandbox       = "unavailable.sandbox"
	CodeNoGit           = "unavailable.git"
	CodeNoRemote        = "unavailable.remote"
	CodeNoShell         = "unavailable.shell"
	CodeNoCheck         = "unavailable.check"
	CodeBusy            = "unavailable.busy"
	CodeNoSnapshotTaken = "unavailable.snapshot"
	CodeLimitProcesses  = "limit.processes"
	CodeLimitQuota      = "limit.quota"
	CodeLimitOutput     = "limit.output"
	CodeInternal        = "internal"

	// CodeCredentialUnavailable: a secret's source cannot be reached now,
	// and a retry may help, where CodeNeedsCredential is a secret that is
	// not there or not granted, which the workspace's owner must act on
	// (§8). A server that cannot tell the two apart answers
	// CodeNeedsCredential.
	CodeCredentialUnavailable = "unavailable.credential"
	// CodeForbiddenEgress: a request a command sent that the workspace may
	// not send as it is, refused by the attaching party's rule (§8.3): plain
	// HTTP to a gated host, names that differ, an address not reached, a
	// host not allowed. The record's line says which. No retry helps.
	CodeForbiddenEgress = "auth.forbidden.egress"
)

// Codes is every code of the contract.
func Codes() []string {
	return []string{CodeParams, CodePath, CodePatch, CodePlaceholder, CodeCursor, CodeBinary, CodeTooLarge, CodeForbiddenRead, CodeForbiddenWrite,
		CodeForbiddenGrant, CodeForbiddenEgress, CodeNoFile, CodeNoEditMatch, CodeNoRepository, CodeNoRef, CodeNoProcess, CodeNoSnapshot, CodeVersion, CodeVersionRequired,
		CodeExists, CodeEditAmbiguous, CodePatchVerification, CodeCheckFailed, CodeProcessRunning, CodeGit, CodeNotPutBack, CodeNeedsApproval, CodeNeedsCredential,
		CodeNoSandbox, CodeCredentialUnavailable, CodeNoGit, CodeNoRemote, CodeNoShell, CodeNoCheck, CodeBusy, CodeNoSnapshotTaken, CodeLimitProcesses, CodeLimitQuota,
		CodeLimitOutput, CodeInternal}
}

// Retry is whether trying a refused call again may help, by its code (§4):
// yes for a remote that could not be reached, a secret's source that could
// not be reached, a lock that is held and the engine's own failure, and no
// for the rest.
func Retry(code string) string {
	switch code {
	case CodeNoRemote, CodeCredentialUnavailable, CodeBusy, CodeInternal:
		return tool.RetryYes
	}
	return tool.RetryNo
}

// Tools are the names of the contract's twenty-seven tools (§6), sorted. A
// server may list fewer (§10a); a tool it lists under one of these names is
// held to the contract.
func Tools() []string {
	return []string{"change", "download", "edit", "file_snapshots", "git_commit", "git_diff", "git_fetch", "git_log", "git_push", "git_reset", "git_status",
		"glob", "grep", "list", "outline", "patch", "process_kill", "process_list", "process_output", "process_wait", "read", "restore_files", "shell",
		"stat", "upload", "workspace", "write"}
}

// The names of the tools the definitions in this package are of.
const (
	ToolWorkspace = "workspace"
	ToolRead      = "read"
	ToolStat      = "stat"
	ToolList      = "list"
	ToolGlob      = "glob"
	ToolGrep      = "grep"
	ToolOutline   = "outline"
	ToolShell     = "shell"
	ToolGitDiff   = "git_diff"
	ToolWrite     = "write"
	ToolEdit      = "edit"
	ToolPatch     = "patch"
	ToolChange    = "change"
)

// defs are the definitions this package holds, by the tool's name: fewer
// than Tools names while some are not written yet (Unbuilt).
var defs = map[string]func() tool.Def{
	ToolWorkspace: Workspace, ToolStat: Stat, ToolRead: Read, ToolList: List, ToolGlob: Glob, ToolGrep: Grep, ToolOutline: Outline,
	ToolWrite: Write, ToolEdit: Edit, ToolPatch: Patch, ToolChange: Change, ToolShell: Shell, ToolProcessList: ProcessList, ToolProcessOutput: ProcessOutput,
	ToolProcessWait: ProcessWait, ToolProcessKill: ProcessKill, ToolGitStatus: GitStatus, ToolGitDiff: GitDiff, ToolGitLog: GitLog,
	ToolGitCommit: GitCommit, ToolGitFetch: GitFetch, ToolGitPush: GitPush, ToolFileSnapshots: FileSnapshots, ToolRestoreFiles: RestoreFiles,
}

// Unbuilt are the contract's tools that no server of this repository
// offers yet, each with what it waits on: none is listed (a tool that cannot
// work is not listed, rule 1.2), and none has a definition here. The
// conformance checker reports each as not offered.
func Unbuilt() map[string]string {
	return map[string]string{
		"download":  "a link maker, which an embedder supplies",
		"upload":    "a link maker, which an embedder supplies",
		"git_reset": "not in the baseline yet: it waits on the decision whether git in the shell replaces it",
	}
}

// Def is the contract's definition of the tool named name, as data: a
// fresh copy the caller may change. It is false for a name this package
// does not define, one of the contract's not written yet or any other.
func Def(name string) (tool.Def, bool) {
	d, ok := defs[name]
	if !ok {
		return tool.Def{}, false
	}
	return d(), true
}

// textForms is the closed list of tools whose result travels as text, with
// each one's facts in the order its header gives them and the field that
// holds its text (§3.4). A new tool does not get a text form.
var textForms = map[string]tool.TextForm{
	ToolRead: {Header: []string{"path", "version", "lines", "total_lines", "cut", "next_offset"}, Body: "content"},
	// grep's result is text in its content mode alone
	ToolGrep: {Header: []string{"mode", "total_matches", "total_files", "skipped_files", "cut", "next_cursor"}, Body: "matches",
		When: map[string]string{"mode": GrepContent}},
	ToolGitDiff: {Header: []string{"from", "to", "files", "insertions", "deletions", "hidden", "total_lines", "cut", "next_offset"}, Body: "diff"},
	ToolShell: {Header: []string{"process", "state", "exit", "reason", "snapshot", "snapshot_after", "snapshot_seconds", "no_snapshot", "changed", "changed_files", "changed_hidden", "refused_hosts", "refused_note",
		"detached", "output_bytes", "elapsed_seconds", "cut", "next_offset", "next"}, Body: "output"},
}

// The modes of grep (§6.2).
const (
	GrepFiles   = "files"
	GrepCount   = "count"
	GrepContent = "content"
)

// TextForm is the text form of the tool named name, nil when it has none.
func TextForm(name string) *tool.TextForm {
	f, ok := textForms[name]
	if !ok {
		return nil
	}
	f.Header = append([]string(nil), f.Header...)
	when := map[string]string{}
	for k, v := range f.When {
		when[k] = v
	}
	f.When = when
	return &f
}

// TextFormTools are the tools that may list no result schema over MCP: the
// closed list, whether or not this package defines each yet.
func TextFormTools() []string { return []string{ToolGitDiff, ToolGrep, ToolRead, ToolShell} }
