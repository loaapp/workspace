package files

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// The outline (docs/coding-tools-design.md §2.10): a file's or a
// directory's definitions with their lines, what an agent reads to choose
// what to read (Aider's repo map, Cline's definitions list), never an index.
// Go is parsed by the standard library's go/parser, exactly; TypeScript,
// JavaScript, Python and Rust by a declaration scanner per language (their
// strings and comments skipped, nesting followed by braces or by
// indentation); any other file by its top-level func, class, def and type
// lines. Tree-sitter, the brief's choice, is not used: it is a cgo
// dependency this pure-Go binary does not carry, and its module was not
// reachable for this build (the decision is §9's).

// OutlineArgs are outline's arguments: a file, or a directory ("" the
// root).
type OutlineArgs struct {
	Path string
	// Offset is how many definitions, in their order, to pass over
	// (0-based); Limit the most to return (0, or more than 500, is 500).
	Offset, Limit int
}

// OutlineEntry is one definition: the file, its line, its kind (func,
// method, type, struct, interface, class, enum, trait, impl, mod, const,
// var, or a fallback's keyword), its name, what it is inside ("" at the
// top), and its signature as the line shows it.
type OutlineEntry struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Parent string `json:"parent,omitempty"`
	Text   string `json:"text"`
}

// OutlineResult is an outline: the text the model reads (each file's path,
// then its definitions indented by nesting, `N: signature`), the entries,
// how many there were and whether the cap cut them.
type OutlineResult struct {
	Text      string         `json:"text"`
	Entries   []OutlineEntry `json:"entries"`
	Total     int            `json:"total"`
	Files     int            `json:"files"`
	Truncated bool           `json:"truncated,omitempty"`
	// Next is the offset of the next page, 0 when this one is the last.
	// Sources says, for each file that has an entry on this page, how its
	// definitions were found.
	Next    int             `json:"next,omitempty"`
	Sources []OutlineSource `json:"sources,omitempty"`
	// Unread is how many code files past MaxOutlineFiles were not read.
	Unread int `json:"unread,omitempty"`
}

// OutlineSource is how one file's definitions were found: OutlineParsed by
// a parser of its language, OutlineScanned by a scan that knows its
// language's shape, OutlineLines by its top-level lines alone.
type OutlineSource struct {
	Path string `json:"path"`
	How  string `json:"how"`
}

// How a file's definitions were found (OutlineSource.How).
const (
	OutlineParsed  = "parsed"
	OutlineScanned = "scanned"
	OutlineLines   = "lines"
)

// MaxOutlineEntries and MaxOutlineFiles are an outline's bounds.
const (
	MaxOutlineEntries = maxOutlineEntries
	MaxOutlineFiles   = maxOutlineFiles
)

// howOutlined says how outlineOf found a file's definitions.
func howOutlined(rel, note string) string {
	switch LanguageOf(rel) {
	case "go":
		if note == "" {
			return OutlineParsed
		}
	case "typescript", "javascript", "vue", "svelte", "rust", "python":
		return OutlineScanned
	}
	return OutlineLines
}

const (
	// maxOutlineEntries caps an outline's entries.
	maxOutlineEntries = 500
	// maxOutlineFiles caps the files a directory's outline reads.
	maxOutlineFiles = 2000
	// maxSignature caps a signature's characters.
	maxSignature = 160
)

// outlined are the languages a directory's outline reads: code, not data or
// prose. A file named alone is outlined whatever it is.
var outlined = map[string]bool{"go": true, "python": true, "typescript": true, "javascript": true, "rust": true, "ruby": true,
	"java": true, "kotlin": true, "shell": true, "c": true, "cpp": true, "csharp": true, "swift": true, "php": true, "scala": true,
	"lua": true, "elixir": true, "haskell": true, "vue": true, "svelte": true, "terraform": true, "protobuf": true}

