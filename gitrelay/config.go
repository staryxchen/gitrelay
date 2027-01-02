package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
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

func (p repoPolicy) allowlistSHA256() string {
	return repoRulesSHA256(p.allowedOwners, p.allowedRepos)
}

func (p repoPolicy) blocklistSHA256() string {
	return repoRulesSHA256(p.blockedOwners, p.blockedRepos)
}

func repoRulesSHA256(owners, repos map[string]struct{}) string {
	rules := make([]string, 0, len(owners)+len(repos))
	for owner := range owners {
		rules = append(rules, owner+"/*")
	}
	for repo := range repos {
		rules = append(rules, repo)
	}
	slices.Sort(rules)
	sum := sha256.Sum256([]byte(strings.Join(rules, ",")))
	return fmt.Sprintf("%x", sum)
}

type shadowedRepoRule struct {
	AllowRule string
	BlockRule string
}

func (p repoPolicy) shadowedRules() []shadowedRepoRule {
	if !p.hasAllowlist() || !p.hasBlocklist() {
		return nil
	}
	var shadowed []shadowedRepoRule
	for owner := range p.allowedOwners {
		if _, blocked := p.blockedOwners[owner]; blocked {
			rule := owner + "/*"
			shadowed = append(shadowed, shadowedRepoRule{
				AllowRule: rule,
				BlockRule: rule,
			})
		}
	}
	for fullRepo := range p.allowedRepos {
		owner, _, _ := strings.Cut(fullRepo, "/")
		if _, blocked := p.blockedOwners[owner]; blocked {
			shadowed = append(shadowed, shadowedRepoRule{
				AllowRule: fullRepo,
				BlockRule: owner + "/*",
			})
			continue
		}
		if _, blocked := p.blockedRepos[fullRepo]; blocked {
			shadowed = append(shadowed, shadowedRepoRule{
				AllowRule: fullRepo,
				BlockRule: fullRepo,
			})
		}
	}
	slices.SortFunc(shadowed, func(a, b shadowedRepoRule) int {
		return strings.Compare(a.AllowRule, b.AllowRule)
	})
	return shadowed
}

func (p repoPolicy) effectiveMode() string {
	return p.effectiveModeForShadowed(p.shadowedRules())
}

func (p repoPolicy) effectiveModeForShadowed(shadowed []shadowedRepoRule) string {
	hasAllow := p.hasAllowlist()
	hasBlock := p.hasBlocklist()
	switch {
	case !hasAllow && !hasBlock:
		return "unrestricted"
	case hasAllow && !hasBlock:
		return "allowlist-only"
	case !hasAllow && hasBlock:
		return "blocklist-only"
	case len(shadowed) == len(p.allowedOwners)+len(p.allowedRepos):
		return "deny-all"
	default:
		return "allowlist-with-blocklist"
	}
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
	var errs []error
	for segment := range strings.SplitSeq(raw, ",") {
		entry := strings.TrimSpace(segment)
		if entry == "" {
			continue
		}
		owner, repo, ok := strings.Cut(entry, "/")
		if !ok || strings.Contains(repo, "/") {
			errs = append(errs, fmt.Errorf("%s contains invalid rule %q: expected owner/repo or owner/*", envName, entry))
			continue
		}
		owner = strings.ToLower(owner)
		repo = strings.ToLower(repo)
		if !isValidOwner(owner) {
			errs = append(errs, fmt.Errorf("%s contains invalid owner in rule %q: expected owner/repo or owner/*", envName, entry))
			continue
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
			errs = append(errs, fmt.Errorf("%s contains invalid repository in rule %q: expected owner/repo or owner/*", envName, entry))
			continue
		}
		if repos == nil {
			repos = make(map[string]struct{})
		}
		repos[owner+"/"+repo] = struct{}{}
	}
	if len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}
	return owners, repos, nil
}

type configError struct {
	err error
}

func (e *configError) Error() string {
	return e.err.Error()
}

