package wiring

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/guiperry/knirv-inference-go/stemgrant"

	"knirv-server/internal/cortex/connection"
)

// RecordTypePrefix qualifies a grant's record types in the Resources list (Q508
// X2): record type "note" becomes the resource "record:note".
const RecordTypePrefix = "record:"

// maxGrantBytes bounds a presented grant before it is parsed.
const maxGrantBytes = 64 * 1024

var (
	ErrBadGrantEncoding = errors.New("wiring: presented grant is not a single well-formed stem grant record")
	ErrBadGrantScope    = errors.New("wiring: grant scope has an empty, oversized or ambiguous entry")
)

// GrantVerifier implements connection.GrantVerifier over stemgrant.VerifyStoredGrant
// (Q508 X4). A grant that does not verify is refused: wrong signer, wrong chain,
// bad or missing signature, edited grant, expired, unknown schema, bad encoding.
// The returned GrantRef is built ONLY from the verified record's own Grant fields.
type GrantVerifier struct {
	chainID  string
	ownerPub []byte
}

var _ connection.GrantVerifier = (*GrantVerifier)(nil)

// NewGrantVerifier pins the owner key and chain id. Both are required.
func NewGrantVerifier(chainID string, ownerPub []byte) (*GrantVerifier, error) {
	if chainID == "" {
		return nil, ErrNoChainID
	}
	if len(ownerPub) == 0 {
		return nil, ErrNoOwnerKey
	}
	return &GrantVerifier{chainID: chainID, ownerPub: append([]byte(nil), ownerPub...)}, nil
}

// VerifyGrant implements connection.GrantVerifier.
func (v *GrantVerifier) VerifyGrant(presented []byte, now time.Time) (connection.GrantRef, error) {
	if len(presented) == 0 || len(presented) > maxGrantBytes {
		return connection.GrantRef{}, ErrBadGrantEncoding
	}
	dec := json.NewDecoder(bytes.NewReader(presented))
	dec.DisallowUnknownFields()
	var rec stemgrant.Record
	if err := dec.Decode(&rec); err != nil {
		return connection.GrantRef{}, fmt.Errorf("%w: %v", ErrBadGrantEncoding, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return connection.GrantRef{}, fmt.Errorf("%w: trailing data", ErrBadGrantEncoding)
	}
	if err := stemgrant.VerifyStoredGrant(rec, v.ownerPub, v.chainID, now); err != nil {
		return connection.GrantRef{}, err
	}
	resources, actions, err := MapScope(rec.Grant)
	if err != nil {
		return connection.GrantRef{}, err
	}
	ref := connection.GrantRef{
		GrantID:       rec.Grant.GrantID,
		CortexID:      rec.Grant.CortexID,
		StemID:        rec.Grant.StemID,
		ExpiresAtUnix: rec.Grant.ExpiresAtUnix,
		Resources:     resources,
		Actions:       actions,
	}
	if rec.Grant.SpendingCapNRN != nil {
		capNRN := *rec.Grant.SpendingCapNRN
		ref.SpendingCapNRN = &capNRN
	}
	return ref, nil
}

// MapScope is the Q508 X2 mapping from a grant to the Proctor's exact lists:
//
//	grant field                  becomes                     list
//	Scopes.ResourcePointers[i]   the same string             Resources
//	Scopes.RecordTypes[i]        "record:" + the same string Resources
//	CapabilityIDs[i]             the same string             Actions
//
// Each list is de-duplicated and sorted, so the same grant always yields the same
// lists. An empty source list gives an empty list, which allows nothing. An empty
// or oversized entry, or a resource pointer that already starts with "record:"
// (it could not be told from a record-type qualifier), refuses the whole grant.
func MapScope(g stemgrant.Grant) (resources, actions []string, err error) {
	const maxEntry = 512
	set := map[string]struct{}{}
	for _, p := range g.Scopes.ResourcePointers {
		if p == "" || len(p) > maxEntry || strings.HasPrefix(p, RecordTypePrefix) {
			return nil, nil, ErrBadGrantScope
		}
		set[p] = struct{}{}
	}
	for _, t := range g.Scopes.RecordTypes {
		if t == "" || len(RecordTypePrefix)+len(t) > maxEntry {
			return nil, nil, ErrBadGrantScope
		}
		set[RecordTypePrefix+t] = struct{}{}
	}
	acts := map[string]struct{}{}
	for _, a := range g.CapabilityIDs {
		if a == "" || len(a) > maxEntry {
			return nil, nil, ErrBadGrantScope
		}
		acts[a] = struct{}{}
	}
	return sortedKeys(set), sortedKeys(acts), nil
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
