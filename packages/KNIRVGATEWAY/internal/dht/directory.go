package dht

// M5 DHT directory, self-certifying resource IDs (DIRECT_DHT_selfcert, scratch r2).
// A resource ID has the form "<owner-address>/<name>", where owner-address is the
// KNIRVSDK bech32 address of the owner's signing key. A record is accepted only if
// its signer, derived from the signature's public key, is the owner address in the
// resource ID. The owner is therefore fixed by the ID itself: there is no
// trust-on-first-use pin, and no network data writes any owner state.
//
// Discovery uses the existing provider path (Provide / FindProviders on the service
// CID, as AnnounceService does). The provider record only says who serves the
// resource, so the signed record is fetched from a provider over a stream. Both ends
// of that stream read with a size cap and a deadline.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

const (
	DirectoryProtocolID = protocol.ID("/knirv/dht-directory/1.0.0")
	DirectoryDomain     = "knirv.gateway"
	DirectoryPurpose    = "dht-directory"
	maxResourceIDLen    = 256
	// maxDirectoryRecordBytes caps one JSON record line read from a remote peer.
	maxDirectoryRecordBytes = 64 << 10
	// directoryStreamTimeout bounds the whole life of one directory stream, so a
	// peer that trickles bytes cannot hold it open.
	directoryStreamTimeout = 10 * time.Second
	// directoryLookupTimeout bounds one whole Lookup across every provider, so a set
	// of providers that never answer cannot add up to one stream timeout per provider.
	directoryLookupTimeout = 30 * time.Second
)

var (
	ErrNoDirectoryRecord   = errors.New("no valid directory record found")
	ErrRecordExpired       = errors.New("directory record expired")
	ErrRecordSignature     = errors.New("directory record signature invalid")
	ErrRecordStaleSeq      = errors.New("directory record sequence is not newer")
	ErrIDNotSelfCertifying = errors.New("directory record signer does not match the owner address in its resource id")
	ErrLineTooLong         = errors.New("directory stream line exceeds its size limit")
	ErrRecordTerms         = errors.New("directory record terms invalid: payout address is required and at most 128 bytes")
)

// maxPayoutAddressLen caps the payout address carried in a signed record.
const maxPayoutAddressLen = 128

// DirectoryTerms are the owner's offer terms. They are signed with the record, so a
// gateway cannot change them. PriceUSDMicro is the price in integer USD micro-units
// (1 USD = 1000000); zero means "no price". PayoutAddress is where the owner is paid
// and is required.
type DirectoryTerms struct {
	PriceUSDMicro uint64 `json:"price_usd_micro"`
	PayoutAddress string `json:"payout_address"`
}

// DirectoryRecord is the signed directory entry. The signer address is taken from
// the signature's public key and must equal the owner address in ResourceID.
type DirectoryRecord struct {
	ResourceID string                     `json:"resource_id"`
	Gateways   []string                   `json:"gateways"`
	Seq        uint64                     `json:"seq"`
	ExpiresAt  int64                      `json:"expires_at_unix"`
	Terms      DirectoryTerms             `json:"terms"`
	Signature  knirvsigning.SignedMessage `json:"signature"`
}

// recordPayload is the exact byte string the owner signs. Changing any field
// changes the payload and breaks the signature.
type recordPayload struct {
	ResourceID string         `json:"resource_id"`
	Gateways   []string       `json:"gateways"`
	Seq        uint64         `json:"seq"`
	ExpiresAt  int64          `json:"expires_at_unix"`
	Terms      DirectoryTerms `json:"terms"`
}

func payloadOf(r DirectoryRecord) ([]byte, error) {
	return json.Marshal(recordPayload{ResourceID: r.ResourceID, Gateways: r.Gateways, Seq: r.Seq, ExpiresAt: r.ExpiresAt, Terms: r.Terms})
}

// validateTerms requires a payout address of 1..maxPayoutAddressLen bytes. A zero
// price is accepted and means "no price".
func validateTerms(t DirectoryTerms) error {
	if strings.TrimSpace(t.PayoutAddress) == "" || len(t.PayoutAddress) > maxPayoutAddressLen {
		return ErrRecordTerms
	}
	return nil
}

