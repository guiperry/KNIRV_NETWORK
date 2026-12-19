package transformer

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/guiperry/knirv-sdk-go/models"
	"knirvmodels/pkg/heart/decision"
)

// decisionAdapterEnv names an optional KNIRVULORA adapter file (the JSON returned by
// POST /ulora/v1/bind) merged into the decision model at startup. Unset means the
// server starts on the base model with no adapter.
const decisionAdapterEnv = "KNIRV_HEART_DECISION_ADAPTER_PATH"

// loadStartupAdapter installs the adapter named by decisionAdapterEnv, if set.
// An unreadable or refused adapter is logged and the service starts without one,
// so a bad adapter file never keeps the server down. SetAdapter leaves the
// service unchanged when it refuses, so no partial state is left behind.
func loadStartupAdapter(svc *decision.Service) {
	p := strings.TrimSpace(os.Getenv(decisionAdapterEnv))
	if p == "" {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		log.Printf("heart decision: adapter %s unreadable, starting without it: %v", p, err)
		return
	}
	if err := svc.SetAdapter(b); err != nil {
		log.Printf("heart decision: adapter %s refused, starting without it: %v", p, err)
	}
}

// DefaultDecisionDir is where HEART's decision model lives
// (data/heart/decision).
const DefaultDecisionDir = "/var/lib/knirvserver/knirvmodels/data/heart/decision"

// decisionDir resolves the directory the decision service READS from.
// KNIRV_HEART_DECISION_DIR (explicit override) ->
// <app data>/knirvmodels/data/heart/decision ->
// DefaultDecisionDir.
func decisionDir() string {
	if d := strings.TrimSpace(os.Getenv("KNIRV_HEART_DECISION_DIR")); d != "" {
		return d
	}
	if root := strings.TrimSpace(os.Getenv("KNIRV_APP_DATA_DIR")); root != "" {
		return filepath.Join(root, "knirvmodels", "data", "heart", "decision")
	}
	return DefaultDecisionDir
}

func (hs *HEARTService) decisionService() *decision.Service {
	hs.decisionOnce.Do(func() {
		svc := decision.NewService(decisionDir())
		loadStartupAdapter(svc)
		hs.decisionSvc = svc
	})
	return hs.decisionSvc
}

// SetDecisionService overrides the model source (tests).
func (hs *HEARTService) SetDecisionService(s *decision.Service) {
	hs.decisionOnce.Do(func() {})
	hs.decisionSvc = s
}

// registerHEARTDecision mounts the decision routes. They carry no CORS headers and are meant
// to be reached only through backend_server, which authenticates callers.
//
// The decision core lives under HEART at /models/heart/decide (sdk.HeartDecisionPrefix).
// Phase 3 removed the legacy /models/head decision mount: HEAD is now the vision model
// and owns /models/head/models and /models/head/weights/{ver} as VLM artefacts, so the
// decision manifest/weights are reachable only via the HEART decision prefix and never
// collide with HEAD's VLM routes.
func (hs *HEARTService) registerHEARTDecision(mux *http.ServeMux) {
	svc := hs.decisionService()
	decision.RoutesAt(svc, mux, sdk.HeartDecisionPrefix)
}
