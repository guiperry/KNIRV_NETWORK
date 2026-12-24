package rollout

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var now = time.Unix(1765000000, 0)

func members() []Member {
	return []Member{
		{ID: "standby-b", Kind: KindReplica},
		{ID: "standby-a", Kind: KindReplica},
		{ID: "gw-1", Kind: KindGateway},
	}
}

func allCurrent() map[string]Report {
	return map[string]Report{
		"standby-a": {ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now.Add(-time.Minute)},
		"standby-b": {ProtocolVersion: ProtocolEpochEnforced + 1, ReportedAt: now},
		"gw-1":      {ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now.Add(-DefaultMaxReportAge), EpochSource: EpochSourceVerifiedHead},
	}
}

func TestAllCurrentAllowsPromotion(t *testing.T) {
	res, err := Check(members(), allCurrent(), DefaultRequirement(now))
	if err != nil || !res.Current || len(res.Laggards) != 0 || res.Members != 3 {
		t.Fatalf("all current: %+v %v", res, err)
	}
	if err := Require(members(), allCurrent(), DefaultRequirement(now)); err != nil {
		t.Fatalf("Require with all current: %v", err)
	}
}

// Design T7 / F5: a replica on the old protocol refuses promotion, and the
// operator sees which one.
func TestOldVersionReplicaRefusesPromotion(t *testing.T) {
	reports := allCurrent()
	reports["standby-a"] = Report{ProtocolVersion: 1, ReportedAt: now}
	res, err := Check(members(), reports, DefaultRequirement(now))
	if err != nil {
		t.Fatal(err)
	}
	if res.Current || len(res.Laggards) != 1 || res.Laggards[0] != (Laggard{ID: "standby-a", Kind: KindReplica, Reason: ReasonOldVersion, ProtocolVersion: 1}) {
		t.Fatalf("old-version replica: current=%v laggards=%+v", res.Current, res.Laggards)
	}
	err = Require(members(), reports, DefaultRequirement(now))
	if !errors.Is(err, ErrNotCurrent) || !strings.Contains(err.Error(), "replica standby-a: old_version") {
		t.Fatalf("Require: %v, want ErrNotCurrent naming replica standby-a", err)
	}
}

func TestOldVersionGatewayRefusesPromotion(t *testing.T) {
	reports := allCurrent()
	reports["gw-1"] = Report{ProtocolVersion: 1, ReportedAt: now}
	if err := Require(members(), reports, DefaultRequirement(now)); !errors.Is(err, ErrNotCurrent) || !strings.Contains(err.Error(), "gateway gw-1: old_version") {
		t.Fatalf("old-version gateway: %v", err)
	}
}

func TestMissingReportRefusesPromotion(t *testing.T) {
	reports := allCurrent()
	delete(reports, "standby-b")
	res, err := Check(members(), reports, DefaultRequirement(now))
	if err != nil || res.Current || len(res.Laggards) != 1 || res.Laggards[0].Reason != ReasonNoReport {
		t.Fatalf("missing report: %+v %v, want one no_report laggard", res, err)
	}
	reports["standby-b"] = Report{ProtocolVersion: ProtocolEpochEnforced}
	res, _ = Check(members(), reports, DefaultRequirement(now))
	if res.Current || res.Laggards[0].Reason != ReasonNoReport {
		t.Fatalf("report without a time: %+v, want no_report", res)
	}
}

func TestStaleReportRefusesPromotion(t *testing.T) {
	reports := allCurrent()
	reports["gw-1"] = Report{ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now.Add(-DefaultMaxReportAge - time.Second), EpochSource: EpochSourceVerifiedHead}
	res, err := Check(members(), reports, DefaultRequirement(now))
	if err != nil || res.Current || len(res.Laggards) != 1 || res.Laggards[0].Reason != ReasonStaleReport {
		t.Fatalf("stale report: %+v %v, want one stale_report laggard", res, err)
	}
}

func TestFutureReportRefusesPromotion(t *testing.T) {
	reports := allCurrent()
	reports["standby-a"] = Report{ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now.Add(MaxClockSkew + time.Second)}
	res, _ := Check(members(), reports, DefaultRequirement(now))
	if res.Current || len(res.Laggards) != 1 || res.Laggards[0].Reason != ReasonFutureReport {
		t.Fatalf("future report: %+v, want one future_report laggard", res)
	}
	reports["standby-a"] = Report{ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now.Add(MaxClockSkew)}
	if res, _ := Check(members(), reports, DefaultRequirement(now)); !res.Current {
		t.Fatalf("report within the skew refused: %+v", res)
	}
}