// readBoundedLine reads one newline-terminated line of at most limit bytes, counting
// the newline. A longer line returns ErrLineTooLong. A stream that ends before a
// newline is accepted when its content fits the limit.
func readBoundedLine(r io.Reader, limit int) ([]byte, error) {
	line, err := bufio.NewReader(io.LimitReader(r, int64(limit)+1)).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(line) > limit {
		return nil, ErrLineTooLong
	}
	return line, nil
}

// ResourceIDFor returns the self-certifying resource ID "<owner-address>/<name>" for
// a 32-byte secp256k1 private key. The name must be non-empty and contain no "/".
func ResourceIDFor(privateKey []byte, name string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.Contains(name, "/") {
		return "", errors.New("resource name must be non-empty and contain no '/'")
	}
	signer, err := knirvsigning.NewLocalSigner(privateKey)
	if err != nil {
		return "", err
	}
	id := signer.Address() + "/" + name
	if len(id) > maxResourceIDLen {
		return "", fmt.Errorf("resource id must be 1..%d bytes", maxResourceIDLen)
	}
	return id, nil
}

// SignDirectoryRecord builds and signs a record with a 32-byte secp256k1 private key.
// It does not check the ID; VerifyDirectoryRecord and Publish refuse any record whose
// signer is not the owner address in the ID.
func SignDirectoryRecord(privateKey []byte, chainID string, resourceID string, gateways []string, seq uint64, expiresAt time.Time, terms DirectoryTerms) (DirectoryRecord, error) {
	if strings.TrimSpace(resourceID) == "" || len(resourceID) > maxResourceIDLen {
		return DirectoryRecord{}, fmt.Errorf("resource id must be 1..%d bytes", maxResourceIDLen)
	}
	if len(gateways) == 0 {
		return DirectoryRecord{}, errors.New("at least one gateway is required")
	}
	if err := validateTerms(terms); err != nil {
		return DirectoryRecord{}, err
	}
	rec := DirectoryRecord{ResourceID: resourceID, Gateways: append([]string(nil), gateways...), Seq: seq, ExpiresAt: expiresAt.Unix(), Terms: terms}
	payload, err := payloadOf(rec)
	if err != nil {
		return DirectoryRecord{}, err
	}
	now := time.Now()
	signed, err := knirvsigning.SignMessage(privateKey, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        DirectoryDomain,
		Purpose:       DirectoryPurpose,
		ChainID:       chainID,
		Nonce:         fmt.Sprintf("dht-dir:%s:%d", resourceID, seq),
		IssuedAtUnix:  now.Unix(),
		ExpiresAtUnix: expiresAt.Unix(),
		Payload:       payload,
	})
	if err != nil {
		return DirectoryRecord{}, err
	}
	rec.Signature = signed
	return rec, nil
}

// signerAddress derives the signer address from the signature's public key. It does
// not trust Signature.Address alone, because that field sits outside the signed
// envelope: the two must agree.
func signerAddress(sig knirvsigning.SignedMessage) (string, error) {
	derived, err := knirvsigning.Address(sig.PublicKey, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrRecordSignature, err)
	}
	if derived != sig.Address {
		return "", fmt.Errorf("%w: address does not match public key", ErrRecordSignature)
	}
	return derived, nil
}

// checkSelfCertified requires the resource ID to be "<signer>/<name>".
func checkSelfCertified(resourceID, signer string) error {
	owner, name, ok := strings.Cut(resourceID, "/")
	if !ok || name == "" || owner != signer {
		return ErrIDNotSelfCertifying
	}
	return nil
}

