package daemon_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine/enginetest"
)

// pinged is a daemon on platform agentcore served over HTTP, with its clock
// in the test's hands and a client that carries its token.
type pinged struct {
	d      *daemon.Daemon
	srv    *httptest.Server
	clock  *enginetest.Clock
	client *http.Client
	// bodyRead has a value when the daemon first reads the body of a control
	// request (its handler is then running and the request counted), and served
	// when the daemon's handler for one has returned (the count is then released).
	// They are the daemon's own events, seen from the server's side of its handler.
	bodyRead, served chan struct{}
}

// signalBody tells when its body is first read.
type signalBody struct {
	io.ReadCloser
	once sync.Once
	read chan<- struct{}
}

func (b *signalBody) Read(p []byte) (int, error) {
	b.once.Do(func() { b.read <- struct{}{} })
	return b.ReadCloser.Read(p)
}

// watching serves the daemon's handler and says, on the two channels, what it
// does with a control request: where the test waits on the daemon and not on time.
func watching(h http.Handler) (http.Handler, chan struct{}, chan struct{}) {
	bodyRead, served := make(chan struct{}, 16), make(chan struct{}, 16)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/control/") {
			h.ServeHTTP(w, r)
			return
		}
		r.Body = &signalBody{ReadCloser: r.Body, read: bodyRead}
		h.ServeHTTP(w, r)
		served <- struct{}{}
	}), bodyRead, served
}

// servePinged serves a daemon whose idle_grace is the given configuration
// text ("" leaves the default).
func servePinged(t *testing.T, extra string) *pinged {
	t.Helper()
	p := newPlace(t)
	token, err := daemon.NewToken(p.data, counted)
	require.NoError(t, err)
	cfg, err := daemon.ParseConfig(p.configFor("", "platform: agentcore\nsnapshots: {guard: 40s}\n"+extra))
	require.NoError(t, err)
	p.cfg = cfg
	deps := p.deps()
	clock := enginetest.NewClock(enginetest.T0)
	deps.Clock = clock
	d, err := daemon.New(context.Background(), p.cfg, deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	h, bodyRead, served := watching(d.Handler())
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &pinged{d: d, srv: srv, clock: clock, client: &http.Client{Transport: bearer{token}}, bodyRead: bodyRead, served: served}
}

// servePingedFirstCall is the same over a daemon whose workspace is placed by
// the first call (setup: first_call): its setup route reads the body, where a
// placed daemon's refuses at once.
func servePingedFirstCall(t *testing.T, extra string) *pinged {
	t.Helper()
	s := newSetupPlace(t, nil, nil, "platform: agentcore\n"+extra)
	token, err := daemon.NewToken(s.data, counted)
	require.NoError(t, err)
	d, err := daemon.New(context.Background(), s.cfg, s.deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	h, bodyRead, served := watching(d.Handler())
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &pinged{d: d, srv: srv, clock: s.clock, client: &http.Client{Transport: bearer{token}}, bodyRead: bodyRead, served: served}
}

// open sends a control request whose body stays open until the returned
// closer is called, and waits for the daemon to read it: the daemon's handler is
// then running. A request that ends first fails the test with what it ended with.
func (p *pinged) open(t *testing.T, method, path string) (closeBody func(), ended <-chan error) {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() }) // a failed wait must not leave the request open
	req, err := http.NewRequest(method, p.srv.URL+path, pr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	errc := make(chan error, 1)
	go func() {
		res, err := p.client.Do(req)
		if err == nil {
			res.Body.Close()
		}
		errc <- err
	}()
	select {
	case <-p.bodyRead:
	case err := <-errc:
		t.Fatalf("the request ended before the daemon read its body: %v", err)
	case <-time.After(30 * time.Second): // a hang guard only
		t.Fatal("the daemon never read the body")
	}
	return func() { pw.Close() }, errc
}

// released waits for the daemon's handler of a control request to return.
func (p *pinged) released(t *testing.T) {
	t.Helper()
	select {
	case <-p.served:
	case <-time.After(30 * time.Second): // a hang guard only
		t.Fatal("the daemon's handler did not return")
	}
}

// until polls the one decision until it says want. The server counts a call
// in flight until its handler returns, which can be a moment after the client
// has the reply, so a test that wants the state after a call asks again; the
// loop yields and never sleeps, and its bound is a hang guard only.
func (p *pinged) until(t *testing.T, want string) {
	t.Helper()
	guard := time.After(30 * time.Second)
	for {
		if got := p.d.BusyReason(); got == want {
			return
		}
		select {
		case <-guard:
			t.Fatalf("busy for %q, not %q", p.d.BusyReason(), want)
		default:
			runtime.Gosched()
		}
	}
}

func (p *pinged) pingStatus(t *testing.T) string {
	t.Helper()
	_, _, body := ping(t, p.srv.URL)
	status, _ := body["status"].(string)
	return status
}

func (p *pinged) tool(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)
}