// Outline lists the definitions of a file, or of every code file of a
// directory the work tree lists (gitignore-aware, deny_read never shown),
// at most 500 with a notice to narrow.
func (t *Tree) Outline(ctx context.Context, a OutlineArgs) (OutlineResult, error) {
	if err := ctx.Err(); err != nil {
		return OutlineResult{}, fault.Unavailable("the outline was cancelled", err)
	}
	abs, rel, err := t.Resolve(a.Path, false)
	if err != nil {
		return OutlineResult{}, err
	}
	f, fi, err := t.open(abs, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return OutlineResult{}, t.missing(ctx, a.Path, rel)
	}
	if err != nil {
		return OutlineResult{}, err
	}
	f.Close()
	var paths []string
	single := !fi.IsDir()
	if single {
		paths = []string{rel}
	} else {
		list, err := t.visible(ctx)
		if err != nil {
			return OutlineResult{}, err
		}
		for _, p := range under(list, rel) {
			if outlined[LanguageOf(p)] {
				paths = append(paths, p)
			}
		}
	}
	if a.Offset < 0 {
		return OutlineResult{}, fault.Invalid("offset is 0 or more", fault.FieldDetail("offset", "min", "0 or more"))
	}
	limit, err := capLimit(a.Limit, maxOutlineEntries, maxOutlineEntries)
	if err != nil {
		return OutlineResult{}, err
	}
	out := OutlineResult{Entries: []OutlineEntry{}}
	var b strings.Builder
	skipped, pass := 0, a.Offset
	for i, p := range paths {
		if i >= maxOutlineFiles {
			skipped = len(paths) - i
			break
		}
		if err := ctx.Err(); err != nil {
			return OutlineResult{}, fault.Unavailable("the outline was cancelled", err)
		}
		pabs, prel, err := t.Resolve(p, false)
		if err != nil {
			if single {
				return OutlineResult{}, err
			}
			continue
		}
		content, _, err := t.load(pabs, prel)
		if err != nil {
			if single {
				return OutlineResult{}, err
			}
			continue
		}
		if binary(content) {
			if single {
				return OutlineResult{}, fault.New("req.invalid.binary_file", fmt.Sprintf("%s is a binary file; it has no outline", prel))
			}
			continue
		}
		es, note := outlineOf(prel, string(content))
		out.Files++
		if len(es) == 0 && !single {
			continue
		}
		out.Total += len(es)
		// the definitions before this page are passed over
		if pass > 0 && pass >= len(es) && !(single && len(es) == 0) {
			pass -= len(es)
			continue
		}
		es, pass = es[pass:], 0
		room := limit - len(out.Entries)
		if room <= 0 {
			out.Truncated = true
			continue
		}
		if len(es) > room {
			es, out.Truncated = es[:room], true
		}
		out.Sources = append(out.Sources, OutlineSource{Path: prel, How: howOutlined(prel, note)})
		b.WriteString(prel)
		if note != "" {
			b.WriteString(" " + note)
		}
		b.WriteByte('\n')
		if len(es) == 0 {
			b.WriteString("  (no definitions found)\n")
		}
		depth := map[string]int{}
		for _, e := range es {
			d := 1
			if e.Parent != "" {
				d = depth[e.Parent] + 1
			}
			key := e.Name
			if e.Parent != "" {
				key = e.Parent + "." + e.Name
			}
			depth[key] = d
			if e.Kind == "impl" {
				depth[e.Name] = d
			}
			fmt.Fprintf(&b, "%s%d: %s\n", strings.Repeat("  ", d), e.Line, e.Text)
		}
		out.Entries = append(out.Entries, es...)
	}
	if len(paths) == 0 {
		b.WriteString("no code files here")
		if rel != "." {
			b.WriteString(" under " + rel)
		}
		b.WriteByte('\n')
	}
	if out.Truncated {
		out.Next = a.Offset + len(out.Entries)
		fmt.Fprintf(&b, "[%d of %d definitions shown; narrow it with path: a directory or a file]\n", len(out.Entries), out.Total)
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "[%d more files not read; narrow it with path]\n", skipped)
		out.Truncated, out.Unread = true, skipped
	}
	out.Text = b.String()
	return out, nil
}

// outlineOf is one file's definitions by its language, and a note on how
// they were found ("" when parsed or scanned as its language).
func outlineOf(rel, text string) ([]OutlineEntry, string) {
	var es []OutlineEntry
	note := ""
	switch LanguageOf(rel) {
	case "go":
		var err error
		if es, err = outlineGo(text); err != nil {
			es, note = outlineFallback(text), "(does not parse as Go: by its top-level lines)"
		}
	case "typescript", "javascript", "vue", "svelte":
		es = outlineBraces(text, tsRules, false)
	case "rust":
		es = outlineBraces(text, rustRules, true)
	case "python":
		es = outlinePython(text)
	case "shell":
		// a shell function is most often written `name() {`, which the
		// lines of other languages do not look like
		es, note = outlineShell(text), "(by its top-level lines)"
	default:
		es, note = outlineFallback(text), "(by its top-level lines)"
	}
	for i := range es {
		es[i].Path = rel
		es[i].Text = signature(es[i].Text)
	}
	return es, note
}

