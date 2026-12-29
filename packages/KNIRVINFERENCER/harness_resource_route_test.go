package inferencer

import (
	"context"
	"errors"
	"testing"

	models "github.com/guiperry/knirv-sdk-go/models"
)

// §6.1 first unit: the routing table is extended from models to resources. A resource
// task routes to "broker", which is not a model, so with no Broker registered the task
// must fail closed (ErrNoRoute, excluded "not registered") and never reach a model.
func TestResourceKindRoutesToBrokerOnlyAndFailsClosed(t *testing.T) {
	for name, r := range map[string]map[Kind][]string{"default": DefaultRoutes(), "user facing": UserFacingRoutes()} {
		got, ok := r[KindResource]
		if !ok || len(got) != 1 || got[0] != "broker" {
			t.Errorf("%s: resource route = %v (present=%v), want [broker]", name, got, ok)
		}
	}

	h := NewHarness([]HarnessModel{up("heart"), up("llama"), up("external")})
	_, tr, err := h.Do(context.Background(), Task{Kind: KindResource, Input: models.VerifyRequest{Text: "x"}})
	if !errors.Is(err, ErrNoRoute) {
		t.Fatalf("resource task with no broker: err = %v, want ErrNoRoute", err)
	}
	if len(tr.Candidates) != 1 || tr.Candidates[0].Model != "broker" || tr.Candidates[0].Excluded != "not registered" {
		t.Fatalf("trace candidates = %+v, want one broker excluded as not registered", tr.Candidates)
	}
}
