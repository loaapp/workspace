package engine

import (
	"bytes"
	"io"
	"sort"
	"sync"

	"github.com/loaapp/workspace/engine/fault"
)

// Redaction (docs/design.md §6): what a command prints is redacted as it is
// taken in, before the capture, the output's file on disk, a watch or the
// embedder's Output sees a byte of it. Nothing the engine keeps of a
// command's output holds a secret's value, so nothing redacts on the way
// out, and the values are needed only while output can still come: the
// redactor holds them until its pipe has ended and its last bytes are
// written, and lets go of them then.
//
// Letting go is all Go allows: the redactor's list of values is emptied and
// unreferenced, and so is the prepared command's, so the values become
// garbage. A string cannot be overwritten in place, so the bytes stay in
// memory until the collector reuses them; no copy the engine can reach is
// left.

// minSecret is the shortest value that is redacted: a shorter one would
// replace common text.
const minSecret = 4

// secretValue is one value to redact and the text that stands for it.
type secretValue struct {
	label, value string
}

// valuesOf are the values of secrets (the text that stands for each, to the
// value) to redact, longest first and then by label, so that the order is
// the same each time.
func valuesOf(secrets map[string]string) []secretValue {
	out := make([]secretValue, 0, len(secrets))
	for label, v := range secrets {
		if len(v) >= minSecret {
			out = append(out, secretValue{label: label, value: v})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].value) != len(out[j].value) {
			return len(out[i].value) > len(out[j].value)
		}
		return out[i].label < out[j].label
	})
	return out
}

// redact replaces each secret's value in text with what stands for it: the
// map is from that text (SecretLabel of the variable's name) to the value.
func redact(text string, secrets map[string]string) string {
	if len(secrets) == 0 {
		return text
	}
	out, _ := scrub([]byte(text), valuesOf(secrets), true)
	return string(out)
}

// scrub is buf with each value in it replaced by its label, and what must
// wait for more bytes before it can be judged. Unless final, the longest end
// of buf that a value begins with is held back, since the next bytes may
// complete it; every value that begins before that is whole in buf. Values
// that overlap are replaced as one run, by the label of each in turn, and a
// value inside another by the other's alone, so that no byte of either is
// let through. A run that reaches into the held part is held with it.
func scrub(buf []byte, values []secretValue, final bool) (out, rest []byte) {
	n := len(buf)
	safe := n
	if !final {
		safe = n - heldBack(buf, values)
	}
	type span struct {
		from, to int
		label    string
	}
	var spans []span
	for _, v := range values {
		val := []byte(v.value)
		// a value found here begins before safe
		end := min(n, safe+len(val)-1)
		for at := 0; at < end; {
			i := bytes.Index(buf[at:end], val)
			if i < 0 {
				break
			}
			spans = append(spans, span{from: at + i, to: at + i + len(val), label: v.label})
			at += i + 1
		}
	}
	if len(spans) == 0 {
		return buf[:safe:safe], buf[safe:]
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].from != spans[j].from {
			return spans[i].from < spans[j].from
		}
		if spans[i].to != spans[j].to {
			return spans[i].to > spans[j].to
		}
		return spans[i].label < spans[j].label
	})
	out = make([]byte, 0, n)
	pos, cut := 0, safe
	for i := 0; i < len(spans); {
		from, to := spans[i].from, spans[i].to
		labels := []string{spans[i].label}
		for i++; i < len(spans) && spans[i].from < to; i++ {
			if spans[i].to > to {
				to = spans[i].to
				labels = append(labels, spans[i].label)
			}
		}
		if !final && to > safe {
			// a value that begins in the held part may overlap this run
			cut = from
			break
		}
		out = append(out, buf[pos:from]...)
		for _, l := range labels {
			out = append(out, l...)
		}
		pos = to
	}
	out = append(out, buf[pos:cut]...)
	return out, buf[cut:]
}

// heldBack is how many bytes at the end of buf a value begins with, without
// being whole there: the most of them over every value.
func heldBack(buf []byte, values []secretValue) int {
	most := 0
	for _, v := range values {
		for k := min(len(v.value)-1, len(buf)); k > most; k-- {
			if buf[len(buf)-k] == v.value[0] && string(buf[len(buf)-k:]) == v.value[:k] {
				most = k
				break
			}
		}
	}
	return most
}

// redactor is what stands between a command's pipe and its capture: it
// writes on what the command printed with each value replaced, holding back
// only what may be the start of a value, until the next bytes or the end
// judge it. Without values it writes on what it is given.
type redactor struct {
	mu     sync.Mutex
	to     io.Writer
	values []secretValue
	held   []byte
	// done is called once, when values it held are let go of.
	done func()
}

// newRedactor is a redactor of secrets in front of to. The map is emptied:
// the redactor holds the only copy of the values from then on.
func newRedactor(to io.Writer, secrets map[string]string) *redactor {
	r := &redactor{to: to, values: valuesOf(secrets)}
	clear(secrets)
	return r
}

// holding says the redactor holds values.
// scrubbed is line redacted of the values r holds, and whether it holds
// any: a line redacted with none would be the line as it was.
func (r *redactor) scrubbed(line string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.values) == 0 {
		return "", false
	}
	out, _ := scrub([]byte(line), r.values, true)
	return string(out), true
}

func (r *redactor) holding() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.values) > 0
}

func (r *redactor) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.values) == 0 {
		_, _ = r.to.Write(p)
		return len(p), nil
	}
	out, rest := scrub(append(r.held, p...), r.values, false)
	if len(out) > 0 {
		_, _ = r.to.Write(out)
	}
	r.held = append([]byte(nil), rest...)
	return len(p), nil
}

// end writes what was held back, judged as the end of the output, and lets
// go of the values: called when the command's pipe has ended, so that no
// more output can come.
func (r *redactor) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.held) > 0 {
		out, _ := scrub(r.held, r.values, true)
		_, _ = r.to.Write(out)
	}
	r.held = nil
	r.forget()
}

// forget lets go of the values, under r.mu.
func (r *redactor) forget() {
	for i := range r.values {
		r.values[i] = secretValue{}
	}
	r.values = nil
	if r.done != nil {
		r.done()
		r.done = nil
	}
}

// outputRedactor is the redactor a preparation answers a caller for a
// stream of its own (Prepared.Redactor): the engine's redactor, ended by
// Close, and refusing what is written after it, since a redactor that has
// let go of its values would write them on raw.
type outputRedactor struct {
	mu     sync.Mutex
	r      *redactor
	closed bool
}

// CodeRedactorClosed is a write to a preparation's redactor after its Close.
const CodeRedactorClosed = "conflict.redactor_closed"

func (o *outputRedactor) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return 0, fault.Conflict(CodeRedactorClosed, "the redactor was closed and has let go of its values: nothing was written").WithRetryable(false)
	}
	return o.r.Write(p)
}

// Close writes what was held back, judged as the end of the stream, and lets
// go of the values. It does not close the writer under it.
func (o *outputRedactor) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.closed {
		o.closed = true
		o.r.end()
	}
	return nil
}
