// Package boundaries holds the rules of this repository that a compiler does
// not: what may be imported, and where time and randomness may come from
// (docs/practices.md). Its test runs them over every Go file here.
package boundaries

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

// File is one Go source file: its path from the repository's root and its text.
type File struct {
	Path   string
	Source string
}

// Modules this repository never imports: the engine imports nothing of an embedder's. They
// import this one.
var forbiddenImports = []string{
	"github.com/loaapp/arbor",
}

// Check returns every violation in the files, sorted, each as
// "path:line: what is wrong".
func Check(files []File) ([]string, error) {
	var out []string
	fset := token.NewFileSet()
	for _, f := range files {
		parsed, err := parser.ParseFile(fset, f.Path, f.Source, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Path, err)
		}
		isTest := strings.HasSuffix(f.Path, "_test.go")
		// Clock, ids and randomness are made in main and in the tests' own
		// helpers, and handed in everywhere else.
		mayMake := parsed.Name.Name == "main" || isTest

		// The names this file gives the packages the rules are about.
		names := map[string]string{} // local name -> import path
		for _, imp := range parsed.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			at := fset.Position(imp.Pos())
			for _, bad := range forbiddenImports {
				if path == bad || strings.HasPrefix(path, bad+"/") {
					out = append(out, fmt.Sprintf("%s:%d: imports %s; this repository imports nothing of %s", f.Path, at.Line, path, bad))
				}
			}
			if (path == "math/rand" || path == "math/rand/v2" || path == "crypto/rand") && !mayMake {
				out = append(out, fmt.Sprintf("%s:%d: imports %s; randomness is handed in, and made only in main and in tests", f.Path, at.Line, path))
			}
			local := path[strings.LastIndex(path, "/")+1:]
			if imp.Name != nil {
				local = imp.Name.Name
			}
			names[local] = path
		}

		ast.Inspect(parsed, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			// A test skips through testenv.Skip, which continuous integration
			// can turn into a failure. A skip written any other way is one
			// the runner cannot see.
			if isTest && !strings.HasPrefix(f.Path, "internal/testenv/") {
				switch sel.Sel.Name {
				case "Skip", "Skipf", "SkipNow":
					if x, ok := sel.X.(*ast.Ident); ok && names[x.Name] == "" {
						at := fset.Position(sel.Pos())
						out = append(out, fmt.Sprintf("%s:%d: %s.%s; a test skips through testenv.Skip, so that the runner can refuse the skip", f.Path, at.Line, x.Name, sel.Sel.Name))
					}
				}
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || names[pkg.Name] != "time" {
				return true
			}
			at := fset.Position(sel.Pos())
			switch sel.Sel.Name {
			case "Sleep":
				// In a test as much as anywhere: a test that sleeps passes on
				// an idle machine and fails on a loaded one.
				out = append(out, fmt.Sprintf("%s:%d: time.Sleep; nothing here sleeps, a test least of all: wait on a fact, or hand the clock in", f.Path, at.Line))
			case "Now", "Since", "Until":
				if !mayMake {
					out = append(out, fmt.Sprintf("%s:%d: time.%s; the clock is handed in, and read only in main and in tests", f.Path, at.Line, sel.Sel.Name))
				}
			}
			return true
		})
	}
	sort.Strings(out)
	return out, nil
}
