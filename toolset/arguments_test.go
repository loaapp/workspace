package toolset_test

import (
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A model that sends another harness's argument name is told what the tool
// takes and which of its arguments is meant (the third sessions' N1).
func TestAnArgumentAnotherHarnessNamesIsAnsweredWithTheOneMeant(t *testing.T) {
	f := newFixture(t, nil)
	ref := f.refused(t, "read", map[string]any{"file_path": "calc.go"}, "req.invalid.params")
	text := ref.Text()
	assert.Contains(t, ref.Reason, "file_path")
	assert.Contains(t, text, "did you mean `path`")
	assert.Contains(t, ref.Next, "`path` (required)", "the arguments are listed, the required ones marked")
	for _, arg := range []string{"offset", "limit"} {
		assert.Contains(t, ref.Next, "`"+arg+"`")
	}
}

// Every tool's refusal of an unknown argument lists that tool's arguments,
// the required ones marked, and a refusal of a missing argument does the same.
func TestEveryToolsRefusalOfItsArgumentsListsThem(t *testing.T) {
	f := newFixture(t, nil)
	for _, d := range f.reg.Defs() {
		props, _ := d.Input["properties"].(map[string]any)
		var names []string
		for n := range props {
			names = append(names, n)
		}
		sort.Strings(names)
		required := map[string]bool{}
		if r, ok := d.Input["required"].([]any); ok {
			for _, n := range r {
				required[n.(string)] = true
			}
		}

		ref := f.refused(t, d.Name, map[string]any{"zz_not_an_argument": 1}, "req.invalid.params")
		assert.Contains(t, ref.Reason, "zz_not_an_argument", d.Name)
		for _, n := range names {
			mark := "`" + n + "`"
			if required[n] {
				mark += " (required)"
			}
			assert.Contains(t, ref.Next, mark, "%s: %s", d.Name, ref.Next)
		}
		assert.NoError(t, ref.Check(), d.Name)

		if len(required) > 0 {
			ref := f.refused(t, d.Name, map[string]any{}, "req.invalid.params")
			require.NoError(t, ref.Check(), d.Name)
			var missing []string
			for n := range required {
				missing = append(missing, n)
			}
			sort.Strings(missing)
			for _, n := range missing {
				assert.Contains(t, ref.Reason, "`"+n+"`", "%s: the missing argument is named: %s", d.Name, ref.Reason)
			}
			assert.Contains(t, ref.Next, "(required)", d.Name)
		}
	}
}

// A wrong type names the argument and what it takes.
func TestAWrongTypeNamesTheArgumentAndWhatItTakes(t *testing.T) {
	f := newFixture(t, nil)
	ref := f.refused(t, "read", map[string]any{"path": "calc.go", "offset": "ten"}, "req.invalid.params")
	require.NoError(t, ref.Check())
	assert.Contains(t, ref.Reason, "`offset`")
	assert.True(t, strings.Contains(ref.Reason, "integer"), ref.Reason)
	assert.Contains(t, ref.Next, "`offset`")
}
