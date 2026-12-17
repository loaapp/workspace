package boundaries

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// statusFunctions are what an `if` must call to run after a job that may have been skipped:
// without one GitHub adds an implicit success(), which is false when any job anywhere upstream
// was skipped, so the job is skipped too and the run is green with nothing done (a release
// workflow once ended green without making its draft).
var statusFunctions = []string{"always()", "!cancelled()", "failure()", "!failure()", "cancelled()"}

type workflowJob struct {
	Needs any    `yaml:"needs"`
	If    string `yaml:"if"`
}

// skippableTrap lists the jobs of one workflow that sit downstream of a job with an `if` (which may
// be skipped) and do not call a status function in their own `if`.
func skippableTrap(source string) ([]string, error) {
	var w struct {
		Jobs map[string]workflowJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(source), &w); err != nil {
		return nil, err
	}
	needs := func(j workflowJob) []string {
		switch n := j.Needs.(type) {
		case string:
			return []string{n}
		case []any:
			var out []string
			for _, x := range n {
				if s, ok := x.(string); ok {
					out = append(out, s)
				}
			}
			return out
		}
		return nil
	}
	var upstream func(name string, seen map[string]bool)
	upstream = func(name string, seen map[string]bool) {
		for _, n := range needs(w.Jobs[name]) {
			if !seen[n] {
				seen[n] = true
				upstream(n, seen)
			}
		}
	}
	var bad []string
	for name, job := range w.Jobs {
		seen := map[string]bool{}
		upstream(name, seen)
		optional := ""
		for up := range seen {
			if strings.TrimSpace(w.Jobs[up].If) != "" && (optional == "" || up < optional) {
				optional = up
			}
		}
		if optional == "" {
			continue
		}
		ok := false
		for _, f := range statusFunctions {
			if strings.Contains(job.If, f) {
				ok = true
			}
		}
		if !ok {
			bad = append(bad, name+" (downstream of "+optional+", which has an `if`)")
		}
	}
	sort.Strings(bad)
	return bad, nil
}

// No job after an optional job relies on the implicit success condition.
func TestNoJobAfterAnOptionalJobReliesOnTheImplicitSuccess(t *testing.T) {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("finding the repository's root: %v", err)
	}
	dir := strings.TrimSpace(string(root))
	files, err := filepath.Glob(filepath.Join(dir, ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflow files found (%v): the test is not looking at the repository", err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		bad, err := skippableTrap(string(src))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, b := range bad {
			t.Errorf("%s: job %s: say what it needs in its `if` (for example `!cancelled() && needs.<job>.result == 'success'`)", filepath.Base(f), b)
		}
	}
}

func TestTheTrapIsFound(t *testing.T) {
	const trap = `
jobs:
  build: {}
  optional:
    if: vars.X == 'true'
  package:
    needs: [build, optional]
    if: ${{ !failure() && !cancelled() }}
  publish:
    needs: package
    if: startsWith(github.ref, 'refs/tags/')
`
	bad, err := skippableTrap(trap)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != 1 || !strings.HasPrefix(bad[0], "publish ") {
		t.Fatalf("want only publish named, got %q", bad)
	}
	fixed := strings.Replace(trap, "if: startsWith(github.ref, 'refs/tags/')", "if: ${{ !cancelled() && needs.package.result == 'success' && startsWith(github.ref, 'refs/tags/') }}", 1)
	if bad, _ := skippableTrap(fixed); len(bad) != 0 {
		t.Fatalf("the fixed workflow is flagged: %q", bad)
	}
}
