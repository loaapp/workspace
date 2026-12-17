package engine

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The approvals (docs/coding-tools-design.md §3 "Approvals"): command text
// decides when to ask a person, never what is allowed (the sandbox is the
// boundary). A command is parsed as POSIX/bash (mvdan.cc/sh/v3/syntax) and
// every simple command in it, a chain's, a pipe's, a substitution's, a
// loop's or a condition's body, a subshell's, and the inner command of
// sh -c and eval with a literal argument, is judged against the built-in
// destructive set and coding.approve's patterns; a command whose name, or
// an argument a rule reads, is not a literal, and a command that does not
// parse, is held.

// buildDirs are the directories an rm -r may remove without asking: what a
// build or a package manager makes again.
var buildDirs = map[string]bool{"node_modules": true, "dist": true, "build": true, "target": true, "out": true, ".next": true, "coverage": true,
	"__pycache__": true, ".cache": true, "tmp": true, ".turbo": true, ".pytest_cache": true, ".parcel-cache": true, ".nuxt": true, "bin": true, "obj": true}

// wrappers run the command after their own flags: judged as that command.
var wrappers = map[string]bool{"sudo": true, "doas": true, "env": true, "nohup": true, "nice": true, "time": true, "command": true, "exec": true,
	"timeout": true, "xargs": true, "stdbuf": true, "ionice": true, "chronic": true}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

var sqlDestructive = regexp.MustCompile(`(?i)\b(drop\s+(table|database|schema|index|view|user)|truncate)\b`)

// Judge is why command needs a person's approval, "" when it does not:
// the built-in destructive set, then the environment's patterns.
func Judge(command string, patterns []string) string {
	return judge(command, patterns, 0)
}

func judge(command string, patterns []string, depth int) string {
	if depth > 4 {
		return "the command nests shells too deep to analyse"
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return "the command could not be parsed, so it cannot be analysed: " + err.Error()
	}
	var why string
	syntax.Walk(f, func(n syntax.Node) bool {
		if why != "" {
			return false
		}
		switch x := n.(type) {
		case *syntax.CallExpr:
			why = judgeCall(x, patterns, depth)
		case *syntax.BinaryCmd:
			if x.Op == syntax.Pipe || x.Op == syntax.PipeAll {
				if from, to := lastName(x.X.Cmd), firstName(x.Y); (from == "curl" || from == "wget") && (shells[to] || to == "python" || to == "python3") {
					why = fmt.Sprintf("it pipes %s into %s: a downloaded script runs", from, to)
				}
			}
		}
		return true
	})
	return why
}

// lit is a word as its literal text, ok false when part of it expands.
func lit(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, p := range w.Parts {
		switch x := p.(type) {
		case *syntax.Lit:
			b.WriteString(x.Value)
		case *syntax.SglQuoted:
			b.WriteString(x.Value)
		case *syntax.DblQuoted:
			for _, q := range x.Parts {
				l, ok := q.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(l.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func callName(s syntax.Stmt) string {
	if c, ok := s.Cmd.(*syntax.CallExpr); ok && len(c.Args) > 0 {
		if n, ok := lit(c.Args[0]); ok {
			return path.Base(n)
		}
	}
	return ""
}

func lastName(c syntax.Command) string {
	if b, ok := c.(*syntax.BinaryCmd); ok {
		return lastName(b.Y.Cmd)
	}
	return callName(syntax.Stmt{Cmd: c})
}

func firstName(s *syntax.Stmt) string {
	if b, ok := s.Cmd.(*syntax.BinaryCmd); ok {
		return firstName(b.X)
	}
	return callName(*s)
}

// unwrap drops the wrappers before a command (sudo, env, timeout 5, ...)
// and their flags and values.
func unwrap(words []string, literal []bool) ([]string, []bool) {
	for len(words) > 0 && wrappers[path.Base(words[0])] {
		w := path.Base(words[0])
		words, literal = words[1:], literal[1:]
		for len(words) > 0 && (strings.HasPrefix(words[0], "-") || strings.Contains(words[0], "=") ||
			(w == "timeout" && len(words[0]) > 0 && strings.Trim(words[0], "0123456789.smhd") == "")) {
			words, literal = words[1:], literal[1:]
		}
	}
	return words, literal
}

func judgeCall(c *syntax.CallExpr, patterns []string, depth int) string {
	if len(c.Args) == 0 {
		return ""
	}
	words := make([]string, len(c.Args))
	literal := make([]bool, len(c.Args))
	for i, a := range c.Args {
		words[i], literal[i] = lit(a)
	}
	words, literal = unwrap(words, literal)
	if len(words) == 0 {
		return ""
	}
	if !literal[0] {
		return "the command's name is not a literal (it expands at run time), so it cannot be analysed"
	}
	name := path.Base(words[0])
	args, argLit := words[1:], literal[1:]
	allLit := func() bool {
		for _, l := range argLit {
			if !l {
				return false
			}
		}
		return true
	}
	for _, w := range words {
		if sqlDestructive.MatchString(w) {
			return "it runs a destructive SQL statement (" + sqlDestructive.FindString(w) + ")"
		}
	}
	switch {
	case name == "rm":
		recursive := false
		var targets []string
		for i, a := range args {
			switch {
			case !argLit[i]:
				return "rm with an argument that expands at run time"
			case a == "--recursive" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "rR")):
				recursive = true
			case !strings.HasPrefix(a, "-"):
				targets = append(targets, a)
			}
		}
		if recursive {
			for _, t := range targets {
				if !buildPath(t) {
					return fmt.Sprintf("rm -r of %s, outside the clone's build directories", t)
				}
			}
		}
	case name == "git":
		if !allLit() {
			return "git with an argument that expands at run time"
		}
		sub, rest := gitSub(args)
		switch sub {
		case "push":
			return "git push sends commits to a remote"
		case "reset":
			if contains(rest, "--hard") {
				return "git reset --hard discards the tree's changes"
			}
		case "clean":
			for _, a := range rest {
				if a == "--force" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "f")) {
					return "git clean -f deletes untracked files"
				}
			}
		case "checkout", "restore":
			for i, a := range rest {
				if a == "--" && i+1 < len(rest) && rest[i+1] == "." {
					return "git " + sub + " -- . discards the tree's changes"
				}
			}
		}
	case name == "chmod":
		for _, a := range args {
			if a == "-R" || a == "--recursive" {
				return "chmod -R changes the modes of a whole tree"
			}
		}
	case strings.HasPrefix(name, "mkfs"):
		return "mkfs makes a file system"
	case shells[name] || name == "eval":
		inner, ok := innerCommand(name, args, argLit)
		if !ok {
			return name + " runs a command that expands at run time, so it cannot be analysed"
		}
		if inner != "" {
			if why := judge(inner, patterns, depth+1); why != "" {
				return why
			}
		}
	}
	return matchPatterns(words, literal, patterns)
}

// innerCommand is the command sh -c or eval runs, "" for none; ok false
// when it is not a literal.
func innerCommand(name string, args []string, literal []bool) (string, bool) {
	if name == "eval" {
		for _, l := range literal {
			if !l {
				return "", false
			}
		}
		return strings.Join(args, " "), true
	}
	for i, a := range args {
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
			if i+1 >= len(args) {
				return "", true
			}
			return args[i+1], literal[i+1]
		}
	}
	return "", true
}

