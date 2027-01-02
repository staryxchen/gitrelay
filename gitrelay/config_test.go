package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cleanConfigEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LISTEN_ADDR", "MAX_CONCURRENT", "REQUESTS_PER_SECOND", "REQUEST_BURST", "GIT_REQUEST_MAX_BYTES",
		"GIT_PUSH_MAX_BYTES", "ENABLE_AUTH_PASSTHROUGH", "ENABLE_PUSH", "ENABLE_RELEASE_DOWNLOAD", "ENABLE_ARCHIVE_DOWNLOAD", "ENABLE_RAW_DOWNLOAD", "ENABLE_LFS", "ENABLE_RELEASE_METADATA", "ENABLE_LANDING_PAGE", "ALLOWED_REPOS", "BLOCKED_REPOS",
	} {
		old, present := os.LookupEnv(name)
		os.Unsetenv(name)
		t.Cleanup(func() {
			if present {
				os.Setenv(name, old)
			} else {
				os.Unsetenv(name)
			}
		})
	}
}

func TestConfigurationValidation(t *testing.T) {
	cleanConfigEnv(t)
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8080" {
		t.Fatalf("default LISTEN_ADDR = %q, want 127.0.0.1:8080", c.Listen)
	}
	if c.AuthPassthrough {
		t.Fatal("default AuthPassthrough = true, want false")
	}
	if c.EnablePush {
		t.Fatal("default EnablePush = true, want false")
	}
	if c.EnableReleaseDownload {
		t.Fatal("default EnableReleaseDownload = true, want false")
	}
	if c.EnableArchiveDownload {
		t.Fatal("default EnableArchiveDownload = true, want false")
	}
	if c.EnableRawDownload {
		t.Fatal("default EnableRawDownload = true, want false")
	}
	if c.EnableLFS {
		t.Fatal("default EnableLFS = true, want false")
	}
	if c.EnableReleaseMetadata {
		t.Fatal("default EnableReleaseMetadata = true, want false")
	}
	if !c.EnableLandingPage {
		t.Fatal("default EnableLandingPage = false, want true")
	}
	if c.GitRequestBytes != 32<<20 {
		t.Fatalf("default GitRequestBytes = %d, want %d", c.GitRequestBytes, 32<<20)
	}
	if c.GitPushBytes != 128<<20 {
		t.Fatalf("default GitPushBytes = %d, want %d", c.GitPushBytes, 128<<20)
	}
	for _, listen := range []string{"[::1]:8080", "localhost:9090"} {
		t.Run("valid_"+listen, func(t *testing.T) {
			t.Setenv("LISTEN_ADDR", listen)
			if _, err := loadConfig(); err != nil {
				t.Fatalf("valid LISTEN_ADDR %q rejected: %v", listen, err)
			}
		})
	}
	for _, tt := range []struct{ name, value string }{
		{"LISTEN_ADDR", ""},
		{"LISTEN_ADDR", "bad"},
		{"LISTEN_ADDR", ":8080"},
		{"LISTEN_ADDR", "0.0.0.0:8080"},
		{"LISTEN_ADDR", "[::]:8080"},
		{"LISTEN_ADDR", "10.0.0.1:8080"},
		{"LISTEN_ADDR", "example.com:8080"},
		{"LISTEN_ADDR", "127.0.0.1:"},
		{"LISTEN_ADDR", "127.0.0.1:0"},
		{"LISTEN_ADDR", "127.0.0.1:-1"},
		{"LISTEN_ADDR", "127.0.0.1:65536"},
		{"LISTEN_ADDR", "127.0.0.1:70000"},
		{"LISTEN_ADDR", "127.0.0.1:abc"},
		{"MAX_CONCURRENT", "0"},
		{"REQUEST_BURST", "10001"},
		{"ENABLE_AUTH_PASSTHROUGH", ""},
		{"ENABLE_AUTH_PASSTHROUGH", "yes"},
		{"ENABLE_AUTH_PASSTHROUGH", "2"},
		{"ENABLE_PUSH", ""},
		{"ENABLE_PUSH", "yes"},
		{"ENABLE_PUSH", "2"},
		{"ENABLE_RELEASE_DOWNLOAD", ""},
		{"ENABLE_RELEASE_DOWNLOAD", "yes"},
		{"ENABLE_RELEASE_DOWNLOAD", "2"},
		{"ENABLE_ARCHIVE_DOWNLOAD", ""},
		{"ENABLE_ARCHIVE_DOWNLOAD", "yes"},
		{"ENABLE_ARCHIVE_DOWNLOAD", "2"},
		{"ENABLE_RAW_DOWNLOAD", ""},
		{"ENABLE_RAW_DOWNLOAD", "yes"},
		{"ENABLE_RAW_DOWNLOAD", "2"},
		{"ENABLE_LFS", ""},
		{"ENABLE_LFS", "yes"},
		{"ENABLE_LFS", "2"},
		{"ENABLE_RELEASE_METADATA", ""},
		{"ENABLE_RELEASE_METADATA", "yes"},
		{"ENABLE_RELEASE_METADATA", "2"},
		{"ENABLE_LANDING_PAGE", ""},
		{"ENABLE_LANDING_PAGE", "yes"},
		{"ENABLE_LANDING_PAGE", "2"},
	} {
		t.Run(tt.name+"="+tt.value, func(t *testing.T) {
			t.Setenv(tt.name, tt.value)
			if _, err := loadConfig(); err == nil {
				t.Fatalf("invalid %s=%q accepted", tt.name, tt.value)
			}
		})
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_AUTH_PASSTHROUGH", value)
		got, err := loadConfig()
		if err != nil || got.AuthPassthrough != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_AUTH_PASSTHROUGH=%q err=%v AuthPassthrough=%v", value, err, got.AuthPassthrough)
		}
	}
	t.Run("push_requires_auth", func(t *testing.T) {
		t.Setenv("ENABLE_AUTH_PASSTHROUGH", "false")
		t.Setenv("ENABLE_PUSH", "1")
		_, err := loadConfig()
		if err == nil || err.Error() != "ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true" {
			t.Fatalf("err=%v", err)
		}
	})
	for _, tt := range []struct {
		name          string
		env           map[string]string
		wantPush      bool
		wantAuth      bool
		wantPushBytes int64
	}{
		{"push_false", map[string]string{"ENABLE_AUTH_PASSTHROUGH": "false", "ENABLE_PUSH": "false"}, false, false, 128 << 20},
		{"push_zero", map[string]string{"ENABLE_AUTH_PASSTHROUGH": "0", "ENABLE_PUSH": "0"}, false, false, 128 << 20},
		{"push_true", map[string]string{"ENABLE_AUTH_PASSTHROUGH": "true", "ENABLE_PUSH": "true", "GIT_PUSH_MAX_BYTES": "2048"}, true, true, 2048},
		{"push_one", map[string]string{"ENABLE_AUTH_PASSTHROUGH": "true", "ENABLE_PUSH": "1", "GIT_PUSH_MAX_BYTES": "2048"}, true, true, 2048},
		{"bytes_without_push", map[string]string{"ENABLE_AUTH_PASSTHROUGH": "false", "ENABLE_PUSH": "false", "GIT_PUSH_MAX_BYTES": "1048576"}, false, false, 1 << 20},
		{"bytes_at_cap", map[string]string{"ENABLE_AUTH_PASSTHROUGH": "false", "ENABLE_PUSH": "false", "GIT_PUSH_MAX_BYTES": "1073741824"}, false, false, 1 << 30},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			got, err := loadConfig()
			if err != nil || got.EnablePush != tt.wantPush || got.AuthPassthrough != tt.wantAuth || got.GitPushBytes != tt.wantPushBytes {
				t.Fatalf("err=%v cfg=%+v", err, got)
			}
		})
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_RELEASE_DOWNLOAD", value)
		got, err := loadConfig()
		if err != nil || got.EnableReleaseDownload != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_RELEASE_DOWNLOAD=%q err=%v EnableReleaseDownload=%v", value, err, got.EnableReleaseDownload)
		}
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_ARCHIVE_DOWNLOAD", value)
		got, err := loadConfig()
		if err != nil || got.EnableArchiveDownload != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_ARCHIVE_DOWNLOAD=%q err=%v EnableArchiveDownload=%v", value, err, got.EnableArchiveDownload)
		}
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_RAW_DOWNLOAD", value)
		got, err := loadConfig()
		if err != nil || got.EnableRawDownload != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_RAW_DOWNLOAD=%q err=%v EnableRawDownload=%v", value, err, got.EnableRawDownload)
		}
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_LFS", value)
		got, err := loadConfig()
		if err != nil || got.EnableLFS != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_LFS=%q err=%v EnableLFS=%v", value, err, got.EnableLFS)
		}
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_RELEASE_METADATA", value)
		got, err := loadConfig()
		if err != nil || got.EnableReleaseMetadata != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_RELEASE_METADATA=%q err=%v EnableReleaseMetadata=%v", value, err, got.EnableReleaseMetadata)
		}
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Setenv("ENABLE_LANDING_PAGE", value)
		got, err := loadConfig()
		if err != nil || got.EnableLandingPage != (value == "true" || value == "1") {
			t.Fatalf("ENABLE_LANDING_PAGE=%q err=%v EnableLandingPage=%v", value, err, got.EnableLandingPage)
		}
	}
	t.Run("limits", func(t *testing.T) {
		t.Setenv("MAX_CONCURRENT", "3")
		t.Setenv("REQUESTS_PER_SECOND", "4")
		t.Setenv("REQUEST_BURST", "5")
		got, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got.Concurrency != 3 || got.RequestsPerSec != 4 || got.Burst != 5 {
			t.Fatalf("Concurrency=%d RequestsPerSec=%d Burst=%d", got.Concurrency, got.RequestsPerSec, got.Burst)
		}
	})
	t.Run("byte_limits", func(t *testing.T) {
		for _, tt := range []struct {
			name    string
			value   string
			wantErr string
		}{
			{"GIT_REQUEST_MAX_BYTES", "", `GIT_REQUEST_MAX_BYTES must be a positive integer in bytes, got ""`},
			{"GIT_REQUEST_MAX_BYTES", "0", `GIT_REQUEST_MAX_BYTES must be a positive integer in bytes, got "0"`},
			{"GIT_REQUEST_MAX_BYTES", "-1", `GIT_REQUEST_MAX_BYTES must be a positive integer in bytes, got "-1"`},
			{"GIT_REQUEST_MAX_BYTES", "abc", `GIT_REQUEST_MAX_BYTES must be a positive integer in bytes, got "abc"`},
			{"GIT_REQUEST_MAX_BYTES", "1073741825", `GIT_REQUEST_MAX_BYTES must be at most 1 GiB, got "1073741825"`},
			{"GIT_PUSH_MAX_BYTES", "", `GIT_PUSH_MAX_BYTES must be a positive integer in bytes, got ""`},
			{"GIT_PUSH_MAX_BYTES", "0", `GIT_PUSH_MAX_BYTES must be a positive integer in bytes, got "0"`},
			{"GIT_PUSH_MAX_BYTES", "-1", `GIT_PUSH_MAX_BYTES must be a positive integer in bytes, got "-1"`},
			{"GIT_PUSH_MAX_BYTES", "abc", `GIT_PUSH_MAX_BYTES must be a positive integer in bytes, got "abc"`},
			{"GIT_PUSH_MAX_BYTES", "1073741825", `GIT_PUSH_MAX_BYTES must be at most 1 GiB, got "1073741825"`},
		} {
			t.Run("invalid_"+tt.name+"="+tt.value, func(t *testing.T) {
				t.Setenv(tt.name, tt.value)
				_, err := loadConfig()
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("loadConfig() err = %v, want %q", err, tt.wantErr)
				}
			})
		}
		for _, tt := range []struct {
			name      string
			value     string
			wantBytes int64
			selectVal func(config) int64
		}{
			{"GIT_REQUEST_MAX_BYTES", "1", 1, func(c config) int64 { return c.GitRequestBytes }},
			{"GIT_REQUEST_MAX_BYTES", "1073741824", 1 << 30, func(c config) int64 { return c.GitRequestBytes }},
			{"GIT_PUSH_MAX_BYTES", "1", 1, func(c config) int64 { return c.GitPushBytes }},
			{"GIT_PUSH_MAX_BYTES", "1073741824", 1 << 30, func(c config) int64 { return c.GitPushBytes }},
		} {
			t.Run("valid_"+tt.name+"="+tt.value, func(t *testing.T) {
				t.Setenv(tt.name, tt.value)
				got, err := loadConfig()
				if err != nil {
					t.Fatalf("loadConfig() unexpected err = %v", err)
				}
				if v := tt.selectVal(got); v != tt.wantBytes {
					t.Fatalf("%s = %d, want %d", tt.name, v, tt.wantBytes)
				}
			})
		}
	})
}

