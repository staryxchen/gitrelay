package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"testing"
)

func TestPublicAddresses(t *testing.T) {
	for _, raw := range []string{
		"127.0.0.1", "::1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.100.100.200", "0.0.0.0", "224.1.1.1",
		"192.0.2.1", "198.18.0.1", "203.0.113.1", "240.0.0.1",
		"fc00::1", "fe80::1", "ff02::1", "2001:db8::1", "2002:7f00:1::",
		"64:ff9b::7f00:1", "::ffff:127.0.0.1", "2001::1", "3fff::1",
	} {
		if publicIP(netip.MustParseAddr(raw)) {
			t.Errorf("allowed special address %s", raw)
		}
	}
	for _, raw := range []string{"140.82.112.3", "185.199.108.133", "2606:50c0:8000::154"} {
		if !publicIP(netip.MustParseAddr(raw)) {
			t.Errorf("rejected public address %s", raw)
		}
	}
}

func TestGuardedDialPinsDNS(t *testing.T) {
	called := 0
	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("140.82.112.3")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		called++
		if addr != "140.82.112.3:443" {
			t.Fatalf("dialed unresolved host: %s", addr)
		}
		return nil, errors.New("test connection")
	}, false, false)
	dial(context.Background(), "tcp", "github.com:443")
	if called != 1 {
		t.Fatal("dial not attempted")
	}
	for _, ips := range [][]netip.Addr{
		{}, {netip.MustParseAddr("127.0.0.1")},
		{netip.MustParseAddr("140.82.112.3"), netip.MustParseAddr("10.0.0.1")},
	} {
		dial = guardedDial(func(context.Context, string, string) ([]netip.Addr, error) { return ips, nil },
			func(context.Context, string, string) (net.Conn, error) { t.Fatal("unsafe dial"); return nil, nil }, false, false)
		if _, err := dial(context.Background(), "tcp", "github.com:443"); err == nil {
			t.Fatal("unsafe DNS accepted")
		}
	}
	for _, addr := range []string{
		"example.com:443",
		"raw.githubusercontent.com:443",
		"codeload.github.com:443",
		"release-assets.githubusercontent.com:443",
		"objects.githubusercontent.com:443",
		"github.com:80",
	} {
		if _, err := dial(context.Background(), "tcp", addr); err == nil {
			t.Fatalf("disallowed dial address %s accepted", addr)
		}
	}
	first, other := net.Pipe()
	t.Cleanup(func() {
		first.Close()
		other.Close()
	})
	var dialed []string
	dial = guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("140.82.112.3"), netip.MustParseAddr("140.82.113.4")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return first, nil
	}, false, false)
	conn, err := dial(context.Background(), "tcp", "github.com:443")
	if err != nil || conn != first || len(dialed) != 1 || dialed[0] != "140.82.112.3:443" {
		t.Fatalf("conn=%v err=%v dialed=%v", conn, err, dialed)
	}
	dial = guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return nil, errors.New("dns down")
	}, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("dialed after dns error")
		return nil, nil
	}, false, false)
	if _, err := dial(context.Background(), "tcp", "github.com:443"); err == nil || err.Error() != "dns down" {
		t.Fatalf("err=%v", err)
	}

	releaseDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("185.199.108.133")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "185.199.108.133:443" {
			t.Fatalf("dialed unexpected addr: %s", addr)
		}
		return first, nil
	}, true, false)
	for _, host := range []string{
		"github.com:443",
		"release-assets.githubusercontent.com:443",
		"objects.githubusercontent.com:443",
	} {
		conn, err := releaseDial(context.Background(), "tcp", host)
		if err != nil || conn != first {
			t.Fatalf("release dial %s: conn=%v err=%v", host, conn, err)
		}
	}
	for _, host := range []string{
		"codeload.github.com:443",
		"raw.githubusercontent.com:443",
		"api.github.com:443",
		"release-assets.githubusercontent.com:80",
	} {
		if _, err := releaseDial(context.Background(), "tcp", host); err == nil {
			t.Fatalf("disallowed release dial %s accepted", host)
		}
	}
	privateReleaseDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("unsafe private dial")
		return nil, nil
	}, true, false)
	if _, err := privateReleaseDial(context.Background(), "tcp", "release-assets.githubusercontent.com:443"); err == nil {
		t.Fatal("private IP for release-assets accepted")
	}

	archiveDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("140.82.121.10")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "140.82.121.10:443" {
			t.Fatalf("dialed unexpected addr: %s", addr)
		}
		return first, nil
	}, false, true)
	for _, host := range []string{"github.com:443", "codeload.github.com:443"} {
		conn, err := archiveDial(context.Background(), "tcp", host)
		if err != nil || conn != first {
			t.Fatalf("archive dial %s: conn=%v err=%v", host, conn, err)
		}
	}
	for _, host := range []string{"release-assets.githubusercontent.com:443", "codeload.github.com:80"} {
		if _, err := archiveDial(context.Background(), "tcp", host); err == nil {
			t.Fatalf("disallowed archive dial %s accepted", host)
		}
	}
}

func TestNewUpstreamClient(t *testing.T) {
	client := newUpstreamClient(4, false, false)
	if err := client.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect err=%v", err)
	}
	conn, err := client.Transport.(*http.Transport).DialContext(context.Background(), "tcp", "github.com:80")
	if conn != nil {
		conn.Close()
	}
	if err == nil || conn != nil {
		t.Fatalf("conn=%v err=%v", conn, err)
	}
}
