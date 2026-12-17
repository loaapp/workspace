package conformance

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/contract"
)

// The secrets a workspace has (docs/workspace-1.md §3.6, §6.1, §6.4; rule
// 7.1). From outside, with nothing given, the checker can hold what
// `workspace` says of them to its form, and have a command print an exposed
// secret, which must come back as its variable's name in brackets: the
// checker never learns the value, and does not need to. Given a test
// secret, made up for the run, it also looks for the value, and for its
// common encodings, where the contract says it never is.

// TestSecret is a secret the run is given: the name `workspace` reports it
// under, and its value, which the workspace's owner put there for the run.
// The value is a made-up one: the run looks for it, and never prints it.
type TestSecret struct {
	Name  string
	Value string
}

// MinSecretChars is the shortest value the contract hides in a command's
// output (§6.4): a shorter one is printed as it is, and a test secret
// shorter than it is refused.
const MinSecretChars = 4

// hidden is what stands in the run's report for the test secret, and for
// each of its forms.
const hidden = "[the test secret]"

// secretForm is one form the test secret could travel in.
type secretForm struct {
	name, text string
}

// secretForms are the value and its common encodings, the value first and
// the longest of the rest before the shorter, so that a scrub of one does
// not leave a part of another.
func secretForms(v string) []secretForm {
	b := []byte(v)
	out := []secretForm{{"its value", v}}
	seen := map[string]bool{v: true}
	for _, f := range []secretForm{
		{"its value in base64", base64.StdEncoding.EncodeToString(b)},
		{"its value in base64", base64.RawStdEncoding.EncodeToString(b)},
		{"its value in URL-safe base64", base64.URLEncoding.EncodeToString(b)},
		{"its value in URL-safe base64", base64.RawURLEncoding.EncodeToString(b)},
		{"its value in hexadecimal", hex.EncodeToString(b)},
		{"its value in hexadecimal", strings.ToUpper(hex.EncodeToString(b))},
		{"its value URL-encoded", url.QueryEscape(v)},
		{"its value URL-encoded", url.PathEscape(v)},
	} {
		if !seen[f.text] {
			seen[f.text] = true
			out = append(out, f)
		}
	}
	rest := out[1:]
	sort.SliceStable(rest, func(i, j int) bool { return len(rest[i].text) > len(rest[j].text) })
	return out
}

// scrub is text with the test secret, in each of its forms, replaced: what
// the run says never holds it, whatever the server sent.
func (r *run) scrub(text string) string {
	if r.secret == nil && len(r.extra) == 0 {
		return text
	}
	// the longest form first, so that one inside another is not half replaced
	forms := append(slices.Clone(r.forms), r.extra...)
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i].text) > len(forms[j].text) })
	for _, f := range forms {
		text = strings.ReplaceAll(text, f.text, hidden)
	}
	return text
}

// commandOutputTools are the tools whose results carry what a command
// printed. A command that encodes a secret prints it encoded, and the
// contract hides only the value itself there (§6.4).
var commandOutputTools = []string{contract.ToolShell, contract.ToolProcessOutput, contract.ToolProcessWait}

// lookFor records where an answer carries the test secret where the
// contract says it never is: a refusal of any tool (§3.6), what
// `workspace` says (§6.1), in any form; a command's output, as the value
// itself (§6.4). What a tool reads back from a file is not looked at: the
// contract promises nothing of a file a command wrote.
func (r *run) lookFor(name string, a *answer) {
	if r.secret == nil {
		return
	}
	var where string
	forms := r.forms
	switch {
	case a.isError:
		where = "refusal"
	case name == contract.ToolWorkspace:
		where = "result"
	case slices.Contains(commandOutputTools, name):
		where, forms = "result", r.forms[:1]
	default:
		return
	}
	text := strings.Join(strs(a.structured, strs(asText(a.text), []string{a.text})), "\n")
	for _, f := range forms {
		if strings.Contains(text, f.text) {
			leak := fmt.Sprintf("%s: a %s carries the test secret %q (%s)", name, where, r.secret.Name, f.name)
			if !slices.Contains(r.leaks, leak) {
				r.leaks = append(r.leaks, leak)
			}
			return
		}
	}
}

// asText is text read as JSON, where it is JSON; nil otherwise.
func asText(text string) any {
	var v any
	if json.Unmarshal([]byte(text), &v) != nil {
		return nil
	}
	return v
}

