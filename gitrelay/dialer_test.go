package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

type closeTrackingConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeTrackingConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func TestInterleaveAddrs(t *testing.T) {
	v6a := netip.MustParseAddr("2606:50c0:8000::154")
	v6b := netip.MustParseAddr("2606:50c0:8001::154")
	v6c := netip.MustParseAddr("2606:50c0:8002::154")
	v4a := netip.MustParseAddr("140.82.112.3")
	v4b := netip.MustParseAddr("140.82.113.4")

	cases := []struct {
		name string
		in   []netip.Addr
		want []netip.Addr
	}{
		{
			name: "single",
			in:   []netip.Addr{v6a},
			want: []netip.Addr{v6a},
		},
		{
			name: "ipv4_only",
			in:   []netip.Addr{v4a, v4b},
			want: []netip.Addr{v4a, v4b},
		},
		{
			name: "ipv6_only",
			in:   []netip.Addr{v6a, v6b},
			want: []netip.Addr{v6a, v6b},
		},
		{
			name: "ipv6_first_balanced",
			in:   []netip.Addr{v6a, v6b, v4a, v4b},
			want: []netip.Addr{v6a, v4a, v6b, v4b},
		},
		{
			name: "ipv4_first_unbalanced",
			in:   []netip.Addr{v4a, v4b, v6a},
			want: []netip.Addr{v4a, v6a, v4b},
		},
		{
			name: "ipv6_first_unbalanced",
			in:   []netip.Addr{v6a, v6b, v6c, v4a},
			want: []netip.Addr{v6a, v4a, v6b, v6c},
		},
		{
			name: "mixed_order_preserves_family_order",
			in:   []netip.Addr{v6a, v4a, v4b, v6b},
			want: []netip.Addr{v6a, v4a, v6b, v4b},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := interleaveAddrs(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("len=%d want=%d got=%v", len(got), len(tc.want), got)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("index %d: got=%v want=%v (all=%v)", i, got[i], tc.want[i], got)
				}
			}
		})
	}
}

func TestGuardedDialHappyEyeballsFailover(t *testing.T) {
	healthy, peer := net.Pipe()
	t.Cleanup(func() {
		healthy.Close()
		peer.Close()
	})

	var (
		mu         sync.Mutex
		dialed     []string
		v6Canceled atomic.Bool
	)

	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("2606:50c0:8000::154"),
			netip.MustParseAddr("140.82.112.3"),
		}, nil
	}, func(ctx context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()

		if addr == "[2606:50c0:8000::154]:443" {
			<-ctx.Done()
			v6Canceled.Store(true)
			return nil, ctx.Err()
		}
		if addr == "140.82.112.3:443" {
			return healthy, nil
		}
		return nil, errors.New("unexpected address: " + addr)
	}, false, false)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	start := time.Now()
	conn, err := dial(ctx, "tcp", "github.com:443")
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("expected IPv4 failover to succeed, got err=%v after %v", err, elapsed)
	}
	if conn != healthy {
		t.Fatalf("expected healthy IPv4 conn, got %v", conn)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("failover took %v, expected < 500ms", elapsed)
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("failover took %v, expected stagger delay around 300ms", elapsed)
	}
	if !v6Canceled.Load() {
		t.Fatal("stalled IPv6 dial context was not canceled before guardedDial returned")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 2 || dialed[0] != "[2606:50c0:8000::154]:443" || dialed[1] != "140.82.112.3:443" {
		t.Fatalf("unexpected dial sequence: %v", dialed)
	}
}

func TestGuardedDialFastErrorAdvancement(t *testing.T) {
	healthy, peer := net.Pipe()
	t.Cleanup(func() {
		healthy.Close()
		peer.Close()
	})

	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("2606:50c0:8000::154"),
			netip.MustParseAddr("140.82.112.3"),
		}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr == "[2606:50c0:8000::154]:443" {
			return nil, errors.New("connection refused")
		}
		return healthy, nil
	}, false, false)

	start := time.Now()
	conn, err := dial(context.Background(), "tcp", "github.com:443")
	elapsed := time.Since(start)

	if err != nil || conn != healthy {
		t.Fatalf("conn=%v err=%v", conn, err)
	}
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("fast-error advancement took %v, expected well under 300ms stagger", elapsed)
	}
}

