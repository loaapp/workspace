package contract

import (
	"fmt"

	"github.com/loaapp/workspace/tool"
)

// The bounds of read (§6.2), as numbers a description states. A server
// whose own bounds are tighter states its own.
const (
	ReadLines = 2000
	LineChars = 2000
)

// The bounds of the listing tools (§6.2).
const (
	ListEntries    = 500
	ListDepth      = 2
	GlobPage       = 100
	GlobCeiling    = 500
	GrepPage       = 100
	GrepLineBytes  = 2 << 10
	GrepContentCap = 1000
	OutlineEntries = 500
	OutlineFiles   = 2000
	SignatureChars = 160
)

// paged are the two arguments and the two results every list has (§3.5).
func paged(p props, page, ceiling int) props {
	p["limit"] = integer(fmt.Sprintf("The most items to return. Default %d, ceiling %d.", page, ceiling), 1)
	p["cursor"] = str("The `next_cursor` of the page before. Good for this workspace's life.")
	return p
}

func pagedResult(p props) props {
	p["cut"] = boolean("True when more follows this page.")
	p["next_cursor"] = str("The cursor that returns the next page, when cut.")
	return p
}

var readOnly = tool.Hints{ReadOnly: true, Idempotent: true}

// What `confinement.outside` says a command reaches outside the machine.
const (
	OutsideNone  = "none"
	OutsideHosts = "hosts"
	OutsideAny   = "any"
)

// The ways a secret reaches the work, as `workspace` says them (§6.1).
const (
	// WayExposed: a command finds it in its environment, under `variable`.
	WayExposed = "exposed"
	// WayGated: whoever attaches it sets it on an HTTPS request to one of
	// its `hosts`; no command sees it (§8).
	WayGated = "gated"
	// WayGit: git's own requests for the remote carry it, for the git
	// operations in `operations` (GitOperations). Where the server's own
	// tools carry it, as the engine's do, only those tools use it; which
	// requests an embedder that attaches it outside the machine attaches it
	// to is the embedder's rule, awaiting the owner's decision (§6.1).
	WayGit = "git"
)

// Ways are the three ways, and there is no other.
func Ways() []string { return []string{WayExposed, WayGated, WayGit} }

// Programs are the names `workspace` looks for on a command's path when
// the workspace starts: what a model would otherwise spend calls finding
// out. A fixed list; a name on it that is found is said, and nothing else.
func Programs() []string {
	return []string{"bash", "git", "curl", "wget", "jq", "rg", "make", "python3", "python", "pip", "node", "npm", "npx", "corepack", "pnpm", "yarn", "bun", "deno",
		"go", "cargo", "rustc", "gcc", "g++", "cc", "clang", "java", "mvn", "gradle", "ruby", "perl", "php", "docker"}
}

