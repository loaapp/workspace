package contract_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// defined are the definitions the package holds, found by the contract's
// names, so that this test and Def read one source.
func defined(t *testing.T) []tool.Def {
	t.Helper()
	var defs []tool.Def
	for _, name := range contract.Tools() {
		if d, ok := contract.Def(name); ok {
			assert.Equal(t, name, d.Name, "Def(%q) is another tool's definition", name)
			defs = append(defs, d)
		}
	}
	return defs
}

// Def answers a definition for the contract's names it holds and for no
// other, and each answer is a copy the caller may change.
func TestDefIsTheContractsDefinitionByName(t *testing.T) {
	assert.Len(t, defined(t), 24, "the tools this package defines")
	for _, name := range []string{"", "standin_shell", "Read", "greet"} {
		_, ok := contract.Def(name)
		assert.False(t, ok, "%q is not a tool of the contract", name)
	}
	// every tool of the contract is defined here or said to be unbuilt, with
	// what it waits on, and never both
	assert.Equal(t, []string{"download", "git_reset", "upload"}, slices.Sorted(maps.Keys(contract.Unbuilt())))
	for _, name := range contract.Tools() {
		_, ok := contract.Def(name)
		waits, unbuilt := contract.Unbuilt()[name]
		assert.NotEqual(t, ok, unbuilt, "%s is defined or unbuilt, never both nor neither", name)
		if unbuilt {
			assert.NotEmpty(t, waits, name)
		}
	}
	assert.Contains(t, contract.Unbuilt()["git_reset"], "waits on the decision whether git in the shell replaces it")
	d, _ := contract.Def(contract.ToolRead)
	d.Output["changed"] = true
	again, _ := contract.Def(contract.ToolRead)
	assert.NotContains(t, again.Output, "changed", "a caller's change reached the next caller")
	assert.Equal(t, contract.Read(), again)
}

// Every result schema of the contract is closed at every level, is published
// with no closing left in it, and closing what is published gives the
// contract's back: the published schema is the contract's with only the
// closing removed (rule 5.2a). Input schemas are not opened.
func TestEveryResultSchemaOpensAndClosesToItself(t *testing.T) {
	for _, d := range defined(t) {
		open := tool.Open(d.Output)
		published, err := json.Marshal(open)
		assert.NoError(t, err, d.Name)
		assert.NotContains(t, string(published), "additionalProperties", d.Name)
		assert.Equal(t, d.Output, tool.Closed(open), "%s: closed again it is the contract's", d.Name)
		closedAsWritten, _ := json.Marshal(d.Output)
		assert.Equal(t, strings.Count(string(closedAsWritten), `"properties":`), strings.Count(string(closedAsWritten), `"additionalProperties":false`),
			"%s: an object of the result names its properties and is not closed", d.Name)
		assert.Equal(t, false, d.Input["additionalProperties"], "%s: its arguments stay closed", d.Name)
	}
}