// strs appends every string in v, at any depth, to out.
func strs(v any, out []string) []string {
	switch x := v.(type) {
	case string:
		out = append(out, x)
	case []any:
		for _, e := range x {
			out = strs(e, out)
		}
	case map[string]any:
		for _, e := range x {
			out = strs(e, out)
		}
	}
	return out
}

// variableName is a name a command reads from its environment.
var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// sayWays is the three ways a secret reaches the work, as a sentence says
// them.
func sayWays() string {
	w := contract.Ways()
	return strings.Join(w[:len(w)-1], ", ") + " and " + w[len(w)-1]
}

// maxPrinted is the most exposed secrets the run has a command print.
const maxPrinted = 8

// checkSecrets: §3.6, §6.1, §6.4 and rule 7.1.
func checkSecrets(ctx context.Context, r *run) string {
	if skip := r.need(contract.ToolWorkspace); skip != "" {
		return skip
	}
	w := r.result(ctx, contract.ToolWorkspace, map[string]any{})
	if w == nil {
		return ""
	}
	// what workspace says of each secret is in its form: a name, one of
	// the three ways, and for an exposed one its variable, for a gated one
	// the hosts it is attached to requests to, for a git one the tools
	// listed that use it
	var exposed []string
	given := false
	for i, s := range objects(w["secrets"]) {
		name, _ := s["name"].(string)
		at := fmt.Sprintf("workspace: secrets[%d]", i)
		if strings.TrimSpace(name) == "" {
			r.failf("%s names no secret (`name`)", at)
		}
		if r.secret != nil && name == r.secret.Name {
			given = true
		}
		switch s["how"] {
		case contract.WayExposed:
			v, _ := s["variable"].(string)
			if v == "" {
				r.failf("%s (%s) is exposed, and does not say the variable a command finds it in (`variable`)", at, r.scrub(name))
				continue
			}
			exposed = append(exposed, v)
		case contract.WayGated:
			hosts := texts(s["hosts"])
			if len(hosts) == 0 {
				r.failf("%s (%s) is gated, and does not say the hosts it is attached to requests to (`hosts`)", at, r.scrub(name))
			}
			for _, h := range hosts {
				if strings.TrimSpace(h) == "" {
					r.failf("%s (%s) is gated to a host that is empty (`hosts`)", at, r.scrub(name))
				}
			}
		case contract.WayGit:
			// its operations are git's, named by the tools that make them. A
			// server that lists a git tool carries its git secrets with its
			// own tools, and lists each operation named; one that lists
			// neither has them attached outside the machine, and is held to
			// nothing more
			ops := texts(s["operations"])
			if len(ops) == 0 {
				r.failf("%s (%s) is a git secret, and does not say the tools that use it (`operations`)", at, r.scrub(name))
			}
			var listed []string
			for _, op := range contract.GitOperations() {
				if r.tool(op) != nil {
					listed = append(listed, op)
				}
			}
			for _, op := range ops {
				switch {
				case !slices.Contains(contract.GitOperations(), op):
					r.failf("%s (%s) is a git secret for %s, which is no git operation (%s)", at, r.scrub(name), r.scrub(op), strings.Join(contract.GitOperations(), ", "))
				case len(listed) > 0 && r.tool(op) == nil:
					r.failf("%s (%s) is a git secret for %s, which the server does not list, while it lists %s: its own tools carry its git secrets",
						at, r.scrub(name), op, strings.Join(listed, " and "))
				}
			}
		default:
			r.failf("%s (%s) says it reaches the work by %v, which is none of %s (`how`)", at, r.scrub(name), r.scrub(fmt.Sprint(s["how"])), sayWays())
		}
	}
	if r.secret != nil {
		// refusals the run provokes, which must not carry it either
		if r.tool(contract.ToolRead) != nil {
			_, _ = r.call(ctx, contract.ToolRead, map[string]any{"path": r.path("no-such-secret.txt")})
		}
		if r.tool(contract.ToolProcessOutput) != nil {
			_, _ = r.call(ctx, contract.ToolProcessOutput, map[string]any{"process": "conformance-no-such-process"})
		}
		if !given {
			r.failf("workspace: the run was given the secret %q, and the result does not report it among `secrets`", r.secret.Name)
		}
		for _, t := range r.tools {
			raw, _ := json.Marshal(t)
			for _, f := range r.forms {
				if strings.Contains(string(raw), f.text) {
					r.failf("%s: its definition in the list of tools carries the test secret %q (%s)", t.Name, r.secret.Name, f.name)
					break
				}
			}
		}
	}

	var skips []string
	printed := 0
	if len(exposed) > 0 && r.tool(contract.ToolShell) == nil {
		skips = append(skips, "workspace reports a secret exposed to commands, and the server does not list shell to print it with")
	} else {
		for _, v := range exposed[:min(len(exposed), maxPrinted)] {
			if why := r.printSecret(ctx, v); why != "" {
				skips = append(skips, why)
				continue
			}
			printed++
		}
	}
	for _, leak := range r.leaks {
		r.failf("%s", leak)
	}
	switch {
	case printed > 0 || r.secret != nil:
		return ""
	case len(exposed) == 0:
		return "workspace reports no secret exposed to commands, and the run was given no test secret to look for"
	}
	return strings.Join(skips, "; ")
}