// VerifyDirectoryRecord checks the validity window, the owner signature over the
// canonical payload, and that the signer is the owner address in the resource ID. It
// returns the signer address on success. The window is checked on the record's own
// expiry field before the signature call, so expiry is a typed result and not a
// match on the SDK's error text. A record that is both expired and forged reports
// ErrRecordExpired; no caller takes a trust decision from which error it gets.
func VerifyDirectoryRecord(rec DirectoryRecord, chainID string, now time.Time) (string, error) {
	if now.Unix() >= rec.ExpiresAt {
		return "", ErrRecordExpired
	}
	payload, err := payloadOf(rec)
	if err != nil {
		return "", err
	}
	if err := knirvsigning.VerifyMessagePayload(rec.Signature, DirectoryDomain, DirectoryPurpose, chainID, payload, now); err != nil {
		return "", fmt.Errorf("%w: %v", ErrRecordSignature, err)
	}
	// Terms are checked after the signature, so a record signed before the terms fields
	// existed is refused as a bad signature, not as bad terms.
	if err := validateTerms(rec.Terms); err != nil {
		return "", err
	}
	signer, err := signerAddress(rec.Signature)
	if err != nil {
		return "", err
	}
	if err := checkSelfCertified(rec.ResourceID, signer); err != nil {
		return "", err
	}
	return signer, nil
}

// Directory is one node's view of the DHT directory. It holds the highest-sequence
// verified record it has seen per resource, serves it over DirectoryProtocolID, and
// announces the resource through the provider path.
type Directory struct {
	h       host.Host
	kad     *dht.IpfsDHT
	chainID string

	// lookupTimeout bounds one whole Lookup across every provider. A value of zero
	// falls back to directoryLookupTimeout.
	lookupTimeout time.Duration

	// announce provides a resource ID through the provider path. Nil means the DHT.
	// Tests set it to make one announce fail.
	announce func(ctx context.Context, resourceID string) error

	mu      sync.Mutex
	records map[string]DirectoryRecord
}

func NewDirectory(h host.Host, kad *dht.IpfsDHT, chainID string) *Directory {
	d := &Directory{h: h, kad: kad, chainID: chainID, lookupTimeout: directoryLookupTimeout, records: map[string]DirectoryRecord{}}
	h.SetStreamHandler(DirectoryProtocolID, d.serve)
	return d
}

// Publish stores a verified, self-certified record (keeping only the highest
// sequence) and announces the resource through the existing provider path.
func (d *Directory) Publish(ctx context.Context, rec DirectoryRecord, now time.Time) error {
	if _, err := VerifyDirectoryRecord(rec, d.chainID, now); err != nil {
		return err
	}
	d.mu.Lock()
	if cur, ok := d.records[rec.ResourceID]; ok && rec.Seq <= cur.Seq {
		d.mu.Unlock()
		return ErrRecordStaleSeq
	}
	d.records[rec.ResourceID] = rec
	d.mu.Unlock()

	return d.announceID(ctx, rec.ResourceID)
}

// announceID provides resourceID through the provider path, or through the announce
// hook when one is set.
func (d *Directory) announceID(ctx context.Context, resourceID string) error {
	if d.announce != nil {
		return d.announce(ctx, resourceID)
	}
	c, err := createCIDFromServiceID(resourceID)
	if err != nil {
		return err
	}
	return d.kad.Provide(ctx, c, true)
}

// Local returns the record this node holds for a resource.
func (d *Directory) Local(resourceID string) (DirectoryRecord, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, ok := d.records[resourceID]
	return r, ok
}

// serve answers one request line with the held record, or an empty line when it has
// none. A request line over the resource-id bound resets the stream and gets no answer.
func (d *Directory) serve(s network.Stream) {
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(directoryStreamTimeout))
	line, err := readBoundedLine(s, maxResourceIDLen+2)
	if err != nil {
		_ = s.Reset()
		return
	}
	id := strings.TrimSpace(string(line))
	rec, ok := d.Local(id)
	if !ok {
		_, _ = s.Write([]byte("\n"))
		return
	}
	b, err := json.Marshal(rec)
	if err != nil {
		_ = s.Reset()
		return
	}
	_, _ = s.Write(append(b, '\n'))
}

