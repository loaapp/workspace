//go:build !linux && !darwin

package engine

// lookingHow says the look does not run on this system.
func lookingHow() (bool, string) {
	return false, "on this system the engine cannot find a process a command detached"
}

func lookMarked(selector, string) ([]marked, error) { return nil, nil }

func zombie(int) bool { return false }
