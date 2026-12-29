package workflowrec

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// mismatchStore stores a different value than the one Set was given, so the
// read-back in load() must catch it. Gap tests for T-1019 (t2f sub-piece).
type mismatchStore struct {
	fakeStore
}

func (m *mismatchStore) Set(service, user, password string) error {
	m.setCalls++
	// Store a valid-length key that differs from the one generated.
	other := make([]byte, storeKeySize)
	other[0] = 0xAA
	m.items[service+"/"+user] = base64.StdEncoding.EncodeToString(other)
	return nil
}

// readBackErrStore accepts the write, then fails the read-back Get.
type readBackErrStore struct {
	fakeStore
	gets int
}

func (r *readBackErrStore) Get(service, user string) (string, error) {
	r.gets++
	if r.gets == 1 {
		return r.fakeStore.Get(service, user)
	}
	return "", errors.New("read-back: backend went away")
}

func TestOSKeyReadBackMismatchRefusesWithoutKeyLeak(t *testing.T) {
	st := &mismatchStore{fakeStore: *newFakeStore()}
	p := newOSKeyProvider(st)
	k, err := p.Key(true)
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable on read-back mismatch, got key=%v err=%v", k, err)
	}
	if k != nil {
		t.Fatal("no key may be returned on mismatch")
	}
	for _, v := range st.items {
		if strings.Contains(err.Error(), v) {
			t.Fatal("error message carries stored key material")
		}
	}
	if p.key != nil {
		t.Fatal("failed load must not cache a key")
	}
}

func TestOSKeyReadBackErrorRefusesAndDoesNotRetryWrite(t *testing.T) {
	st := &readBackErrStore{fakeStore: *newFakeStore()}
	p := newOSKeyProvider(st)
	_, err := p.Key(true)
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable on read-back error, got %v", err)
	}
	if st.setCalls != 1 {
		t.Fatalf("exactly one write expected, got %d", st.setCalls)
	}
	if p.key != nil {
		t.Fatal("failed load must not cache a key")
	}
}

func TestOSKeyFailedLoadNotCachedAndNoCreateOnRetry(t *testing.T) {
	st := &mismatchStore{fakeStore: *newFakeStore()}
	p := newOSKeyProvider(st)
	if _, err := p.Key(true); err == nil {
		t.Fatal("setup: mismatch must fail")
	}
	before := st.setCalls
	// A later read without create must not write, and must refuse, since the
	// stored value is now malformed (empty), so no usable key loads.
	st.items[keystoreService+"/"+keystoreAccount] = "" // empty value: malformed
	if _, err := p.Key(false); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable on retry without create, got %v", err)
	}
	if st.setCalls != before {
		t.Fatal("retry without create must not write")
	}
}
