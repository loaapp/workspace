//go:build !(darwin && cgo)

package engine_test

// sandboxLook says the engine of this build asks a process's sandbox: it
// does only on macOS with cgo.
const sandboxLook = false
