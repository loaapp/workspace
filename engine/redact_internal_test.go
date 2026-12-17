package engine

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The values of these tests are obvious fakes.
var fakeValues = map[string]string{"[LONG]": "fake-long-value-0001", "[SHORT]": "fake", "[TINY]": "abc"}

// redactedInChunks is text written to a redactor in the chunks cut at the
// given places, then ended, as the capture receives it.
func redactedInChunks(text string, cuts ...int) string {
	var got bytes.Buffer
	values := map[string]string{}
	for k, v := range fakeValues {
		values[k] = v
	}
	r := newRedactor(&got, values)
	at := 0
	for _, c := range append(cuts, len(text)) {
		_, _ = r.Write([]byte(text[at:c]))
		at = c
	}
	r.end()
	return got.String()
}

// A value is redacted wherever the output is cut: across two reads, in the
// last bytes before the end, one inside another, and one beside another.
// What can only be the start of a value is held back until the next bytes
// say, and nothing else is.
func TestTheRedactorRedactsAValueWhereverTheOutputIsCut(t *testing.T) {
	for _, text := range []string{
		"a fake-long-value-0001 b\n",
		"fake-long-value-0001",
		"x fake y fakefake-long-value-0001fake\n",
		"tail ends in fake-long-value-00",
		"abc is too short to stand for anything\n",
	} {
		want := redact(text, fakeValues)
		assert.NotContains(t, want, "fake-long-value-0001")
		for i := 0; i <= len(text); i++ {
			for j := i; j <= len(text); j++ {
				assert.Equal(t, want, redactedInChunks(text, i, j), "cut at %d and %d", i, j)
			}
		}
	}
	assert.Equal(t, "a [LONG] b\n", redact("a fake-long-value-0001 b\n", fakeValues))
	assert.Equal(t, "x [SHORT] y [SHORT][LONG][SHORT]\n", redact("x fake y fakefake-long-value-0001fake\n", fakeValues))
	assert.Equal(t, "tail ends in [SHORT]-long-value-00", redact("tail ends in fake-long-value-00", fakeValues), "a value cut off by the end is not whole, and only the one inside it is replaced")

	var got bytes.Buffer
	r := newRedactor(&got, map[string]string{"[LONG]": "fake-long-value-0001"})
	_, _ = r.Write([]byte("ready\n"))
	assert.Equal(t, "ready\n", got.String(), "a line that cannot begin a value is written on at once")
	_, _ = r.Write([]byte("then fake-lo"))
	assert.Equal(t, "ready\nthen ", got.String(), "what may begin a value waits for the next bytes")
}

// Values that overlap are replaced as one run, so no byte of either is let
// through, and a value inside another goes with it.
func TestOverlappingValuesLetNoByteThrough(t *testing.T) {
	values := map[string]string{"[A]": "xxfake-ab", "[B]": "fake-abcd-yy", "[C]": "abcd"}
	text := "1 xxfake-abcd-yy 2\n"
	want := "1 [A][B] 2\n"
	assert.Equal(t, want, redact(text, values))
	for i := 0; i <= len(text); i++ {
		var got bytes.Buffer
		r := newRedactor(&got, map[string]string{"[A]": "xxfake-ab", "[B]": "fake-abcd-yy", "[C]": "abcd"})
		_, _ = r.Write([]byte(text[:i]))
		_, _ = r.Write([]byte(text[i:]))
		r.end()
		assert.Equal(t, want, got.String(), "cut at %d", i)
	}
}

// The redactor holds the only copy of the values, and lets go of them when
// the output ends: the map it was given is emptied at once, and what it
// writes after its end is written as it comes.
func TestTheRedactorLetsGoOfTheValuesAtTheEnd(t *testing.T) {
	values := map[string]string{"[LONG]": "fake-long-value-0001"}
	var got bytes.Buffer
	ended := 0
	r := newRedactor(&got, values)
	r.done = func() { ended++ }
	assert.Empty(t, values, "the map it was given is emptied")
	assert.True(t, r.holding())
	_, _ = r.Write([]byte("one fake-long-value-0001"))
	r.end()
	assert.False(t, r.holding())
	assert.Nil(t, r.values)
	assert.Equal(t, 1, ended)
	r.end()
	assert.Equal(t, 1, ended, "it is let go of once")
	assert.Equal(t, "one [LONG]", got.String())
	assert.False(t, strings.Contains(got.String(), "fake-long-value-0001"))
}
