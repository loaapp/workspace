//go:build darwin && cgo

package engine

import "path/filepath"

/*
#include <stdlib.h>
#include <sys/types.h>

// sandbox_check is Apple's, in libsystem_sandbox (part of libSystem): it is
// not in a public header, and it is variadic, so it is called from here and
// never from Go.
extern int sandbox_check(pid_t pid, const char *operation, int type, ...);

// SANDBOX_FILTER_PATH is 1 in Apple's sandbox.h; SANDBOX_CHECK_NO_REPORT
// keeps a denial out of the system log.
#define LOA_FILTER_PATH 1
#define LOA_NO_REPORT 0x40000000

// loa_sandboxed says pid runs under a sandbox: with no operation sandbox_check
// answers 1 for a sandboxed process and 0 for one that is not.
static int loa_sandboxed(pid_t pid) {
	return sandbox_check(pid, NULL, LOA_NO_REPORT) > 0;
}

// loa_allowed says pid's sandbox allows file-write-flags on path (0 is
// allowed; anything else is denied or an error, a process that has gone).
static int loa_allowed(pid_t pid, const char *path) {
	return sandbox_check(pid, "file-write-flags", LOA_FILTER_PATH | LOA_NO_REPORT, path) == 0;
}
*/
import "C"

import "unsafe"

const sandboxHow = "on macOS the engine finds what a command detached under Seatbelt by asking each process's sandbox (sandbox_check), whatever its program is, and under none only a program that is not one of the system's own, by the marker in its environment: the system leaves the environment of its own programs out of what another process may read"

// askSandbox asks pid's sandbox about each probe file and answers the mark
// of the first one it is allowed to flag. A process that is not sandboxed
// is allowed everything and is not the engine's; one that is allowed the
// directory the probes are in (a profile that allows everything) cannot be
// told apart and is not either.
func askSandbox(pid int, probes []probe) (string, bool) {
	if len(probes) == 0 || C.loa_sandboxed(C.pid_t(pid)) == 0 {
		return "", false
	}
	canary := C.CString(filepath.Dir(probes[0].path))
	defer C.free(unsafe.Pointer(canary))
	if C.loa_allowed(C.pid_t(pid), canary) != 0 {
		return "", false
	}
	for _, p := range probes {
		path := C.CString(p.path)
		ok := C.loa_allowed(C.pid_t(pid), path) != 0
		C.free(unsafe.Pointer(path))
		if ok {
			return p.mark, true
		}
	}
	return "", false
}
