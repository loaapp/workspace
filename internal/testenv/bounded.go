package testenv

import (
	"fmt"
	"time"
)

// HangGuard is how long Bounded waits for a probe. It is a guard against a
// call that never returns (a system prompt no one can answer), not a wait the
// tests rely on: a probe that works answers at once.
const HangGuard = 10 * time.Second

// Bounded runs probe and returns its error, or an error saying it did not
// answer within HangGuard. A probe that hangs is left behind, blocked: the
// caller decides, with Skip, what the machine's silence means.
func Bounded(probe func() error) error {
	done := make(chan error, 1)
	go func() { done <- probe() }()
	select {
	case err := <-done:
		return err
	case <-time.After(HangGuard):
		return fmt.Errorf("it did not answer within %s", HangGuard)
	}
}