// A daemon with no work, and a grace of none, is idle.
func TestBusyReasonNoneWhenIdle(t *testing.T) {
	p := servePinged(t, "idle_grace: -1s\n")
	assert.Equal(t, "", p.d.BusyReason())
	assert.Equal(t, "Healthy", p.pingStatus(t))
}

// A background process keeps the session, whatever the grace.
func TestBusyReasonProcess(t *testing.T) {
	p := servePinged(t, "idle_grace: -1s\n")
	session := connectTo(t, p.srv.URL, p.client)
	p.tool(t, session, "shell", map[string]any{"command": "sleep 300", "background": true})
	p.until(t, "process")
	assert.Equal(t, "HealthyBusy", p.pingStatus(t))
	p.tool(t, session, "process_kill", map[string]any{"process": "p1"})
	p.until(t, "")
}

// A call in flight keeps the session: a tool call that waits.
func TestBusyReasonToolCallInFlight(t *testing.T) {
	p := servePinged(t, "idle_grace: -1s\n")
	session := connectTo(t, p.srv.URL, p.client)
	p.tool(t, session, "shell", map[string]any{"command": "sleep 300", "background": true})
	held := make(chan error, 1)
	go func() {
		_, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "process_wait", Arguments: map[string]any{"process": "p1", "until": "exit"}})
		held <- err
	}()
	// the wait holds a call, and a process runs under it: the call is asked first
	p.until(t, "call")
	p.tool(t, session, "process_kill", map[string]any{"process": "p1"})
	require.NoError(t, <-held)
	p.until(t, "")
}

// A control route in flight keeps the session: a save that is still being
// read is a call, and so is one that is being made.
func TestBusyReasonControlCallInFlight(t *testing.T) {
	p := servePinged(t, "idle_grace: -1s\n")
	closeBody, ended := p.open(t, http.MethodPost, "/control/save")
	assert.Equal(t, "call", p.d.BusyReason(), "the daemon is reading the body: its handler is running")
	assert.Equal(t, "HealthyBusy", p.pingStatus(t))
	closeBody()
	require.NoError(t, <-ended)
	p.released(t)
	assert.Equal(t, "", p.d.BusyReason())
}

// A placement is work: the host must not end the session while the daemon
// clones.
func TestBusyReasonPlacing(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "platform: agentcore\nidle_grace: -1s\n")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	token, err := daemon.NewToken(s.data, counted)
	require.NoError(t, err)
	d, err := daemon.New(context.Background(), s.cfg, s.deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	srv := httptest.NewServer(d.Handler())
	t.Cleanup(srv.Close)
	r := &running{s: s, d: d, endpoint: srv.URL, client: &http.Client{Transport: bearer{token}}}

	assert.Equal(t, "", d.BusyReason())
	a := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	<-held
	assert.Equal(t, "placing", d.BusyReason())
	closed.Do(func() { close(release) })
	r.until(t, "ready")
	assert.Equal(t, "", d.BusyReason(), "a placement is not a tool call: no grace follows it")
}