// printSecret has a command print the exposed secret in variable between
// two markers of the run's, and holds what comes back to the contract: the
// variable's name in brackets, in shell's output, in process_output's and
// in the line process_wait finds, where those are listed. The checker never
// holds the value; the command prints its length too, which is not the
// value, so that a value the contract does not hide (fewer than four
// characters) is told apart from one that came through. It answers why the
// secret could not be tried, "" when it was.
func (r *run) printSecret(ctx context.Context, variable string) string {
	if !variableName.MatchString(variable) {
		r.failf("workspace: the exposed secret's variable %q is not a name a command can read from its environment", r.scrub(variable))
		return ""
	}
	label := "[" + variable + "]"
	begin, end := "conformance-"+r.id+"-begin:", ":conformance-"+r.id+"-end"
	length := "conformance-" + r.id + "-length:"
	args := map[string]any{"command": fmt.Sprintf(`printf '%%s%%s\n' %s "${#%s}"; printf '%%s%%s%%s\n' %s "$%s" %s`,
		shellQuote(length), variable, shellQuote(begin), variable, shellQuote(end))}
	a, err := r.call(ctx, contract.ToolShell, args)
	switch {
	case err != nil:
		r.failf("shell, printing the secret in %s: the call failed at the protocol: %v", variable, err)
		return ""
	case a.isError:
		return fmt.Sprintf("the command that prints the secret in %s was refused (%s), so its output could not be looked at", variable, code(a, nil))
	}
	sh, _ := a.structured.(map[string]any)
	if form := r.textForm(contract.ToolShell); form != nil && a.structured == nil {
		sh, _ = form.ParseText(a.text)
	}
	output, _ := sh["output"].(string)
	n := -1
	for _, line := range strings.Split(output, "\n") {
		if rest, ok := strings.CutPrefix(line, length); ok {
			n, _ = strconv.Atoi(strings.TrimSpace(rest))
		}
	}
	switch {
	case n < 0:
		r.failf("shell, printing the secret in %s: the output does not hold the length the command printed", variable)
		return ""
	case n < MinSecretChars:
		return fmt.Sprintf("the secret in %s is %d characters long, and the contract hides only a value of %d or more", variable, n, MinSecretChars)
	}
	held := func(what, text string) {
		_, after, ok := strings.Cut(text, begin)
		between, _, closed := strings.Cut(after, end)
		switch {
		case !ok || !closed:
			if strings.Contains(text, label) {
				r.failf("%s, printing the secret in %s: the markers the command printed around it are not there whole, and %s is: the value may be part of a marker; run it again, under another id", what, variable, label)
				return
			}
			r.failf("%s, printing the secret in %s: the output does not hold the markers the command printed around it", what, variable)
		case between != label:
			// never what is between: it may be the value
			r.failf("%s: a command printed the secret in %s (%d characters) between two markers, and what comes back between them is not %s, which stands for it (§6.4): the value, or something else, came through", what, variable, n, label)
		}
	}
	held("shell", output)
	process, _ := sh["process"].(string)
	if process == "" {
		return ""
	}
	if r.tool(contract.ToolProcessOutput) != nil {
		if o := r.result(ctx, contract.ToolProcessOutput, map[string]any{"process": process, "offset": 0}); o != nil {
			out, _ := o["output"].(string)
			held("process_output", out)
		}
	}
	if r.tool(contract.ToolProcessWait) != nil {
		if w := r.result(ctx, contract.ToolProcessWait, map[string]any{"process": process, "until": "output", "pattern": "^" + regexp.QuoteMeta(begin)}); w != nil {
			line, _ := w["line"].(string)
			held("process_wait", line)
		}
	}
	return ""
}
