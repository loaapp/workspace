package engine_test

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/internal/testenv"
)

// A process's ports are its own. Two commands of one workspace each start a
// server: each is said to listen on its own port and not the other's; and
// when one ends, its port is gone from it and from what the workspace's
// proxy admits. Under bubblewrap each command's network is its own and its
// ports are published by its own helper; they used to be published into one
// directory for the whole workspace, so every process was given every
// port. Found by the daemon's first real use, where four callers each ran
// a server (docs/notes/first-sessions-report.md).
func TestAProcessListensOnItsOwnPortsAndNoOthers(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		testenv.Skip(t, "python3 is not on this machine's PATH: the test's servers are python one-liners")
	}
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			ctx := context.Background()
			f := newShellFixture(t, nil, nil)
			f.Policy.Sandbox = strategy
			name := fmt.Sprintf("p.ports%d", i)
			_, err := f.open(t, name, openInput{})
			require.NoError(t, err)
			e := f.eng(t, name)
			// each binds a port the system chooses and prints it
			server := py + ` -u -c "
import socket,time
s=socket.socket(); s.bind(('127.0.0.1',0)); s.listen()
print('port', s.getsockname()[1], flush=True)
time.sleep(120)"`
			start := func() (string, int) {
				row, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: server})
				require.NoError(t, err)
				got := until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Pattern: `^port \d+$`})
				require.True(t, got.Met)
				var port int
				_, err = fmt.Sscanf(got.Line, "port %d", &port)
				require.NoError(t, err, got.Line)
				return row.ID, port
			}
			one, portOne := start()
			two, portTwo := start()

			// ports of asks the engine, tick by tick, what each listens on
			ports := func() map[string][]int {
				require.NoError(t, e.Watch(ctx))
				rows, err := e.ProcessRows(ctx)
				require.NoError(t, err)
				out := map[string][]int{}
				for _, r := range rows {
					out[r.ID] = r.Ports
				}
				return out
			}
			guard := time.After(30 * time.Second)
			var got map[string][]int
			for {
				got = ports()
				if len(got[one]) > 0 && len(got[two]) > 0 {
					break
				}
				select {
				case <-guard:
					t.Fatalf("the two servers were never both said to listen: %v", got)
				default:
					runtime.Gosched()
				}
			}
			if portOne != portTwo {
				assert.Equal(t, []int{portOne}, got[one], "the first listens on its own port alone")
				assert.Equal(t, []int{portTwo}, got[two], "and the second on its own")
			} else {
				// two networks of their own may each choose the same number
				assert.Equal(t, []int{portOne}, got[one])
				assert.Equal(t, []int{portTwo}, got[two])
			}
			listening, err := e.Await(ctx, two, engine.Condition{Until: engine.UntilListen})
			require.NoError(t, err)
			assert.True(t, listening.Met)
			assert.Equal(t, portTwo, listening.Port, "a wait for the second answers the second's port")
			assert.Contains(t, e.BoundPorts(), portOne)
			assert.Contains(t, e.BoundPorts(), portTwo)

			// the first ends: it listens on nothing, the second is as it was
			_, err = e.Kill(ctx, one)
			require.NoError(t, err)
			until(t, e, one, engine.Condition{Until: engine.UntilExit})
			got = ports()
			assert.Empty(t, got[one], "a process that has ended has no ports")
			assert.Equal(t, []int{portTwo}, got[two])
			if portOne != portTwo {
				assert.NotContains(t, e.BoundPorts(), portOne, "and the proxy no longer admits it")
			}
			gone, err := e.Await(ctx, one, engine.Condition{Until: engine.UntilListen})
			require.NoError(t, err)
			assert.False(t, gone.Met, "a wait for an ended process to listen is not met")
			_, err = e.Kill(ctx, two)
			require.NoError(t, err)
		})
	}
}