// signature is a definition's line as an outline shows it: trimmed, cut
// before its body, capped.
func signature(line string) string {
	s := strings.TrimSpace(line)
	if i := strings.Index(s, " {"); i > 0 {
		s = s[:i]
	} else if strings.HasSuffix(s, "{") {
		s = strings.TrimSpace(strings.TrimSuffix(s, "{"))
	}
	if strings.HasSuffix(s, ":") && !strings.Contains(s, "::") {
		s = strings.TrimSuffix(s, ":")
	}
	if len(s) > maxSignature {
		s = s[:maxSignature] + "…"
	}
	return s
}

// ---- Go -------------------------------------------------------------------------------------

func outlineGo(text string) ([]OutlineEntry, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", text, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(text, "\n")
	lineOf := func(p token.Pos) (int, string) {
		n := fset.Position(p).Line
		if n >= 1 && n <= len(lines) {
			return n, lines[n-1]
		}
		return n, ""
	}
	var out []OutlineEntry
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			n, l := lineOf(d.Pos())
			e := OutlineEntry{Line: n, Kind: "func", Name: d.Name.Name, Text: l}
			if d.Recv != nil && len(d.Recv.List) > 0 {
				e.Kind, e.Parent = "method", receiverName(d.Recv.List[0].Type)
			}
			out = append(out, e)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					n, l := lineOf(s.Pos())
					kind := "type"
					switch s.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
					}
					if d.Lparen == token.NoPos {
						n, l = lineOf(d.Pos())
					}
					out = append(out, OutlineEntry{Line: n, Kind: kind, Name: s.Name.Name, Text: l})
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, name := range s.Names {
						if !name.IsExported() {
							continue
						}
						n, l := lineOf(name.Pos())
						out = append(out, OutlineEntry{Line: n, Kind: kind, Name: name.Name, Text: l})
					}
				}
			}
		}
	}
	return out, nil
}

func receiverName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return receiverName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return receiverName(t.X)
	case *ast.IndexListExpr:
		return receiverName(t.X)
	}
	return ""
}

// ---- the brace languages: TypeScript, JavaScript, Rust ------------------------------------------

// braceRule is one declaration a brace language's scanner knows: the
// pattern over a code line (strings and comments blanked), the group
// holding the name, its kind, whether it opens a container (a class, an
// impl) whose members are methods, and whether it is a member (found only
// directly inside a container).
type braceRule struct {
	re        *regexp.Regexp
	name      int
	kind      string
	container bool
	member    bool
	// nameOf derives the name from the match when the group is not enough
	// (an impl's header).
	nameOf func(m []string) string
}

var tsModifiers = `(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?`

var tsRules = []braceRule{
	{re: regexp.MustCompile(`^\s*` + tsModifiers + `class\s+([A-Za-z_$][\w$]*)`), name: 1, kind: "class", container: true},
	{re: regexp.MustCompile(`^\s*` + tsModifiers + `interface\s+([A-Za-z_$][\w$]*)`), name: 1, kind: "interface"},
	{re: regexp.MustCompile(`^\s*` + tsModifiers + `type\s+([A-Za-z_$][\w$]*)\s*(?:<[^=]*>)?\s*=`), name: 1, kind: "type"},
	{re: regexp.MustCompile(`^\s*` + tsModifiers + `(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)`), name: 1, kind: "enum"},
	{re: regexp.MustCompile(`^\s*` + tsModifiers + `(?:namespace|module)\s+([A-Za-z_$][\w$.]*)\s*\{`), name: 1, kind: "mod"},
	{re: regexp.MustCompile(`^\s*` + tsModifiers + `(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)`), name: 1, kind: "func"},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*(?::[^=]+)?=>|[A-Za-z_$][\w$]*\s*=>)`), name: 1, kind: "func"},
	{re: regexp.MustCompile(`^\s*export\s+(?:const|let|var)\s+([A-Za-z_$][\w$]*)`), name: 1, kind: "const"},
	{re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|static|readonly|async|override|abstract|get|set)\s+)*\*?\s*([A-Za-z_$#][\w$]*)\s*(?:<[^>]*>)?\s*\(`), name: 1, kind: "method", member: true},
}

