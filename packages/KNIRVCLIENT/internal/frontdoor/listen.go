package frontdoor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Serve listens on bind (host:port) and serves fd until ctx is done.
// The bind host must be a loopback IP literal (127.0.0.1 or ::1). Names such
// as "localhost", unspecified addresses such as 0.0.0.0 or ":port", and any
// routable address are refused, so a front door never listens beyond the
// machine. It returns nil after a clean shutdown on ctx cancellation.
func Serve(ctx context.Context, bind string, fd *FrontDoor) error {
	if fd == nil {
		return errors.New("frontdoor: nil front door")
	}
	host, _, err := net.SplitHostPort(bind)
	if err != nil {
		return fmt.Errorf("frontdoor: bind %q: %w", bind, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("frontdoor: bind %q must be a loopback IP literal", bind)
	}
	ln, err := net.Listen("tcp", bind)
	if err != nil {
		return fmt.Errorf("frontdoor: listen %s: %w", bind, err)
	}
	srv := &http.Server{
		Handler:           fd,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		<-errc
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
