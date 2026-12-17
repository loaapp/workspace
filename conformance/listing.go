package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/contract"
)

// baseline names the tools of workspace/1 (docs/workspace-1.md §6), from the
// contract as data.
var baseline = func() map[string]bool {
	m := map[string]bool{}
	for _, name := range contract.Tools() {
		m[name] = true
	}
	return m
}()

// notOffered are the contract's tools the server does not list, sorted. A
// tool that is not offered is reported, and is never a pass.
func notOffered(tools []*sdk.Tool) []string {
	listed := map[string]bool{}
	for _, t := range tools {
		listed[t.Name] = true
	}
	out := []string{}
	for _, name := range contract.Tools() {
		if !listed[name] {
			out = append(out, name)
		}
	}
	return out
}

// measureListing is the listing's size: the baseline's tools (those
// workspace/1 names) summed toward its budget, and the others, an
// embedder's own, summed apart toward the bound the run was given for them.
// What a server publishes for a tool of the contract's name beyond the
// contract's own definition, an argument the contract's tool has not (the
// hosted sandbox's edge adds `sandbox` to every tool), is the embedder's addition:
// it is taken out of that tool's size and counted with the embedder's own
// tools. It is measured as the difference it makes to the input schema's
// compact JSON, so that the baseline and the extension sum to what a model
// is sent. The description is the server's own text, and stays the
// baseline's.
func measureListing(tools []*sdk.Tool, extensionBudget int) Listing {
	l := Listing{Tools: []ToolSize{}, Budget: ListingBudget, DescriptionBudget: DescriptionBudget, ExtensionBudget: extensionBudget}
	for _, t := range tools {
		input, _ := json.Marshal(t.InputSchema)
		size := ToolSize{
			Name:        t.Name,
			Description: len(t.Description),
			Baseline:    baseline[t.Name],
		}
		own := len(input)
		if def, ok := contract.Def(t.Name); ok {
			if full, rest, added := withoutAdded(input, def.Input); len(added) > 0 {
				size.Added, size.AddedArguments, own = full-rest, added, len(input)-(full-rest)
			}
		}
		size.Characters = len(t.Name) + len(t.Description) + own
		l.Tools = append(l.Tools, size)
		l.Characters += size.Characters + size.Added
		l.AddedCharacters += size.Added
		l.ExtensionCharacters += size.Added
		if size.Baseline {
			l.BaselineCharacters += size.Characters
		} else {
			l.ExtensionCharacters += size.Characters
		}
	}
	if extensionBudget <= 0 {
		l.ExtensionBudget = 0
		l.ExtensionNote = "no bound was given for the tools that are not the contract's, nor for what is added to the contract's: their size is reported and fails nothing"
	}
	return l
}

// withoutAdded measures a published input schema against the contract's
// own: its size as compact JSON, its size without the arguments the
// contract's has not (each taken out of its properties and of what is
// required), and the names of those, sorted.
func withoutAdded(published []byte, contract map[string]any) (full, rest int, added []string) {
	var schema map[string]any
	if json.Unmarshal(published, &schema) != nil {
		return len(published), len(published), nil
	}
	whole, _ := json.Marshal(schema)
	props, _ := schema["properties"].(map[string]any)
	theirs, _ := contract["properties"].(map[string]any)
	for name := range props {
		if _, ok := theirs[name]; !ok {
			added = append(added, name)
		}
	}
	if len(added) == 0 {
		return len(whole), len(whole), nil
	}
	sort.Strings(added)
	for _, name := range added {
		delete(props, name)
	}
	if req, ok := schema["required"].([]any); ok {
		kept := []any{}
		for _, r := range req {
			if n, _ := r.(string); !slices.Contains(added, n) {
				kept = append(kept, r)
			}
		}
		schema["required"] = kept
	}
	without, _ := json.Marshal(schema)
	return len(whole), len(without), added
}