func TestIsLoopbackRequestHost(t *testing.T) {
	for _, tt := range []struct {
		hostport string
		want     bool
	}{
		{"", false},
		{" ", false},
		{"\t", false},
		{"localhost", true},
		{"LOCALHOST", true},
		{"localhost:8080", true},
		{"127.0.0.1", true},
		{"127.0.0.1:18080", true},
		{"::1", true},
		{"[::1]", true},
		{"[::1]:8080", true},
		{"[localhost]", false},
		{"[localhost]:8080", false},
		{"relay.example.com", false},
		{"relay.example.com:443", false},
		{"10.0.0.1:8080", false},
	} {
		if got := isLoopbackRequestHost(tt.hostport); got != tt.want {
			t.Errorf("isLoopbackRequestHost(%q) = %v, want %v", tt.hostport, got, tt.want)
		}
	}
}

func TestRepoPolicyConfig(t *testing.T) {
	t.Run("empty_defaults", func(t *testing.T) {
		cleanConfigEnv(t)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("loadConfig() err = %v", err)
		}
		if cfg.RepoPolicy.hasAllowlist() || cfg.RepoPolicy.hasBlocklist() {
			t.Fatalf("expected empty policy by default, got %+v", cfg.RepoPolicy)
		}
		if !cfg.RepoPolicy.allow("any-org", "any-repo") {
			t.Fatal("empty policy should allow any valid repository")
		}
	})

	t.Run("whitespace_and_empty_segments", func(t *testing.T) {
		cleanConfigEnv(t)
		t.Setenv("ALLOWED_REPOS", " , \t ,  ")
		t.Setenv("BLOCKED_REPOS", ",,,")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("loadConfig() err = %v", err)
		}
		if cfg.RepoPolicy.hasAllowlist() || cfg.RepoPolicy.hasBlocklist() {
			t.Fatalf("expected empty policy for blank segments, got %+v", cfg.RepoPolicy)
		}
	})

	t.Run("valid_parsing_normalization_and_precedence", func(t *testing.T) {
		cleanConfigEnv(t)
		t.Setenv("ALLOWED_REPOS", " My-Org/* , , GoLang/Go.git , git/git.GIT , dot-org/my.repo.git ")
		t.Setenv("BLOCKED_REPOS", " MY-ORG/Huge-Assets.git , Blocked-Org/* ")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("loadConfig() err = %v", err)
		}
		if !cfg.RepoPolicy.hasAllowlist() || !cfg.RepoPolicy.hasBlocklist() {
			t.Fatalf("expected both allowlist and blocklist enabled, got %+v", cfg.RepoPolicy)
		}
		for _, tc := range []struct {
			owner, repo string
			want        bool
		}{
			{"my-org", "app", true},
			{"MY-ORG", "APP", true},
			{"golang", "go", true},
			{"GoLang", "GO", true},
			{"golang", "go.git", true},
			{"golang", "go.GIT", true},
			{"git", "git", true},
			{"dot-org", "my.repo", true},
			{"dot-org", "my.repo.GIT", true},
			{"my-org", "huge-assets", false},
			{"MY-ORG", "HUGE-ASSETS", false},
			{"my-org", "huge-assets.git", false},
			{"my-org", "huge-assets.GIT", false},
			{"MY-ORG", "Huge-Assets.Git", false},
			{"blocked-org", "anything", false},
			{"other-org", "repo", false},
			{"golang", "tools", false},
		} {
			if got := cfg.RepoPolicy.allow(tc.owner, tc.repo); got != tc.want {
				t.Errorf("allow(%q, %q) = %v, want %v", tc.owner, tc.repo, got, tc.want)
			}
		}
	})

	t.Run("malformed_rules_rejected", func(t *testing.T) {
		badRules := []string{
			"*/*",
			"*/repo",
			"org-*/*",
			"org/app-*",
			"org/*-app",
			"org",
			"org/",
			"/repo",
			"org/repo/extra",
			"https://github.com/org/repo",
			"-badorg/*",
			"-badorg/repo",
			"bad_owner/repo",
			"bad.owner/repo",
			"org/.git",
			"org/..git",
			"org/...git",
			"org/.",
			"org/..",
			"org/repo.git.git",
			"org/*.git",
			"org/repo?foo=1",
			"org/repo#frag",
			"org /repo",
			"org/ repo",
			"valid/repo,bad_rule",
		}
		for _, envName := range []string{"ALLOWED_REPOS", "BLOCKED_REPOS"} {
			for _, rule := range badRules {
				t.Run(envName+"="+rule, func(t *testing.T) {
					cleanConfigEnv(t)
					t.Setenv(envName, rule)
					if _, err := loadConfig(); err == nil {
						t.Fatalf("loadConfig() accepted malformed %s=%q", envName, rule)
					}
				})
			}
		}
	})
}

