package nrvtrainer

// Dataset version for per-user adapter training (S-1/28, T-1032 step 3, OQ-1416 A).
//
// A dataset version is SHA-256 over the canonical form of its records: records
// sorted by ID, and each record hashed as
//   uint64be(len(ID)) || ID || uint64be(len(Payload)) || Payload
// The version is independent of the order the caller passes records in (duplicate
// IDs are tie-broken on payload), and changes if any ID, payload byte, or record
// count changes. An empty set hashes to the SHA-256 of the empty string here;
// refusing empty training sets happens in TrainGated (ErrNoHeldOut).

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
)

// DatasetVersion returns the canonical SHA-256 version of records, hex encoded.
// The input slice is not modified.
func DatasetVersion(records []Record) string {
	sorted := make([]Record, len(records))
	copy(sorted, records)
	// Tie-break duplicate IDs on payload so equal-ID records hash the same in any input order.
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].ID != sorted[j].ID {
			return sorted[i].ID < sorted[j].ID
		}
		return bytes.Compare(sorted[i].Payload, sorted[j].Payload) < 0
	})
	h := sha256.New()
	var n [8]byte
	for _, r := range sorted {
		binary.BigEndian.PutUint64(n[:], uint64(len(r.ID)))
		h.Write(n[:])
		h.Write([]byte(r.ID))
		binary.BigEndian.PutUint64(n[:], uint64(len(r.Payload)))
		h.Write(n[:])
		h.Write(r.Payload)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// DatasetVersionOf returns the dataset version the adapter was trained on, or
// "" when the adapter is unknown or was registered without a version.
func (r *Registry) DatasetVersionOf(adapterID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Versions[adapterID]
}
