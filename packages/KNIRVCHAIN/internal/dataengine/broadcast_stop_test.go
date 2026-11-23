package dataengine

import (
	"context"
	"net"
	"runtime"
	"testing"
	"time"
)

// The alert and metrics loops send on s.broadcast. If the broadcast loop stops
// draining while those loops are mid-send, the sends must still return once the
// server context is cancelled. Otherwise the sender goroutines block forever and
// Stop cannot reclaim them.
func TestAlertAndMetricsSendersExitWhenServerStops(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	baseline := runtime.NumGoroutine()

	de := &DataEngine{alertChan: make(chan Alert, 100), metricsChan: make(chan *MetricsSnapshot, 10)}
	s := NewWebSocketServer(WebSocketConfig{Port: port}, de)
	if err := s.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Holding the write lock blocks writeToClients, so the broadcast loop stops
	// draining s.broadcast and the buffer fills.
	s.clientsMutex.Lock()
	for i := 0; i < 102; i++ {
		de.alertChan <- Alert{}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !(len(s.broadcast) == cap(s.broadcast) && len(de.alertChan) == 0) {
		if time.Now().After(deadline) {
			s.clientsMutex.Unlock()
			t.Fatalf("broadcast buffer did not fill: len=%d cap=%d alerts=%d", len(s.broadcast), cap(s.broadcast), len(de.alertChan))
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The metrics sender now blocks on the full buffer too.
	de.metricsChan <- &MetricsSnapshot{}
	time.Sleep(50 * time.Millisecond)

	s.cancel()
	s.clientsMutex.Unlock()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	_ = s.server.Shutdown(shutdownCtx)

	deadline = time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines did not exit after stop: %d running, baseline %d",
				runtime.NumGoroutine(), baseline)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