// S6: an empty member set refuses; a report for an unknown id never counts.
func TestEmptyMembersAndUnknownReportsFailClosed(t *testing.T) {
	if _, err := Check(nil, allCurrent(), DefaultRequirement(now)); !errors.Is(err, ErrNoMembers) {
		t.Fatalf("empty members: %v, want ErrNoMembers", err)
	}
	if err := Require([]Member{}, allCurrent(), DefaultRequirement(now)); !errors.Is(err, ErrNoMembers) {
		t.Fatalf("Require empty members: %v", err)
	}
	reports := map[string]Report{"someone-else": {ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now}}
	res, err := Check([]Member{{ID: "standby-a", Kind: KindReplica}}, reports, DefaultRequirement(now))
	if err != nil || res.Current || res.Laggards[0].Reason != ReasonNoReport {
		t.Fatalf("unknown report counted: %+v %v", res, err)
	}
}

func TestRequirementAndMembersValidated(t *testing.T) {
	bad := []Requirement{
		{MinVersion: 1, MaxReportAge: DefaultMaxReportAge, Now: now},
		{MinVersion: ProtocolEpochEnforced, MaxReportAge: 0, Now: now},
		{MinVersion: ProtocolEpochEnforced, MaxReportAge: MaxReportAgeLimit + time.Second, Now: now},
		{MinVersion: ProtocolEpochEnforced, MaxReportAge: DefaultMaxReportAge},
	}
	for i, req := range bad {
		if _, err := Check(members(), allCurrent(), req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("requirement %d accepted: %v", i, err)
		}
	}
	for name, ms := range map[string][]Member{
		"duplicate":    {{ID: "a", Kind: KindReplica}, {ID: "a", Kind: KindGateway}},
		"empty id":     {{ID: "", Kind: KindReplica}},
		"space in id":  {{ID: "a b", Kind: KindReplica}},
		"unknown kind": {{ID: "a", Kind: "validator"}},
		"long id":      {{ID: strings.Repeat("a", MaxIDLen+1), Kind: KindReplica}},
	} {
		if _, err := Check(ms, map[string]Report{}, DefaultRequirement(now)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s members accepted: %v", name, err)
		}
	}
	many := make([]Member, MaxMembers+1)
	if _, err := Check(many, nil, DefaultRequirement(now)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many members accepted: %v", err)
	}
}

// The operator list is deterministic: every laggard, by kind then id.
func TestLaggardsListedInOrder(t *testing.T) {
	res, err := Check(members(), map[string]Report{}, DefaultRequirement(now))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range res.Laggards {
		got = append(got, string(l.Kind)+":"+l.ID)
	}
	if strings.Join(got, ",") != "gateway:gw-1,replica:standby-a,replica:standby-b" {
		t.Fatalf("laggard order %v", got)
	}
	err = Require(members(), map[string]Report{}, DefaultRequirement(now))
	if err == nil || !strings.Contains(err.Error(), "3 of 3") {
		t.Fatalf("Require summary: %v", err)
	}
}

// OQ-40 A: a current-version gateway whose epoch floor does not come from
// verified signed replication heads holds promotion back; a replica never
// needs an epoch source.
func TestGatewayWithoutVerifiedHeadSourceRefusesPromotion(t *testing.T) {
	for _, src := range []string{"", "operator_config", "verified_head "} {
		reports := allCurrent()
		reports["gw-1"] = Report{ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now, EpochSource: src}
		res, err := Check(members(), reports, DefaultRequirement(now))
		if err != nil || res.Current || len(res.Laggards) != 1 || res.Laggards[0].Reason != ReasonNoHeadEpochSource {
			t.Fatalf("gateway epoch source %q: %+v %v, want one no_head_epoch_source laggard", src, res, err)
		}
		if err := Require(members(), reports, DefaultRequirement(now)); !strings.Contains(fmt.Sprint(err), "gateway gw-1: no_head_epoch_source") {
			t.Fatalf("gateway epoch source %q: Require = %v", src, err)
		}
	}
	reports := allCurrent()
	reports["standby-a"] = Report{ProtocolVersion: ProtocolEpochEnforced, ReportedAt: now}
	if err := Require(members(), reports, DefaultRequirement(now)); err != nil {
		t.Fatalf("replica without an epoch source refused: %v", err)
	}
}
