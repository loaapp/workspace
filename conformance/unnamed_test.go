package conformance

import (
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
)

// A field whose name the description does not say is listed, at whatever
// depth it is, by its path; one it says is not; and a name inside a longer
// word is not a saying of it.
func TestFieldsNoDescriptionNamesAreListed(t *testing.T) {
	object := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	str := map[string]any{"type": "string"}
	tools := []*sdk.Tool{
		{Name: "all_said", Description: "Answers `state` and the `ended` count.", OutputSchema: object(map[string]any{"state": str, "ended": str})},
		{Name: "some_said", Description: "Lists `processes`, each suspended or not, with its `reason`.",
			OutputSchema: object(map[string]any{
				"processes": map[string]any{"type": "array", "items": object(map[string]any{"kind": str, "reason": str})},
				"ended":     str,
				"limits":    object(map[string]any{"commands": str}),
			})},
		{Name: "no_schema", Description: "Says nothing."},
	}
	assert.Equal(t, []Unnamed{{Tool: "some_said", Fields: []string{"ended", "limits", "limits.commands", "processes.kind"}}}, unnamedFields(tools))
	assert.Empty(t, unnamedFields(nil))
}

func TestANameIsSaidOnlyAsAWordOfItsOwn(t *testing.T) {
	assert.True(t, says("`exit` is its code", "exit"))
	assert.True(t, says("ends with exit", "exit"))
	assert.True(t, says("limits.commands is said", "commands"))
	assert.False(t, says("it exited", "exit"))
	assert.False(t, says("snapshot_after", "snapshot"))
	assert.False(t, says("", "exit"))
}
