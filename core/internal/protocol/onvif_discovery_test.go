package protocol

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"
)

func TestDiscoverAtChecksXAddrAgainstUDPPeer(t *testing.T) {
	camera, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer camera.Close()
	if err := camera.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}

	const hostname = "http://localhost:8080/onvif/device_service"
	const literal = "https://127.0.0.1/onvif/device_service"
	const response = `<d:ProbeMatches xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery">
		<d:ProbeMatch><d:XAddrs>` + hostname + " " + literal + `
			http://192.0.2.8/onvif/device_service
			http://localhost/onvif?query=1
			http://localhost/onvif#fragment
		</d:XAddrs></d:ProbeMatch>
	</d:ProbeMatches>`
	replied := make(chan error, 1)
	go func() {
		_, peer, err := camera.ReadFromUDP(make([]byte, 2048))
		if err == nil {
			_, err = camera.WriteToUDP([]byte(response), peer)
		}
		replied <- err
	}()

	addresses, err := DiscoverAt(t.Context(), camera.LocalAddr().String(), 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-replied; err != nil {
		t.Fatal(err)
	}
	slices.Sort(addresses)
	if !slices.Equal(addresses, []string{hostname, literal}) {
		t.Fatalf("wrong discovery addresses: %v", addresses)
	}
}

func TestDiscoveryHostRequiresMatchingPeerEvenWhenCached(t *testing.T) {
	cache := make(map[string][]net.IP)
	if !discoveryHostMatches(t.Context(), "localhost", net.IPv4(127, 0, 0, 1), cache) {
		t.Fatal("matching hostname rejected")
	}
	if discoveryHostMatches(t.Context(), "LOCALHOST", net.IPv4(192, 0, 2, 8), cache) {
		t.Fatal("hostname accepted for a different UDP peer")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if discoveryHostMatches(canceled, "localhost", net.IPv4(127, 0, 0, 1), make(map[string][]net.IP)) {
		t.Fatal("new hostname lookup attempted after cancellation")
	}
}