// Workspace is the definition of `workspace` (§6.1): what this workspace is
// and what the caller can reach.
func Workspace() tool.Def {
	repo := object(props{
		"path":           str("Where the repository is, relative to the root; `.` is the root."),
		"branch":         str("The branch its tree is on."),
		"head":           str("The commit its tree is at."),
		"remote":         str("The remote git_fetch and git_push talk to, where the workspace was given one; else the URL the repository was cloned from. Without any credential; empty when it has none."),
		"push":           boolean("Whether a tool of this workspace may push it."),
		"commands_write": boolean("Whether a command can change the repository's own metadata (`.git`). False: git in the shell reads, and commits, fetches and pushes go through the git tools."),
		"past_guard":     boolean("True when the last snapshot of this repository was given up at the guard: commands run with no snapshot until one succeeds."),
	}, "path", "branch", "head", "remote", "push")
	secret := object(props{
		"name": str("The secret's name; the remote's credential, where the workspace's owner gave it no name, is named by the host it is for. Its value is never in a result."),
		"how": enum("How it reaches the work: `exposed`, a command finds it in `variable`; `gated`, it is attached to HTTPS requests to its `hosts`, and no command sees it; "+
			"`git`, git's own requests for the remote carry it, for the git operations in `operations`, and no command can read it.", Ways()...),
		"variable":   str("For an exposed secret, the variable a command finds it in."),
		"hosts":      array("For a gated secret, the hosts whose HTTPS requests it is attached to: a name, or `*.` and a name for any name under it; with `:port` for that port alone, else 443.", str("A host.")),
		"operations": array("For a git secret, the git operations it is used for, by the names of the tools that make them: `git_fetch`, `git_push`. Where this server lists those tools, they are the ones that use it.", str("A tool's name.")),
	}, "name", "how")
	limits := object(props{
		"text_bytes":         integer("The most text one call carries, in an argument or a result.", 0),
		"read_lines":         integer("The most lines one read returns.", 0),
		"read_bytes":         integer("The most bytes one read returns.", 0),
		"line_chars":         integer("The length past which read cuts a line.", 0),
		"call_bound_seconds": integer("How long a call may take before it answers; a command still running then goes on as a process.", 0),
		"commands":           integer("How many shell calls may be waiting on their commands at once; a background command does not count.", 0),
		"processes":          integer("How many processes may be alive at once.", 0),
		"output_bytes":       integer("How many bytes a process may print before the ceiling is reached.", 0),
		"timeout_seconds":    integer("The longest timeout a command may be given.", 0),
	}, "text_bytes", "read_lines", "read_bytes", "line_chars")
	return tool.Def{
		Name:  ToolWorkspace,
		Input: object(props{}),
		Output: object(props{
			"contract":     str("The contract this server keeps."),
			"root":         str("The workspace's root. Every path a tool takes is relative to it."),
			"repositories": array("The git repositories in the workspace.", repo),
			"secrets":      array("The secrets this workspace has, by name and never a value, and how each reaches the work.", secret),
			"confinement": described("How a command is confined.", object(props{
				"strategy": str("The confinement a command runs under; `none` when the owner chose none; empty when none is available, and then no command runs."),
				"reason":   str("Why no confinement is available, when none is."),
				"network":  boolean("Whether a command has any network at all. True does not mean it reaches outside: see `outside`."),
				"outside":  enum("What a command reaches outside this machine: `none`, nothing at all (a download or an install from a registry fails); `hosts`, only the hosts listed; `any`, whatever the machine reaches, because commands are not confined.", OutsideNone, OutsideHosts, OutsideAny),
				"hosts":    array("The hosts a command may reach outside this machine, as they are now. Empty: none.", str("A host.")),
				"refused": array(fmt.Sprintf("The hosts commands asked for and were refused since this server started, the most refused first, at most %d. They are every caller's, not yours alone. "+
					"A host here has been tried and is not reached: do not try it again; the workspace's owner decides which hosts are.", RefusedCounted), object(props{
					"host":  str("The host."),
					"port":  integer("The port.", 1),
					"count": integer("How many times it was asked for and refused.", 1),
				}, "host", "port", "count")),
			}, "strategy", "network", "outside", "hosts")),
			"programs": array("Which of a fixed list of common programs were found on a command's path when the workspace started (interpreters, compilers, package managers). A name that is not here was not found; no version is promised. Left out by a server that did not look.", str("A program's name.")),
			"file_snapshots": described("Whether the repository's files are saved around each command, so that what a command changed can be listed and put back with restore_files.", object(props{
				"on":            boolean("True when a snapshot of the repository's files is taken before each command, so that restore_files can put them back."),
				"guard_seconds": map[string]any{"type": "number", "minimum": 0, "description": "How long a snapshot may take before it is given up and the command runs with none."},
				"ignored":       boolean("Whether a snapshot holds what git ignores too."),
				"kept":          integer("How many snapshots are kept.", 0),
			}, "on")),
			"restored": described("Present when this workspace's tree opened at the head of a branch of its own name that the remote already had, or of the ref its saves go to (which is what a save leaves there); absent where the branch began at a ref. "+
				"It says no more than that: whether another machine did that work is not known here. What `not_restored` lists is not in the tree, whatever was there before: a command that was running is gone, and a build's output is made again.", object(props{
				"from":         str("The branch of the remote the tree opened at, which the remote already had: the workspace's own, or the ref its saves go to."),
				"at":           str("The commit the tree opened at: the head of that branch."),
				"saved_at":     str("When that commit was made, RFC 3339, UTC."),
				"not_restored": array("The classes of what a save never carries, in words: ignored files, snapshots, processes and their output, the record of answered call ids.", str("One class.")),
			}, "from", "at", "saved_at", "not_restored")),
			"receipts":     boolean("Whether a change answers a receipt and the workspace keeps what was there before. When false, write and edit answer the versions before and after and no receipt."),
			"checks":       boolean("Whether a change may carry a check that puts it back when it fails. When false, run the check with a command after the change."),
			"drops_output": boolean("What becomes of a process running on its own whose output passes the ceiling. True: its oldest output is dropped and it runs on. False: it is killed. Said by a server that lists shell."),
			"now":          str("The time now, RFC 3339, UTC."),
			"tools":        array("The tools this server lists, by name. A tool of the contract that is not here is not offered by this workspace.", str("A tool's name.")),
			"limits":       described("The numbers every tool is held to here.", limits),
		}, "contract", "root", "repositories", "secrets", "confinement", "file_snapshots", "receipts", "checks", "tools", "limits"),
		Hints: readOnly,
	}
}