func (e *configError) Unwrap() error {
	return e.err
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

func (c config) summary() string {
	shadowed := c.RepoPolicy.shadowedRules()
	mode := c.RepoPolicy.effectiveModeForShadowed(shadowed)
	lines := []string{
		"configuration valid",
		fmt.Sprintf("LISTEN_ADDR=%s", c.Listen),
		fmt.Sprintf("MAX_CONCURRENT=%d", c.Concurrency),
		fmt.Sprintf("REQUESTS_PER_SECOND=%d", c.RequestsPerSec),
		fmt.Sprintf("REQUEST_BURST=%d", c.Burst),
		fmt.Sprintf("GIT_REQUEST_MAX_BYTES=%d", c.GitRequestBytes),
		fmt.Sprintf("GIT_PUSH_MAX_BYTES=%d", c.GitPushBytes),
		fmt.Sprintf("ENABLE_AUTH_PASSTHROUGH=%t", c.AuthPassthrough),
		fmt.Sprintf("ENABLE_PUSH=%t", c.EnablePush),
		fmt.Sprintf("ENABLE_RELEASE_DOWNLOAD=%t", c.EnableReleaseDownload),
		fmt.Sprintf("ENABLE_ARCHIVE_DOWNLOAD=%t", c.EnableArchiveDownload),
		fmt.Sprintf("ENABLE_RAW_DOWNLOAD=%t", c.EnableRawDownload),
		fmt.Sprintf("ENABLE_LFS=%t", c.EnableLFS),
		fmt.Sprintf("ENABLE_RELEASE_METADATA=%t", c.EnableReleaseMetadata),
		fmt.Sprintf("ENABLE_LANDING_PAGE=%t", c.EnableLandingPage),
		fmt.Sprintf("ALLOWED_REPOS=%d owners, %d repos", len(c.RepoPolicy.allowedOwners), len(c.RepoPolicy.allowedRepos)),
		fmt.Sprintf("BLOCKED_REPOS=%d owners, %d repos", len(c.RepoPolicy.blockedOwners), len(c.RepoPolicy.blockedRepos)),
		fmt.Sprintf("REPO_POLICY_MODE=%s", mode),
	}
	for _, s := range shadowed {
		lines = append(lines, fmt.Sprintf("warning: ALLOWED_REPOS rule %s is shadowed by BLOCKED_REPOS rule %s", s.AllowRule, s.BlockRule))
	}
	if mode == "deny-all" {
		lines = append(lines, "warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories")
	}
	return strings.Join(lines, "\n")
}

func loadConfig() (config, error) {
	return loadConfigFromLookup(os.LookupEnv)
}

func loadConfigFromEnvFile(path string) (config, error) {
	envMap, parseErr := parseEnvFile(path, true)
	if parseErr != nil {
		var cfgErr *configError
		if !errors.As(parseErr, &cfgErr) {
			return config{}, parseErr
		}
	}
	c, cfgErr := loadConfigFromLookup(func(key string) (string, bool) {
		v, ok := envMap[key]
		return v, ok
	})
	if parseErr != nil && cfgErr != nil {
		return c, &configError{err: errors.Join(parseErr, cfgErr)}
	}
	if parseErr != nil {
		return c, parseErr
	}
	return c, cfgErr
}

func loadConfigFromLookup(lookup func(string) (string, bool)) (config, error) {
	c := config{
		Listen:            resolveListenAddrFromLookup(lookup),
		Concurrency:       8,
		RequestsPerSec:    10,
		Burst:             20,
		GitRequestBytes:   32 << 20,
		GitPushBytes:      128 << 20,
		EnableLandingPage: true,
	}
	var errs []error
	if _, _, err := validateListenAddr(c.Listen); err != nil {
		errs = append(errs, err)
	}
	for _, limit := range []struct {
		name string
		dest *int
	}{
		{"MAX_CONCURRENT", &c.Concurrency},
		{"REQUESTS_PER_SECOND", &c.RequestsPerSec},
		{"REQUEST_BURST", &c.Burst},
	} {
		if value, ok := lookup(limit.name); ok {
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 || n > 10000 {
				errs = append(errs, fmt.Errorf("%s must be an integer from 1 to 10000, got %q", limit.name, value))
				continue
			}
			*limit.dest = n
		}
	}
	for _, limit := range []struct {
		name string
		dest *int64
	}{
		{"GIT_REQUEST_MAX_BYTES", &c.GitRequestBytes},
		{"GIT_PUSH_MAX_BYTES", &c.GitPushBytes},
	} {
		if value, ok := lookup(limit.name); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 {
				errs = append(errs, fmt.Errorf("%s must be a positive integer in bytes, got %q", limit.name, value))
				continue
			}
			if n > 1<<30 {
				errs = append(errs, fmt.Errorf("%s must be at most 1 GiB, got %q", limit.name, value))
				continue
			}
			*limit.dest = n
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
		if value, ok := lookup(b.name); ok {
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s must be a boolean (true or false), got %q", b.name, value))
				continue
			}
			*b.dest = enabled
		}
	}
	if c.EnablePush && !c.AuthPassthrough {
		errs = append(errs, errors.New("ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true"))
	}
	allowedRaw, _ := lookup("ALLOWED_REPOS")
	blockedRaw, _ := lookup("BLOCKED_REPOS")
	var err error
	if c.RepoPolicy.allowedOwners, c.RepoPolicy.allowedRepos, err = parseRepoRules("ALLOWED_REPOS", allowedRaw); err != nil {
		errs = append(errs, err)
	}
	if c.RepoPolicy.blockedOwners, c.RepoPolicy.blockedRepos, err = parseRepoRules("BLOCKED_REPOS", blockedRaw); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return c, &configError{err: errors.Join(errs...)}
	}
	return c, nil
}

func resolveListenAddr() string {
	return resolveListenAddrFromLookup(os.LookupEnv)
}

func resolveListenAddrFromEnvFile(path string) (string, error) {
	envMap, err := parseEnvFile(path, false)
	if err != nil {
		return "", err
	}
	return resolveListenAddrFromLookup(func(key string) (string, bool) {
		v, ok := envMap[key]
		return v, ok
	}), nil
}

func resolveListenAddrFromLookup(lookup func(string) (string, bool)) string {
	if value, ok := lookup("LISTEN_ADDR"); ok {
		return value
	}
	return defaultListenAddr
}

func validateListenAddr(addr string) (string, string, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", "", fmt.Errorf("invalid LISTEN_ADDR %q: %w", addr, err)
	}
	var errs []error
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		errs = append(errs, fmt.Errorf("LISTEN_ADDR port must be an integer from 1 to 65535, got %q", portStr))
	}
	if !isLoopbackHost(host) {
		errs = append(errs, fmt.Errorf("LISTEN_ADDR must bind to a loopback host (127.0.0.1, ::1, or localhost), got %q", host))
	}
	if len(errs) > 0 {
		return "", "", errors.Join(errs...)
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
