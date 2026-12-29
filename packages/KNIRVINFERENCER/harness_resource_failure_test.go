package inferencer

import (
	"context"
	"errors"
	"testing"
)

// §6.1 failure paths for the resource route. A resource task routes to "broker" only.
// Every failure must fail closed with ErrNoRoute, and no model in the table or outside it
// may be called in its place.

func resourceHarness(broker *fakeModel, others ...*fakeModel) *Harness {
	models := []HarnessModel{broker}
	for _, m := range others {
		models = append(models, m)
	}
	return NewHarness(models)
}

func TestResourceTaskWithBrokerRunsOnBrokerOnly(t *testing.T) {
	broker, heart, llama := up("broker"), up("heart"), up("llama")
	h := resourceHarness(broker, heart, llama)
	_, tr, err := h.Do(context.Background(), Task{Kind: KindResource, Input: "knirv://pub/cap"})
	if err != nil || tr.Chosen != "broker" {
		t.Fatalf("chose %q err %v, want broker", tr.Chosen, err)
	}
	if heart.Calls() != 0 || llama.Calls() != 0 || broker.Calls() != 1 {
		t.Fatalf("calls broker=%d heart=%d llama=%d, want 1/0/0", broker.Calls(), heart.Calls(), llama.Calls())
	}
}

func TestResourceTaskPinToModelFailsClosed(t *testing.T) {
	broker, llama := up("broker"), up("llama")
	h := resourceHarness(broker, llama)
	_, tr, err := h.Do(context.Background(), Task{Kind: KindResource, Input: "k", Constraints: Constraints{Pin: "llama"}})
	if !errors.Is(err, ErrNoRoute) || llama.Calls() != 0 || broker.Calls() != 0 {
		t.Fatalf("pin to a model must not reach a model or the broker: err=%v llama=%d broker=%d", err, llama.Calls(), broker.Calls())
	}
	if len(tr.Candidates) != 1 || tr.Candidates[0].Excluded != "constraint: pinned to llama" {
		t.Fatalf("trace must say why: %+v", tr.Candidates)
	}
}

func TestResourceTaskLocalOnlyNeverLeavesBox(t *testing.T) {
	broker := ext()
	broker.name = "broker"
	h := resourceHarness(broker)
	_, tr, err := h.Do(context.Background(), Task{Kind: KindResource, Input: "k", Constraints: Constraints{LocalOnly: true}})
	if !errors.Is(err, ErrNoRoute) || broker.Calls() != 0 {
		t.Fatalf("local-only resource task reached external broker: err=%v calls=%d", err, broker.Calls())
	}
	if len(tr.Candidates) != 1 || tr.Candidates[0].Excluded != "constraint: must stay local" {
		t.Fatalf("trace must say why: %+v", tr.Candidates)
	}
}

func TestResourceTaskNoSpendSkipsPaidBroker(t *testing.T) {
	broker := ext()
	broker.name = "broker"
	h := resourceHarness(broker)
	_, tr, err := h.Do(context.Background(), Task{Kind: KindResource, Input: "k", Constraints: Constraints{NoSpend: true}})
	if !errors.Is(err, ErrNoRoute) || broker.Calls() != 0 {
		t.Fatalf("no-spend resource task used paid broker: err=%v calls=%d", err, broker.Calls())
	}
	if len(tr.Candidates) != 1 || tr.Candidates[0].Excluded != "constraint: no spend" {
		t.Fatalf("trace must say why: %+v", tr.Candidates)
	}
}

func TestResourceBrokerErrorNeverFallsBackToModel(t *testing.T) {
	broker := up("broker")
	broker.do = func(Task) (Result, error) { return Result{}, errors.New("broker: ticket refused") }
	heart, llama, e := up("heart"), up("llama"), ext()
	h := resourceHarness(broker, heart, llama, e)
	_, _, err := h.Do(context.Background(), Task{Kind: KindResource, Input: "k"})
	if err == nil || errors.Is(err, ErrHeartDown) {
		t.Fatalf("broker failure must surface as an error, got %v", err)
	}
	if heart.Calls() != 0 || llama.Calls() != 0 || e.Calls() != 0 {
		t.Fatalf("broker failure fell back to a model: heart=%d llama=%d external=%d", heart.Calls(), llama.Calls(), e.Calls())
	}
}
