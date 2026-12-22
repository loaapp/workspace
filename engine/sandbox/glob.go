package sandbox

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/loaapp/workspace/engine/files"
)

// rule is one name or glob the sandbox denies inside the clone: the
// protected list (writes) or a deny_read glob (reads and writes).
type rule struct {
	// body is the glob as a regular expression's body over a path relative
	// to the root (Go's syntax: (?: groups).
	body string
	// anchored matches the root-relative path (or a directory above it); a
	// glob without a `/` matches a name at any depth.
	anchored bool
}

func compileRule(g string, anyDepth bool) (rule, error) {
	if why := files.PatternFault(g); why != "" {
		return rule{}, fmt.Errorf("the pattern is not one a policy takes: %s", why)
	}
	p := strings.TrimSuffix(strings.TrimPrefix(g, "/"), "/")
	body, err := files.GlobBody(p)
	if err != nil {
		return rule{}, err
	}
	// a body Go's regexp does not compile (a class like [z-a]) is refused here,
	// where it is said, and not met as a panic when the walk of a clone builds its matcher
	if _, err := regexp.Compile(body); err != nil {
		return rule{}, fmt.Errorf("the pattern is not a glob that compiles")
	}
	anchored := !anyDepth && (strings.HasPrefix(g, "/") || strings.Contains(p, "/"))
	return rule{body: body, anchored: anchored}, nil
}

// protectedRules are the protected list's names and the embedder's own,
// each at any depth.
func protectedRules(extra []string) ([]rule, error) {
	var out []rule
	for _, n := range append(files.ProtectedNames(), extra...) {
		r, err := compileRule(n, true)
		if err != nil {
			return nil, fmt.Errorf("a protected name does not compile: %w", err)
		}
		out = append(out, r)
	}
	return out, nil
}

func denyRules(globs []string) ([]rule, error) {
	var out []rule
	for _, g := range append(files.DefaultDenyRead(), globs...) {
		r, err := compileRule(g, false)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// globERE is glob g as an extended regular expression's body (Seatbelt's
// regex syntax: no (?: groups, no (?i)), case-folded by letter classes
// when fold.
func globERE(g string, fold bool) (string, error) {
	r, err := compileRule(g, false)
	if err != nil {
		return "", err
	}
	return ere(r.body, fold), nil
}

// ere is a Go regular expression body as an ERE: its (?: groups plain, its
// letters outside a bracket class [xX] when fold.
func ere(body string, fold bool) string {
	body = strings.ReplaceAll(body, "(?:", "(")
	if !fold {
		return body
	}
	var b strings.Builder
	rs := []rune(body)
	inClass := false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && i+1 < len(rs):
			b.WriteRune(c)
			b.WriteRune(rs[i+1])
			i++
		case c == '[' && !inClass:
			inClass = true
			b.WriteRune(c)
		case c == ']' && inClass:
			inClass = false
			b.WriteRune(c)
		case !inClass && unicode.IsLetter(c) && unicode.ToLower(c) != unicode.ToUpper(c):
			b.WriteString("[" + string(unicode.ToLower(c)) + string(unicode.ToUpper(c)) + "]")
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// pathERE is the ERE matching rule r under root, and everything below
// what it matches.
func pathERE(root string, r rule, fold bool) string {
	prefix := "^" + regexp.QuoteMeta(root) + "/"
	if !r.anchored {
		prefix += "(.*/)?"
	}
	return prefix + ere(r.body, fold) + "(/.*)?$"
}

// matches says rel (root-relative, `/` separators) is r's or under r's.
func (r rule) matcher(fold bool) *regexp.Regexp {
	expr := "^" + r.body + "(?:/.*)?$"
	if !r.anchored {
		expr = "^(?:.*/)?" + r.body + "(?:/.*)?$"
	}
	if fold {
		expr = "(?i)" + expr
	}
	return regexp.MustCompile(expr)
}

// maxWalk bounds the entries bubblewrap's walk of a clone looks at to find
// the existing paths its mounts must cover; pruneDirs are skipped (a
// package manager's tree: never the protected names' home).
const maxWalk = 50_000

var pruneDirs = map[string]bool{"node_modules": true, "vendor": true, "target": true, ".venv": true, "venv": true, "__pycache__": true}

// existing are the paths under root that rules match, the shallowest of
// each (a matched directory covers what is under it): what bubblewrap's
// mounts cover, since a mount names a path that exists. The walk skips
// pruneDirs and stops after maxWalk entries.
func existing(root string, rules []rule, fold bool) []string {
	res := make([]*regexp.Regexp, len(rules))
	for i, r := range rules {
		res[i] = r.matcher(fold)
	}
	var out []string
	n := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		n++
		if n > maxWalk {
			return filepath.SkipAll
		}
		rel := filepath.ToSlash(p[len(root)+1:])
		for _, re := range res {
			if re.MatchString(rel) {
				out = append(out, p)
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() && pruneDirs[d.Name()] {
			return filepath.SkipDir
		}
		return nil
	})
	return out
}

func isDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}
