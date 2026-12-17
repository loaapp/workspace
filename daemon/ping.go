package daemon

import (
	"encoding/json"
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
}

// ping answers GET /ping without the token: Healthy, or HealthyBusy while a
// tool call is in flight or a background process runs, so a long command
// keeps its session from being ended for idleness. It says that and when the
// status changed, and nothing else: no tool, count, path or secret. It is
// not recorded, for a host pings often.
func (d *Daemon) ping(w http.ResponseWriter, r *http.Request) {
	status := statusHealthy
	// no engine is built while the workspace is being placed: that is work
	// too, and a host that ends a session for idleness must not end it
	if e := d.eng(); d.busy.calls.Load() > 0 || d.setup.working() || (e != nil && e.Running() > 0) {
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
