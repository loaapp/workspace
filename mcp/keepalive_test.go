package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/loaapp/workspace/tool"
)

// A registry of one tool that answers when the test lets it.
func waiting(t *testing.T) (reg *tool.Registry, release chan struct{}) {
	t.Helper()
	release = make(chan struct{})
	reg = tool.NewRegistry()
	err := reg.Add(tool.Tool{
		Def: tool.Def{
			Name: "wait", Description: "Answers when it is let go.",
			Input:  map[string]any{"type": "object"},
			Output: map[string]any{"type": "object", "properties": map[string]any{"done": map[string]any{"type": "boolean"}}, "required": []any{"done"}},
			Hints:  tool.Hints{ReadOnly: true},
		},
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return map[string]any{"done": true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return reg, release
}

func post(t *testing.T, url string) *http.Response {
	t.Helper()
	res, err := doPost(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func doPost(url string) (*http.Response, error) {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait","arguments":{}}}`
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	return http.DefaultClient.Do(req)
}

// hangGuard bounds a step that should happen at once. It is not a wait for
// something to come true: when it fires the test fails, saying what it was
// waiting for, in seconds and not at the package's timeout.
const hangGuard = 20 * time.Second

// The keep-alive wrapper rests on this: the pinned SDK answers a tool call as
// an event stream. If a new version of the SDK answers otherwise, this fails,
// and the wrapper must be looked at again before the version is taken
// (docs/decisions/mcp-library.md).
func TestTheSDKAnswersAToolCallAsAnEventStream(t *testing.T) {
	reg, release := waiting(t)
	close(release)
	srv := httptest.NewServer(Handler(reg, Options{Name: "t", Version: "1"})) // no keep-alive: the SDK alone
	defer srv.Close()
	res := post(t, srv.URL)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !isEventStream(ct) {
		t.Fatalf("the SDK answered a tool call as %q, not an event stream", ct)
	}
}

func TestASilentCallIsKeptAliveAndThenAnswered(t *testing.T) {
	reg, release := waiting(t)
	ticks := make(chan time.Time)
	h := keepAlive(Handler(reg, Options{Name: "t", Version: "1"}), time.Hour, func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() {}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	answered, failed := make(chan *http.Response, 1), make(chan error, 1)
	go func() {
		res, err := doPost(srv.URL)
		if err != nil {
			failed <- err
			return
		}
		answered <- res
	}()
	// tick hands the wrapper one tick, and fails at once if nothing is there
	// to take it: the request did not reach the server, or has already ended.
	tick := func() {
		t.Helper()
		select {
		case ticks <- time.Time{}:
		case err := <-failed:
			t.Fatalf("the request failed: %v", err)
		case <-time.After(hangGuard):
			t.Fatal("nothing took the tick: the request has ended, or its body was never read")
		}
	}

	// Nothing has been sent: the call is silent until the first tick.
	tick()
	var res *http.Response
	select {
	case res = <-answered:
	case err := <-failed:
		t.Fatalf("the request failed: %v", err)
	case <-time.After(hangGuard):
		t.Fatal("no response began after the first tick")
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); !isEventStream(ct) {
		t.Fatalf("content type %q", ct)
	}
	lines := bufio.NewReader(res.Body)
	readLine := func() string {
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the stream: %v", err)
		}
		return strings.TrimRight(line, "\n")
	}
	if l := readLine(); l != ": waiting" {
		t.Fatalf("first line %q, want a comment", l)
	}
	tick()
	readLine() // the blank line that ends the first comment
	if l := readLine(); l != ": waiting" {
		t.Fatalf("after a second tick got %q", l)
	}
	close(release)
	// The SDK's own event follows the comments, untouched.
	var data string
	for data == "" {
		if l := readLine(); strings.HasPrefix(l, "data: ") {
			data = strings.TrimPrefix(l, "data: ")
		}
	}
	var msg struct {
		Result struct {
			StructuredContent struct{ Done bool } `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(data), &msg); err != nil || !msg.Result.StructuredContent.Done {
		t.Fatalf("the result after the comments: %s (%v)", data, err)
	}
}

func TestACallAnsweredBeforeATickIsUntouched(t *testing.T) {
	reg, release := waiting(t)
	close(release)
	h := keepAlive(Handler(reg, Options{Name: "t", Version: "1"}), time.Hour, func(time.Duration) (<-chan time.Time, func()) {
		return make(chan time.Time), func() {} // never ticks
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	res := post(t, srv.URL)
	line, err := bufio.NewReader(res.Body).ReadString('\n')
	if err != nil || strings.HasPrefix(line, ":") {
		t.Fatalf("first line %q, %v", line, err)
	}
}

func TestOtherRequestsPassThrough(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, wrapped := w.(*keptWriter); wrapped {
			t.Error("a request that is not a streaming POST was wrapped")
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	h := keepAlive(inner, time.Hour, realTicker)
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/", nil),
		httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")), // no Accept of a stream
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d", req.Method, rec.Code)
		}
	}
}

// The wrapper never turns an answer that is not a stream into events. Once it
// has opened the response as a stream, an answer in another form is dropped
// and the write fails, so the caller sees a failed call and never a wrong one.
func TestTheWrapperFailsClosed(t *testing.T) {
	for name, answer := range map[string]func(k *keptWriter) (int, error){
		"JSON": func(k *keptWriter) (int, error) {
			k.Header().Set("Content-Type", "application/json")
			return k.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
		},
		"an error status": func(k *keptWriter) (int, error) {
			k.WriteHeader(http.StatusBadRequest)
			return k.Write([]byte("Bad Request"))
		},
	} {
		rec := httptest.NewRecorder()
		k := newKeptWriter(rec)
		k.comment() // the wrapper opens the stream first
		n, err := answer(k)
		if err == nil || n != 0 {
			t.Errorf("%s: the write went through (%d, %v)", name, n, err)
		}
		k.comment() // and it writes nothing more
		if body := rec.Body.String(); body != ": waiting\n\n" {
			t.Errorf("%s: the response holds %q", name, body)
		}
	}
}

func TestAnAnswerInAnotherFormBeforeAnyTickIsLeftAlone(t *testing.T) {
	rec := httptest.NewRecorder()
	k := newKeptWriter(rec)
	k.Header().Set("Content-Type", "application/json")
	k.WriteHeader(http.StatusBadRequest)
	if _, err := k.Write([]byte(`{"error":"x"}`)); err != nil {
		t.Fatal(err)
	}
	k.comment() // a tick after: no comment may be added to a JSON body
	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"x"}` {
		t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
	}
}

// A response must not be opened before the request's body has been read: on
// HTTP/1 the body may be gone once the response has begun, and the SDK then
// answers the call as a bad request. A tick that lands while the SDK is still
// reading must not cost the call. (Found on a loaded runner, 2026-11-12: the
// first tick beat the SDK to the body.)
func TestACommentNeverComesBeforeTheBodyIsRead(t *testing.T) {
	body := strings.Repeat("x", 200<<10) // more than the server buffers with the headers
	ticks := make(chan time.Time)
	commented := make(chan struct{})
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The handler reads the body only after a comment has been written.
		ticks <- time.Time{}
		<-commented
		got, err := io.ReadAll(r.Body)
		if err != nil || len(got) != len(body) {
			t.Errorf("the body after a comment: %d bytes, %v", len(got), err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: done\n\n"))
	})
	srv := httptest.NewServer(keepAlive(inner, time.Hour, func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() {}
	}))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	lines := bufio.NewReader(res.Body)
	if l, _ := lines.ReadString('\n'); l != ": waiting\n" {
		t.Fatalf("first line %q", l)
	}
	close(commented)
	rest, _ := io.ReadAll(lines)
	if !strings.Contains(string(rest), "data: done") {
		t.Fatalf("the answer after the comment: %q", rest)
	}
}

func TestABodyTooLargeToHoldGoesToTheHandlerWholeAndUnwrapped(t *testing.T) {
	body := strings.Repeat("y", maxBufferedBody+4096)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, wrapped := w.(*keptWriter); wrapped {
			t.Error("a call whose body could not be held was kept alive")
		}
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != body {
			t.Errorf("the handler read %d bytes of %d, %v", len(got), len(body), err)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Accept", "application/json, text/event-stream")
	keepAlive(inner, time.Hour, realTicker).ServeHTTP(httptest.NewRecorder(), req)
}

func TestABodyThatFailsToReadReachesTheHandlerWithItsError(t *testing.T) {
	broken := errors.New("the connection broke")
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if string(got) != "half" || !errors.Is(err, broken) {
			t.Errorf("the handler read %q, %v", got, err)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/", io.MultiReader(strings.NewReader("half"), failingReader{broken}))
	req.Header.Set("Accept", "application/json, text/event-stream")
	keepAlive(inner, time.Hour, realTicker).ServeHTTP(httptest.NewRecorder(), req)
}
