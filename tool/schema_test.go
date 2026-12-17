package tool

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func closedObject(props map[string]any, required ...any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// What is published forbids no additional property at any level, and is
// otherwise the schema; closing it again gives the schema back; and neither
// changes the schema it was given.
func TestASchemaIsOpenedAtEveryLevelAndClosedAgain(t *testing.T) {
	str := map[string]any{"type": "string"}
	schema := closedObject(map[string]any{
		"path":   str,
		"files":  map[string]any{"type": "array", "items": closedObject(map[string]any{"path": str, "at": closedObject(map[string]any{"line": str})}, "path")},
		"limits": closedObject(map[string]any{"bytes": map[string]any{"type": "integer"}}),
		"env":    map[string]any{"type": "object", "additionalProperties": str}, // a map: its values have a schema
		"any":    map[string]any{"type": "object"},
	}, "path")

	open := Open(schema)
	item := open["properties"].(map[string]any)["files"].(map[string]any)["items"].(map[string]any)
	for what, m := range map[string]map[string]any{
		"the result": open, "an item of a list": item, "an object in an item": item["properties"].(map[string]any)["at"].(map[string]any),
		"an object in the result": open["properties"].(map[string]any)["limits"].(map[string]any),
	} {
		assert.NotContains(t, m, "additionalProperties", what)
	}
	assert.Equal(t, []any{"path"}, open["required"], "what is required stays required")
	assert.Equal(t, str, open["properties"].(map[string]any)["env"].(map[string]any)["additionalProperties"], "a schema for a map's values is not a closing")

	assert.Equal(t, false, schema["additionalProperties"], "the schema it was given is as it was")
	assert.Equal(t, false, schema["properties"].(map[string]any)["limits"].(map[string]any)["additionalProperties"])

	again := Closed(open)
	assert.Equal(t, schema["properties"].(map[string]any)["files"], again["properties"].(map[string]any)["files"])
	assert.Equal(t, schema["properties"].(map[string]any)["limits"], again["properties"].(map[string]any)["limits"])
	assert.Equal(t, false, again["additionalProperties"])
	assert.NotContains(t, again["properties"].(map[string]any)["any"], "additionalProperties", "an object that names no property is not closed")
	assert.NotContains(t, open, "additionalProperties", "closing a copy leaves the open one open")
	assert.Nil(t, Open(nil))
	assert.Nil(t, Closed(nil))
}
