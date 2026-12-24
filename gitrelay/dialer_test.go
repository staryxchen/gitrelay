package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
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
	}, false, false, false)
	dial(t.Context(), "tcp", "github.com:443")
	if called != 1 {
		t.Fatal("dial not attempted")
	}
	for _, ips := range [][]netip.Addr{
		{}, {netip.MustParseAddr("127.0.0.1")},
		{netip.MustParseAddr("140.82.112.3"), netip.MustParseAddr("10.0.0.1")},
	} {
		dial = guardedDial(func(context.Context, string, string) ([]netip.Addr, error) { return ips, nil },
			func(context.Context, string, string) (net.Conn, error) { t.Fatal("unsafe dial"); return nil, nil }, false, false, false)
		if _, err := dial(t.Context(), "tcp", "github.com:443"); err == nil {
			t.Fatal("unsafe DNS accepted")
		}
	}
	for _, addr := range []string{
		"example.com:443",
		"raw.githubusercontent.com:443",
		"codeload.github.com:443",
		"release-assets.githubusercontent.com:443",
		"objects.githubusercontent.com:443",
		"github-cloud.s3.amazonaws.com:443",
		"media.githubusercontent.com:443",
		"github.com:80",
	} {
		if _, err := dial(t.Context(), "tcp", addr); err == nil {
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
	}, false, false, false)
	conn, err := dial(t.Context(), "tcp", "github.com:443")
	if err != nil || conn != first || len(dialed) != 1 || dialed[0] != "140.82.112.3:443" {
		t.Fatalf("conn=%v err=%v dialed=%v", conn, err, dialed)
	}
	dial = guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return nil, errors.New("dns down")
	}, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("dialed after dns error")
		return nil, nil
	}, false, false, false)
	if _, err := dial(t.Context(), "tcp", "github.com:443"); err == nil || err.Error() != "dns down" {
		t.Fatalf("err=%v", err)
	}

	releaseDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("185.199.108.133")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "185.199.108.133:443" {
			t.Fatalf("dialed unexpected addr: %s", addr)
		}
		return first, nil
	}, true, false, false)
	for _, host := range []string{
		"github.com:443",
		"release-assets.githubusercontent.com:443",
		"objects.githubusercontent.com:443",
	} {
		conn, err := releaseDial(t.Context(), "tcp", host)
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
		if _, err := releaseDial(t.Context(), "tcp", host); err == nil {
			t.Fatalf("disallowed release dial %s accepted", host)
		}
	}
	privateReleaseDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("unsafe private dial")
		return nil, nil
	}, true, false, false)
	if _, err := privateReleaseDial(t.Context(), "tcp", "release-assets.githubusercontent.com:443"); err == nil {
		t.Fatal("private IP for release-assets accepted")
	}

	archiveDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("140.82.121.10")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "140.82.121.10:443" {
			t.Fatalf("dialed unexpected addr: %s", addr)
		}
		return first, nil
	}, false, true, false)
	for _, host := range []string{"github.com:443", "codeload.github.com:443"} {
		conn, err := archiveDial(t.Context(), "tcp", host)
		if err != nil || conn != first {
			t.Fatalf("archive dial %s: conn=%v err=%v", host, conn, err)
		}
	}
	for _, host := range []string{"release-assets.githubusercontent.com:443", "codeload.github.com:80"} {
		if _, err := archiveDial(t.Context(), "tcp", host); err == nil {
			t.Fatalf("disallowed archive dial %s accepted", host)
		}
	}

	lfsDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("185.199.108.133")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "185.199.108.133:443" {
			t.Fatalf("dialed unexpected addr: %s", addr)
		}
		return first, nil
	}, false, false, true)
	for _, host := range []string{
		"github.com:443",
		"objects.githubusercontent.com:443",
		"github-cloud.s3.amazonaws.com:443",
		"media.githubusercontent.com:443",
	} {
		conn, err := lfsDial(t.Context(), "tcp", host)
		if err != nil || conn != first {
			t.Fatalf("lfs dial %s: conn=%v err=%v", host, conn, err)
		}
	}
	for _, host := range []string{
		"release-assets.githubusercontent.com:443",
		"codeload.github.com:443",
		"raw.githubusercontent.com:443",
		"api.github.com:443",
		"objects.githubusercontent.com:80",
		"github-cloud.s3.amazonaws.com:80",
		"media.githubusercontent.com:80",
	} {
		if _, err := lfsDial(t.Context(), "tcp", host); err == nil {
			t.Fatalf("disallowed lfs dial %s accepted", host)
		}
	}
	privateLFSDial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("unsafe private lfs dial")
		return nil, nil
	}, false, false, true)
	if _, err := privateLFSDial(t.Context(), "tcp", "github-cloud.s3.amazonaws.com:443"); err == nil {
		t.Fatal("private IP for github-cloud.s3.amazonaws.com accepted")
	}
}