var rustRules = []braceRule{
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:default\s+)?(?:unsafe\s+)?impl\b(.*)`), kind: "impl", container: true, nameOf: implName},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?trait\s+([A-Za-z_]\w*)`), name: 1, kind: "trait", container: true},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:(?:const|async|unsafe|extern\s+"[^"]*")\s+)*fn\s+([A-Za-z_]\w*)`), name: 1, kind: "func"},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?struct\s+([A-Za-z_]\w*)`), name: 1, kind: "struct"},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?enum\s+([A-Za-z_]\w*)`), name: 1, kind: "enum"},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?union\s+([A-Za-z_]\w*)`), name: 1, kind: "struct"},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_]\w*)\s*\{`), name: 1, kind: "mod", container: true},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?type\s+([A-Za-z_]\w*)`), name: 1, kind: "type"},
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const|static)\s+(?:mut\s+)?([A-Za-z_]\w*)\s*:`), name: 1, kind: "const"},
	{re: regexp.MustCompile(`^\s*macro_rules!\s*([A-Za-z_]\w*)`), name: 1, kind: "macro"},
}

// implName is an impl block's name: its header without the generics, e.g.
// "fmt::Display for Point".
func implName(m []string) string {
	s := strings.TrimSpace(m[1])
	if i := strings.Index(s, "{"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, " where "); i >= 0 {
		s = s[:i]
	}
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '<':
			depth++
		case r == '>' && depth > 0:
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// jsKeywords are words a member rule must not take for a method's name.
var jsKeywords = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true, "function": true,
	"with": true, "do": true, "else": true, "new": true, "typeof": true, "await": true, "yield": true, "super": true, "this": true}

// container is an open block an outline follows: its name and the brace
// depth its members are at.
type container struct {
	name  string
	depth int
	// kind is what opened it ("class", "impl", "trait", "mod", or "" for
	// any other block).
	kind string
}

// outlineBraces scans a brace language line by line: each line's code
// (strings and comments blanked, so a brace or a keyword inside them is not
// seen) matched against the rules at the line's start, the nesting followed
// by the braces. A member rule matches only directly inside a class (or a
// trait, an impl); a function in a module is the module's.
func outlineBraces(text string, rules []braceRule, rust bool) []OutlineEntry {
	var out []OutlineEntry
	var stack []container
	depth := 0
	inBlock := false
	for i, line := range strings.Split(text, "\n") {
		code := ""
		code, inBlock = blankCode(line, inBlock, rust)
		var top *container
		if len(stack) > 0 {
			top = &stack[len(stack)-1]
		}
		directly := top != nil && depth == top.depth
		var opened *container
		for _, r := range rules {
			m := r.re.FindStringSubmatch(code)
			if m == nil {
				continue
			}
			name := ""
			if r.nameOf != nil {
				name = r.nameOf(m)
			} else {
				name = m[r.name]
			}
			kind := r.kind
			if r.member {
				if !directly || (top.kind != "class") || jsKeywords[name] {
					continue
				}
			} else if !rust && depth > 0 && !directly {
				// a declaration inside a function's body is not an outline's
				continue
			}
			if !rust && directly && top.kind == "class" && !r.member {
				continue // a class body holds members only
			}
			if rust && kind == "func" && directly && (top.kind == "impl" || top.kind == "trait") {
				kind = "method"
			}
			if rust && depth > 0 && !directly {
				continue
			}
			e := OutlineEntry{Line: i + 1, Kind: kind, Name: name, Text: line}
			if top != nil && directly {
				e.Parent = top.name
			}
			out = append(out, e)
			if r.container {
				opened = &container{name: name, depth: depth + 1, kind: kind}
			}
			break
		}
		// follow the braces: the first one this line opens is the container's
		for _, c := range code {
			switch c {
			case '{':
				depth++
				if opened != nil && depth == opened.depth {
					stack = append(stack, *opened)
					opened = nil
				}
			case '}':
				if len(stack) > 0 && depth == stack[len(stack)-1].depth {
					stack = stack[:len(stack)-1]
				}
				if depth > 0 {
					depth--
				}
			}
		}
	}
	return out
}

// blankCode is line with its strings and comments replaced by spaces (the
// code a rule reads), and whether a block comment is still open at its end.
// A Rust lifetime ('a) is not a character literal.
func blankCode(line string, inBlock, rust bool) (string, bool) {
	b := []byte(line)
	out := make([]byte, len(b))
	copy(out, b)
	blank := func(from, to int) {
		for k := from; k < to && k < len(out); k++ {
			out[k] = ' '
		}
	}
	i := 0
	for i < len(b) {
		if inBlock {
			j := strings.Index(line[i:], "*/")
			if j < 0 {
				blank(i, len(b))
				return string(out), true
			}
			blank(i, i+j+2)
			i += j + 2
			inBlock = false
			continue
		}
		c := b[i]
		switch {
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			blank(i, len(b))
			return string(out), false
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			inBlock = true
			blank(i, i+2)
			i += 2
		case c == '"' || c == '`' || (c == '\'' && (!rust || charLiteral(line[i:]))):
			j := i + 1
			for j < len(b) && b[j] != c {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			// keep the quotes, blank what is inside
			blank(i+1, min(j, len(b)))
			i = j + 1
		default:
			i++
		}
	}
	return string(out), inBlock
}