// checkBudget: the listing's size (docs/workspace-1.md §5; rule 1.4). Every
// description is held to its bound; the baseline's tools are held to the
// budget of the list, and the others, an embedder's own, to the bound the
// run was given for them, where it was given one.
func checkBudget(_ context.Context, r *run) string {
	l := measureListing(r.tools, r.extensionBudget)
	for _, t := range l.Tools {
		if t.Description > l.DescriptionBudget {
			r.failf("%s: its description is %d characters, past the bound of %d", t.Name, t.Description, l.DescriptionBudget)
		}
	}
	if l.BaselineCharacters > l.Budget {
		r.failf("the baseline's tools are listed in %d characters, past the budget of %d, over it by %d; the largest: %s",
			l.BaselineCharacters, l.Budget, l.BaselineCharacters-l.Budget, largest(l.Tools, true, 5))
	}
	if l.ExtensionBudget > 0 && l.ExtensionCharacters > l.ExtensionBudget {
		var names []string
		for _, t := range l.Tools {
			if !t.Baseline {
				names = append(names, t.Name)
			}
			if t.Added > 0 {
				names = append(names, "what is added to "+t.Name)
			}
		}
		r.failf("the tools that are not the contract's (%s) are listed in %d characters, past the bound of %d given for them, over it by %d; the largest: %s",
			strings.Join(names, ", "), l.ExtensionCharacters, l.ExtensionBudget, l.ExtensionCharacters-l.ExtensionBudget, largest(l.Tools, false, 5))
	}
	return ""
}

// largest says the n largest of the baseline's tools, or of the others,
// each with its size, the largest first.
func largest(tools []ToolSize, baseline bool, n int) string {
	var of []ToolSize
	for _, t := range tools {
		if t.Baseline == baseline {
			of = append(of, t)
		}
	}
	sort.SliceStable(of, func(i, j int) bool { return of[i].Characters > of[j].Characters })
	var said []string
	for _, t := range of[:min(n, len(of))] {
		said = append(said, fmt.Sprintf("%s %d", t.Name, t.Characters))
	}
	return strings.Join(said, ", ")
}

// Unnamed is a tool and the fields of its result whose names its description
// does not say.
type Unnamed struct {
	Tool   string   `json:"tool"`
	Fields []string `json:"fields"`
}

// unnamedFields are, for each listed tool, the fields of its published result
// schema, at any depth, whose names are not in its description (rule 1.4a: a
// model is shown the description and not the result's schema). A name that
// explains itself needs no saying, and a program cannot tell which does: this
// is a list for a person to judge, and never a failure.
func unnamedFields(tools []*sdk.Tool) []Unnamed {
	out := []Unnamed{}
	for _, t := range tools {
		raw, err := json.Marshal(t.OutputSchema)
		if err != nil || t.OutputSchema == nil {
			continue
		}
		var schema any
		if json.Unmarshal(raw, &schema) != nil {
			continue
		}
		seen := map[string]bool{}
		fields := []string{}
		var walk func(path string, node any)
		walk = func(path string, node any) {
			m, ok := node.(map[string]any)
			if !ok {
				return
			}
			props, _ := m["properties"].(map[string]any)
			names := make([]string, 0, len(props))
			for name := range props {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				at := name
				if path != "" {
					at = path + "." + name
				}
				if !seen[at] && !says(t.Description, name) {
					seen[at] = true
					fields = append(fields, at)
				}
				walk(at, props[name])
			}
			walk(path, m["items"])
		}
		walk("", schema)
		if len(fields) > 0 {
			out = append(out, Unnamed{Tool: t.Name, Fields: fields})
		}
	}
	return out
}

// says reports whether text holds name as a word of its own: `ended` is not
// said by "suspended".
func says(text, name string) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(name)
		if (start == 0 || !wordByte(text[start-1])) && (end == len(text) || !wordByte(text[end])) {
			return true
		}
		from = start + 1
	}
}

func wordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
