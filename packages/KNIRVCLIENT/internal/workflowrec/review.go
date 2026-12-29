package workflowrec

import (
	"encoding/json"
	"os"
	"strings"
)

// Load reads and decrypts a stored recording by id.
func (r *Recorder) Load(id string) (*Recording, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loadLocked(id)
}

// loadLocked is Load for callers that already hold r.mu.
func (r *Recorder) loadLocked(id string) (*Recording, error) {
	p, err := r.path(id)
	if err != nil {
		return nil, err
	}
	blob, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	key, err := r.storeKey(false)
	if err != nil {
		return nil, err
	}
	data, err := open(key, blob)
	if err != nil {
		return nil, err
	}
	var rec Recording
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListPending returns the ids of recordings waiting for review.
func (r *Recorder) ListPending() ([]string, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		rec, err := r.Load(id)
		if err != nil {
			continue
		}
		if rec.Status == StatusPendingReview {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Review approves or rejects a pending recording. Only the review gate moves a
// recording out of pending_review.
func (r *Recorder) Review(id string, approve bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.loadLocked(id)
	if err != nil {
		return err
	}
	if rec.Status != StatusPendingReview {
		return ErrNotPending
	}
	if approve {
		rec.Status = StatusApproved
	} else {
		rec.Status = StatusRejected
	}
	return r.save(rec)
}

// Export returns the recording as indented JSON. It fails unless the recording
// was approved in review.
func (r *Recorder) Export(id string) ([]byte, error) {
	rec, err := r.Load(id)
	if err != nil {
		return nil, err
	}
	if rec.Status != StatusApproved {
		return nil, ErrNotReviewed
	}
	return json.MarshalIndent(rec, "", "  ")
}
