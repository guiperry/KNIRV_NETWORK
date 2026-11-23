package knirvbase

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/knirvcorp/knirvbase/pkg/nrv"
)

// NRVDataset.AppendFrameWithPayload must write a payload section that the
// dataset's ML-DSA-65 signature covers. The keys here are generated in memory
// for the test and never touch a key file.
func TestDatasetAppendFrameWithPayloadIsSignedAndVerifies(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	kp, err := LoadOrCreateKeyPair(filepath.Join(t.TempDir(), "fake-key.json"), "payload-test")
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewNRV(ctx, Options{DataDir: dir}, kp)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Shutdown()

	ds := d.Dataset("payload-ds")
	brackets := make([]byte, 2*nrv.BracketSize)
	for i := range brackets {
		brackets[i] = byte(i*3 + 1)
	}
	metas := []nrv.BracketMeta{
		{ID: "p1", Type: nrv.DeltaTypeI, Offset: 0},
		{ID: "p2", Type: nrv.DeltaTypeI, Offset: nrv.BracketSize},
	}
	want := nrv.FramePayload{TRLSample: &nrv.TRLSamplePayload{Prompt: "fix the leak", Completion: "use a with block"}}
	if err := ds.AppendFrameWithPayload("frame-payload-1", brackets, want, metas,
		nrv.ThermoAtmosphere{AvgTempC: 21}, nrv.LinguisticMapping{Token: "t", Unit: "word"}); err != nil {
		t.Fatal(err)
	}

	// Written at once: no Flush, no ticker.
	frames, err := ds.Frames()
	if err != nil || len(frames) != 1 || frames[0].ID != "frame-payload-1" {
		t.Fatalf("frames = %+v, %v", frames, err)
	}
	entry := frames[0]
	if entry.Payload == nil || entry.Payload.Length == 0 {
		t.Fatalf("payload section not indexed: %+v", entry.Payload)
	}

	sig, err := ds.FrameSignature("frame-payload-1")
	if err != nil || sig == "" {
		t.Fatalf("signature = %q, %v; want a recorded ML-DSA-65 signature", sig, err)
	}
	if ok, err := ds.VerifyFrame("frame-payload-1", kp); err != nil || !ok {
		t.Fatalf("VerifyFrame(owner key) = %v, %v; want true", ok, err)
	}
	other, err := LoadOrCreateKeyPair(filepath.Join(t.TempDir(), "other-fake-key.json"), "other")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := ds.VerifyFrame("frame-payload-1", other); ok {
		t.Fatal("VerifyFrame(other key) = true; want false")
	}

	// The payload section on disk decodes back to what was written.
	raw, err := os.ReadFile(filepath.Join(dir, "payload-ds.nrv"))
	if err != nil {
		t.Fatal(err)
	}
	p := entry.Payload
	if p.Offset < 0 || p.Offset+p.Length > len(raw) {
		t.Fatalf("payload index %+v outside file of %d bytes", p, len(raw))
	}
	got, err := nrv.DecodeFramePayload(raw[p.Offset : p.Offset+p.Length])
	if err != nil {
		t.Fatalf("decode payload section: %v", err)
	}
	if got.TRLSample == nil || got.TRLSample.Prompt != "fix the leak" || got.TRLSample.Completion != "use a with block" {
		t.Fatalf("decoded payload = %+v; want %+v", got, want)
	}
	if !bytes.Equal(raw[p.Offset-len(brackets):p.Offset], brackets) {
		t.Fatal("bracket section is not directly before the payload section")
	}
}
