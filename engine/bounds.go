package engine

import (
	"fmt"
	"unicode/utf8"

	"github.com/loaapp/workspace/engine/fault"
)

// The bounds of the strings of an engine's configuration that a tool's
// description prints (docs/workspace-1.md §5): each is held to its bound
// when the engine is made, so that no description is past its own bound
// whatever its owner configured. A description that prints a list (the
// hosts, the secrets) cuts the list to fit, and its elements are bounded
// here; one that prints a single string cuts it too, and the string is
// bounded here all the same, so that what a configuration says is said
// whole or refused at the start, never cut in silence.
const (
	// MaxRemoteURL is the most a remote's URL may hold: a few hundred
	// characters are a long one.
	MaxRemoteURL = 512
	// MaxAuthorName and MaxAuthorEmail bound who the commits are by; an
	// address is at most 254 characters.
	MaxAuthorName  = 100
	MaxAuthorEmail = 254
	// MaxHost bounds one host a command may reach: a name of 253
	// characters and a port.
	MaxHost = 260
	// MaxEnvName bounds the name of a variable a command is given, which
	// is the name an exposed secret is said by.
	MaxEnvName = 64
)

// tooLong is the refusal of a configuration's string past its bound,
// naming the setting and the bound.
func tooLong(field, what string, s string, bound int) error {
	n := utf8.RuneCountInString(s)
	return fault.Invalid(fmt.Sprintf("%s: %s is %d characters, and is at most %d: a tool's description says it, and every description has a bound", field, what, n, bound),
		fault.FieldDetail(field, "too_long", fmt.Sprintf("at most %d characters", bound)))
}

// over says s is past bound characters.
func over(s string, bound int) bool { return utf8.RuneCountInString(s) > bound }

// checkBounds holds the configuration's strings that a description prints
// to their bounds: the remote's URL and the author. The policy's (the hosts,
// the variables) are its Validate's.
func (c Config) checkBounds() error {
	if c.Remote != nil && over(c.Remote.URL, MaxRemoteURL) {
		return tooLong("remote.url", "the remote's URL", c.Remote.URL, MaxRemoteURL)
	}
	if over(c.Author.Name, MaxAuthorName) {
		return tooLong("author.name", "the author's name", c.Author.Name, MaxAuthorName)
	}
	if over(c.Author.Email, MaxAuthorEmail) {
		return tooLong("author.email", "the author's email", c.Author.Email, MaxAuthorEmail)
	}
	return nil
}
