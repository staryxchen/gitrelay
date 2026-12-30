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

type repoPolicy struct {
	allowedOwners map[string]struct{}
	allowedRepos  map[string]struct{}
	blockedOwners map[string]struct{}
	blockedRepos  map[string]struct{}
}

func (p repoPolicy) hasAllowlist() bool {
	return len(p.allowedOwners) > 0 || len(p.allowedRepos) > 0
}

func (p repoPolicy) hasBlocklist() bool {
	return len(p.blockedOwners) > 0 || len(p.blockedRepos) > 0
}

func (p repoPolicy) allow(owner, repo string) bool {
	if !p.hasAllowlist() && !p.hasBlocklist() {
		return true
	}
	lowerOwner := strings.ToLower(owner)
	lowerRepoName := strings.TrimSuffix(strings.ToLower(repo), ".git")
	lowerRepo := lowerOwner + "/" + lowerRepoName
	if _, blocked := p.blockedOwners[lowerOwner]; blocked {
		return false
	}
	if _, blocked := p.blockedRepos[lowerRepo]; blocked {
		return false
	}
	if p.hasAllowlist() {
		if _, ok := p.allowedOwners[lowerOwner]; ok {
			return true
		}
		if _, ok := p.allowedRepos[lowerRepo]; ok {
			return true
		}
		return false
	}
	return true
}

func parseRepoRules(envName, raw string) (map[string]struct{}, map[string]struct{}, error) {
	var owners, repos map[string]struct{}
	for segment := range strings.SplitSeq(raw, ",") {
		entry := strings.TrimSpace(segment)
		if entry == "" {
			continue
		}
		owner, repo, ok := strings.Cut(entry, "/")
		if !ok || strings.Contains(repo, "/") {
			return nil, nil, fmt.Errorf("%s contains invalid rule %q: expected owner/repo or owner/*", envName, entry)
		}
		owner = strings.ToLower(owner)
		repo = strings.ToLower(repo)
		if !isValidOwner(owner) {
			return nil, nil, fmt.Errorf("%s contains invalid owner in rule %q: expected owner/repo or owner/*", envName, entry)
		}
		if repo == "*" {
			if owners == nil {
				owners = make(map[string]struct{})
			}
			owners[owner] = struct{}{}
			continue
		}
		repo = strings.TrimSuffix(repo, ".git")
		if !isValidRepo(repo) || repo == "." || repo == ".." || strings.HasSuffix(repo, ".git") {
			return nil, nil, fmt.Errorf("%s contains invalid repository in rule %q: expected owner/repo or owner/*", envName, entry)
		}
		if repos == nil {
			repos = make(map[string]struct{})
		}
		repos[owner+"/"+repo] = struct{}{}
	}
	return owners, repos, nil
}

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
	RepoPolicy            repoPolicy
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
	var err error
	if c.RepoPolicy.allowedOwners, c.RepoPolicy.allowedRepos, err = parseRepoRules("ALLOWED_REPOS", os.Getenv("ALLOWED_REPOS")); err != nil {
		return c, err
	}
	if c.RepoPolicy.blockedOwners, c.RepoPolicy.blockedRepos, err = parseRepoRules("BLOCKED_REPOS", os.Getenv("BLOCKED_REPOS")); err != nil {
		return c, err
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
