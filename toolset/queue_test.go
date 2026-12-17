package toolset

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// never is a bound on the wait that does not pass.
func never() <-chan time.Time { return nil }

// waiters starts n calls into q, one after another, each once the one
// before has joined the queue, so that the order of arrival is the test's:
// each answers its number on served when it has the turn, and gives the
// turn back when let go.
func waiters(t *testing.T, q *queue, n int, served chan<- int, letGo <-chan struct{}) {
	t.Helper()
	joined := make(chan int, n)
	q.joined = func(k int) { joined <- k }
	for i := range n {
		go func() {
			release, err := q.enter(context.Background(), never)
			if err != nil {
				served <- -1
				return
			}
			served <- i
			<-letGo
			release()
		}()
		require.Equal(t, i+1, <-joined, "call %d joined behind the ones before it", i)
	}
}

// Calls that reach the queue while a change is being made are served in
// the order they reached it, and one that arrives as the turn is handed on
// does not take it from those that waited.
func TestTheQueueServesCallsInTheOrderTheyArrive(t *testing.T) {
	var q queue
	release, err := q.enter(context.Background(), never)
	require.NoError(t, err)
	const n = 16
	served, letGo := make(chan int, n+1), make(chan struct{})
	waiters(t, &q, n, served, letGo)
	release()
	late := make(chan struct{})
	go func() {
		close(late)
		r, err := q.enter(context.Background(), never)
		if err == nil {
			served <- n
			<-letGo
			r()
		}
	}()
	<-late
	for i := range n + 1 {
		assert.Equal(t, i, <-served, "the %d-th served", i)
		letGo <- struct{}{}
	}
	again, err := q.enter(context.Background(), never)
	require.NoError(t, err, "once every call has given the turn back, it is free")
	again()
}

// At most contract.QueueCalls wait; the next is refused at once, holding
// nothing, and nothing of the queue is changed by it.
func TestTheQueueRefusesACallPastHowManyMayWait(t *testing.T) {
	var q queue
	release, err := q.enter(context.Background(), never)
	require.NoError(t, err)
	served, letGo := make(chan int, contract.QueueCalls), make(chan struct{})
	waiters(t, &q, contract.QueueCalls, served, letGo)
	_, err = q.enter(context.Background(), never)
	var why *queueRefusal
	require.ErrorAs(t, err, &why)
	assert.True(t, why.full)
	release()
	for i := range contract.QueueCalls {
		assert.Equal(t, i, <-served)
		letGo <- struct{}{}
	}
}

// A call whose wait runs out leaves the queue, refused, and the calls
// behind it move up.
func TestACallWhoseWaitRunsOutLeavesTheQueue(t *testing.T) {
	var q queue
	release, err := q.enter(context.Background(), never)
	require.NoError(t, err)
	fire := make(chan time.Time, 1)
	joined := make(chan int, 2)
	q.joined = func(k int) { joined <- k }
	out := make(chan error, 1)
	go func() {
		_, err := q.enter(context.Background(), func() <-chan time.Time { return fire })
		out <- err
	}()
	require.Equal(t, 1, <-joined)
	served := make(chan int, 1)
	go func() {
		r, err := q.enter(context.Background(), never)
		if err == nil {
			served <- 1
			r()
		}
	}()
	require.Equal(t, 2, <-joined)
	fire <- time.Time{}
	var why *queueRefusal
	require.ErrorAs(t, <-out, &why)
	assert.False(t, why.full || why.ended, "the wait ran out")
	release()
	assert.Equal(t, 1, <-served, "the call behind it is served next")
}

// A call whose context ends while it waits leaves the queue, and holds
// nothing.
func TestACancelledCallLeavesTheQueue(t *testing.T) {
	var q queue
	release, err := q.enter(context.Background(), never)
	require.NoError(t, err)
	joined := make(chan int, 1)
	q.joined = func(k int) { joined <- k }
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan error, 1)
	go func() {
		_, err := q.enter(ctx, never)
		out <- err
	}()
	require.Equal(t, 1, <-joined)
	cancel()
	var why *queueRefusal
	require.ErrorAs(t, <-out, &why)
	assert.True(t, why.ended)
	q.mu.Lock()
	assert.Empty(t, q.waiting, "it left the queue")
	q.mu.Unlock()
	release()
	again, err := q.enter(context.Background(), never)
	require.NoError(t, err, "the turn is free: the cancelled call took none")
	again()
}

// The wait is QueueSeconds, half the call bound where that is shorter,
// whole seconds, and a second at the least.
func TestTheQueueWaitsWithinTheCallBound(t *testing.T) {
	assert.Equal(t, contract.QueueSeconds*time.Second, queueWait(contract.CallBoundSeconds*time.Second))
	assert.Equal(t, 12*time.Second, queueWait(25*time.Second))
	assert.Equal(t, time.Second, queueWait(time.Second))
}

// A call the queue does not let in is refused as the contract says a busy
// workspace is: unavailable.busy, may be tried again, nothing changed, and
// the same call as the one that works next.
func TestACallTheQueueRefusesIsBusy(t *testing.T) {
	fired := make(chan time.Time, 1)
	fired <- time.Time{}
	var named []string
	s := &server{cmd: newCommands(0), timer: func(name string, d time.Duration) <-chan time.Time {
		named = append(named, name+" "+d.String())
		return fired
	}}
	release, err := s.enqueue(context.Background(), contract.ToolWrite)
	require.NoError(t, err)
	assert.Empty(t, named, "a call that need not wait arms no timer")

	_, err = s.enqueue(context.Background(), contract.ToolEdit)
	var ref *tool.Refusal
	require.ErrorAs(t, err, &ref)
	assert.Equal(t, contract.CodeBusy, ref.Code)
	assert.Equal(t, tool.RetryYes, ref.Retry)
	assert.Equal(t, "the call waited 30 seconds for the changes sent before it, the longest a call waits", ref.Reason)
	assert.Contains(t, ref.Now, "nothing was changed")
	assert.Equal(t, "call edit again, the same call", ref.Next)
	require.NoError(t, ref.Check())
	assert.Equal(t, []string{"edit queue 30s"}, named, "the wait is the handed-in timer's, named for the call")

	for range contract.QueueCalls {
		s.changes.queue.waiting = append(s.changes.queue.waiting, make(chan struct{}))
	}
	_, err = s.enqueue(context.Background(), contract.ToolWrite)
	require.ErrorAs(t, err, &ref)
	assert.Equal(t, "64 calls are waiting already to change this workspace's files, the most that may wait at once", ref.Reason)
	s.changes.queue.waiting = nil
	release()
}