func TestNewUpstreamClient(t *testing.T) {
	client := newUpstreamClient(4, false, false, false)
	if err := client.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect err=%v", err)
	}
	conn, err := client.Transport.(*http.Transport).DialContext(t.Context(), "tcp", "github.com:80")
	if conn != nil {
		conn.Close()
	}
	if err == nil || conn != nil {
		t.Fatalf("conn=%v err=%v", conn, err)
	}
}

func TestInterleaveIPs(t *testing.T) {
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
		{"single", []netip.Addr{v4a}, []netip.Addr{v4a}},
		{"two_mixed", []netip.Addr{v6a, v4a}, []netip.Addr{v6a, v4a}},
		{"same_family", []netip.Addr{v4a, v4b, v4a}, []netip.Addr{v4a, v4b, v4a}},
		{"v6_first_even", []netip.Addr{v6a, v6b, v4a, v4b}, []netip.Addr{v6a, v4a, v6b, v4b}},
		{"v4_first_even", []netip.Addr{v4a, v4b, v6a, v6b}, []netip.Addr{v4a, v6a, v4b, v6b}},
		{"v6_first_uneven", []netip.Addr{v6a, v6b, v6c, v4a}, []netip.Addr{v6a, v4a, v6b, v6c}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.in)
			got := interleaveIPs(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("interleaveIPs(%v) = %v, want %v", tc.in, got, tc.want)
			}
			if !slices.Equal(tc.in, orig) {
				t.Fatalf("interleaveIPs mutated input slice: got %v, want %v", tc.in, orig)
			}
		})
	}
}

func TestDialAttemptDeadline(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		rem       time.Duration
		remaining int
		wantShare time.Duration
	}{
		{"15s_two_ips", 15 * time.Second, 2, 7500 * time.Millisecond},
		{"15s_four_ips", 15 * time.Second, 4, 3750 * time.Millisecond},
		{"15s_ten_ips_floor", 15 * time.Second, 10, 2 * time.Second},
		{"last_ip_gets_all", 5 * time.Second, 1, 5 * time.Second},
		{"short_budget_splits_evenly", 200 * time.Millisecond, 2, 100 * time.Millisecond},
		{"expired_returns_deadline", -10 * time.Millisecond, 2, -10 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deadline := now.Add(tc.rem)
			got := dialAttemptDeadline(now, deadline, tc.remaining)
			want := now.Add(tc.wantShare)
			if !got.Equal(want) {
				t.Fatalf("dialAttemptDeadline(rem=%v, n=%d) = %v, want %v", tc.rem, tc.remaining, got.Sub(now), tc.wantShare)
			}
		})
	}
}

