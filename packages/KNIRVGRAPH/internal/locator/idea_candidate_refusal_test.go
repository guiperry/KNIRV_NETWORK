package locator

import "testing"

// Story4A r2 owner-scope gate. ideaCandidateRefusal was introduced by the r2 change
// (idea_semantic.go) and does not exist at HEAD, so this test fails to build on the
// HEAD-only scratch copy (expected: it targets the r2 change) and passes once the
// change is applied. It covers every branch of the gate: missing record, other owner,
// non-private visibility, and the allowed own-private case.
func TestIdeaCandidateRefusalGate(t *testing.T) {
	cases := []struct {
		name  string
		owner string
		other *IdeaNode
		want  string
	}{
		{"nil record", "c", nil, "missing record"},
		{"other owner", "c", &IdeaNode{OwnerCortexID: "x", Visibility: IdeaVisibilityPrivate}, "other owner"},
		{"public candidate", "c", &IdeaNode{OwnerCortexID: "c", Visibility: IdeaVisibilityPublic}, "not private"},
		{"own private allowed", "c", &IdeaNode{OwnerCortexID: "c", Visibility: IdeaVisibilityPrivate}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ideaCandidateRefusal(c.owner, c.other); got != c.want {
				t.Fatalf("ideaCandidateRefusal(%q, %v) = %q, want %q", c.owner, c.other, got, c.want)
			}
		})
	}
}