// Lookup finds the record for a resource. It gathers candidates from the local store
// and from every provider the DHT returns (skipping self). A candidate counts only if
// it verifies and is self-certified under the requested ID, so a record from any other
// signer is dropped before it can be chosen. The highest-sequence candidate wins.
// No owner state is written: a lookup never pins a signer.
func (d *Directory) Lookup(ctx context.Context, resourceID string, now time.Time) (DirectoryRecord, error) {
	timeout := d.lookupTimeout
	if timeout <= 0 {
		timeout = directoryLookupTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cands []DirectoryRecord
	consider := func(rec DirectoryRecord) {
		if rec.ResourceID != resourceID {
			return
		}
		if _, err := VerifyDirectoryRecord(rec, d.chainID, now); err != nil {
			return
		}
		cands = append(cands, rec)
	}
	if rec, ok := d.Local(resourceID); ok {
		consider(rec)
	}

	c, err := createCIDFromServiceID(resourceID)
	if err != nil {
		return DirectoryRecord{}, err
	}
	providers := d.kad.FindProvidersAsync(ctx, c, 20)
	// Each provider is fetched on its own goroutine, and this loop waits on ctx for every
	// result. A fetch that blocks in a libp2p call that does not honour ctx therefore
	// cannot hold Lookup past its overall bound: the select below returns at ctx.Done
	// while the fetch winds down in the background, bounded by its own stream deadline.
	// The results channel holds one slot per provider the DHT can return (count 20), so a
	// late fetch never blocks on send. Only this goroutine touches cands.
	type fetched struct {
		rec DirectoryRecord
		err error
	}
	results := make(chan fetched, 20)
	pending := 0
	providersOpen := true
collect:
	for {
		if !providersOpen && pending == 0 {
			break collect
		}
		select {
		case <-ctx.Done():
			break collect
		case p, ok := <-providers:
			if !ok {
				providersOpen = false
				providers = nil // a nil channel is never selected again
				continue
			}
			if p.ID == d.h.ID() || len(p.Addrs) == 0 {
				continue
			}
			pending++
			go func(p peer.AddrInfo) {
				rec, err := d.fetch(ctx, p.ID, p, resourceID)
				results <- fetched{rec: rec, err: err}
			}(p)
		case f := <-results:
			pending--
			if f.err == nil {
				consider(f.rec)
			}
		}
	}

	if len(cands) == 0 {
		return DirectoryRecord{}, ErrNoDirectoryRecord
	}
	best := cands[0]
	for _, cd := range cands[1:] {
		if cd.Seq > best.Seq {
			best = cd
		}
	}
	return best, nil
}

// fetch asks one provider for the record of resourceID. The provider's reply is read
// with a size cap and the stream has a deadline, so a hostile provider cannot grow the
// buffer without limit or hold the stream open.
func (d *Directory) fetch(ctx context.Context, id peer.ID, info peer.AddrInfo, resourceID string) (DirectoryRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, directoryStreamTimeout)
	defer cancel()
	if err := d.h.Connect(ctx, info); err != nil {
		return DirectoryRecord{}, err
	}
	s, err := d.h.NewStream(ctx, id, DirectoryProtocolID)
	if err != nil {
		return DirectoryRecord{}, err
	}
	defer s.Close()
	// Use the context deadline when it is earlier than the per-stream timeout, so the
	// Lookup's overall bound also bounds this stream's read.
	if dl, ok := ctx.Deadline(); ok {
		_ = s.SetDeadline(dl)
	} else {
		_ = s.SetDeadline(time.Now().Add(directoryStreamTimeout))
	}
	if _, err := s.Write([]byte(resourceID + "\n")); err != nil {
		return DirectoryRecord{}, err
	}
	line, err := readBoundedLine(s, maxDirectoryRecordBytes)
	if err != nil {
		return DirectoryRecord{}, err
	}
	var rec DirectoryRecord
	if len(strings.TrimSpace(string(line))) == 0 {
		return DirectoryRecord{}, ErrNoDirectoryRecord
	}
	if err := json.Unmarshal(line, &rec); err != nil {
		return DirectoryRecord{}, err
	}
	return rec, nil
}