// Stat is the definition of `stat` (§6.2).
func Stat() tool.Def {
	return tool.Def{
		Name: ToolStat,
		Input: object(props{
			"path": str("The path, relative to the workspace's root."),
		}, "path"),
		Output: object(props{
			"path":       str("The path, relative to the root."),
			"exists":     boolean("Whether anything is at the path."),
			"kind":       enum("What is there: a file, a directory, or a symbolic link (then the rest is said of what it points to).", "file", "dir", "link"),
			"size":       integer("Its size in bytes.", 0),
			"version":    str("A file's version: the first 12 hexadecimal characters of the SHA-256 of its content; `" + Absent + "` when nothing is at the path; left out for a directory."),
			"binary":     boolean("True when the file is not text, so read will refuse it."),
			"executable": boolean("For a file: whether it may be run."),
		}, "path", "exists"),
		Hints: readOnly,
	}
}

// Read is the definition of `read` (§6.2). Its result travels as text.
func Read() tool.Def {
	return tool.Def{
		Name: ToolRead,
		Input: object(props{
			"path":   str("The file, relative to the workspace's root."),
			"offset": integer("The first line to return, 1-based. Default 1.", 1),
			"limit":  integer(fmt.Sprintf("The most lines to return. Default and ceiling %d.", ReadLines), 1),
		}, "path"),
		Output: object(props{
			"path":        str("The file, relative to the root."),
			"version":     str("The file's version: the first 12 hexadecimal characters of the SHA-256 of its whole content."),
			"lines":       str("The range of lines shown, as `first-last`; `0-0` for an empty file."),
			"total_lines": integer("How many lines the file has.", 0),
			"cut":         boolean("True when lines after the last one shown were left out."),
			"next_offset": integer("The offset that returns the next lines, when cut.", 1),
			"content":     str("The lines, each as `N: text`."),
		}, "path", "version", "lines", "total_lines", "cut", "content"),
		Hints: readOnly,
		Text:  TextForm(ToolRead),
	}
}

// List is the definition of `list` (§6.2).
func List() tool.Def {
	entry := object(props{
		"path":       str("The entry, relative to the root."),
		"kind":       enum("A file or a directory.", "file", "dir"),
		"size":       integer("A file's size in bytes.", 0),
		"executable": boolean("True for a file that may be run; left out otherwise."),
	}, "path", "kind")
	return tool.Def{
		Name: ToolList,
		Input: object(paged(props{
			"path":  str("The directory to list, relative to the root. Default the root."),
			"depth": integer(fmt.Sprintf("How many levels down to list. Default %d.", ListDepth), 1),
		}, ListEntries, ListEntries)),
		Output: object(pagedResult(props{
			"path":    str("The directory listed, relative to the root; `.` is the root."),
			"entries": array("The entries, sorted by path, a directory before what is in it.", entry),
			"total":   integer("How many entries there are in all, over every page.", 0),
			"ignored": integer("How many paths under the directory were left out because git ignores them; a directory ignored whole counts once.", 0),
		}), "path", "entries", "total", "ignored", "cut"),
		Hints: readOnly,
	}
}

