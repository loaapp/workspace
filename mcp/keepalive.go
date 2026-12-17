package mcp

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// keepAlive wraps the SDK's streamable HTTP handler so that a call's response
// does not fall silent: once it has been quiet for `every`, a comment line of
// the event-stream format is written on it, and again each `every` after, until
// the handler returns. A client ignores a comment line by that format.
//
// This is a workaround, to be retired when the SDK keeps a response alive
// itself (docs/decisions/mcp-library.md). It rests on one assumption: the SDK
// answers a POST as an event stream. If the wrapper has opened the response as
// a stream and the SDK then answers as anything else, the wrapper does not
// translate; it writes nothing more and the response ends without a result, so
// the caller sees a failure, never a result in the wrong form. A test pins the
// assumption against the pinned SDK.
//
// No comment is written before the request's body has been read (bufferBody).
func keepAlive(next http.Handler, every time.Duration, ticker tickerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			next.ServeHTTP(w, r)
			return
		}
		// The request's body is read whole before anything else. On HTTP/1 a
		// body may be gone once the response has begun, so a comment written
		// while the handler was still reading would cost the call. A body
		// that is too large to hold, or that fails to read, goes to the handler
		// as it is, with no keep-alive.
		if !bufferBody(r) {
			next.ServeHTTP(w, r)
			return
		}
		kw := newKeptWriter(w)
		done := make(chan struct{})
		go func() {
			ticks, stop := ticker(every)
			defer stop()
			for {
				select {
				case <-done:
					return
				case <-r.Context().Done():
					return
				case <-ticks:
					kw.comment()
				}
			}
		}()
		next.ServeHTTP(kw, r)
		close(done)
		kw.finish()
	})
}

// maxBufferedBody is the largest request body the wrapper holds in memory. A
// call's arguments are far smaller: text in one call is at most 64 KiB
// (docs/workspace-1.md §3.5).
const maxBufferedBody = 1 << 20

// bufferBody reads the request's body into memory and puts it back for the
// handler. It reports false, with the body put back unread or as far as it was
// read, when the body is larger than maxBufferedBody or reading it failed; the
// handler then meets the same bytes and the same error it would have met.
func bufferBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	orig := r.Body
	buf, err := io.ReadAll(io.LimitReader(orig, maxBufferedBody+1))
	rest := io.Reader(orig)
	if err != nil {
		rest = failingReader{err}
	}
	if err != nil || len(buf) > maxBufferedBody {
		r.Body = readCloser{io.MultiReader(bytes.NewReader(buf), rest), orig}
		return false
	}
	r.Body = readCloser{bytes.NewReader(buf), orig}
	return true
}

type readCloser struct {
	io.Reader
	io.Closer
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

// tickerFunc starts a ticker and returns its channel and how to stop it. Time is
// handed in, so a test drives the ticks itself and never waits.
type tickerFunc func(every time.Duration) (ticks <-chan time.Time, stop func())

func realTicker(every time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(every)
	return t.C, t.Stop
}

// keptWriter serialises the wrapped handler's writes with the comment lines.
//
// The handler sets its headers on a map of the wrapper's own, which only the
// handler's goroutine touches; they are copied to the real response under the
// lock when the handler writes its header. The ticker's goroutine touches only
// the real response, under the same lock.
type keptWriter struct {
	http.ResponseWriter
	own http.Header // the handler's headers, until it writes them

	mu sync.Mutex
	// started: a header has been written, by the handler or by a comment.
	started bool
	// opened: a comment wrote the header, as an event stream, before the
	// handler wrote anything.
	opened bool
	// stream: the response under way is an event stream.
	stream bool
	// failed: the handler answered as something other than a stream after a
	// comment had opened one. Everything after is dropped.
	failed   bool
	finished bool
}

func newKeptWriter(w http.ResponseWriter) *keptWriter {
	return &keptWriter{ResponseWriter: w, own: http.Header{}}
}

// Header returns the handler's own header map.
func (k *keptWriter) Header() http.Header { return k.own }

func (k *keptWriter) WriteHeader(code int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.header(code)
}

// header is called with the lock held, from the handler's goroutine, when the
// handler writes its header or its first bytes.
func (k *keptWriter) header(code int) {
	answersAsStream := code == http.StatusOK && isEventStream(k.own.Get("Content-Type"))
	if k.opened {
		// The stream is already open with status 200. Anything but a 200 event
		// stream from the handler cannot be carried on it.
		if !answersAsStream {
			k.failed = true
		}
		return
	}
	if k.started {
		return
	}
	k.started, k.stream = true, answersAsStream
	real := k.ResponseWriter.Header()
	for name, values := range k.own {
		real[name] = values
	}
	k.ResponseWriter.WriteHeader(code)
}

func (k *keptWriter) Write(b []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.header(http.StatusOK)
	if k.failed {
		return 0, http.ErrAbortHandler
	}
	return k.ResponseWriter.Write(b)
}

// Flush lets the SDK's response controller flush through the wrapper.
func (k *keptWriter) Flush() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.failed {
		return
	}
	_ = http.NewResponseController(k.ResponseWriter).Flush()
}

// comment is called from the ticker's goroutine.
func (k *keptWriter) comment() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.finished || k.failed {
		return
	}
	if !k.started {
		real := k.ResponseWriter.Header()
		real.Set("Content-Type", "text/event-stream")
		real.Set("Cache-Control", "no-cache, no-transform")
		k.started, k.opened, k.stream = true, true, true
		k.ResponseWriter.WriteHeader(http.StatusOK)
	}
	if !k.stream {
		return // the handler answered as something else; leave it alone
	}
	_, _ = k.ResponseWriter.Write([]byte(": waiting\n\n"))
	_ = http.NewResponseController(k.ResponseWriter).Flush()
}

func (k *keptWriter) finish() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.finished = true
}

func isEventStream(contentType string) bool {
	return strings.HasPrefix(contentType, "text/event-stream")
}
