package lifecycle

import (
	"context"
	"testing"
	"time"

	"mcp_engine/internal/installation"
	"mcp_engine/internal/registry"
)

// E9: server start follows the service lifetime, not the HTTP request.
func TestOperationCtxFollowsServiceLifetime(t *testing.T) {
	reg := registry.NewMCPRegistryService()
	svc := NewMCPLifecycleService(reg, installation.NewMCPInstallationService(reg))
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