var rustChar = regexp.MustCompile(`^'(?:\\.|\\u\{[0-9a-fA-F]+\}|[^\\'])'`)

func charLiteral(s string) bool { return rustChar.MatchString(s) }

// ---- Python ---------------------------------------------------------------------------------

var (
	pyDef   = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_]\w*)`)
	pyClass = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_]\w*)`)
)

// outlinePython follows the indentation: a def directly in a class is a
// method, a def or class inside another is its parent's (Class.method);
// triple-quoted strings are skipped.
func outlinePython(text string) []OutlineEntry {
	type open struct {
		indent int
		name   string
		class  bool
	}
	var out []OutlineEntry
	var stack []open
	quote := ""
	for i, line := range strings.Split(text, "\n") {
		if quote != "" {
			if strings.Contains(line, quote) {
				quote = ""
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		for _, q := range []string{`"""`, `'''`} {
			if strings.HasPrefix(trimmed, q) || strings.Contains(trimmed, "= "+q) || strings.Contains(trimmed, "("+q) {
				if strings.Count(trimmed, q) == 1 {
					quote = q
				}
			}
		}
		if quote != "" || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		parent, inClass := "", false
		if len(stack) > 0 {
			var names []string
			for _, o := range stack {
				names = append(names, o.name)
			}
			parent, inClass = strings.Join(names, "."), stack[len(stack)-1].class
		}
		if m := pyClass.FindStringSubmatch(line); m != nil {
			out = append(out, OutlineEntry{Line: i + 1, Kind: "class", Name: m[2], Parent: parent, Text: line})
			stack = append(stack, open{indent: indent, name: m[2], class: true})
			continue
		}
		if m := pyDef.FindStringSubmatch(line); m != nil {
			kind := "func"
			if inClass {
				kind = "method"
			}
			out = append(out, OutlineEntry{Line: i + 1, Kind: kind, Name: m[2], Parent: parent, Text: line})
			stack = append(stack, open{indent: indent, name: m[2]})
		}
	}
	return out
}

// ---- the rest -------------------------------------------------------------------------------

var fallbackLine = regexp.MustCompile(`^(func|class|def|type|function|fn|interface|struct|module)\s+([A-Za-z_][\w.]*)`)

// shellFunction is a shell function's first line, in either form:
// `name() {` or `function name`.
var shellFunction = regexp.MustCompile(`^(?:function\s+([A-Za-z_][\w:.-]*)|([A-Za-z_][\w:.-]*)\s*\(\s*\))`)

// outlineShell is a shell file's top-level functions.
func outlineShell(text string) []OutlineEntry {
	var out []OutlineEntry
	for i, line := range strings.Split(text, "\n") {
		if m := shellFunction.FindStringSubmatch(line); m != nil {
			name := m[1]
			if name == "" {
				name = m[2]
			}
			out = append(out, OutlineEntry{Line: i + 1, Kind: "function", Name: name, Text: line})
		}
	}
	return out
}

// outlineFallback is a file's top-level func, class, def and type lines.
func outlineFallback(text string) []OutlineEntry {
	var out []OutlineEntry
	for i, line := range strings.Split(text, "\n") {
		if m := fallbackLine.FindStringSubmatch(line); m != nil {
			out = append(out, OutlineEntry{Line: i + 1, Kind: m[1], Name: m[2], Text: line})
		}
	}
	return out
}