func TestConfigDiagnosticsQuotedValuesAndMultiErrorOrder(t *testing.T) {
	t.Run("quoted_values_single_errors", func(t *testing.T) {
		for _, tt := range []struct {
			name    string
			value   string
			wantSub string
		}{
			{"LISTEN_ADDR", "bad-addr", `invalid LISTEN_ADDR "bad-addr":`},
			{"LISTEN_ADDR", "127.0.0.1:99999", `LISTEN_ADDR port must be an integer from 1 to 65535, got "99999"`},
			{"LISTEN_ADDR", "0.0.0.0:8080", `LISTEN_ADDR must bind to a loopback host (127.0.0.1, ::1, or localhost), got "0.0.0.0"`},
			{"MAX_CONCURRENT", " 0 ", `MAX_CONCURRENT must be an integer from 1 to 10000, got " 0 "`},
			{"REQUESTS_PER_SECOND", "abc", `REQUESTS_PER_SECOND must be an integer from 1 to 10000, got "abc"`},
			{"REQUEST_BURST", "10001", `REQUEST_BURST must be an integer from 1 to 10000, got "10001"`},
			{"GIT_REQUEST_MAX_BYTES", "0", `GIT_REQUEST_MAX_BYTES must be a positive integer in bytes, got "0"`},
			{"GIT_PUSH_MAX_BYTES", "1073741825", `GIT_PUSH_MAX_BYTES must be at most 1 GiB, got "1073741825"`},
			{"ENABLE_AUTH_PASSTHROUGH", "yes", `ENABLE_AUTH_PASSTHROUGH must be a boolean (true or false), got "yes"`},
			{"ENABLE_LANDING_PAGE", "nope", `ENABLE_LANDING_PAGE must be a boolean (true or false), got "nope"`},
		} {
			t.Run(tt.name+"="+tt.value, func(t *testing.T) {
				cleanConfigEnv(t)
				t.Setenv(tt.name, tt.value)
				_, err := loadConfig()
				if err == nil {
					t.Fatalf("loadConfig() succeeded for invalid %s=%q", tt.name, tt.value)
				}
				var cfgErr *configError
				if !errors.As(err, &cfgErr) {
					t.Fatalf("expected *configError, got %T: %v", err, err)
				}
				if !strings.Contains(err.Error(), tt.wantSub) {
					t.Fatalf("err = %q, want substring %q", err.Error(), tt.wantSub)
				}
			})
		}
	})

	t.Run("deterministic_multi_error_aggregation", func(t *testing.T) {
		cleanConfigEnv(t)
		t.Setenv("LISTEN_ADDR", "0.0.0.0:99999")
		t.Setenv("MAX_CONCURRENT", "0")
		t.Setenv("REQUESTS_PER_SECOND", "-5")
		t.Setenv("REQUEST_BURST", "10001")
		t.Setenv("GIT_REQUEST_MAX_BYTES", "not-a-number")
		t.Setenv("GIT_PUSH_MAX_BYTES", "1073741825")
		t.Setenv("ENABLE_AUTH_PASSTHROUGH", "false")
		t.Setenv("ENABLE_PUSH", "true")
		t.Setenv("ENABLE_RELEASE_DOWNLOAD", "yes")
		t.Setenv("ENABLE_LANDING_PAGE", "maybe")
		t.Setenv("ALLOWED_REPOS", "bad1,org/..")
		t.Setenv("BLOCKED_REPOS", "*/*")

		want := strings.Join([]string{
			`LISTEN_ADDR port must be an integer from 1 to 65535, got "99999"`,
			`LISTEN_ADDR must bind to a loopback host (127.0.0.1, ::1, or localhost), got "0.0.0.0"`,
			`MAX_CONCURRENT must be an integer from 1 to 10000, got "0"`,
			`REQUESTS_PER_SECOND must be an integer from 1 to 10000, got "-5"`,
			`REQUEST_BURST must be an integer from 1 to 10000, got "10001"`,
			`GIT_REQUEST_MAX_BYTES must be a positive integer in bytes, got "not-a-number"`,
			`GIT_PUSH_MAX_BYTES must be at most 1 GiB, got "1073741825"`,
			`ENABLE_RELEASE_DOWNLOAD must be a boolean (true or false), got "yes"`,
			`ENABLE_LANDING_PAGE must be a boolean (true or false), got "maybe"`,
			`ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true`,
			`ALLOWED_REPOS contains invalid rule "bad1": expected owner/repo or owner/*`,
			`ALLOWED_REPOS contains invalid repository in rule "org/..": expected owner/repo or owner/*`,
			`BLOCKED_REPOS contains invalid owner in rule "*/*": expected owner/repo or owner/*`,
		}, "\n")

		for i := range 20 {
			_, err := loadConfig()
			if err == nil {
				t.Fatalf("iteration %d: expected error, got nil", i)
			}
			if err.Error() != want {
				t.Fatalf("iteration %d:\ngot:\n%s\n\nwant:\n%s", i, err.Error(), want)
			}
			var cfgErr *configError
			if !errors.As(err, &cfgErr) || errors.Unwrap(cfgErr) == nil {
				t.Fatalf("iteration %d: expected wrappable *configError, got %T", i, err)
			}
		}
	})
}