func TestGuardedDialStalledIPFailover(t *testing.T) {
	first, other := net.Pipe()
	t.Cleanup(func() {
		first.Close()
		other.Close()
	})

	v6 := netip.MustParseAddr("2606:50c0:8000::154")
	v4 := netip.MustParseAddr("140.82.112.3")
	var dialed []string
	var attemptCtxs []context.Context

	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{v6, v4}, nil
	}, func(ctx context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		attemptCtxs = append(attemptCtxs, ctx)
		if addr == "["+v6.String()+"]:443" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if ctx.Err() != nil {
			t.Fatalf("second IP received expired context: %v", ctx.Err())
		}
		return first, nil
	}, false, false, false)

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	conn, err := dial(ctx, "tcp", "github.com:443")
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("expected failover to healthy IPv4, got err=%v (elapsed=%v)", err, elapsed)
	}
	if conn != first {
		t.Fatalf("got unexpected conn %v", conn)
	}
	wantDialed := []string{"[" + v6.String() + "]:443", v4.String() + ":443"}
	if !slices.Equal(dialed, wantDialed) {
		t.Fatalf("dialed=%v, want %v", dialed, wantDialed)
	}
	if ctx.Err() != nil {
		t.Fatalf("parent context unexpectedly expired: %v (elapsed=%v)", ctx.Err(), elapsed)
	}
	for i, actx := range attemptCtxs {
		if actx.Err() == nil {
			t.Fatalf("attempt %d context was not canceled after dial returned", i)
		}
	}
}

func TestGuardedDialInterleavesFamiliesOnFailover(t *testing.T) {
	first, other := net.Pipe()
	t.Cleanup(func() {
		first.Close()
		other.Close()
	})

	v6a := netip.MustParseAddr("2606:50c0:8000::154")
	v6b := netip.MustParseAddr("2606:50c0:8001::154")
	v4 := netip.MustParseAddr("140.82.112.3")
	var dialed []string

	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{v6a, v6b, v4}, nil
	}, func(ctx context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		if strings.HasPrefix(addr, "[") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return first, nil
	}, false, false, false)

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	conn, err := dial(ctx, "tcp", "github.com:443")
	if err != nil || conn != first {
		t.Fatalf("conn=%v err=%v", conn, err)
	}
	wantDialed := []string{"[" + v6a.String() + "]:443", v4.String() + ":443"}
	if !slices.Equal(dialed, wantDialed) {
		t.Fatalf("dialed=%v, want %v (IPv4 should be tried before second IPv6)", dialed, wantDialed)
	}
}

func TestGuardedDialStopsOnOuterContextCancel(t *testing.T) {
	v4a := netip.MustParseAddr("140.82.112.3")
	v4b := netip.MustParseAddr("140.82.113.4")

	t.Run("canceled_during_first_dial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var dialed []string
		dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{v4a, v4b}, nil
		}, func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			cancel()
			return nil, context.Canceled
		}, false, false, false)

		_, err := dial(ctx, "tcp", "github.com:443")
		if err == nil || !strings.Contains(err.Error(), "connect upstream:") || !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected err=%v", err)
		}
		if len(dialed) != 1 || dialed[0] != v4a.String()+":443" {
			t.Fatalf("dialed=%v, want single attempt on %s", dialed, v4a)
		}
	})

	t.Run("already_canceled_before_loop", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called := 0
		dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{v4a, v4b}, nil
		}, func(context.Context, string, string) (net.Conn, error) {
			called++
			return nil, errors.New("should not be called")
		}, false, false, false)

		_, err := dial(ctx, "tcp", "github.com:443")
		if called != 0 {
			t.Fatalf("dial called %d times on canceled context", called)
		}
		if err == nil || !strings.Contains(err.Error(), "connect upstream:") || !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected err=%v", err)
		}
	})
}

func TestGuardedDialAllFailWrapsError(t *testing.T) {
	v4a := netip.MustParseAddr("140.82.112.3")
	v4b := netip.MustParseAddr("140.82.113.4")
	errFirst := errors.New("first failed")
	errSecond := errors.New("second failed")
	var dialed []string

	dial := guardedDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{v4a, v4b}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		if addr == v4a.String()+":443" {
			return nil, errFirst
		}
		return nil, errSecond
	}, false, false, false)

	_, err := dial(t.Context(), "tcp", "github.com:443")
	if err == nil || !strings.Contains(err.Error(), "connect upstream:") || !errors.Is(err, errSecond) {
		t.Fatalf("unexpected err=%v", err)
	}
	if len(dialed) != 2 {
		t.Fatalf("dialed=%v, want 2 attempts", dialed)
	}
}
