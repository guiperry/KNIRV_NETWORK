package tunnel

// M5-2a seam (T-218): the tunnel registry publishes and resolves resource records through
// the gateway's DHT directory, so a record published on one gateway can be found from
// another gateway, and again after a restart. The in-memory maps in RegistryManager are
// unchanged. Production wiring (passing the DHT manager's Directory to the registry in
// internal/server) waits for Q454; until then the directory is nil and both calls return
// ErrNoResourceDirectory.

import (
	"context"
	"errors"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/dht"
)

// ErrNoResourceDirectory is returned by PublishResource and LookupResource when no
// directory is attached to the registry.
var ErrNoResourceDirectory = errors.New("tunnel: no resource directory attached")

// ResourceDirectory publishes and resolves signed, self-certifying resource records by
// resource id. *dht.Directory implements it: Publish verifies the record and announces
// it through the DHT provider path, and Lookup fetches and verifies it from any provider.
type ResourceDirectory interface {
	Publish(ctx context.Context, rec dht.DirectoryRecord, now time.Time) error
	Lookup(ctx context.Context, resourceID string, now time.Time) (dht.DirectoryRecord, error)
}

var _ ResourceDirectory = (*dht.Directory)(nil)

// SetResourceDirectory attaches the directory the registry publishes to and resolves
// from. A nil directory (including a nil *dht.Directory) detaches it.
func (rm *RegistryManager) SetResourceDirectory(d ResourceDirectory) {
	if dd, ok := d.(*dht.Directory); ok && dd == nil {
		d = nil
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.directory = d
}

// resourceDirectory returns the attached directory and the registry clock's time.
func (rm *RegistryManager) resourceDirectory() (ResourceDirectory, time.Time) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	return rm.directory, rm.now()
}

// PublishResource publishes a signed record for a resource through the attached
// directory. The directory verifies the record (signature, expiry, self-certified id)
// and keeps only the highest sequence.
func (rm *RegistryManager) PublishResource(ctx context.Context, rec dht.DirectoryRecord) error {
	d, now := rm.resourceDirectory()
	if d == nil {
		return ErrNoResourceDirectory
	}
	return d.Publish(ctx, rec, now)
}

// LookupResource resolves the record for resourceID through the attached directory,
// from this gateway or any gateway that announced it. Only a record that verifies and is
// self-certified under resourceID is returned.
func (rm *RegistryManager) LookupResource(ctx context.Context, resourceID string) (dht.DirectoryRecord, error) {
	d, now := rm.resourceDirectory()
	if d == nil {
		return dht.DirectoryRecord{}, ErrNoResourceDirectory
	}
	return d.Lookup(ctx, resourceID, now)
}
