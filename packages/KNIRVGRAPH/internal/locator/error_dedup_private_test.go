package locator

import "testing"

func TestErrorNodeDedupPrivateNodeNoHit(t *testing.T) {
	sys := NewLocatorSystem("peer", nil)
	priv, err := sys.SubmitErrorNode(subOwner("cortex-a", "private dedup probe text", ""))
	if err != nil {
		t.Fatal(err)
	}
	view, ok, err := sys.ErrorNodeDedup(priv.Node.Id)
	if err != nil {
		t.Fatalf("dedup probe on a private node returned an error: %v", err)
	}
	if ok {
		t.Fatalf("private node dedup probe leaked existence: view=%+v", view)
	}
	if view != (ErrorDedupView{}) {
		t.Fatalf("private node dedup probe returned a non-zero view: %+v", view)
	}
}

func TestErrorNodeDedupMissingSidecarNoHit(t *testing.T) {
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	pub, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: "legacy node with no sidecar", Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	delete(kv.rows, errorVisibilityKeyPrefix+pub.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.errorNodes[pub.Node.Id]; !ok {
		t.Fatal("setup: node was not loaded on restart")
	}
	view, ok, err := reloaded.ErrorNodeDedup(pub.Node.Id)
	if err != nil {
		t.Fatalf("dedup probe on a node with no sidecar returned an error: %v", err)
	}
	if ok {
		t.Fatalf("node with no sidecar leaked existence: view=%+v", view)
	}
	if view != (ErrorDedupView{}) {
		t.Fatalf("node with no sidecar returned a non-zero view: %+v", view)
	}
}

func TestErrorNodeDedupUnreadableVisibilityNoHit(t *testing.T) {
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	pub, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: "node with unreadable visibility", Severity: 2})
	if err != nil {
		t.Fatal(err)
	}

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(visGetFailKV{kv}); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.errorNodes[pub.Node.Id]; !ok {
		t.Fatal("setup: node was not loaded on restart")
	}
	view, ok, err := reloaded.ErrorNodeDedup(pub.Node.Id)
	if err != nil {
		t.Fatalf("dedup probe on an unreadable node returned an error: %v", err)
	}
	if ok {
		t.Fatalf("node with unreadable visibility leaked existence: view=%+v", view)
	}
	if view != (ErrorDedupView{}) {
		t.Fatalf("node with unreadable visibility returned a non-zero view: %+v", view)
	}
}

func TestErrorNodeDedupPublicNodeUnchanged(t *testing.T) {
	sys := NewLocatorSystem("peer", nil)
	res := submit(t, sys, "dve-a")
	view, ok, err := sys.ErrorNodeDedup(res.Node.Id)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("public node dedup probe returned no hit")
	}
	want := ErrorDedupView{OriginatorDVEID: "dve-a"}
	if view != want {
		t.Fatalf("public node dedup view = %+v, want %+v", view, want)
	}
}
