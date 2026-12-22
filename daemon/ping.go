package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// pingPath is where a host that keeps a session by its liveness asks whether
// the server is up and busy (Amazon Bedrock AgentCore Runtime's contract for
// an MCP server). It is at the root whatever the MCP path is.
const pingPath = "/ping"

const (
	statusHealthy = "Healthy"
	statusBusy    = "HealthyBusy"
)

// busyState is what the answer to a ping is made from: the calls in flight
// in the handler, and when the status it last gave changed.
type busyState struct {
	calls atomic.Int64

	mu     sync.Mutex
	status string
	// since is when the status last changed, as the daemon's clock saw it:
	// at the start, or at the ping that found a different one.
	since time.Time
	// lastCall is when the last tool call ended, by the daemon's clock, and
	// called says there was one: the grace after it is busy time.
	lastCall time.Time
	called   bool
}

// callEnded notes that a tool call has just ended, for the grace after it.
func (d *Daemon) callEnded() {
	now := d.deps.Clock.Now()
	d.busy.mu.Lock()
	d.busy.lastCall, d.busy.called = now, true
	d.busy.mu.Unlock()
}

// inGrace says a tool call ended less than the grace ago.
func (d *Daemon) inGrace() bool {
	grace := d.cfg.Grace()
	if grace <= 0 {
		return false
	}
	now := d.deps.Clock.Now()
	d.busy.mu.Lock()
	defer d.busy.mu.Unlock()
	return d.busy.called && now.Sub(d.busy.lastCall) < grace
}

// The reasons the daemon is busy, in the order they are asked. They are for
// tests and never leave the daemon: a ping says HealthyBusy and not why.
const (
	busyCall    = "call"    // a call is in flight in the handler (a tool call or a control route that is a POST, the save)
	busyProcess = "process" // a background process runs
	busyPlacing = "placing" // the workspace is being placed or proved
	busyGrace   = "grace"   // a tool call ended less than the grace ago
)

// busyReason is the one place that decides whether the daemon has work that
// should keep its session: the reason, or "" when it is idle. A host that
// ends a session it finds idle must not end one that is working, so the
// answer errs toward busy.
func (d *Daemon) busyReason() string {
	// no engine is built while the workspace is being placed: that is work
	// too
	if d.busy.calls.Load() > 0 {
		return busyCall
	}
	if e := d.eng(); e != nil && e.Running() > 0 {
		return busyProcess
	}
	if d.setup.working() {
		return busyPlacing
	}
	if d.inGrace() {
		return busyGrace
	}
	return ""
}

// ping answers GET /ping without the token: Healthy, or HealthyBusy while a
// tool call is in flight or a background process runs, so a long command
// keeps its session from being ended for idleness. It says that and when the
// status changed, and nothing else: no tool, count, path or secret. It is
// not recorded, for a host pings often.
func (d *Daemon) ping(w http.ResponseWriter, r *http.Request) {
	status := statusHealthy
	if d.busyReason() != "" {
		status = statusBusy
	}
	b := &d.busy
	b.mu.Lock()
	if b.status == "" {
		b.status = statusHealthy
	}
	if status != b.status {
		b.status, b.since = status, d.deps.Clock.Now()
	}
	since := b.since
	b.mu.Unlock()

	body, _ := json.Marshal(struct {
		Status           string `json:"status"`
		TimeOfLastUpdate int64  `json:"time_of_last_update"`
	}{status, since.Unix()})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// startsGrace says the request is a tool call (tools/call, alone or in a
// batch) and so starts the grace when it ends. Connecting, listing the tools
// and a notification are not. It reads the body, which is put back for the
// MCP server, and a body it cannot read or understand is not a tool call.
func (d *Daemon) startsGrace(r *http.Request) bool {
	if r.Method != http.MethodPost || d.cfg.Grace() <= 0 || r.Body == nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), r.Body), r.Body}
	if err != nil || len(raw) > maxBody {
		return false
	}
	var one struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(raw, &one) == nil {
		return one.Method == "tools/call"
	}
	var batch []struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(raw, &batch) == nil {
		for _, m := range batch {
			if m.Method == "tools/call" {
				return true
			}
		}
	}
	return false
}
