package engine

import (
	"encoding/json"
	"time"

	"github.com/loaapp/workspace/engine/state"
)

// What the engine takes from whoever builds it, each an interface or a
// plain type of its own: an embedder's clock and ids fit them as they are,
// or through a few lines.

// Clock is the engine's only source of time.
type Clock interface {
	Now() time.Time
}

// IDGen is the engine's only source of new identifiers.
type IDGen interface {
	NewID() string
}

// Duration is a time.Duration that unmarshals from a Go duration string
// ("30m", "1h30m"; "" is 0) or from a JSON number of milliseconds, and
// marshals as the string.
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			*d = 0
			return nil
		}
		v, err := time.ParseDuration(s)
		if err != nil {
			return err
		}
		*d = Duration(v)
		return nil
	}
	var ms int64
	if err := json.Unmarshal(b, &ms); err != nil {
		return err
	}
	*d = Duration(time.Duration(ms) * time.Millisecond)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// A process as the state keeps it, and its states and codes, under the
// names the engine's callers use.
type (
	Process = state.Process
	Watch   = state.Watch
)

// The process's states (Process.State).
const (
	ProcessRunning = state.Running
	ProcessExited  = state.Exited
	ProcessKilled  = state.Killed
	ProcessLost    = state.Lost
)

// CodeProcessNotFound and CodeProcessState are the state's process codes.
const (
	CodeProcessNotFound = state.CodeProcessNotFound
	CodeProcessState    = state.CodeProcessState
)
