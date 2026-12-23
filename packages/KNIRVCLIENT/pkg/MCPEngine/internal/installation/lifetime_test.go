package installation

import (
	"context"
	"testing"
	"time"

	"mcp_engine/internal/registry"
)

// E9: install work follows the service lifetime, not the HTTP request, so it
// survives the response and stops only on shutdown.
func TestOperationCtxFollowsServiceLifetime(t *testing.T) {
	svc := NewMCPInstallationService(registry.NewMCPRegistryService())
	life, stop := context.WithCancel(context.Background())
	defer stop()
	svc.SetLifetime(life)

	op := svc.operationCtx()
	select {
	case <-op.Done():
		t.Fatal("operation context ended while the service is running")
	default:
	}

	stop()
	select {
	case <-op.Done():
	case <-time.After(time.Second):
		t.Fatal("operation context did not stop with the service")
	}
}
