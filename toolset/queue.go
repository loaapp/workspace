package toolset

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// queue is where the tools' own changes (write, edit, restore_files) wait
// for each other: one is made at a time, and the others are served in the
// order they reached the queue, first come first served. It is bounded: at
// most contract.QueueCalls wait at once, and none waits past the bound it
// is given. A call that waits leaves the queue when its context ends.
type queue struct {
	mu   sync.Mutex
	held bool
	// waiting are the calls that wait, oldest first: each is handed the
	// turn by the closing of its channel.
	waiting []chan struct{}
	// joined, when set, is told how many wait once a call has joined them:
	// for a test that makes the order of arrival its own.
	joined func(n int)
}

// The ways a call is not let in.
type queueRefusal struct {
	// full: QueueCalls wait already. Otherwise the wait ran out, or the
	// call's context ended (ended).
	full, ended bool
}

func (q *queueRefusal) Error() string {
	switch {
	case q.full:
		return "the queue is full"
	case q.ended:
		return "the call ended while it waited"
	}
	return "the wait ran out"
}

// enter takes the turn, waiting for it behind the calls that reached the
// queue first, and answers the function that gives it back (once, however
// often it is called). after arms the bound on the wait; it is called only
// when the call must wait. A call refused is a *queueRefusal, and holds
// nothing.
func (q *queue) enter(ctx context.Context, after func() <-chan time.Time) (func(), error) {
	q.mu.Lock()
	if !q.held {
		q.held = true
		q.mu.Unlock()
		return q.releaser(), nil
	}
	if len(q.waiting) >= contract.QueueCalls {
		q.mu.Unlock()
		return nil, &queueRefusal{full: true}
	}
	turn := make(chan struct{})
	q.waiting = append(q.waiting, turn)
	n, joined := len(q.waiting), q.joined
	q.mu.Unlock()
	if joined != nil {
		joined(n)
	}
	var why *queueRefusal
	select {
	case <-turn:
		return q.releaser(), nil
	case <-after():
		why = &queueRefusal{}
	case <-ctx.Done():
		why = &queueRefusal{ended: true}
	}
	q.mu.Lock()
	if i := slices.Index(q.waiting, turn); i >= 0 {
		q.waiting = slices.Delete(q.waiting, i, i+1)
		q.mu.Unlock()
		return nil, why
	}
	q.mu.Unlock()
	// the turn was handed over as the wait ended: a call whose wait ran out
	// takes it, and one whose caller is gone hands it on
	if why.ended {
		q.releaser()()
		return nil, why
	}
	return q.releaser(), nil
}

// releaser is the function that gives the turn back once: to the call
// that has waited longest, or to nobody.
func (q *queue) releaser() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			if len(q.waiting) > 0 {
				close(q.waiting[0])
				q.waiting = q.waiting[1:]
				return
			}
			q.held = false
		})
	}
}

// queueWait is how long a call waits in the queue, in whole seconds:
// QueueSeconds, and never more than half the call bound, so that the
// refusal reaches the caller within the call; one second at the least.
func queueWait(bound time.Duration) time.Duration {
	return max(time.Second, min(contract.QueueSeconds*time.Second, (bound/2).Truncate(time.Second)))
}

// enqueue takes the tools' turn to change files for the call of the tool
// name: answered the function that gives it back, or the refusal a caller
// reads when the queue is full, the wait ran out or the call ended.
func (s *server) enqueue(ctx context.Context, name string) (func(), error) {
	wait := queueWait(s.cmd.bound)
	release, err := s.changes.queue.enter(ctx, func() <-chan time.Time { return s.timer(name+" queue", wait) })
	if err == nil {
		return release, nil
	}
	why, _ := err.(*queueRefusal)
	ref := &tool.Refusal{Code: contract.CodeBusy, Now: "nothing was changed; the changes sent before this call are still being made, one at a time",
		Next: "call " + name + " again, the same call", Retry: tool.RetryYes}
	switch {
	case why != nil && why.full:
		ref.Reason = fmt.Sprintf("%d calls are waiting already to change this workspace's files, the most that may wait at once", contract.QueueCalls)
	case why != nil && why.ended:
		ref.Reason = "the call ended while it waited for the changes sent before it"
	default:
		ref.Reason = fmt.Sprintf("the call waited %d seconds for the changes sent before it, the longest a call waits", seconds(wait))
	}
	if process, left, ok := s.heldBy(); ok && (why == nil || !why.ended) {
		// what the caller needs at this moment: what holds the turn, and for
		// how long it may (rule 2.1)
		ref.Reason += "; " + checkHolds(process, left)
		ref.Next = fmt.Sprintf("call %s again, the same call, in %d seconds or once that check has ended", name, left)
		ref.Retry = tool.RetryAfter(left)
	}
	return nil, ref
}
