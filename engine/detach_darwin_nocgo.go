//go:build darwin && !cgo

package engine

// Without cgo the engine cannot call sandbox_check (detach_darwin_cgo.go):
// it finds a detached process by the marker in its environment alone.

const sandboxHow = "on macOS, in a build without cgo, the engine finds a detached process only when its program is not one of the system's own: the system leaves the environment of its own programs out of what another process may read"

func askSandbox(int, []probe) (string, bool) { return "", false }
