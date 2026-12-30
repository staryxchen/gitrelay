package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

const defaultListenAddr = "127.0.0.1:8080"

type config struct {
	Listen                string
	Concurrency           int
	RequestsPerSec        int
	Burst                 int
	GitRequestBytes       int64
	GitPushBytes          int64
	AuthPassthrough       bool
	EnablePush            bool
	EnableReleaseDownload bool
	EnableArchiveDownload bool
	EnableRawDownload     bool
	EnableLFS             bool
	EnableReleaseMetadata bool
	EnableLandingPage     bool
}

func loadConfig() (config, error) {
	c := config{
		Listen:            resolveListenAddr(),
		Concurrency:       8,
		RequestsPerSec:    10,
		Burst:             20,
		GitRequestBytes:   32 << 20,
		GitPushBytes:      128 << 20,
		EnableLandingPage: true,
	}
	for _, limit := range []struct {
		name string
		dest *int64
	}{
		{"GIT_REQUEST_MAX_BYTES", &c.GitRequestBytes},
		{"GIT_PUSH_MAX_BYTES", &c.GitPushBytes},
	} {
		if value, ok := os.LookupEnv(limit.name); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 {
				return c, fmt.Errorf("%s must be a positive integer in bytes", limit.name)
			}
			if n > 1<<30 {
				return c, fmt.Errorf("%s must be at most 1 GiB", limit.name)
			}
			*limit.dest = n
		}
	}
	for name, dest := range map[string]*int{
		"MAX_CONCURRENT": &c.Concurrency, "REQUESTS_PER_SECOND": &c.RequestsPerSec,
		"REQUEST_BURST": &c.Burst,
	} {
		if value, ok := os.LookupEnv(name); ok {
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 || n > 10000 {
				return c, fmt.Errorf("%s must be an integer from 1 to 10000", name)
			}
			*dest = n
		}
	}
	for _, b := range []struct {
		name string
		dest *bool
	}{
		{"ENABLE_AUTH_PASSTHROUGH", &c.AuthPassthrough},
		{"ENABLE_PUSH", &c.EnablePush},
		{"ENABLE_RELEASE_DOWNLOAD", &c.EnableReleaseDownload},
		{"ENABLE_ARCHIVE_DOWNLOAD", &c.EnableArchiveDownload},
		{"ENABLE_RAW_DOWNLOAD", &c.EnableRawDownload},
		{"ENABLE_LFS", &c.EnableLFS},
		{"ENABLE_RELEASE_METADATA", &c.EnableReleaseMetadata},
		{"ENABLE_LANDING_PAGE", &c.EnableLandingPage},
	} {
		if value, ok := os.LookupEnv(b.name); ok {
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				return c, fmt.Errorf("%s must be a boolean (true or false)", b.name)
			}
			*b.dest = enabled
		}
	}
	if _, _, err := validateListenAddr(c.Listen); err != nil {
		return c, err
	}
	if c.EnablePush && !c.AuthPassthrough {
		return c, errors.New("ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true")
	}
	return c, nil
}

func resolveListenAddr() string {
	if value, ok := os.LookupEnv("LISTEN_ADDR"); ok {
		return value
	}
	return defaultListenAddr
}

func validateListenAddr(addr string) (string, string, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", "", fmt.Errorf("invalid LISTEN_ADDR: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", "", errors.New("LISTEN_ADDR port must be an integer from 1 to 65535")
	}
	if !isLoopbackHost(host) {
		return "", "", errors.New("LISTEN_ADDR must bind to a loopback host (127.0.0.1, ::1, or localhost)")
	}
	return host, strconv.Itoa(port), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func isLoopbackRequestHost(hostport string) bool {
	if hostport == "" {
		return false
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	} else if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
		ip, err := netip.ParseAddr(hostport[1 : len(hostport)-1])
		return err == nil && ip.Unmap().IsLoopback()
	}
	if strings.HasPrefix(hostport, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Unmap().IsLoopback()
	}
	return isLoopbackHost(host)
}
