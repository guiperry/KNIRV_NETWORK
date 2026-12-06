package locator

import "testing"

func alertTestNodes() []*ErrorNode {
	return []*ErrorNode{
		{Id: "n2", ErrorType: "leak", Domain: "net", Description: "fd leak", ResolvedBy: "dev1"},
		{Id: "n1", ErrorType: "panic", Domain: "db", Description: "nil deref", ModelOrigin: "m1"},
		// Missing domain and resolved_by: empty strings, not an error.
		{Id: "n3", ErrorType: "leak"},
		nil,
	}
}

func idsOf(nodes []*ErrorNode) []string {
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.Id)
	}
	return ids
}

func TestAlertExactKeyHit(t *testing.T) {
	got := MatchAlertNodes(alertTestNodes(), AlertQuery{Key: "n1"})
	if ids := idsOf(got); len(ids) != 1 || ids[0] != "n1" {
		t.Fatalf("key n1: got %v, want [n1]", ids)
	}
}

func TestAlertFieldHit(t *testing.T) {
	got := MatchAlertNodes(alertTestNodes(), AlertQuery{Fields: map[string]string{"error_type": "leak", "domain": "net"}})
	if ids := idsOf(got); len(ids) != 1 || ids[0] != "n2" {
		t.Fatalf("fields error_type=leak domain=net: got %v, want [n2]", ids)
	}
}

func TestAlertFieldHitReturnsAllInIDOrder(t *testing.T) {
	got := MatchAlertNodes(alertTestNodes(), AlertQuery{Fields: map[string]string{"error_type": "leak"}})
	if ids := idsOf(got); len(ids) != 2 || ids[0] != "n2" || ids[1] != "n3" {
		t.Fatalf("error_type=leak: got %v, want [n2 n3]", ids)
	}
}

func TestAlertKeyAndFieldMustBothHold(t *testing.T) {
	got := MatchAlertNodes(alertTestNodes(), AlertQuery{Key: "n1", Fields: map[string]string{"error_type": "leak"}})
	if len(got) != 0 {
		t.Fatalf("key n1 with error_type=leak: got %v, want none", idsOf(got))
	}
}

func TestAlertMiss(t *testing.T) {
	nodes := alertTestNodes()
	cases := map[string]AlertQuery{
		"unknown key":          {Key: "nope"},
		"wrong field value":    {Fields: map[string]string{"error_type": "oom"}},
		"unknown field name":   {Fields: map[string]string{"no_such_field": "leak"}},
		"empty query":          {},
		"empty field value":    {Fields: map[string]string{"domain": ""}},
		"one field of two off": {Fields: map[string]string{"error_type": "leak", "domain": "db"}},
	}
	for name, q := range cases {
		if got := MatchAlertNodes(nodes, q); len(got) != 0 {
			t.Errorf("%s: got %v, want no match", name, idsOf(got))
		}
	}
}

func TestAlertNodeWithMissingFieldDoesNotMatchQuery(t *testing.T) {
	nodes := alertTestNodes()
	// n3 has no domain. A non-empty domain query must not match it, and must
	// not panic on the empty field.
	got := MatchAlertNodes(nodes, AlertQuery{Fields: map[string]string{"domain": "net"}})
	if ids := idsOf(got); len(ids) != 1 || ids[0] != "n2" {
		t.Fatalf("domain=net: got %v, want [n2]", ids)
	}
	// n3 is still matched on the fields it does have.
	got = MatchAlertNodes(nodes, AlertQuery{Key: "n3", Fields: map[string]string{"error_type": "leak"}})
	if ids := idsOf(got); len(ids) != 1 || ids[0] != "n3" {
		t.Fatalf("key n3 error_type=leak: got %v, want [n3]", ids)
	}
}

func TestMatchAlertOnSystemUsesStoredNodes(t *testing.T) {
	sys := NewLocatorSystem("peer", nil)
	node, err := sys.CreateErrorNode("leak", "fd leak", nil, 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := sys.MatchAlert(AlertQuery{Key: node.Id})
	if ids := idsOf(got); len(ids) != 1 || ids[0] != node.Id {
		t.Fatalf("system key match: got %v, want [%s]", ids, node.Id)
	}
	if got := sys.MatchAlert(AlertQuery{Fields: map[string]string{"error_type": "leak"}}); len(got) != 1 {
		t.Fatalf("system field match: got %d nodes, want 1", len(got))
	}
}
