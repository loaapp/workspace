package conformance

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/loaapp/workspace/contract"
)

// checkNamed: rule 1.2 turned on the descriptions. A tool that cannot work
// here is not listed, and no description sends a model to one: no tool's
// description, nor any of its arguments' descriptions, names a tool of the
// contract that the server does not list. An embedder's own tools are held
// to it too, for the contract's names they use.
func checkNamed(_ context.Context, r *run) string {
	listed := make([]string, 0, len(r.tools))
	for _, t := range r.tools {
		listed = append(listed, t.Name)
	}
	for _, t := range r.tools {
		for _, said := range describedIn(t.Name, t.Description, t.InputSchema) {
			for _, name := range NamedUnlisted(said.text, listed) {
				r.failf("%s: %s names %s, which this server does not list", t.Name, said.where, name)
			}
		}
	}
	return ""
}

// said is one description a tool lists, and where it is.
type said struct{ where, text string }

// describedIn are a tool's description and each description in its input
// schema, with where each is ("the description", "argument check").
func describedIn(name, description string, input any) []said {
	out := []said{{"the description", description}}
	var schema map[string]any
	if raw, err := json.Marshal(input); err == nil {
		_ = json.Unmarshal(raw, &schema)
	}
	var walk func(path string, s map[string]any)
	walk = func(path string, s map[string]any) {
		if d, ok := s["description"].(string); ok && path != "" {
			out = append(out, said{"argument " + path, d})
		}
		props, _ := s["properties"].(map[string]any)
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if p, ok := props[k].(map[string]any); ok {
				walk(strings.TrimPrefix(path+"."+k, "."), p)
			}
		}
		if items, ok := s["items"].(map[string]any); ok {
			walk(path+"[]", items)
		}
	}
	walk("", schema)
	return out
}

// NamedUnlisted are the tools of the contract that a text names and that
// are not among listed, sorted, each once. A name that cannot be an
// ordinary word, one with an underscore (git_commit, restore_files), is
// matched wherever it stands as a whole word, but for a field of a result
// that shares the name, which is followed by a dot and the field's name
// (`file_snapshots.guard_seconds`). A name that is also an
// ordinary word (read, write, list, change, shell, patch, edit, stat,
// download) is matched only where the text plainly names a tool by it: in
// backticks (`shell`), after "call", before a call's arguments (`read {`),
// or as the owner of an argument (change's `check`). So an embedder's
// honest prose ("read the file", "a shell script") fails nothing, and a
// text that sends a model to a tool by its name is held to the list.
func NamedUnlisted(text string, listed []string) []string {
	var out []string
	for _, name := range contract.Tools() {
		if slices.Contains(listed, name) || !names(text, name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// names says text names the tool name, by the rule NamedUnlisted gives.
func names(text, name string) bool {
	q := regexp.QuoteMeta(name)
	if strings.Contains(name, "_") {
		// a name followed by a dot and a field is a field of a result that
		// shares the tool's name (`file_snapshots.guard_seconds`)
		return regexp.MustCompile(`(^|[^A-Za-z0-9_.])` + q + `($|[^A-Za-z0-9_.]|\.($|[^A-Za-z0-9_]))`).MatchString(text)
	}
	return regexp.MustCompile("`" + q + "`" + `|(?i:\bcall)\s+` + q + `\b|\b` + q + `\s*\{|\b` + q + "'s `").MatchString(text)
}
