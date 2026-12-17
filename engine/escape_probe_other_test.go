//go:build !darwin

package engine_test

import "testing"

// platformShowsASystemProgramsEnvironment: only macOS withholds a system
// program's environment, and only macOS needs the answer.
func platformShowsASystemProgramsEnvironment(t *testing.T) bool { return true }
