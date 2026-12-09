package dht

// M5 DHT lifecycle (round-3 unit 8, scratch). A directory record is short-lived: the
// owner re-signs it with the next sequence before it expires and publishes it again.
// When the gateway that served the record dies, the owner republishes through another
// gateway with a new gateway list. Nothing here signs on the owner's behalf without
// the owner's key, and nothing reads or writes any state outside the Directory.
//
// Library only: no caller exists yet and server.go is not touched.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

var (
	ErrRenewTTL     = errors.New("directory record renewal needs a ttl of at least one second")
	ErrSeqExhausted = errors.New("directory record sequence cannot be advanced")
)

// NeedsRenewal reports whether rec expires within margin of now. An expired record
// needs renewal too. It uses the same second-granular comparison as
// VerifyDirectoryRecord, so with a zero margin it is true exactly when the record
// would be rejected as expired.
func NeedsRenewal(rec DirectoryRecord, now time.Time, margin time.Duration) bool {
	return now.Add(margin).Unix() >= rec.ExpiresAt
}

// RenewDirectoryRecord re-signs prev with the next sequence and the expiry now+ttl.
// An empty gateways list keeps prev's gateways; a non-empty list replaces them. The
// key must be the owner key of prev's resource ID, so a renewal that could never
// verify is refused here and not at Publish.
func RenewDirectoryRecord(privateKey []byte, chainID string, prev DirectoryRecord, gateways []string, now time.Time, ttl time.Duration) (DirectoryRecord, error) {
	if ttl < time.Second {
		return DirectoryRecord{}, ErrRenewTTL
	}
	if prev.Seq == math.MaxUint64 {
		return DirectoryRecord{}, ErrSeqExhausted
	}
	signer, err := knirvsigning.NewLocalSigner(privateKey)
	if err != nil {
		return DirectoryRecord{}, err
	}
	if err := checkSelfCertified(prev.ResourceID, signer.Address()); err != nil {
		return DirectoryRecord{}, err
	}
	if len(gateways) == 0 {
		gateways = prev.Gateways
	}
	return SignDirectoryRecord(privateKey, chainID, prev.ResourceID, gateways, prev.Seq+1, now.Add(ttl), prev.Terms)
}

// Republish renews prev with the owner key and publishes the result on this node. It
// works on a node that has never held the record, which is the case after the first
// gateway died and the owner reconnected through another one. A node that already
// holds prev's next sequence or a later one returns ErrRecordStaleSeq and keeps what
// it has.
func (d *Directory) Republish(ctx context.Context, privateKey []byte, prev DirectoryRecord, gateways []string, now time.Time, ttl time.Duration) (DirectoryRecord, error) {
	next, err := RenewDirectoryRecord(privateKey, d.chainID, prev, gateways, now, ttl)
	if err != nil {
		return DirectoryRecord{}, err
	}
	if err := d.Publish(ctx, next, now); err != nil {
		return DirectoryRecord{}, err
	}
	return next, nil
}

// Expiring returns a copy of every held record that needs renewal at now with the
// given margin, sorted by resource ID.
func (d *Directory) Expiring(now time.Time, margin time.Duration) []DirectoryRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []DirectoryRecord
	for _, rec := range d.records {
		if !NeedsRenewal(rec, now, margin) {
			continue
		}
		rec.Gateways = append([]string(nil), rec.Gateways...)
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ResourceID < out[j].ResourceID })
	return out
}

// RenewDue renews and publishes every held record that is owned by privateKey and
// needs renewal at now with the given margin. Records of other owners are left
// alone: only their owner can re-sign them. It returns the renewed records in
// resource ID order. A failure does not stop the others: every failure is joined into
// the returned error, and the records that failed to announce are announced again.
func (d *Directory) RenewDue(ctx context.Context, privateKey []byte, now time.Time, margin, ttl time.Duration) ([]DirectoryRecord, error) {
	signer, err := knirvsigning.NewLocalSigner(privateKey)
	if err != nil {
		return nil, err
	}
	owner := signer.Address()
	var renewed []DirectoryRecord
	var errs []error
	for _, rec := range d.Expiring(now, margin) {
		if checkSelfCertified(rec.ResourceID, owner) != nil {
			continue
		}
		next, err := d.Republish(ctx, privateKey, rec, nil, now, ttl)
		if err != nil {
			errs = append(errs, fmt.Errorf("renew %s: %w", rec.ResourceID, err))
			continue
		}
		renewed = append(renewed, next)
	}
	// A failed announce leaves its record stored at the new sequence but not provided.
	// Announce every live held record again now, so that record is reachable without
	// waiting for a later Reannounce.
	if len(errs) > 0 {
		if _, err := d.Reannounce(ctx, now); err != nil {
			errs = append(errs, fmt.Errorf("recover announce: %w", err))
		}
	}
	return renewed, errors.Join(errs...)
}

// Reannounce provides again every held record that has not expired at now, so the
// provider entries for live records do not age out of the DHT. Expired records are
// skipped: they are no longer announced. It returns how many records were announced
// and the joined errors of those that were not. Calling it twice changes nothing in
// the store.
func (d *Directory) Reannounce(ctx context.Context, now time.Time) (int, error) {
	d.mu.Lock()
	ids := make([]string, 0, len(d.records))
	for id, rec := range d.records {
		if now.Unix() < rec.ExpiresAt {
			ids = append(ids, id)
		}
	}
	d.mu.Unlock()
	sort.Strings(ids)

	var errs []error
	announced := 0
	for _, id := range ids {
		if err := d.announceID(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("reannounce %s: %w", id, err))
			continue
		}
		announced++
	}
	return announced, errors.Join(errs...)
}
