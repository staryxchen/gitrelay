package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEnvContentValid(t *testing.T) {
	input := "\xef\xbb\xbf" + strings.Join([]string{
		"",
		"   \t  ",
		"# hash comment",
		"  ; semicolon comment",
		"LISTEN_ADDR=127.0.0.1:18080\r",
		"MAX_CONCURRENT = 12   ",
		"ALLOWED_REPOS=my-org/*,golang/go",
		"BLOCKED_REPOS=",
		"ENABLE_PUSH='true'   ",
		`ENABLE_AUTH_PASSTHROUGH="true"	`,
		`ENABLE_LANDING_PAGE="false"`,
		"GOMEMLIMIT=128MiB",
		"GOMAXPROCS=2",
		"# Duplicate key: last wins",
		"MAX_CONCURRENT=16",
	}, "\n")

	got, err := parseEnvContent("test.env", []byte(input), true)
	if err != nil {
		t.Fatalf("parseEnvContent() unexpected err = %v", err)
	}
	want := map[string]string{
		"LISTEN_ADDR":             "127.0.0.1:18080",
		"MAX_CONCURRENT":          "16",
		"ALLOWED_REPOS":           "my-org/*,golang/go",
		"BLOCKED_REPOS":           "",
		"ENABLE_PUSH":             "true",
		"ENABLE_AUTH_PASSTHROUGH": "true",
		"ENABLE_LANDING_PAGE":     "false",
		"GOMEMLIMIT":              "128MiB",
		"GOMAXPROCS":              "2",
	}
	if len(got) != len(want) {
		t.Fatalf("len(got) = %d, want %d: %#v", len(got), len(want), got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("got[%q] = %q, want %q", k, got[k], w)
		}
	}
}

func TestParseEnvValueQuotesAndNoShellExpansion(t *testing.T) {
	for _, tt := range []struct {
		name    string
		raw     string
		want    string
		wantErr string
	}{
		{"empty", "", "", ""},
		{"spaces_only", "   \t ", "", ""},
		{"unquoted_glob", "my-org/*,golang/go", "my-org/*,golang/go", ""},
		{"unquoted_command_sub_literal", "$(id);`whoami`", "$(id);`whoami`", ""},
		{"unquoted_inline_hash_literal", "foo#bar", "foo#bar", ""},
		{"single_quoted_literal", `'my-org/*,$HOME,\n'`, `my-org/*,$HOME,\n`, ""},
		{"single_quoted_empty", `''`, "", ""},
		{"double_quoted_escapes", `"a\"b\\c\$d\te"`, "a\"b\\c$d\te", ""},
		{"double_quoted_unknown_escape_kept", `"\x"`, `\x`, ""},
		{"double_quoted_empty", `""`, "", ""},
		{"unterminated_single", `'secret-value`, "", "unterminated single-quoted value"},
		{"unterminated_double", `"secret-value`, "", "unterminated double-quoted value"},
		{"unterminated_double_trailing_backslash", `"secret-value\`, "", "unterminated double-quoted value"},
		{"trailing_after_single", `'ok' extra`, "", "unexpected characters after closing single quote"},
		{"trailing_after_double", `"ok" extra`, "", "unexpected characters after closing double quote"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseEnvValue(tt.raw)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseEnvValue(%q) err = %v, want %q", tt.raw, err, tt.wantErr)
				}
				if strings.Contains(err.Error(), "secret-value") {
					t.Fatalf("error leaked raw value: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseEnvValue(%q) unexpected err = %v", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("parseEnvValue(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestParseEnvContentErrorsAndNoSecretLeakage(t *testing.T) {
	const secret = "ghp_super_secret_token_do_not_leak"
	input := strings.Join([]string{
		"# line 1 comment",
		"LISTEN_ADDR=127.0.0.1:8080",
		"ENABLE_RAW=true",
		"ALLOW_REPOS=org/*",
		"GITHUB_TOKEN=" + secret,
		"NO_EQUALS_SECRET_" + secret,
		"=" + secret,
		`ALLOWED_REPOS="unterminated_` + secret,
		`BLOCKED_REPOS='unterminated_` + secret,
	}, "\n")

	vals, err := parseEnvContent("/etc/gitrelay/gitrelay.env", []byte(input), true)
	if err == nil {
		t.Fatal("parseEnvContent() expected error, got nil")
	}
	var cfgErr *configError
	if !errors.As(err, &cfgErr) {
		t.Fatalf("expected *configError, got %T: %v", err, err)
	}
	msg := err.Error()
	if strings.Contains(msg, secret) {
		t.Fatalf("error output leaked secret value:\n%s", msg)
	}
	wantLines := []string{
		`/etc/gitrelay/gitrelay.env:3: unknown configuration key "ENABLE_RAW"`,
		`/etc/gitrelay/gitrelay.env:4: unknown configuration key "ALLOW_REPOS"`,
		`/etc/gitrelay/gitrelay.env:5: unknown configuration key "GITHUB_TOKEN"`,
		`/etc/gitrelay/gitrelay.env:6: malformed line: missing '='`,
		`/etc/gitrelay/gitrelay.env:7: malformed line: empty key`,
		`/etc/gitrelay/gitrelay.env:8: ALLOWED_REPOS: unterminated double-quoted value`,
		`/etc/gitrelay/gitrelay.env:9: BLOCKED_REPOS: unterminated single-quoted value`,
	}
	if got := strings.Split(msg, "\n"); strings.Join(got, "\n") != strings.Join(wantLines, "\n") {
		t.Fatalf("parseEnvContent() err =\n%s\n\nwant:\n%s", msg, strings.Join(wantLines, "\n"))
	}
	if vals["LISTEN_ADDR"] != "127.0.0.1:8080" {
		t.Fatalf("valid key not preserved: %#v", vals)
	}
}

