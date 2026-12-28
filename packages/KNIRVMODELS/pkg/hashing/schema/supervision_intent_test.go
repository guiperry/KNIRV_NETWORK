package schema

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// T-876 (OQ-1289 B): the Intent enum gains ask_for_evidence and ask_me so the five Home call
// cards map one to one. Existing values must keep their exact strings (old records stay readable).

func TestIntentExistingValuesUnchanged(t *testing.T) {
	want := map[Intent]string{
		IntentPlan:        "plan",
		IntentInvestigate: "investigate",
		IntentDevelop:     "develop",
		IntentReview:      "review",
		IntentValidate:    "validate",
		IntentRecover:     "recover",
		IntentAskOperator: "ask_operator",
	}
	for got, s := range want {
		if string(got) != s {
			t.Fatalf("intent value %q changed: want %q", got, s)
		}
	}
}

func TestIntentAskValuesAreNewAndDistinct(t *testing.T) {
	if string(IntentAskForEvidence) != "ask_for_evidence" {
		t.Fatalf("IntentAskForEvidence = %q, want ask_for_evidence", IntentAskForEvidence)
	}
	if string(IntentAskMe) != "ask_me" {
		t.Fatalf("IntentAskMe = %q, want ask_me", IntentAskMe)
	}
	all := []Intent{IntentPlan, IntentInvestigate, IntentDevelop, IntentReview, IntentValidate,
		IntentRecover, IntentAskOperator, IntentAskForEvidence, IntentAskMe}
	seen := map[Intent]bool{}
	for _, in := range all {
		if seen[in] {
			t.Fatalf("duplicate intent value %q", in)
		}
		seen[in] = true
	}
}

func TestIntentNewValuesJSONRoundTrip(t *testing.T) {
	for _, in := range []Intent{IntentAskForEvidence, IntentAskMe} {
		raw, err := json.Marshal(TaskInfo{Intent: in, Risk: RiskLow})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"intent":"`+string(in)+`"`) {
			t.Fatalf("marshal of %q lost the intent: %s", in, raw)
		}
		var back TaskInfo
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Intent != in {
			t.Fatalf("round trip %q -> %q", in, back.Intent)
		}
	}
}

func TestSchemaVersionBumpedToTwo(t *testing.T) {
	if SupervisionSchemaVersion != 2 {
		t.Fatalf("SupervisionSchemaVersion = %d, want 2", SupervisionSchemaVersion)
	}
}

// Old (v1) records must still pass the version check on every type that validates a version.
// They may fail later checks (their other fields are empty here); the test only asserts that the
// version gate itself does not reject them. A v3 record must still be rejected by the gate.
func TestVersionGateReadsV1AndRejectsUnknown(t *testing.T) {
	ep := SupervisionEpisode{SchemaVersion: 1}
	if err := ep.Validate(); errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("episode v1 rejected by version gate: %v", err)
	}
	ep.SchemaVersion = 3
	if err := ep.Validate(); !errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("episode v3 accepted: %v", err)
	}

	cs := ContrastSet{SchemaVersion: 1}
	if err := cs.Validate(); errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("contrast set v1 rejected by version gate: %v", err)
	}
	cs.SchemaVersion = 3
	if err := cs.Validate(); !errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("contrast set v3 accepted: %v", err)
	}

	m := DatasetManifest{SchemaVersion: 1}
	if err := m.Validate(); errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("manifest v1 rejected by version gate: %v", err)
	}
	m.SchemaVersion = 3
	if err := m.Validate(); !errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("manifest v3 accepted: %v", err)
	}

	ov := OwnerOverride{SchemaVersion: 1}
	if err := ov.Validate(); errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("owner override v1 rejected by version gate: %v", err)
	}
	ov.SchemaVersion = 3
	if err := ov.Validate(); !errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("owner override v3 accepted: %v", err)
	}
}
