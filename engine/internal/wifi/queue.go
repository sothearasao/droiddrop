package wifi

import (
	"context"
	"errors"
	"sync"
)

// queue hands jobs to the connections. A connection that is lost gives back
// what it had not finished, so that another one can do it.
type queue struct {
	mu     sync.Mutex
	items  []job
	out    int  // taken, and not settled or given back
	closed bool // nothing new will come
	change chan struct{}
	over   chan struct{} // closed once every job is settled
}

const (
	maxQueued  = 1024
	maxReturns = 40 // for one job, which then must be what breaks the connections
)

func newQueue() *queue { return &queue{change: make(chan struct{}), over: make(chan struct{})} }

// changed wakes everyone who waits. The lock is held.
func (q *queue) changed() {
	close(q.change)
	q.change = make(chan struct{})
	if q.closed && len(q.items) == 0 && q.out == 0 && !q.finished() {
		close(q.over)
	}
}

func (q *queue) finished() bool {
	select {
	case <-q.over:
		return true
	default:
		return false
	}
}

func (q *queue) push(ctx context.Context, j job) error {
	for {
		q.mu.Lock()
		if len(q.items) < maxQueued {
			q.items = append(q.items, j)
			q.changed()
			q.mu.Unlock()
			return nil
		}
		change := q.change
		q.mu.Unlock()
		select {
		case <-change:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func (q *queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.changed()
}

// poll takes a job if there is one now.
func (q *queue) poll() (j job, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return j, false
	}
	j, q.items = q.items[0], q.items[1:]
	q.out++
	if len(q.items) == maxQueued-1 {
		q.changed() // there is room again
	}
	return j, true
}

// take waits for a job. ok is false when every job is settled.
func (q *queue) take(ctx context.Context) (j job, ok bool, err error) {
	for {
		q.mu.Lock()
		change := q.change
		q.mu.Unlock()
		if j, ok = q.poll(); ok {
			return j, true, nil
		}
		if q.finished() {
			return j, false, nil
		}
		select {
		case <-change:
		case <-ctx.Done():
			return j, false, context.Cause(ctx)
		}
	}
}

func (q *queue) settle() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.out--; q.out == 0 {
		q.changed()
	}
}

// giveBack returns jobs that were taken, to be done before any others.
func (q *queue) giveBack(jobs []job) error {
	if len(jobs) == 0 {
		return nil
	}
	back := make([]job, len(jobs))
	for i, j := range jobs {
		if j.returns++; j.returns > maxReturns {
			return errors.New("lost the connection to the phone each time at " + j.f.Rel)
		}
		back[i] = j
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(back, q.items...)
	q.out -= len(jobs)
	q.changed()
	return nil
}

// flying counts what was sent and has no answer yet.
type flying struct {
	mu    sync.Mutex
	less  *sync.Cond
	jobs  int
	bytes int64
}

func newFlying() *flying {
	f := &flying{}
	f.less = sync.NewCond(&f.mu)
	return f
}

func (f *flying) add(n int64) { f.mu.Lock(); f.jobs++; f.bytes += n; f.mu.Unlock() }

func (f *flying) done(n int64) {
	f.mu.Lock()
	f.jobs--
	f.bytes -= n
	f.mu.Unlock()
	f.less.Broadcast()
}

func (f *flying) fits(n, limit int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jobs == 0 || f.bytes+n <= limit
}

// wait returns when n more bytes fit within the limit, or nothing is left.
func (f *flying) wait(n, limit int64) {
	f.mu.Lock()
	for f.jobs > 0 && f.bytes+n > limit {
		f.less.Wait()
	}
	f.mu.Unlock()
}