func TestParseEnvFileErrors(t *testing.T) {
	t.Run("missing_file", func(t *testing.T) {
		_, err := parseEnvFile(filepath.Join(t.TempDir(), "missing.env"), true)
		if err == nil || !strings.Contains(err.Error(), "missing.env") {
			t.Fatalf("parseEnvFile(missing) err = %v", err)
		}
	})

	t.Run("directory_path", func(t *testing.T) {
		dir := t.TempDir()
		_, err := parseEnvFile(dir, true)
		if err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("parseEnvFile(dir) err = %v", err)
		}
	})

	t.Run("oversized_file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "huge.env")
		data := make([]byte, maxEnvFileBytes+1)
		for i := range data {
			data[i] = '#'
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := parseEnvFile(path, true)
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("parseEnvFile(huge) err = %v", err)
		}
	})
}

func TestParseEnvContentNonStrictIgnoresUnknownKeys(t *testing.T) {
	input := strings.Join([]string{
		"LISTEN_ADDR=127.0.0.1:19090",
		"FUTURE_RELEASE_KEY=enabled",
		"GOGC=50",
		"TZ=UTC",
	}, "\n")

	got, err := parseEnvContent("rollback.env", []byte(input), false)
	if err != nil {
		t.Fatalf("parseEnvContent(strictKeys=false) unexpected err = %v", err)
	}
	if len(got) != 1 || got["LISTEN_ADDR"] != "127.0.0.1:19090" {
		t.Fatalf("got = %#v, want only LISTEN_ADDR", got)
	}

	// Malformed lines and invalid quotes on known keys are still rejected when strictKeys=false.
	bad := "FUTURE_KEY=ok\nNO_EQUALS\nLISTEN_ADDR=\"unterminated\n"
	_, err = parseEnvContent("bad.env", []byte(bad), false)
	if err == nil || !strings.Contains(err.Error(), "missing '='") || !strings.Contains(err.Error(), "unterminated double-quoted value") {
		t.Fatalf("parseEnvContent(bad, strictKeys=false) err = %v", err)
	}
}

func TestIsReadableRegularFile(t *testing.T) {
	dir := t.TempDir()
	regPath := filepath.Join(dir, "gitrelay.env")
	if err := os.WriteFile(regPath, []byte("LISTEN_ADDR=127.0.0.1:8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.env")
	if err := os.Symlink(regPath, linkPath); err != nil {
		t.Fatal(err)
	}

	if !isReadableRegularFile(regPath) {
		t.Fatalf("isReadableRegularFile(%q) = false, want true", regPath)
	}
	if !isReadableRegularFile(linkPath) {
		t.Fatalf("isReadableRegularFile(%q) = false, want true for symlink to regular file", linkPath)
	}
	if isReadableRegularFile(dir) {
		t.Fatalf("isReadableRegularFile(%q) = true, want false for directory", dir)
	}
	if isReadableRegularFile(filepath.Join(dir, "missing.env")) {
		t.Fatal("isReadableRegularFile(missing) = true, want false")
	}
	if isReadableRegularFile(os.DevNull) {
		t.Fatalf("isReadableRegularFile(%q) = true, want false for device file", os.DevNull)
	}
}

func TestParseEnvFileExample(t *testing.T) {
	examplePath := filepath.Join("..", "deploy", "gitrelay.env.example")
	c, err := loadConfigFromEnvFile(examplePath)
	if err != nil {
		t.Fatalf("loadConfigFromEnvFile(%q) unexpected err = %v", examplePath, err)
	}
	if c.Listen != defaultListenAddr {
		t.Fatalf("Listen = %q, want %q", c.Listen, defaultListenAddr)
	}
}