func TestConfigSummary(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cleanConfigEnv(t)
		c, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Join([]string{
			"configuration valid",
			"LISTEN_ADDR=127.0.0.1:8080",
			"MAX_CONCURRENT=8",
			"REQUESTS_PER_SECOND=10",
			"REQUEST_BURST=20",
			"GIT_REQUEST_MAX_BYTES=33554432",
			"GIT_PUSH_MAX_BYTES=134217728",
			"ENABLE_AUTH_PASSTHROUGH=false",
			"ENABLE_PUSH=false",
			"ENABLE_RELEASE_DOWNLOAD=false",
			"ENABLE_ARCHIVE_DOWNLOAD=false",
			"ENABLE_RAW_DOWNLOAD=false",
			"ENABLE_LFS=false",
			"ENABLE_RELEASE_METADATA=false",
			"ENABLE_LANDING_PAGE=true",
			"ALLOWED_REPOS=0 owners, 0 repos",
			"BLOCKED_REPOS=0 owners, 0 repos",
			"REPO_POLICY_MODE=unrestricted",
		}, "\n")
		if got := c.summary(); got != want {
			t.Fatalf("summary() =\n%s\n\nwant:\n%s", got, want)
		}
	})

	t.Run("overrides_and_policy_counts", func(t *testing.T) {
		cleanConfigEnv(t)
		t.Setenv("LISTEN_ADDR", "localhost:18080")
		t.Setenv("MAX_CONCURRENT", "12")
		t.Setenv("REQUESTS_PER_SECOND", "25")
		t.Setenv("REQUEST_BURST", "50")
		t.Setenv("GIT_REQUEST_MAX_BYTES", "1048576")
		t.Setenv("GIT_PUSH_MAX_BYTES", "2097152")
		t.Setenv("ENABLE_AUTH_PASSTHROUGH", "true")
		t.Setenv("ENABLE_PUSH", "true")
		t.Setenv("ENABLE_RELEASE_DOWNLOAD", "true")
		t.Setenv("ENABLE_ARCHIVE_DOWNLOAD", "true")
		t.Setenv("ENABLE_RAW_DOWNLOAD", "true")
		t.Setenv("ENABLE_LFS", "true")
		t.Setenv("ENABLE_RELEASE_METADATA", "true")
		t.Setenv("ENABLE_LANDING_PAGE", "false")
		t.Setenv("ALLOWED_REPOS", "my-org/*,golang/go,git/git")
		t.Setenv("BLOCKED_REPOS", "blocked-org/*,my-org/secret")

		c, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		got := c.summary()
		for _, line := range []string{
			"configuration valid",
			"LISTEN_ADDR=localhost:18080",
			"MAX_CONCURRENT=12",
			"REQUESTS_PER_SECOND=25",
			"REQUEST_BURST=50",
			"GIT_REQUEST_MAX_BYTES=1048576",
			"GIT_PUSH_MAX_BYTES=2097152",
			"ENABLE_AUTH_PASSTHROUGH=true",
			"ENABLE_PUSH=true",
			"ENABLE_RELEASE_DOWNLOAD=true",
			"ENABLE_ARCHIVE_DOWNLOAD=true",
			"ENABLE_RAW_DOWNLOAD=true",
			"ENABLE_LFS=true",
			"ENABLE_RELEASE_METADATA=true",
			"ENABLE_LANDING_PAGE=false",
			"ALLOWED_REPOS=1 owners, 2 repos",
			"BLOCKED_REPOS=1 owners, 1 repos",
			"REPO_POLICY_MODE=allowlist-with-blocklist",
		} {
			if !strings.Contains(got, line) {
				t.Errorf("summary() missing %q:\n%s", line, got)
			}
		}
		if strings.Contains(got, "my-org") || strings.Contains(got, "secret") || strings.Contains(got, "warning:") {
			t.Errorf("summary() should report counts without warnings for non-shadowing rules:\n%s", got)
		}
	})
}