// After a tool call the daemon stays busy for the grace, so that an agent
// that is thinking between two calls is not taken for idle, and is idle the
// moment the grace is spent. The clock is the test's.
func TestBusyReasonGraceAfterTheLastToolCall(t *testing.T) {
	p := servePinged(t, "idle_grace: 90s\n")
	assert.Equal(t, "", p.d.BusyReason(), "no call yet, no grace")
	session := connectTo(t, p.srv.URL, p.client)
	p.tool(t, session, "list", map[string]any{})
	p.until(t, "grace")
	assert.Equal(t, "HealthyBusy", p.pingStatus(t))

	p.clock.Advance(89 * time.Second)
	assert.Equal(t, "grace", p.d.BusyReason(), "a second of it is left")
	p.clock.Advance(time.Second)
	assert.Equal(t, "", p.d.BusyReason(), "the grace is spent")
	assert.Equal(t, "Healthy", p.pingStatus(t))

	// a later call starts it again, from its own end
	p.tool(t, session, "list", map[string]any{})
	p.until(t, "grace")
	p.clock.Advance(89 * time.Second)
	assert.Equal(t, "grace", p.d.BusyReason())
	p.clock.Advance(time.Second)
	assert.Equal(t, "", p.d.BusyReason())
}

// Left out, the grace is two minutes; a negative one turns it off.
func TestBusyGraceDefaultAndOff(t *testing.T) {
	p := servePinged(t, "")
	session := connectTo(t, p.srv.URL, p.client)
	p.tool(t, session, "list", map[string]any{})
	p.until(t, "grace")
	p.clock.Advance(daemon.DefaultIdleGrace - time.Second)
	assert.Equal(t, "grace", p.d.BusyReason())
	p.clock.Advance(time.Second)
	assert.Equal(t, "", p.d.BusyReason())

	off := servePinged(t, "idle_grace: -1s\n")
	session = connectTo(t, off.srv.URL, off.client)
	off.tool(t, session, "list", map[string]any{})
	off.until(t, "")
}

// idle_grace is read, bounded, and the platform's alone.
func TestIdleGraceConfiguration(t *testing.T) {
	p := newPlace(t)
	cfg, err := daemon.ParseConfig(p.configFor("", "platform: agentcore\n"))
	require.NoError(t, err)
	assert.Equal(t, 2*time.Minute, cfg.Grace(), "the default")
	cfg, err = daemon.ParseConfig(p.configFor("", "platform: agentcore\nidle_grace: 45s\n"))
	require.NoError(t, err)
	assert.Equal(t, 45*time.Second, cfg.Grace())
	cfg, err = daemon.ParseConfig(p.configFor("", "platform: agentcore\nidle_grace: -1s\n"))
	require.NoError(t, err)
	assert.Equal(t, time.Duration(0), cfg.Grace(), "negative is none")

	_, err = daemon.ParseConfig(p.configFor("", "platform: agentcore\nidle_grace: 9h\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "idle_grace: at most 8h")

	for _, extra := range []string{"idle_grace: 30s\n", "platform: container\nidle_grace: 30s\n"} {
		_, err = daemon.ParseConfig(p.configFor("127.0.0.1:7443", extra))
		require.Error(t, err, extra)
		assert.Contains(t, err.Error(), "idle_grace: it is for platform agentcore", extra)
	}
}

// Every control request that does work is a call in flight, whatever its
// method: a setup is a PUT, and its credential check, before the placement
// is marked as working, is not a window of Healthy. (The daemon is the one
// that places by the first call: a placed daemon refuses a setup without
// reading it.)
func TestBusyReasonControlPutInFlight(t *testing.T) {
	p := servePingedFirstCall(t, "idle_grace: -1s\n")
	closeBody, ended := p.open(t, http.MethodPut, "/control/setup")
	assert.Equal(t, "call", p.d.BusyReason(), "the daemon is reading the body: its handler is running")
	assert.Equal(t, "HealthyBusy", p.pingStatus(t))
	closeBody()
	require.NoError(t, <-ended)
	p.released(t)
	assert.Equal(t, "", p.d.BusyReason())
}

// Only a tool call starts the grace: not initialize, not the list of tools,
// not a notification.
func TestGraceStartsAtAToolCallAndNotBefore(t *testing.T) {
	p := servePinged(t, "idle_grace: 90s\n")
	session := connectTo(t, p.srv.URL, p.client)
	_, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	p.until(t, "")
	assert.Equal(t, "Healthy", p.pingStatus(t), "connecting and listing are not work")

	p.tool(t, session, "list", map[string]any{})
	p.until(t, "grace")
	p.clock.Advance(90 * time.Second)
	assert.Equal(t, "", p.d.BusyReason())
}