func TestGuardedDialFamilyInterleavingOrder(t *testing.T) {
	healthy, peer := net.Pipe()
	t.Cleanup(func() {
		healthy.Close()
		peer.Close()
	})

	var (
		mu     sync.Mutex
		dialed []string
	)
	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("2606:50c0:8000::154"),
			netip.MustParseAddr("2606:50c0:8001::154"),
			netip.MustParseAddr("140.82.112.3"),
		}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		if addr == "140.82.112.3:443" {
			return healthy, nil
		}
		return nil, errors.New("connection refused")
	}, false, false)

	conn, err := dial(context.Background(), "tcp", "github.com:443")
	if err != nil || conn != healthy {
		t.Fatalf("conn=%v err=%v", conn, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 2 || dialed[0] != "[2606:50c0:8000::154]:443" || dialed[1] != "140.82.112.3:443" {
		t.Fatalf("expected interleaved dial order [v6a, v4a], got %v", dialed)
	}
}

func TestGuardedDialConcurrentWinnersCloseLoser(t *testing.T) {
	raw1, peer1 := net.Pipe()
	raw2, peer2 := net.Pipe()
	t.Cleanup(func() {
		raw1.Close()
		peer1.Close()
		raw2.Close()
		peer2.Close()
	})
	c1 := &closeTrackingConn{Conn: raw1}
	c2 := &closeTrackingConn{Conn: raw2}

	secondStarted := make(chan struct{})
	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("2606:50c0:8000::154"),
			netip.MustParseAddr("140.82.112.3"),
		}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr == "[2606:50c0:8000::154]:443" {
			// Wait until the staggered second dial starts, then both succeed concurrently.
			<-secondStarted
			return c1, nil
		}
		close(secondStarted)
		return c2, nil
	}, false, false)

	conn, err := dial(context.Background(), "tcp", "github.com:443")
	if err != nil {
		t.Fatalf("unexpected err=%v", err)
	}
	if conn != c1 && conn != c2 {
		t.Fatalf("unexpected returned conn=%v", conn)
	}
	winner, loser := c1, c2
	if conn == c2 {
		winner, loser = c2, c1
	}
	if winner.closed.Load() {
		t.Fatal("winning connection was unexpectedly closed")
	}
	if !loser.closed.Load() {
		t.Fatal("losing concurrent connection was not closed before guardedDial returned")
	}
}

func TestGuardedDialAllFailAndTimeout(t *testing.T) {
	t.Run("all_fail", func(t *testing.T) {
		errRefused := errors.New("connection refused")
		dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("2606:50c0:8000::154"),
				netip.MustParseAddr("140.82.112.3"),
			}, nil
		}, func(context.Context, string, string) (net.Conn, error) {
			return nil, errRefused
		}, false, false)

		conn, err := dial(context.Background(), "tcp", "github.com:443")
		if conn != nil {
			conn.Close()
			t.Fatal("expected nil conn")
		}
		if !errors.Is(err, errRefused) || !strings.HasPrefix(err.Error(), "connect upstream: ") {
			t.Fatalf("unexpected err=%v", err)
		}
	})

	t.Run("context_deadline", func(t *testing.T) {
		dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("2606:50c0:8000::154"),
				netip.MustParseAddr("140.82.112.3"),
			}, nil
		}, func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, false, false)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		conn, err := dial(ctx, "tcp", "github.com:443")
		if conn != nil {
			conn.Close()
			t.Fatal("expected nil conn")
		}
		if !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "connect upstream: ") {
			t.Fatalf("unexpected err=%v", err)
		}
	})
}

func BenchmarkGuardedDialFailover(b *testing.B) {
	ips := []netip.Addr{
		netip.MustParseAddr("2606:50c0:8000::154"),
		netip.MustParseAddr("140.82.112.3"),
	}
	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return ips, nil
	}, func(ctx context.Context, _, addr string) (net.Conn, error) {
		if addr == "[2606:50c0:8000::154]:443" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}, false, false)

	b.ResetTimer()
	for b.Loop() {
		conn, err := dial(context.Background(), "tcp", "github.com:443")
		if err != nil {
			b.Fatalf("dial failed: %v", err)
		}
		_ = conn.Close()
	}
}
