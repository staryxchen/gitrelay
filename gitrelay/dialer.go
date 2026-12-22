package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

var (
	globalIPv6        = netip.MustParsePrefix("2000::/3")
	forbiddenNetworks = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.31.196.0/24"), netip.MustParsePrefix("192.52.193.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("192.175.48.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
		netip.MustParsePrefix("2620:4f:8000::/48"),
	}
)

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() ||
		(ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, block := range forbiddenNetworks {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

type lookupFunc func(context.Context, string, string) ([]netip.Addr, error)
type dialFunc func(context.Context, string, string) (net.Conn, error)

func isAllowedDialHost(host string, allowRelease, allowArchive bool) bool {
	if host == allowedUpstreamHost {
		return true
	}
	if allowRelease && isReleaseAssetHost(host) {
		return true
	}
	return allowArchive && host == codeloadUpstreamHost
}

const happyEyeballsFallbackDelay = 300 * time.Millisecond

func interleaveAddrs(ips []netip.Addr) []netip.Addr {
	if len(ips) <= 1 {
		return ips
	}
	firstIs6 := ips[0].Unmap().Is6()
	primary := make([]netip.Addr, 0, len(ips))
	var secondary []netip.Addr
	for _, ip := range ips {
		if ip.Unmap().Is6() == firstIs6 {
			primary = append(primary, ip)
		} else {
			secondary = append(secondary, ip)
		}
	}
	if len(secondary) == 0 {
		return ips
	}
	out := make([]netip.Addr, 0, len(ips))
	for i := 0; i < len(primary) || i < len(secondary); i++ {
		if i < len(primary) {
			out = append(out, primary[i])
		}
		if i < len(secondary) {
			out = append(out, secondary[i])
		}
	}
	return out
}

type dialResult struct {
	conn net.Conn
	err  error
}

func dialParallel(ctx context.Context, network, port string, ips []netip.Addr, dial dialFunc, fallbackDelay time.Duration) (net.Conn, error) {
	if len(ips) == 1 {
		// Dial only the validated numeric address, preventing DNS rebinding.
		conn, err := dial(ctx, network, net.JoinHostPort(ips[0].String(), port))
		if err == nil {
			return conn, nil
		}
		return nil, fmt.Errorf("connect upstream: %w", err)
	}

	dialCtx, cancelDial := context.WithCancel(ctx)
	defer cancelDial()

	results := make(chan dialResult, len(ips))
	var launched, completed int

	launch := func(ip netip.Addr) {
		launched++
		// Dial only the validated numeric address, preventing DNS rebinding.
		addr := net.JoinHostPort(ip.String(), port)
		go func() {
			conn, err := dial(dialCtx, network, addr)
			results <- dialResult{conn: conn, err: err}
		}()
	}

	var timer *time.Timer
	var timerCh <-chan time.Time
	resetTimer := func() {
		if timer == nil {
			timer = time.NewTimer(fallbackDelay)
			timerCh = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(fallbackDelay)
		timerCh = timer.C
	}
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timerCh = nil
		}
	}
	defer stopTimer()

	next := 0
	launch(ips[next])
	next++
	if next < len(ips) {
		resetTimer()
	}

	var (
		winner net.Conn
		last   error
	)

	for completed < len(ips) {
		select {
		case res := <-results:
			completed++
			if res.err == nil && res.conn != nil {
				winner = res.conn
				goto done
			}
			if res.err != nil {
				last = res.err
			} else if last == nil {
				last = errors.New("dial returned nil connection")
			}
			if next < len(ips) {
				launch(ips[next])
				next++
				if next < len(ips) {
					resetTimer()
				} else {
					stopTimer()
				}
			}
		case <-timerCh:
			if next < len(ips) {
				launch(ips[next])
				next++
				if next < len(ips) {
					resetTimer()
				} else {
					stopTimer()
				}
			} else {
				stopTimer()
			}
		case <-ctx.Done():
			last = ctx.Err()
			goto done
		}
	}

done:
	cancelDial()
	for completed < launched {
		res := <-results
		completed++
		if res.conn != nil {
			_ = res.conn.Close()
		}
	}

	if winner != nil {
		return winner, nil
	}
	if last == nil {
		last = ctx.Err()
	}
	return nil, fmt.Errorf("connect upstream: %w", last)
}

func guardedDial(lookup lookupFunc, dial dialFunc, allowRelease, allowArchive bool) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		host, port, err := net.SplitHostPort(address)
		if err != nil || port != "443" || !isAllowedDialHost(host, allowRelease, allowArchive) {
			return nil, errors.New("invalid upstream dial address")
		}
		ips, err := lookup(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, errors.New("upstream DNS returned no addresses")
		}
		for _, ip := range ips {
			if !publicIP(ip) {
				return nil, errors.New("upstream DNS returned a non-public address")
			}
		}
		return dialParallel(ctx, network, port, interleaveAddrs(ips), dial, happyEyeballsFallbackDelay)
	}
}

func newUpstreamClient(concurrency int, allowRelease, allowArchive bool) *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:             nil,
		DialContext:       guardedDial(net.DefaultResolver.LookupNetIP, dialer.DialContext, allowRelease, allowArchive),
		ForceAttemptHTTP2: true, DisableCompression: true,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second, IdleConnTimeout: 90 * time.Second,
		MaxIdleConns: concurrency * 2, MaxIdleConnsPerHost: concurrency,
		MaxConnsPerHost: concurrency, MaxResponseHeaderBytes: 64 << 10,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
