package nrvtrainer

// Idle/pausable scheduling for per-user adapter training (S-1/28, T-1032 step 4,
// OQ-1416 C: the idle signal is injected by the caller).
//
// Off by default: a new Scheduler does nothing until Enable is called. It runs
// at most one job at a time, only while enabled, not paused, and the injected
// IdleGate reports idle. A nil IdleGate never reports idle (fail closed).
// Pause cancels the in-flight job and puts it back at the front of the queue,
// so it resumes from the start after Resume. Jobs over the record bound are
// refused at Submit, which bounds memory per job.

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// DefaultMaxRecords bounds one training job's record count.
const DefaultMaxRecords = 10000

var (
	ErrSchedulerDisabled = errors.New("adapter scheduler: disabled")
	ErrJobTooLarge       = errors.New("adapter scheduler: job exceeds record bound")
)

// IdleGate reports whether training may run now (true = idle). The caller
// supplies it; KNIRVMODELS has no user-activity probe.
type IdleGate func() bool

// TrainJob is one queued TrainGatedDiscard call.
type TrainJob struct {
	Dataset string
	Records []Record
	Train   CandidateTrainer
	Eval    Evaluator
	Discard CandidateDiscarder
}

// Scheduler runs queued training jobs against a Registry. Safe for concurrent use.
type Scheduler struct {
	mu          sync.Mutex
	reg         *Registry
	idle        IdleGate
	maxRecords  int
	enabled     bool
	paused      bool
	interrupted bool // set by Pause/Disable to requeue the in-flight job
	running     bool
	cancel      context.CancelFunc
	queue       []TrainJob
}

// NewScheduler returns a disabled scheduler bound to reg.
func NewScheduler(reg *Registry, idle IdleGate) *Scheduler {
	return &Scheduler{reg: reg, idle: idle, maxRecords: DefaultMaxRecords}
}

// Enable allows jobs to run. Scheduling stays off until this is called.
func (s *Scheduler) Enable() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = true
}

// Disable stops new jobs and cancels the in-flight one, which is requeued.
func (s *Scheduler) Disable() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = false
	s.interruptLocked()
}

// Pause stops new jobs and cancels the in-flight one, which is requeued.
func (s *Scheduler) Pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = true
	s.interruptLocked()
}

// Resume clears a pause. Queued jobs run on the next Tick while idle.
func (s *Scheduler) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = false
}

// SetMaxRecords changes the per-job record bound. n must be positive.
func (s *Scheduler) SetMaxRecords(n int) error {
	if n <= 0 {
		return fmt.Errorf("adapter scheduler: record bound must be positive, got %d", n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxRecords = n
	return nil
}

// Submit queues a job. It is refused while the scheduler is disabled and when
// the job is over the record bound.
func (s *Scheduler) Submit(job TrainJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return ErrSchedulerDisabled
	}
	if len(job.Records) > s.maxRecords {
		return fmt.Errorf("%w: %d > %d", ErrJobTooLarge, len(job.Records), s.maxRecords)
	}
	s.queue = append(s.queue, job)
	return nil
}

// Pending returns the number of queued jobs (the in-flight job counts while it runs).
func (s *Scheduler) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.queue)
	if s.running {
		n++
	}
	return n
}

// Tick runs at most one queued job. ran is false when nothing ran: disabled,
// paused, not idle, a job already running, or an empty queue. A job cancelled
// by Pause or Disable is requeued and reported as not run, with a nil error.
func (s *Scheduler) Tick(ctx context.Context) (d Decision, ran bool, err error) {
	s.mu.Lock()
	if !s.enabled || s.paused || s.running || len(s.queue) == 0 || s.idle == nil || !s.idle() {
		s.mu.Unlock()
		return Decision{}, false, nil
	}
	job := s.queue[0]
	s.queue = s.queue[1:]
	jobCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.running = true
	s.interrupted = false
	s.mu.Unlock()

	d, err = s.reg.TrainGatedDiscard(jobCtx, job.Dataset, job.Records, job.Train, job.Eval, job.Discard)

	s.mu.Lock()
	defer s.mu.Unlock()
	cancel()
	s.running = false
	s.cancel = nil
	if s.interrupted && errors.Is(err, context.Canceled) {
		s.queue = append([]TrainJob{job}, s.queue...)
		s.interrupted = false
		return Decision{}, false, nil
	}
	s.interrupted = false
	return d, true, err
}

// interruptLocked cancels the in-flight job and marks it for requeue. Caller holds s.mu.
func (s *Scheduler) interruptLocked() {
	if s.running && s.cancel != nil {
		s.interrupted = true
		s.cancel()
	}
}
