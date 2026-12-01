package v1

import "sync"

// jobTracker records which jobs are currently running in this process, so a
// duplicate request for the same job is rejected instead of started twice.
//
// It is in-memory: with several API units it only de-duplicates requests that
// reach the same unit. The open-pull-request check in the workflow covers
// repeats once a run has finished.
type jobTracker struct {
	mu      sync.Mutex
	running map[string]struct{}
}

func newJobTracker() *jobTracker {
	return &jobTracker{running: make(map[string]struct{})}
}

// start marks key as running. It returns a release function and true, or false
// if the job is already running.
func (t *jobTracker) start(key string) (release func(), ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, busy := t.running[key]; busy {
		return nil, false
	}
	t.running[key] = struct{}{}

	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			delete(t.running, key)
		})
	}, true
}

// inflight is the process-wide tracker used by WorkflowPost.
var inflight = newJobTracker()