func TestLoadConfigFromEnvFileIsolationAndValidation(t *testing.T) {
	t.Run("isolated_from_ambient_process_env", func(t *testing.T) {
		cleanConfigEnv(t)
		t.Setenv("LISTEN_ADDR", "0.0.0.0:99999")
		t.Setenv("MAX_CONCURRENT", "0")
		t.Setenv("ENABLE_PUSH", "true")
		t.Setenv("ALLOWED_REPOS", "bad-rule")

		path := filepath.Join(t.TempDir(), "gitrelay.env")
		content := strings.Join([]string{
			"# systemd env file",
			"LISTEN_ADDR=127.0.0.1:18080",
			"ALLOWED_REPOS=my-org/*,golang/go",
			"GOMEMLIMIT=128MiB",
			"GOMAXPROCS=2",
		}, "\n") + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}

		c, err := loadConfigFromEnvFile(path)
		if err != nil {
			t.Fatalf("loadConfigFromEnvFile() unexpected err = %v", err)
		}
		if c.Listen != "127.0.0.1:18080" || c.Concurrency != 8 || c.EnablePush {
			t.Fatalf("unexpected config (ambient env leaked?): %+v", c)
		}
		if !c.RepoPolicy.allow("my-org", "any-repo") || !c.RepoPolicy.allow("golang", "go") || c.RepoPolicy.allow("other", "repo") {
			t.Fatalf("unexpected repo policy: %+v", c.RepoPolicy)
		}
	})

	t.Run("combines_unknown_key_and_value_errors", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bad.env")
		content := "ENABLE_RAW=true\nMAX_CONCURRENT=0\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadConfigFromEnvFile(path)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), `unknown configuration key "ENABLE_RAW"`) || !strings.Contains(err.Error(), `MAX_CONCURRENT must be an integer`) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("resolveListenAddrFromEnvFile", func(t *testing.T) {
		dir := t.TempDir()
		setPath := filepath.Join(dir, "set.env")
		if err := os.WriteFile(setPath, []byte("LISTEN_ADDR=127.0.0.1:19090\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		addr, err := resolveListenAddrFromEnvFile(setPath)
		if err != nil || addr != "127.0.0.1:19090" {
			t.Fatalf("resolveListenAddrFromEnvFile(set) = (%q, %v)", addr, err)
		}

		unsetPath := filepath.Join(dir, "unset.env")
		if err := os.WriteFile(unsetPath, []byte("MAX_CONCURRENT=4\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LISTEN_ADDR", "127.0.0.1:29999")
		addr, err = resolveListenAddrFromEnvFile(unsetPath)
		if err != nil || addr != defaultListenAddr {
			t.Fatalf("resolveListenAddrFromEnvFile(unset) = (%q, %v), want %q", addr, err, defaultListenAddr)
		}

		unknownKeysPath := filepath.Join(dir, "rollback.env")
		rollbackContent := "LISTEN_ADDR=127.0.0.1:19091\nFUTURE_FLAG=true\nGOGC=50\nTZ=UTC\n"
		if err := os.WriteFile(unknownKeysPath, []byte(rollbackContent), 0o600); err != nil {
			t.Fatal(err)
		}
		addr, err = resolveListenAddrFromEnvFile(unknownKeysPath)
		if err != nil || addr != "127.0.0.1:19091" {
			t.Fatalf("resolveListenAddrFromEnvFile(unknown keys) = (%q, %v), want 127.0.0.1:19091", addr, err)
		}
		if _, err := loadConfigFromEnvFile(unknownKeysPath); err == nil || !strings.Contains(err.Error(), `unknown configuration key "FUTURE_FLAG"`) {
			t.Fatalf("loadConfigFromEnvFile(unknown keys) err = %v, want unknown key error", err)
		}
	})
}

func TestRepoPolicyShadowingAndEffectiveMode(t *testing.T) {
	for _, tt := range []struct {
		name         string
		allowed      string
		blocked      string
		wantMode     string
		wantShadowed []shadowedRepoRule
		wantWarnings []string
	}{
		{
			name:     "unrestricted",
			wantMode: "unrestricted",
		},
		{
			name:     "allowlist_only",
			allowed:  "my-org/*,golang/go",
			wantMode: "allowlist-only",
		},
		{
			name:     "blocklist_only",
			blocked:  "bad-org/*,other/secret",
			wantMode: "blocklist-only",
		},
		{
			name:     "valid_org_minus_repo_exception",
			allowed:  "my-org/*",
			blocked:  "my-org/secret",
			wantMode: "allowlist-with-blocklist",
		},
		{
			name:     "exact_repo_overlap_partial",
			allowed:  "my-org/app,other/repo",
			blocked:  "my-org/app",
			wantMode: "allowlist-with-blocklist",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "my-org/app", BlockRule: "my-org/app"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/app",
			},
		},
		{
			name:     "exact_repo_overlap_lockout",
			allowed:  "My-Org/App.git",
			blocked:  "my-org/app",
			wantMode: "deny-all",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "my-org/app", BlockRule: "my-org/app"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/app",
				"warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories",
			},
		},
		{
			name:     "owner_wildcard_shadows_repo_lockout",
			allowed:  "my-org/app",
			blocked:  "my-org/*",
			wantMode: "deny-all",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "my-org/app", BlockRule: "my-org/*"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/*",
				"warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories",
			},
		},
		{
			name:     "owner_wildcard_shadows_owner_wildcard_lockout",
			allowed:  "my-org/*",
			blocked:  "my-org/*",
			wantMode: "deny-all",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "my-org/*", BlockRule: "my-org/*"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule my-org/* is shadowed by BLOCKED_REPOS rule my-org/*",
				"warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories",
			},
		},
		{
			name:     "owner_wildcard_precedence_over_exact_block",
			allowed:  "my-org/app",
			blocked:  "my-org/*,my-org/app",
			wantMode: "deny-all",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "my-org/app", BlockRule: "my-org/*"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/*",
				"warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories",
			},
		},
		{
			name:     "org_wildcard_plus_blocked_child_repo_partial",
			allowed:  "my-org/*,my-org/secret",
			blocked:  "my-org/secret",
			wantMode: "allowlist-with-blocklist",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "my-org/secret", BlockRule: "my-org/secret"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule my-org/secret is shadowed by BLOCKED_REPOS rule my-org/secret",
			},
		},
		{
			name:     "multiple_shadowed_rules_sorted_deterministically",
			allowed:  "zeta/app,alpha/*,alpha/one,beta/two,keep/ok",
			blocked:  "alpha/*,zeta/app,beta/*",
			wantMode: "allowlist-with-blocklist",
			wantShadowed: []shadowedRepoRule{
				{AllowRule: "alpha/*", BlockRule: "alpha/*"},
				{AllowRule: "alpha/one", BlockRule: "alpha/*"},
				{AllowRule: "beta/two", BlockRule: "beta/*"},
				{AllowRule: "zeta/app", BlockRule: "zeta/app"},
			},
			wantWarnings: []string{
				"warning: ALLOWED_REPOS rule alpha/* is shadowed by BLOCKED_REPOS rule alpha/*",
				"warning: ALLOWED_REPOS rule alpha/one is shadowed by BLOCKED_REPOS rule alpha/*",
				"warning: ALLOWED_REPOS rule beta/two is shadowed by BLOCKED_REPOS rule beta/*",
				"warning: ALLOWED_REPOS rule zeta/app is shadowed by BLOCKED_REPOS rule zeta/app",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cleanConfigEnv(t)
			if tt.allowed != "" {
				t.Setenv("ALLOWED_REPOS", tt.allowed)
			}
			if tt.blocked != "" {
				t.Setenv("BLOCKED_REPOS", tt.blocked)
			}
			for i := range 10 {
				c, err := loadConfig()
				if err != nil {
					t.Fatalf("iteration %d: loadConfig() unexpected err = %v", i, err)
				}
				if gotMode := c.RepoPolicy.effectiveMode(); gotMode != tt.wantMode {
					t.Fatalf("iteration %d: effectiveMode() = %q, want %q", i, gotMode, tt.wantMode)
				}
				gotShadowed := c.RepoPolicy.shadowedRules()
				if len(gotShadowed) != len(tt.wantShadowed) {
					t.Fatalf("iteration %d: shadowedRules() = %+v, want %+v", i, gotShadowed, tt.wantShadowed)
				}
				for j := range gotShadowed {
					if gotShadowed[j] != tt.wantShadowed[j] {
						t.Fatalf("iteration %d: shadowedRules()[%d] = %+v, want %+v", i, j, gotShadowed[j], tt.wantShadowed[j])
					}
				}
				summary := c.summary()
				if !strings.Contains(summary, "REPO_POLICY_MODE="+tt.wantMode) {
					t.Fatalf("iteration %d: summary() missing REPO_POLICY_MODE=%s:\n%s", i, tt.wantMode, summary)
				}
				var gotWarnings []string
				for line := range strings.SplitSeq(summary, "\n") {
					if strings.HasPrefix(line, "warning: ") {
						gotWarnings = append(gotWarnings, line)
					}
				}
				if len(gotWarnings) != len(tt.wantWarnings) {
					t.Fatalf("iteration %d: warnings = %q, want %q", i, gotWarnings, tt.wantWarnings)
				}
				for j := range gotWarnings {
					if gotWarnings[j] != tt.wantWarnings[j] {
						t.Fatalf("iteration %d: warning[%d] = %q, want %q", i, j, gotWarnings[j], tt.wantWarnings[j])
					}
				}
			}
		})
	}
}

func TestRepoPolicySHA256(t *testing.T) {
	emptySum := fmt.Sprintf("%x", sha256.Sum256(nil))

	cleanConfigEnv(t)
	cEmpty, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := cEmpty.RepoPolicy.allowlistSHA256(); got != emptySum {
		t.Fatalf("empty allowlistSHA256() = %q, want %q", got, emptySum)
	}
	if got := cEmpty.RepoPolicy.blocklistSHA256(); got != emptySum {
		t.Fatalf("empty blocklistSHA256() = %q, want %q", got, emptySum)
	}

	// Order, whitespace, case, .git suffix, and duplicate entries must produce identical digests.
	t.Setenv("ALLOWED_REPOS", "GoLang/Go.git, my-org/* , golang/go, MY-ORG/*,")
	t.Setenv("BLOCKED_REPOS", "Zeta/Beta.GIT , alpha/*")
	c1, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALLOWED_REPOS", "my-org/*,golang/go")
	t.Setenv("BLOCKED_REPOS", "alpha/*,zeta/beta")
	c2, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	wantAllow := fmt.Sprintf("%x", sha256.Sum256([]byte("golang/go,my-org/*")))
	wantBlock := fmt.Sprintf("%x", sha256.Sum256([]byte("alpha/*,zeta/beta")))
	if c1.RepoPolicy.allowlistSHA256() != wantAllow || c2.RepoPolicy.allowlistSHA256() != wantAllow {
		t.Fatalf("allowlistSHA256 mismatch: c1=%q c2=%q want=%q", c1.RepoPolicy.allowlistSHA256(), c2.RepoPolicy.allowlistSHA256(), wantAllow)
	}
	if c1.RepoPolicy.blocklistSHA256() != wantBlock || c2.RepoPolicy.blocklistSHA256() != wantBlock {
		t.Fatalf("blocklistSHA256 mismatch: c1=%q c2=%q want=%q", c1.RepoPolicy.blocklistSHA256(), c2.RepoPolicy.blocklistSHA256(), wantBlock)
	}

	// Replacing a rule within a non-empty list changes the digest.
	t.Setenv("ALLOWED_REPOS", "my-org/*,golang/tools")
	c3, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c3.RepoPolicy.allowlistSHA256() == wantAllow {
		t.Fatalf("expected different allowlistSHA256 after rule replacement, got %q", c3.RepoPolicy.allowlistSHA256())
	}
}
