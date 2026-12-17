package tool

// Open is a copy of a result's schema that forbids no additional property at
// any level: what a server publishes (the MCP standard, rule 5.2a). A
// client holds the list it fetched for as long as it is connected and checks
// each result against the schema it holds, so a published schema that is
// closed makes every field a later version adds a result that client refuses.
// The server, and the checker, hold results to the closed schema all the same.
func Open(schema map[string]any) map[string]any {
	return walk(schema, func(m map[string]any) {
		// a schema for the additional properties, or true, is left as it is
		if no, isBool := m["additionalProperties"].(bool); isBool && !no {
			delete(m, "additionalProperties")
		}
	})
}

// Closed is a copy of a schema in which every object that names its
// properties and does not say what others it takes, takes no others: Open,
// undone. The checker holds a result to it.
func Closed(schema map[string]any) map[string]any {
	return walk(schema, func(m map[string]any) {
		if _, ok := m["properties"].(map[string]any); !ok {
			return
		}
		if _, said := m["additionalProperties"]; !said {
			m["additionalProperties"] = false
		}
	})
}

// walk copies a schema and calls at on every schema in it: the schema, each
// of its properties, and what its arrays hold.
func walk(schema map[string]any, at func(map[string]any)) map[string]any {
	if schema == nil {
		return nil
	}
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		out[k] = v
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		copied := make(map[string]any, len(props))
		for name, p := range props {
			if m, ok := p.(map[string]any); ok {
				copied[name] = walk(m, at)
			} else {
				copied[name] = p
			}
		}
		out["properties"] = copied
	}
	if items, ok := schema["items"].(map[string]any); ok {
		out["items"] = walk(items, at)
	}
	at(out)
	return out
}
