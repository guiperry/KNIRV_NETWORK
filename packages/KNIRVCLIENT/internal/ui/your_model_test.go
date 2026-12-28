package ui

import (
	"context"
	"errors"
	"testing"
)

// The unwired default must never report success. Every action returns the
// unwired error and the status reads as not connected.
func TestUnwiredModelNeverReportsSuccess(t *testing.T) {
	ctx := context.Background()
	var ctl ModelController = unwiredModel{}

	st, err := ctl.Status(ctx)
	if err == nil {
		t.Fatal("Status: want non-nil error from unwired controller")
	}
	if st.Connected {
		t.Fatal("Status: unwired controller must not report Connected")
	}

	if err := ctl.Start(ctx); !errors.Is(err, errModelUnwired) {
		t.Fatalf("Start: want errModelUnwired, got %v", err)
	}
	if err := ctl.Stop(ctx); !errors.Is(err, errModelUnwired) {
		t.Fatalf("Stop: want errModelUnwired, got %v", err)
	}
	if err := ctl.TrainNow(ctx); !errors.Is(err, errModelUnwired) {
		t.Fatalf("TrainNow: want errModelUnwired, got %v", err)
	}
}

// lessonsLine must never invent a count it does not have.
func TestLessonsLine(t *testing.T) {
	if got := lessonsLine(2, 5); got != "2 of 5 needed" {
		t.Fatalf("lessonsLine(2,5) = %q", got)
	}
	if got := lessonsLine(3, 0); got != "3 verified" {
		t.Fatalf("lessonsLine(3,0) = %q", got)
	}
}
