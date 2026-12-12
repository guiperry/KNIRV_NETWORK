package decision

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// KR T-261: Close and kill tore the wazero runtime down while the module
// goroutine was still inside a WASI call (its stdin read), a data race in
// wazero's resource cleanup. These tests pin the lifecycle: the module
// goroutine has returned before the runtime is closed, and the runtime is
// closed exactly once. Run them under -race: the race detector reports the
// old order directly.

// moduleInRead returns a runner whose module has answered one request and is
// therefore back in its stdin read: the in-flight read the race was about.
func moduleInRead(t *testing.T) *Runner {
	t.Helper()
	r, err := NewRunner(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// an unknown op is a model-level error: the module answered and reads again
	err = r.call(context.Background(), map[string]any{"op": "kr-t261-probe"}, nil)
	if err == nil || errors.Is(err, ErrRunnerDead) {
		t.Fatalf("probe op: want a plain model error from a live module, got %v", err)
	}
	return r
}

func assertTornDown(t *testing.T, r *Runner, what string) {
	t.Helper()
	select {
	case <-r.exited:
	default:
		t.Fatalf("%s returned before the module goroutine exited", what)
	}
	select {
	case <-r.rtClosed:
	default:
		t.Fatalf("%s returned before the runtime was closed", what)
	}
}

func TestCloseDuringInFlightReadWaitsForTheModule(t *testing.T) {
	for i := 0; i < 25; i++ {
		r := moduleInRead(t)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := r.Close(ctx)
		cancel()
		if err != nil {
			t.Fatalf("iteration %d: Close: %v", i, err)
		}
		assertTornDown(t, r, "Close")
		// a second Close is harmless and still returns the first result
		if err := r.Close(context.Background()); err != nil {
			t.Fatalf("iteration %d: second Close: %v", i, err)
		}
	}
}

func TestConcurrentCloseAndCallAreRaceFree(t *testing.T) {
	for i := 0; i < 25; i++ {
		r := moduleInRead(t)
		var wg sync.WaitGroup
		wg.Add(4)
		go func() { // a call racing the teardown: any error is fine, no race is
			defer wg.Done()
			r.call(context.Background(), map[string]any{"op": "kr-t261-probe"}, nil)
		}()
		errs := make([]error, 3)
		for j := 0; j < 3; j++ {
			go func(j int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				errs[j] = r.Close(ctx)
			}(j)
		}
		wg.Wait()
		for j, err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: concurrent Close %d: %v", i, j, err)
			}
		}
		assertTornDown(t, r, "concurrent Close")
	}
}

func TestKillClosesTheRuntimeOnlyAfterTheModuleExits(t *testing.T) {
	for i := 0; i < 25; i++ {
		r := moduleInRead(t)
		r.mu.Lock()
		r.kill(errors.New("kr-t261 kill"))
		r.mu.Unlock()
		if !errors.Is(r.Dead(), ErrRunnerDead) {
			t.Fatalf("iteration %d: kill did not mark the runner dead: %v", i, r.Dead())
		}
		select {
		case <-r.rtClosed:
		case <-time.After(30 * time.Second):
			t.Fatalf("iteration %d: runtime never closed after kill", i)
		}
		select {
		case <-r.exited:
		default:
			t.Fatalf("iteration %d: runtime closed before the module goroutine exited", i)
		}
		// Close after kill waits for the same exit and closes nothing twice
		if err := r.Close(context.Background()); err != nil {
			t.Fatalf("iteration %d: Close after kill: %v", i, err)
		}
	}
}

func TestCloseHonoursItsContext(t *testing.T) {
	for i := 0; i < 25; i++ {
		r := moduleInRead(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := r.Close(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("iteration %d: Close with a done context: %v", i, err)
		}
		// either way the runtime is closed once the module has returned
		select {
		case <-r.rtClosed:
		case <-time.After(30 * time.Second):
			t.Fatalf("iteration %d: runtime never closed after Close with a done context", i)
		}
		select {
		case <-r.exited:
		default:
			t.Fatalf("iteration %d: runtime closed before the module goroutine exited", i)
		}
	}
}
