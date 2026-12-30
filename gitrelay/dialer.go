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
	errInvalidDialAddr = errors.New("invalid upstream dial address")
	errDNSNoAddrs      = errors.New("upstream DNS returned no addresses")
	errNonPublicIP     = errors.New("upstream DNS returned a non-public address")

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

func isAllowedDialHost(host string, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata bool) bool {
	if host == allowedUpstreamHost {
		return true
	}
	if allowRelease && isReleaseAssetHost(host) {
		return true
	}
	if allowArchive && host == codeloadUpstreamHost {
		return true
	}
	if allowRaw && host == rawUpstreamHost {
		return true
	}
	if allowLFS && isLFSStorageHost(host) {
		return true
	}
	return allowReleaseMetadata && host == apiUpstreamHost
}

const (
	upstreamDialTimeout   = 15 * time.Second
	minDialAttemptTimeout = 2 * time.Second
)

func interleaveIPs(ips []netip.Addr) []netip.Addr {
	if len(ips) <= 2 {
		return ips
	}
	firstIs6 := ips[0].Unmap().Is6()
	var primary, secondary []netip.Addr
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
	for i := range max(len(primary), len(secondary)) {
		if i < len(primary) {
			out = append(out, primary[i])
		}
		if i < len(secondary) {
			out = append(out, secondary[i])
		}
	}
	return out
}

func dialAttemptDeadline(now, deadline time.Time, remaining int) time.Time {
	rem := deadline.Sub(now)
	if remaining <= 1 || rem <= 0 {
		return deadline
	}
	share := rem / time.Duration(remaining)
	if share < minDialAttemptTimeout && rem > minDialAttemptTimeout {
		share = minDialAttemptTimeout
	}
	return now.Add(share)
}

func guardedDial(lookup lookupFunc, dial dialFunc, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata bool) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, upstreamDialTimeout)
		defer cancel()
		host, port, err := net.SplitHostPort(address)
		if err != nil || port != "443" || !isAllowedDialHost(host, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata) {
			return nil, errInvalidDialAddr
		}
		ips, err := lookup(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, errDNSNoAddrs
		}
		for _, ip := range ips {
			if !publicIP(ip) {
				return nil, errNonPublicIP
			}
		}
		ips = interleaveIPs(ips)
		deadline, _ := ctx.Deadline()
		var last error
		for i, ip := range ips {
			if err := ctx.Err(); err != nil {
				if last == nil {
					last = err
				}
				break
			}
			attemptCtx, attemptCancel := context.WithDeadline(ctx, dialAttemptDeadline(time.Now(), deadline, len(ips)-i))
			// Dial only the validated numeric address, preventing DNS rebinding.
			conn, err := dial(attemptCtx, network, net.JoinHostPort(ip.String(), port))
			attemptCancel()
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, fmt.Errorf("connect upstream: %w", last)
	}
}

func newUpstreamClient(concurrency int, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata bool) *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:             nil,
		DialContext:       guardedDial(net.DefaultResolver.LookupNetIP, dialer.DialContext, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata),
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
