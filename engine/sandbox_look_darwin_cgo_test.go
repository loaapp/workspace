//go:build darwin && cgo

package engine_test

// sandboxLook says the engine of this build asks a process's sandbox
// (engine/detach_darwin_cgo.go), and so finds what a command detached under
// Seatbelt whatever its program is.
const sandboxLook = true
