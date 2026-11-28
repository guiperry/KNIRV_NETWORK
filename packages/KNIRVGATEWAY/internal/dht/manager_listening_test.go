package dht

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/multiformats/go-multiaddr"
)

func mustListeningAddr(t *testing.T, value string) multiaddr.Multiaddr {
	t.Helper()
	addr, err := multiaddr.NewMultiaddr(value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return addr
}

func captureListeningLog(t *testing.T, addrs []multiaddr.Multiaddr) string {
	t.Helper()
	previous := log.Writer()
	previousFlags := log.Flags()
	var output bytes.Buffer
	log.SetOutput(&output)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(previous)
		log.SetFlags(previousFlags)
	}()
	logListeningAddresses(addrs, "server", "chain-1", "peer-1")
	return output.String()
}

func TestListeningLogKeepsRoutableAndCountsHidden(t *testing.T) {
	addrs := []multiaddr.Multiaddr{
		mustListeningAddr(t, "/ip4/1.1.1.1/tcp/4001"),
		mustListeningAddr(t, "/ip4/172.17.0.2/tcp/4001"),
		mustListeningAddr(t, "/ip4/127.0.0.1/tcp/4001"),
		mustListeningAddr(t, "/ip4/169.254.1.1/tcp/4001"),
		mustListeningAddr(t, "/ip6/fd12::1/tcp/4001"),
		mustListeningAddr(t, "/ip6/fe80::1/tcp/4001"),
	}

	output := captureListeningLog(t, addrs)
	if !strings.Contains(output, "[server][chain-1] Listening on: /ip4/1.1.1.1/tcp/4001/p2p/peer-1") {
		t.Errorf("routable address missing from log: %q", output)
	}
	for _, hidden := range []string{"172.17.0.2", "127.0.0.1", "169.254.1.1", "fd12::1", "fe80::1"} {
		if strings.Contains(output, hidden) {
			t.Errorf("non-routable address %s was logged: %q", hidden, output)
		}
	}
	if !strings.Contains(output, "[server][chain-1] Listening summary: 5 non-routable addresses hidden") {
		t.Errorf("hidden count missing or wrong: %q", output)
	}
}

func TestListeningLogOmitsSummaryWhenAllRoutable(t *testing.T) {
	addrs := []multiaddr.Multiaddr{
		mustListeningAddr(t, "/ip4/1.1.1.1/tcp/4001"),
		mustListeningAddr(t, "/ip6/2606:4700:4700::1111/tcp/4001"),
	}

	output := captureListeningLog(t, addrs)
	if got := strings.Count(output, "Listening on:"); got != 2 {
		t.Errorf("got %d listening lines; want 2: %q", got, output)
	}
	if strings.Contains(output, "Listening summary:") {
		t.Errorf("unexpected hidden-address summary: %q", output)
	}
}

func TestListeningLogSummarizesAllHiddenAddresses(t *testing.T) {
	addrs := []multiaddr.Multiaddr{
		mustListeningAddr(t, "/ip4/10.0.0.5/tcp/4001"),
		mustListeningAddr(t, "/ip6/fd00::1234/tcp/4001"),
		mustListeningAddr(t, "/ip4/0.0.0.0/tcp/4001"),
	}

	output := captureListeningLog(t, addrs)
	if strings.Contains(output, "Listening on:") {
		t.Errorf("non-routable address was logged: %q", output)
	}
	if !strings.Contains(output, "[server][chain-1] Listening summary: 3 non-routable addresses hidden") {
		t.Errorf("hidden count missing or wrong: %q", output)
	}
}

func TestIsRoutableListenAddressRejectsLinkLocal(t *testing.T) {
	for _, value := range []string{
		"/ip4/169.254.1.1/tcp/4001",
		"/ip6/fe80::1/tcp/4001",
	} {
		if isRoutableListenAddress(mustListeningAddr(t, value)) {
			t.Errorf("link-local address %s classified as routable", value)
		}
	}
}

func TestListeningLogHidesNonRoutableAddresses(t *testing.T) {
	addrs := []multiaddr.Multiaddr{
		mustListeningAddr(t, "/ip4/169.254.1.1/tcp/4001"),
		mustListeningAddr(t, "/ip6/fe80::1/tcp/4001"),
		mustListeningAddr(t, "/ip4/127.0.0.1/tcp/4001"),
		mustListeningAddr(t, "/ip4/0.0.0.0/tcp/4001"),
	}

	output := captureListeningLog(t, addrs)
	if strings.Contains(output, "Listening on:") {
		t.Errorf("non-routable address was logged: %q", output)
	}
	if !strings.Contains(output, "[server][chain-1] Listening summary: 4 non-routable addresses hidden") {
		t.Errorf("hidden count or label missing or wrong: %q", output)
	}
}