// Glob is the definition of `glob` (§6.2).
func Glob() tool.Def {
	return tool.Def{
		Name: ToolGlob,
		Input: object(paged(props{
			"pattern": str("The glob, such as `*.go` or `src/**/*.{ts,tsx}`."),
			"path":    str("The directory to search under, relative to the root. Default the root."),
		}, GlobPage, GlobCeiling), "pattern"),
		Output: object(pagedResult(props{
			"paths": array("The files that match, newest first, then by path.", str("A file, relative to the root.")),
			"total": integer("How many files match in all, over every page.", 0),
		}), "paths", "total", "cut"),
		Hints: readOnly,
	}
}

// Grep is the definition of `grep` (§6.2). Its result travels as text in
// its content mode.
func Grep() tool.Def {
	file := object(props{
		"path":  str("A file with a match, relative to the root."),
		"count": integer("How many of its lines match.", 1),
	}, "path", "count")
	return tool.Def{
		Name: ToolGrep,
		Input: object(paged(props{
			"pattern": str("The regular expression, in RE2 syntax."),
			"path":    str("The directory or the file to search, relative to the root. Default the root."),
			"include": str("A glob a file's path must match to be searched, such as `*.go`."),
			"mode":    enum("What to return, as the description says. Default `files`.", GrepFiles, GrepCount, GrepContent),
		}, GrepPage, GrepPage), "pattern"),
		Output: object(pagedResult(props{
			"mode":          enum("The mode the result is in. A content search that matched too much answers `files`, with `too_many` true.", GrepFiles, GrepCount, GrepContent),
			"total_matches": integer("How many lines match in all.", 0),
			"total_files":   integer("How many files hold a match.", 0),
			"skipped_files": integer("How many files were not searched because they are not text or are too large.", 0),
			"files":         array("In `files` mode: the files with a match, by count then by path.", file),
			"matches":       str("In `content` mode: the matching lines, each as `path:line: text`."),
			"too_many":      boolean("True when a content search matched more lines than a search shows, so the files and their counts are given: narrow the search, then ask for content."),
		}), "mode", "total_matches", "total_files", "skipped_files", "cut"),
		Hints: readOnly,
		Text:  TextForm(ToolGrep),
	}
}

// The ways a file's definitions were found, as outline reports them.
const (
	OutlineParsed  = "parsed"
	OutlineScanned = "scanned"
	OutlineLines   = "lines"
)

// Outline is the definition of `outline` (§6.2).
func Outline() tool.Def {
	entry := object(props{
		"path":      str("The file the definition is in, relative to the root."),
		"kind":      str("What it is: func, method, type, struct, interface, class, const, var, and so on."),
		"name":      str("Its name."),
		"line":      integer("The line it begins on.", 1),
		"receiver":  str("For a method, what it is a method of; for a nested definition, what it is inside."),
		"signature": str(fmt.Sprintf("Its signature as its line shows it, cut at %d characters.", SignatureChars)),
	}, "path", "kind", "name", "line", "signature")
	file := object(props{
		"path": str("A file with a definition on this page."),
		"read": enum("How its definitions were found: `parsed` exactly by its language's parser, `scanned` by its language's shape, or by its top-level `lines` alone.", OutlineParsed, OutlineScanned, OutlineLines),
	}, "path", "read")
	return tool.Def{
		Name: ToolOutline,
		Input: object(paged(props{
			"path": str("A file, or a directory whose code files are outlined, relative to the root. Default the root."),
		}, OutlineEntries, OutlineEntries)),
		Output: object(pagedResult(props{
			"entries":        array("The definitions, file by file in path order, each file's in line order.", entry),
			"files":          array("The files with a definition on this page, and how each was read.", file),
			"total":          integer("How many definitions there are in all, over every page.", 0),
			"files_read":     integer("How many files were read for definitions. More than the files listed when a file was read and no definition was found in it: that is a file with none at its top level, or one whose language is read by its lines alone, not a failure.", 0),
			"files_not_read": boolean(fmt.Sprintf("True when the directory holds more than %d code files and the rest were not read: name a narrower path.", OutlineFiles)),
		}), "entries", "files", "total", "files_read", "cut"),
		Hints: readOnly,
	}
}
