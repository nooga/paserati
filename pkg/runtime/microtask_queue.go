package runtime

import "sync"

// MicrotaskQueue is a queue of jobs apart from an AsyncRuntime's, for a realm
// that has its own.
type MicrotaskQueue struct {
	mu   sync.Mutex
	jobs []func()
}

// NewMicrotaskQueue returns an empty queue.
func NewMicrotaskQueue() *MicrotaskQueue { return &MicrotaskQueue{} }

// ScheduleMicrotask adds job at the end. Safe to call from any goroutine.
func (q *MicrotaskQueue) ScheduleMicrotask(job func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, job)
}

// RunUntilIdle runs the jobs queued so far, not those they queue, and reports
// whether there were any.
func (q *MicrotaskQueue) RunUntilIdle() bool {
	q.mu.Lock()
	jobs := q.jobs
	q.jobs = nil
	q.mu.Unlock()
	for _, job := range jobs {
		job()
	}
	return len(jobs) > 0
}