// gitSub is git's subcommand after its global options, and its arguments.
func gitSub(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a, args[i+1:]
		}
	}
	return "", nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// buildPath says an rm -r target is a build directory inside the clone (or
// under one): relative, no .., its first segment one of buildDirs.
func buildPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
		return false
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	first, _, _ := strings.Cut(clean, "/")
	return buildDirs[first]
}

// matchPatterns is the coding.approve pattern a simple command matches: its
// words joined by a space, a `*` spanning anything.
func matchPatterns(words []string, literal []bool, patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	text := strings.Join(words, " ")
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		re := "^" + strings.ReplaceAll(regexp.QuoteMeta(strings.Join(strings.Fields(p), " ")), `\*`, ".*") + "$"
		if ok, _ := regexp.MatchString(re, text); ok {
			return fmt.Sprintf("it matches coding.approve's %q", p)
		}
	}
	return ""
}

// ApprovalKey is a command as an approval remembers it: the whole
// invocation as the parser prints it (spacing normalised), never a
// prefix; the text itself when it does not parse.
func ApprovalKey(command string) string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return "shell:" + command
	}
	var b bytes.Buffer
	if err := syntax.NewPrinter(syntax.Minify(true)).Print(&b, f); err != nil {
		return "shell:" + command
	}
	return "shell:" + strings.TrimSpace(b.String())
}

// Instead is a form of command that does what it asks and that the rule
// does not hold, "" where the engine knows none: a git clone into $TMPDIR
// named by its variable, an argument that expands at run time, is the same
// clone made from inside the directory, whose arguments are literal.
func Instead(command string) string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(f.Stmts) != 1 {
		return ""
	}
	c, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(c.Args) < 3 {
		return ""
	}
	var words []string
	tail := ""
	for i, a := range c.Args {
		if w, ok := lit(a); ok {
			words = append(words, shellWord(w))
			continue
		}
		t, ok := tmpdirTail(a)
		if !ok || tail != "" || i != len(c.Args)-1 {
			return ""
		}
		tail = t
	}
	if tail == "" || words[0] != "git" {
		return ""
	}
	if sub, _ := gitSub(words[1:]); sub != "clone" {
		return ""
	}
	return `cd "$TMPDIR" && ` + strings.Join(append(words, shellWord(tail)), " ")
}

// tmpdirTail is what follows $TMPDIR/ in w, a word that is $TMPDIR (quoted
// or not) and then literal text: "$TMPDIR/thing" is thing.
func tmpdirTail(w *syntax.Word) (string, bool) {
	var parts []syntax.WordPart
	for _, p := range w.Parts {
		if q, ok := p.(*syntax.DblQuoted); ok {
			parts = append(parts, q.Parts...)
			continue
		}
		parts = append(parts, p)
	}
	if len(parts) < 2 {
		return "", false
	}
	pe, ok := parts[0].(*syntax.ParamExp)
	if !ok || pe.Param == nil || pe.Param.Value != "TMPDIR" || pe.Exp != nil || pe.Repl != nil || pe.Slice != nil || pe.Index != nil || pe.Length || pe.Excl || pe.Width {
		return "", false
	}
	var b strings.Builder
	for _, p := range parts[1:] {
		l, ok := p.(*syntax.Lit)
		if !ok {
			return "", false
		}
		b.WriteString(l.Value)
	}
	rest, ok := strings.CutPrefix(b.String(), "/")
	rest = strings.Trim(rest, "/")
	if !ok || rest == "" || strings.Contains("/"+rest+"/", "/../") {
		return "", false
	}
	return rest, true
}

// shellWord is w as a shell reads it back: as it is where it holds nothing
// a shell treats apart, otherwise in single quotes.
func shellWord(w string) string {
	if w != "" && strings.Trim(w, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return w
	}
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}
