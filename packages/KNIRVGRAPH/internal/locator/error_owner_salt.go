package locator

// Per-owner dedup salt and node ID v2 (T-241 U2; DESIGN_T241_VISIBILITY §3,
// option S-A; owner OQ-29 = A: the owner is the Cortex ID).
//
// A private node's ID used to be sha256 over a fixed domain, the plaintext
// owner and the signature, so anyone who knew the owner and the failure text
// could compute it. v2 keys it with a per-owner secret salt:
//
//	id = hex(HMAC-SHA256(salt_owner, "knirv.error-node-id.owner.v2" || 0x00 || signature [|| 0x00 || binding]))
//
// The salt is 32 random bytes per owner, stored at
// graph:error_owner_salt:<hex(sha256(owner))> and never returned by any API.
// If it cannot be read or created, the private submission is refused
// (ErrOwnerSaltUnavailable): there is no fallback to the predictable v1 ID.
//
// Exposure (design §3.2, V t2f N4): the salts live in the same KV as the graph
// data. Anyone who can read that store, a replica or a backup can read them, so
// v2 protects against outsiders of the store, not against its operators. A lost
// salt splits dedup for that owner (new submissions get new IDs; existing nodes
// stay readable through the owner listing). Back the store up with its salts.
// The long-term answer is S-B (salt derived from the owner's Cortex key).

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage/storageerr"
)

const (
	// errorOwnerSaltKeyPrefix is where per-owner salts are written.
	errorOwnerSaltKeyPrefix = "graph:error_owner_salt:"
	// errorOwnerSaltBytes is the salt length.
	errorOwnerSaltBytes = 32
	// errorNodeOwnerIDDomainV2 versions the v2 private node ID.
	errorNodeOwnerIDDomainV2 = "knirv.error-node-id.owner.v2"
	// ErrorIDSchemeV2 marks a dedup record whose node ID is v2.
	ErrorIDSchemeV2 = "v2"
)

// ErrOwnerSaltUnavailable is returned when an owner's salt cannot be read or
// created. The private submission is refused; nothing is written.
var ErrOwnerSaltUnavailable = errors.New("owner dedup salt is unavailable; private error submission refused")

// ownerSaltRand is the salt entropy source. Tests replace it.
var ownerSaltRand io.Reader = rand.Reader

// ownerDigest is hex(sha256(owner)): the salt key suffix and the dedup record's
// owner_digest. The raw owner never appears in either.
func ownerDigest(owner string) string {
	sum := sha256.Sum256([]byte(owner))
	return hex.EncodeToString(sum[:])
}

// ownerSaltFor returns owner's salt, creating it on first use. It holds
// ownerSaltMutex only (never errorsMutex), so it is called before the
// submission takes errorsMutex and cannot invert the lock order. The KV has no
// compare-and-set; the mutex serializes get-or-create inside this process.
// Only storageerr.ErrNotFound means "no salt yet"; any other read failure, a
// stored value of the wrong length, a short random read or a failed write
// returns ErrOwnerSaltUnavailable and caches nothing.
func (nrv *LocatorSystem) ownerSaltFor(owner string) ([]byte, error) {
	if owner == "" {
		return nil, fmt.Errorf("%w: no owner", ErrOwnerSaltUnavailable)
	}
	digest := ownerDigest(owner)
	nrv.ownerSaltMutex.Lock()
	defer nrv.ownerSaltMutex.Unlock()
	if salt, ok := nrv.ownerSalts[digest]; ok {
		return salt, nil
	}
	key := []byte(errorOwnerSaltKeyPrefix + digest)
	if nrv.errorStore != nil {
		raw, err := nrv.errorStore.Get(key)
		switch {
		case errors.Is(err, storageerr.ErrNotFound):
			// No salt yet: create one below.
		case err != nil:
			return nil, fmt.Errorf("%w: read: %v", ErrOwnerSaltUnavailable, err)
		case len(raw) != errorOwnerSaltBytes:
			return nil, fmt.Errorf("%w: stored salt has %d bytes", ErrOwnerSaltUnavailable, len(raw))
		default:
			salt := append([]byte(nil), raw...)
			nrv.cacheOwnerSaltLocked(digest, salt)
			return salt, nil
		}
	}
	salt := make([]byte, errorOwnerSaltBytes)
	if _, err := io.ReadFull(ownerSaltRand, salt); err != nil {
		return nil, fmt.Errorf("%w: entropy: %v", ErrOwnerSaltUnavailable, err)
	}
	if nrv.errorStore != nil {
		if err := nrv.errorStore.Put(key, salt); err != nil {
			return nil, fmt.Errorf("%w: write: %v", ErrOwnerSaltUnavailable, err)
		}
	}
	nrv.cacheOwnerSaltLocked(digest, salt)
	return salt, nil
}

func (nrv *LocatorSystem) cacheOwnerSaltLocked(digest string, salt []byte) {
	if nrv.ownerSalts == nil {
		nrv.ownerSalts = map[string][]byte{}
	}
	nrv.ownerSalts[digest] = salt
}

// errorNodeIDForOwnerV2 derives a private node's v2 ID from the owner's salt
// and the signature, plus the content binding when one is set (the same
// binding rule as errorNodeIDForOwnerContent). The owner is not in the input:
// the salt is the only per-owner value. A signature is "sha256:<hex>" and
// holds no NUL, so the two input shapes cannot collide.
func errorNodeIDForOwnerV2(salt []byte, signature, binding string) string {
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(errorNodeOwnerIDDomainV2))
	mac.Write([]byte{0})
	mac.Write([]byte(signature))
	if binding != "" {
		mac.Write([]byte{0})
		mac.Write([]byte(binding))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// errorNodeIDForOwnerV1 is the transition ID (design §3.5): the predictable v1
// private ID, looked up only for the same owner and never created.
func errorNodeIDForOwnerV1(owner, signature, binding string) string {
	if binding != "" {
		return errorNodeIDForOwnerContent(owner, signature, binding)
	}
	return errorNodeIDForOwner(owner, signature)
}
