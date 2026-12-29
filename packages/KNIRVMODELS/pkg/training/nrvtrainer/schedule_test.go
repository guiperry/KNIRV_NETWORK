package nrvtrainer

import (
	"context"
	"errors"
	"testing"
)

func idleOn() bool  { return true }
func idleOff() bool { return false }

func job(ds, id string, score float64) TrainJob {
	return TrainJob{
		Dataset: ds,
		Records: mkRecords(200, ds),
		Train:   fixedTrainer(id),
		Eval:    scoreMap(map[string]float64{id: score}),
	}
}

func TestSchedulerOffByDefault(t *testing.T) {
	s := NewScheduler(NewRegistry(), idleOn)
	if err := s.Submit(job("ds", "a1", 0.8)); !errors.Is(err, ErrSchedulerDisabled) {
		t.Fatalf("submit while disabled: want ErrSchedulerDisabled, got %v", err)
	}
	if _, ran, _ := s.Tick(context.Background()); ran {
		t.Fatal("disabled scheduler ran a job")
	}
}

func TestSchedulerRunsOnlyWhenIdle(t *testing.T) {
	reg := NewRegistry()
	idle := false
	s := NewScheduler(reg, func() bool { return idle })
	s.Enable()
	if err := s.Submit(job("ds", "a1", 0.8)); err != nil {
		t.Fatal(err)
	}
	if _, ran, _ := s.Tick(context.Background()); ran {
		t.Fatal("ran while not idle")
	}
	idle = true
	if _, ran, err := s.Tick(context.Background()); !ran || err != nil {
		t.Fatalf("idle tick: ran=%v err=%v", ran, err)
	}
	if reg.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1", reg.Active("ds"))
	}
}

func TestSchedulerNilIdleNeverRuns(t *testing.T) {
	s := NewScheduler(NewRegistry(), nil)
	s.Enable()
	_ = s.Submit(job("ds", "a1", 0.8))
	if _, ran, _ := s.Tick(context.Background()); ran {
		t.Fatal("nil idle gate must fail closed")
	}
}

func TestSchedulerRunsOneJobPerTick(t *testing.T) {
	reg := NewRegistry()
	s := NewScheduler(reg, idleOn)
	s.Enable()
	_ = s.Submit(job("ds", "a1", 0.8))
	_ = s.Submit(job("ds", "a2", 0.9))
	if _, ran, _ := s.Tick(context.Background()); !ran {
		t.Fatal("first tick did not run")
	}
	if s.Pending() != 1 {
		t.Fatalf("pending = %d, want 1", s.Pending())
	}
	if reg.Active("ds") != "a1" {
		t.Fatalf("after one tick active = %q, want a1", reg.Active("ds"))
	}
}

func TestSchedulerRefusesOversizeJob(t *testing.T) {
	s := NewScheduler(NewRegistry(), idleOn)
	s.Enable()
	if err := s.SetMaxRecords(10); err != nil {
		t.Fatal(err)
	}
	if err := s.Submit(job("ds", "a1", 0.8)); !errors.Is(err, ErrJobTooLarge) {
		t.Fatalf("want ErrJobTooLarge, got %v", err)
	}
	if err := s.SetMaxRecords(0); err == nil {
		t.Fatal("zero record bound must be refused")
	}
}

// Pause during a running job cancels it, requeues it, and a later Tick after
// Resume runs it to completion.
func TestSchedulerPauseRequeuesInFlightJob(t *testing.T) {
	reg := NewRegistry()
	s := NewScheduler(reg, idleOn)
	s.Enable()
	started := make(chan struct{})
	blocking := job("ds", "a1", 0.8)
	// Only the first call blocks. The resumed run calls Train again and must
	// finish, so the started channel is closed once, not on every call.
	resumed := blocking.Train
	calls := 0
	blocking.Train = func(ctx context.Context, recs []Record) (string, error) {
		calls++
		if calls > 1 {
			return resumed(ctx, recs)
		}
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	_ = s.Submit(blocking)

	type result struct {
		ran bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		_, ran, err := s.Tick(context.Background())
		done <- result{ran, err}
	}()
	<-started
	s.Pause()
	res := <-done
	if res.ran || res.err != nil {
		t.Fatalf("paused tick: ran=%v err=%v, want not run, nil error", res.ran, res.err)
	}
	if s.Pending() != 1 {
		t.Fatalf("requeued job missing: pending=%d", s.Pending())
	}
	if reg.Active("ds") != "" {
		t.Fatalf("cancelled job activated %q", reg.Active("ds"))
	}

	if _, ran, _ := s.Tick(context.Background()); ran {
		t.Fatal("paused scheduler ran a job")
	}
	s.Resume()
	if _, ran, err := s.Tick(context.Background()); !ran || err != nil {
		t.Fatalf("resumed tick: ran=%v err=%v", ran, err)
	}
	if reg.Active("ds") == "" {
		t.Fatal("resumed job did not complete")
	}
}

func TestSchedulerDisableStopsNewJobs(t *testing.T) {
	s := NewScheduler(NewRegistry(), idleOn)
	s.Enable()
	_ = s.Submit(job("ds", "a1", 0.8))
	s.Disable()
	if _, ran, _ := s.Tick(context.Background()); ran {
		t.Fatal("disabled scheduler ran a job")
	}
}
