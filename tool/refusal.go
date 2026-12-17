package tool

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Retry values of a refusal. RetryAfter builds the third form.
const (
	RetryNo  = "no"
	RetryYes = "yes"
)

// RetryAfter says a retry may help after the given number of seconds.
func RetryAfter(seconds int) string { return fmt.Sprintf("after %d", seconds) }

// Refusal is an answer, not a failure: the code, the plain reason, what is true
// now, the call that would work next, and whether trying again may help
// (docs/workspace-1.md §3.6). It never holds a secret.
type Refusal struct {
	Code    string         `json:"code"`
	Reason  string         `json:"reason"`
	Now     string         `json:"now"`
	Next    string         `json:"next"`
	Retry   string         `json:"retry"`
	Details map[string]any `json:"details,omitempty"`
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Reason }

// AsRefusal finds a refusal in an error's chain.
func AsRefusal(err error) (*Refusal, bool) {
	var ref *Refusal
	if errors.As(err, &ref) {
		return ref, true
	}
	return nil, false
}

var (
	codeRE  = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	retryRE = regexp.MustCompile(`^(no|yes|after [1-9][0-9]*)$`)
)

// Check says what a refusal lacks, or nil. The registry holds every refusal to
// it, and so does the conformance checker.
func (r *Refusal) Check() error {
	switch {
	case !codeRE.MatchString(r.Code):
		return fmt.Errorf("the code %q is not dot-separated lower-case words", r.Code)
	case strings.TrimSpace(r.Reason) == "":
		return errors.New("no reason")
	case strings.TrimSpace(r.Now) == "":
		return errors.New("nothing of what is true now")
	case strings.TrimSpace(r.Next) == "":
		return errors.New("no next step")
	case !retryRE.MatchString(r.Retry):
		return fmt.Errorf("retry is %q, not no, yes or after <seconds>", r.Retry)
	}
	for _, s := range []string{r.Reason, r.Now, r.Next} {
		if strings.ContainsAny(s, "\n\r") {
			return errors.New("a field spans more than one line")
		}
	}
	return nil
}

// Text is the refusal as a model reads it: the form a transport sends as text.
func (r *Refusal) Text() string {
	return "refused: " + r.Code + "\n" +
		"reason: " + r.Reason + "\n" +
		"now: " + r.Now + "\n" +
		"next: " + r.Next + "\n" +
		"retry: " + r.Retry
}

// ParseRefusalText reads the text form back. It is the inverse of Text for the
// five fields a model reads; details travel only in the structured part.
func ParseRefusalText(text string) (*Refusal, error) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	names := []string{"refused", "reason", "now", "next", "retry"}
	if len(lines) != len(names) {
		return nil, fmt.Errorf("a refusal's text has %d lines, not %d", len(lines), len(names))
	}
	values := make([]string, len(names))
	for i, name := range names {
		v, ok := strings.CutPrefix(lines[i], name+": ")
		if !ok {
			return nil, fmt.Errorf("line %d does not start with %q", i+1, name+": ")
		}
		values[i] = v
	}
	return &Refusal{Code: values[0], Reason: values[1], Now: values[2], Next: values[3], Retry: values[4]}, nil
}
