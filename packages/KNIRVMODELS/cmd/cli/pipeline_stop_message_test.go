package main

import (
	"errors"
	"strings"
	"testing"

	"knirvmodels/internal/pidstop"
)

// A refused stop must not be reported as a removed record: nothing was removed or signalled.
func TestPipelineStopMessageRefusedIsNotReportedRemoved(t *testing.T) {
	msg := pipelineStopMessage("data-mapper", pidstop.Refused, errors.New("unsupported"))
	if !strings.Contains(msg, "left in place") || !strings.Contains(msg, "nothing signalled") {
		t.Fatalf("refused message = %q, want it to say the record was left in place", msg)
	}
	if strings.Contains(msg, "removed") {
		t.Fatalf("refused message claims the record was removed: %q", msg)
	}
}

func TestPipelineStopMessageInvalidStillReportsRemoved(t *testing.T) {
	msg := pipelineStopMessage("data-mapper", pidstop.Invalid, errors.New("bad record"))
	if !strings.Contains(msg, "has been removed") {
		t.Fatalf("invalid message = %q, want the removed wording", msg)
	}
}

func TestPipelineStopMessageOutcomes(t *testing.T) {
	cases := map[pidstop.Outcome]string{
		pidstop.Stopped: "stopped",
		pidstop.Killed:  "killed",
		pidstop.Stale:   "not signalled",
	}
	for out, want := range cases {
		if msg := pipelineStopMessage("x", out, nil); !strings.Contains(msg, want) {
			t.Fatalf("outcome %d message = %q, want %q", out, msg, want)
		}
	}
	if msg := pipelineStopMessage("x", pidstop.NotRecorded, nil); msg != "" {
		t.Fatalf("NotRecorded message = %q, want none", msg)
	}
}
