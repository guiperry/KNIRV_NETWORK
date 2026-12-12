package locator

import (
	"encoding/json"
	"strings"
	"testing"

	gproto "google.golang.org/protobuf/proto"
)

// resolved_by_skill (proto field 28) is a SEPARATE field from resolved_by (10):
// resolved_by is the resolving agent or model, resolved_by_skill the fixing skill.

func TestResolvedBySkillIsSeparateFromResolvedBy(t *testing.T) {
	n := &ErrorNode{Id: "n1", ResolvedBy: "agent-7", ResolvedBySkill: "skill-42"}
	raw, err := gproto.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	var back ErrorNode
	if err := gproto.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.ResolvedBy != "agent-7" || back.ResolvedBySkill != "skill-42" {
		t.Fatalf("round trip = %q / %q", back.ResolvedBy, back.ResolvedBySkill)
	}
	if back.GetResolvedBySkill() != "skill-42" {
		t.Fatal("getter disagrees with the field")
	}
}

func TestResolvedBySkillAbsentOnOldRows(t *testing.T) {
	// An older row has no field 28: it loads with an empty skill, resolved_by intact.
	old := &ErrorNode{Id: "n1", ResolvedBy: "agent-7"}
	raw, err := gproto.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var back ErrorNode
	if err := gproto.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.ResolvedBySkill != "" || back.ResolvedBy != "agent-7" {
		t.Fatalf("old row = %q / %q", back.ResolvedBy, back.ResolvedBySkill)
	}
}

func TestPublicErrorNodeKeepsSkillRefAndReducesPaths(t *testing.T) {
	n := &ErrorNode{Id: "n1", ResolvedBy: "agent-7", ResolvedBySkill: "skill-42"}
	pub := PublicErrorNode(n)
	if pub.ResolvedBySkill != "skill-42" || pub.ResolvedBy != "agent-7" {
		t.Fatalf("public = %q / %q", pub.ResolvedBy, pub.ResolvedBySkill)
	}
	leak := &ErrorNode{Id: "n2", ResolvedBySkill: "/home/u/secret/skill"}
	got := PublicErrorNode(leak).ResolvedBySkill
	if strings.Contains(got, "/home/u/secret") {
		t.Fatalf("absolute path survived in the public skill ref: %q", got)
	}
	if leak.ResolvedBySkill != "/home/u/secret/skill" {
		t.Fatal("the stored node must not be modified")
	}
}

func TestErrorNodeJSONCarriesSkillRefUnderItsOwnKey(t *testing.T) {
	raw, err := json.Marshal(PublicErrorNode(&ErrorNode{Id: "n1", ResolvedBy: "agent-7", ResolvedBySkill: "skill-42"}))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["resolved_by"] != "agent-7" || m["resolved_by_skill"] != "skill-42" {
		t.Fatalf("json keys = %v / %v", m["resolved_by"], m["resolved_by_skill"])
	}
	empty, _ := json.Marshal(PublicErrorNode(&ErrorNode{Id: "n3"}))
	if strings.Contains(string(empty), "resolved_by_skill") {
		t.Fatalf("empty skill ref must be omitted: %s", empty)
	}
}
