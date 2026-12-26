package network

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"go.uber.org/zap"
)

// T-576 rev4 (OQ-1142 Q2 B): createSkill refuses integers above 2^53 in requirements
// with 400, instead of rounding them through float64. Exactly 2^53 is accepted.
func TestCreateSkillRefusesInexactIntegers(t *testing.T) {
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: locator.NewLocatorSystem("test-peer", nil)}
	post := func(body string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/skills", strings.NewReader(body))
		rpc.createSkill(rec, req)
		return rec.Code
	}
	if code := post(`{"skill_type":"debug","capabilities":["c"],"requirements":{"nonce":9007199254740993}}`); code != http.StatusBadRequest {
		t.Fatalf("2^53+1 must be refused with 400, got %d", code)
	}
	if code := post(`{"skill_type":"debug","capabilities":["c"],"requirements":{"nonce":9007199254740992}}`); code != http.StatusOK {
		t.Fatalf("2^53 must be accepted, got %d", code)
	}
}
