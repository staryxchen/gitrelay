package main

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("GITRELAY_COVER_CHILD") == "1" {
		os.Args = append([]string{os.Args[0]}, strings.Fields(os.Getenv("GITRELAY_COVER_ARGS"))...)
		main()
	}
	os.Exit(m.Run())
}

func runCommand(t *testing.T, cmd *exec.Cmd, afterStart func(*os.Process)) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if afterStart != nil {
		afterStart(cmd.Process)
	}
	err := cmd.Wait()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatal(err)
	return -1, stdout.String(), stderr.String()
}

func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func waitForHealthz(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("http://%s/healthz not ready: %v", addr, err)
			}
			t.Fatalf("http://%s/healthz not ready: status %d", addr, resp.StatusCode)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func runCoverChild(t *testing.T, args string, extra []string, afterStart func(*os.Process)) (int, string, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	env := os.Environ()
	for _, kv := range append([]string{"GITRELAY_COVER_CHILD=1", "GITRELAY_COVER_ARGS=" + args}, extra...) {
		key, _, _ := strings.Cut(kv, "=")
		prefix := key + "="
		dst := make([]string, 0, len(env)+1)
		for _, existing := range env {
			if !strings.HasPrefix(existing, prefix) {
				dst = append(dst, existing)
			}
		}
		env = append(dst, kv)
	}
	cmd.Env = env
	return runCommand(t, cmd, afterStart)
}

func TestHealthcheckURL(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{"127.0.0.1:8080", "http://127.0.0.1:8080/healthz", true},
		{"127.0.0.1:18080", "http://127.0.0.1:18080/healthz", true},
		{"[::1]:9090", "http://[::1]:9090/healthz", true},
		{"localhost:9090", "http://localhost:9090/healthz", true},
		{"", "", false},
		{"bad", "", false},
		{":8080", "", false},
		{"0.0.0.0:8080", "", false},
		{"[::]:8080", "", false},
		{"10.0.0.1:8080", "", false},
		{"example.com:8080", "", false},
		{"127.0.0.1:", "", false},
		{"127.0.0.1:0", "", false},
		{"127.0.0.1:-1", "", false},
		{"127.0.0.1:65536", "", false},
		{"127.0.0.1:70000", "", false},
		{"127.0.0.1:abc", "", false},
	} {
		got, err := healthcheckURL(tt.in)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("healthcheckURL(%q) = (%q, %v), want (%q, ok=%v)", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

func TestParseCommand(t *testing.T) {
	for _, tt := range []struct {
		args    []string
		want    parsedCLI
		wantErr string
	}{
		{nil, parsedCLI{cmd: cmdServe}, ""},
		{[]string{}, parsedCLI{cmd: cmdServe}, ""},
		{[]string{"check-config"}, parsedCLI{cmd: cmdCheckConfig}, ""},
		{[]string{"check-config", "--help"}, parsedCLI{cmd: cmdCheckConfig, help: true}, ""},
		{[]string{"check-config", "-h"}, parsedCLI{cmd: cmdCheckConfig, help: true}, ""},
		{[]string{"check-config", "--env-file", "/etc/gitrelay/gitrelay.env"}, parsedCLI{cmd: cmdCheckConfig, envFile: "/etc/gitrelay/gitrelay.env"}, ""},
		{[]string{"check-config", "--env-file=/etc/gitrelay/gitrelay.env"}, parsedCLI{cmd: cmdCheckConfig, envFile: "/etc/gitrelay/gitrelay.env"}, ""},
		{[]string{"healthcheck"}, parsedCLI{cmd: cmdHealthcheck}, ""},
		{[]string{"healthcheck", "--help"}, parsedCLI{cmd: cmdHealthcheck, help: true}, ""},
		{[]string{"healthcheck", "-h"}, parsedCLI{cmd: cmdHealthcheck, help: true}, ""},
		{[]string{"healthcheck", "--env-file", "/etc/gitrelay/gitrelay.env"}, parsedCLI{cmd: cmdHealthcheck, envFile: "/etc/gitrelay/gitrelay.env"}, ""},
		{[]string{"healthcheck", "--env-file=/etc/gitrelay/gitrelay.env"}, parsedCLI{cmd: cmdHealthcheck, envFile: "/etc/gitrelay/gitrelay.env"}, ""},
		{[]string{"--version"}, parsedCLI{cmd: cmdVersion}, ""},
		{[]string{"version"}, parsedCLI{cmd: cmdVersion}, ""},
		{[]string{"--help"}, parsedCLI{cmd: cmdHelp}, ""},
		{[]string{"-h"}, parsedCLI{cmd: cmdHelp}, ""},
		{[]string{"help"}, parsedCLI{cmd: cmdHelp}, ""},
		{[]string{"-v"}, parsedCLI{}, "unknown flag: -v\n" + cliUsage},
		{[]string{"-version"}, parsedCLI{}, "unknown flag: -version\n" + cliUsage},
		{[]string{"--env-file", "/etc/gitrelay/gitrelay.env"}, parsedCLI{}, "unknown flag: --env-file\n" + cliUsage},
		{[]string{"serve"}, parsedCLI{}, "unknown command: serve\n" + cliUsage},
		{[]string{"check-config", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + checkConfigUsage},
		{[]string{"check-config", "--unknown"}, parsedCLI{}, "unknown flag: --unknown\n" + checkConfigUsage},
		{[]string{"check-config", "--env-file"}, parsedCLI{}, "flag requires a value: --env-file\n" + checkConfigUsage},
		{[]string{"check-config", "--env-file="}, parsedCLI{}, "flag requires a non-empty value: --env-file\n" + checkConfigUsage},
		{[]string{"check-config", "--env-file", ""}, parsedCLI{}, "flag requires a non-empty value: --env-file\n" + checkConfigUsage},
		{[]string{"check-config", "--env-file", "a.env", "--env-file", "b.env"}, parsedCLI{}, "duplicate flag: --env-file\n" + checkConfigUsage},
		{[]string{"healthcheck", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + healthcheckUsage},
		{[]string{"healthcheck", "--unknown"}, parsedCLI{}, "unknown flag: --unknown\n" + healthcheckUsage},
		{[]string{"healthcheck", "--env-file"}, parsedCLI{}, "flag requires a value: --env-file\n" + healthcheckUsage},
		{[]string{"healthcheck", "--env-file="}, parsedCLI{}, "flag requires a non-empty value: --env-file\n" + healthcheckUsage},
		{[]string{"--version", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + cliUsage},
		{[]string{"version", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + cliUsage},
		{[]string{"--help", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + cliUsage},
		{[]string{"-h", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + cliUsage},
		{[]string{"help", "extra"}, parsedCLI{}, "unexpected argument: extra\n" + cliUsage},
	} {
		got, err := parseCommand(tt.args)
		if tt.wantErr != "" {
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("parseCommand(%q) err = %v, want %q", tt.args, err, tt.wantErr)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("parseCommand(%q) = (%+v, %v), want (%+v, nil)", tt.args, got, err, tt.want)
		}
	}
}

func TestCLIHelpContent(t *testing.T) {
	if strings.Contains(cliUsage, "Environment:") {
		t.Fatalf("cliUsage should remain concise, got %q", cliUsage)
	}
	if !strings.Contains(cliUsage, "check-config") {
		t.Fatalf("cliUsage missing check-config: %q", cliUsage)
	}
	commandsPart, envSection, ok := strings.Cut(cliHelp, "\nEnvironment:\n")
	if !ok {
		t.Fatalf("cliHelp missing Environment section:\n%s", cliHelp)
	}
	if !strings.Contains(commandsPart, "check-config") {
		t.Fatalf("cliHelp Commands section missing check-config:\n%s", commandsPart)
	}
	wantVars := []struct {
		name   string
		tokens []string
	}{
		{"LISTEN_ADDR", []string{"127.0.0.1:8080", "127.0.0.1", "::1", "localhost", "1-65535"}},
		{"MAX_CONCURRENT", []string{"default 8", "1-10000"}},
		{"REQUESTS_PER_SECOND", []string{"default 10", "1-10000"}},
		{"REQUEST_BURST", []string{"default 20", "1-10000"}},
		{"GIT_REQUEST_MAX_BYTES", []string{"default 33554432", "1 GiB"}},
		{"GIT_PUSH_MAX_BYTES", []string{"default 134217728", "1 GiB"}},
		{"ENABLE_AUTH_PASSTHROUGH", []string{"default false"}},
		{"ENABLE_PUSH", []string{"default false", "ENABLE_AUTH_PASSTHROUGH=true"}},
		{"ENABLE_RELEASE_DOWNLOAD", []string{"default false"}},
		{"ENABLE_ARCHIVE_DOWNLOAD", []string{"default false"}},
		{"ENABLE_RAW_DOWNLOAD", []string{"default false"}},
		{"ENABLE_LFS", []string{"default false"}},
		{"ENABLE_RELEASE_METADATA", []string{"default false"}},
		{"ENABLE_LANDING_PAGE", []string{"default true"}},
		{"ALLOWED_REPOS", []string{"owner/*", "owner/repo"}},
		{"BLOCKED_REPOS", []string{"owner/*", "owner/repo", "ALLOWED_REPOS"}},
	}
	lines := strings.Split(envSection, "\n")
	if len(lines) != len(wantVars) {
		t.Fatalf("Environment section has %d lines, want %d:\n%s", len(lines), len(wantVars), envSection)
	}
	for i, want := range wantVars {
		line := lines[i]
		if !strings.HasPrefix(strings.TrimSpace(line), want.name+" ") {
			t.Errorf("line %d = %q, want entry for %s in canonical order", i, line, want.name)
		}
		for _, tok := range want.tokens {
			if !strings.Contains(line, tok) {
				t.Errorf("%s help line %q missing %q", want.name, line, tok)
			}
		}
	}
}

func TestResolveBuildInfoAndString(t *testing.T) {
	if readBuildInfo() == nil {
		t.Fatal("readBuildInfo() = nil")
	}
	const sha = "ba17b5c6e5f955ecca2f934455391465344b22c2"
	cleanBI := &debug.BuildInfo{
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: sha},
			{Key: "vcs.modified", Value: "false"},
			{Key: "vcs.time", Value: "2026-11-27T14:50:50Z"},
		},
	}
	dirtyBI := &debug.BuildInfo{
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: sha},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	emptyRevBI := &debug.BuildInfo{
		Settings: []debug.BuildSetting{
			{Key: "vcs.modified", Value: "true"},
		},
	}

	for _, tt := range []struct {
		name            string
		ver, rev, built string
		bi              *debug.BuildInfo
		want            buildInfo
		wantStr         string
	}{
		{
			name:    "defaults without buildinfo",
			ver:     "dev",
			rev:     "",
			built:   "unknown",
			bi:      nil,
			want:    buildInfo{Version: "dev", Commit: "unknown", BuildTime: "unknown"},
			wantStr: "gitrelay dev (commit unknown, built unknown)",
		},
		{
			name:    "whitespace falls back",
			ver:     "  ",
			rev:     "\t",
			built:   " ",
			bi:      emptyRevBI,
			want:    buildInfo{Version: "dev", Commit: "unknown", BuildTime: "unknown"},
			wantStr: "gitrelay dev (commit unknown, built unknown)",
		},
		{
			name:    "clean vcs fallback ignores vcs.time",
			ver:     "dev",
			rev:     "",
			built:   "unknown",
			bi:      cleanBI,
			want:    buildInfo{Version: "dev", Commit: sha, BuildTime: "unknown"},
			wantStr: "gitrelay dev (commit " + sha + ", built unknown)",
		},
		{
			name:    "explicit unknown commit not clobbered by vcs",
			ver:     "dev",
			rev:     "unknown",
			built:   "unknown",
			bi:      cleanBI,
			want:    buildInfo{Version: "dev", Commit: "unknown", BuildTime: "unknown"},
			wantStr: "gitrelay dev (commit unknown, built unknown)",
		},
		{
			name:    "dirty vcs fallback",
			ver:     "",
			rev:     "",
			built:   "",
			bi:      dirtyBI,
			want:    buildInfo{Version: "dev", Commit: sha + "-dirty", BuildTime: "unknown"},
			wantStr: "gitrelay dev (commit " + sha + "-dirty, built unknown)",
		},
		{
			name:    "explicit ldflags preserved verbatim",
			ver:     " v1.2.3 ",
			rev:     " 0123456789abcdef0123456789abcdef01234567 ",
			built:   " 2026-11-27T15:00:00Z ",
			bi:      dirtyBI,
			want:    buildInfo{Version: "v1.2.3", Commit: "0123456789abcdef0123456789abcdef01234567", BuildTime: "2026-11-27T15:00:00Z"},
			wantStr: "gitrelay v1.2.3 (commit 0123456789abcdef0123456789abcdef01234567, built 2026-11-27T15:00:00Z)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveBuildInfo(tt.ver, tt.rev, tt.built, tt.bi)
			if got != tt.want {
				t.Fatalf("resolveBuildInfo() = %+v, want %+v", got, tt.want)
			}
			if got.String() != tt.wantStr {
				t.Fatalf("String() = %q, want %q", got.String(), tt.wantStr)
			}
		})
	}
}

func TestRunCLI(t *testing.T) {
	info := buildInfo{
		Version:   "v0.1.0",
		Commit:    "0123456789abcdef0123456789abcdef01234567",
		BuildTime: "2026-11-27T15:00:00Z",
	}
	wantLine := "gitrelay v0.1.0 (commit 0123456789abcdef0123456789abcdef01234567, built 2026-11-27T15:00:00Z)\n"

	t.Run("version and --version match and ignore invalid LISTEN_ADDR", func(t *testing.T) {
		t.Setenv("LISTEN_ADDR", "invalid")
		var outFlag, errFlag bytes.Buffer
		codeFlag := runCLI(
			[]string{"--version"},
			&outFlag,
			&errFlag,
			info,
			func(string) (string, string, error) { return "", "", errors.New("unexpected check-config call") },
			func(string) error { return checkHealth(resolveListenAddr()) },
			func() error {
				_, err := loadConfig()
				return err
			},
		)
		if codeFlag != 0 || outFlag.String() != wantLine || errFlag.Len() != 0 {
			t.Fatalf("--version = (code=%d, stdout=%q, stderr=%q)", codeFlag, outFlag.String(), errFlag.String())
		}

		var outSub, errSub bytes.Buffer
		codeSub := runCLI(
			[]string{"version"},
			&outSub,
			&errSub,
			info,
			func(string) (string, string, error) { return "", "", errors.New("unexpected check-config call") },
			func(string) error { return errors.New("unexpected healthcheck call") },
			func() error { return errors.New("unexpected server call") },
		)
		if codeSub != 0 || outSub.String() != outFlag.String() || errSub.Len() != 0 {
			t.Fatalf("version = (code=%d, stdout=%q, stderr=%q)", codeSub, outSub.String(), errSub.String())
		}
	})

	t.Run("help, --help, and -h print usage to stdout and ignore invalid LISTEN_ADDR", func(t *testing.T) {
		t.Setenv("LISTEN_ADDR", "invalid")
		for _, arg := range []string{"--help", "-h", "help"} {
			var stdout, stderr bytes.Buffer
			called := false
			code := runCLI(
				[]string{arg},
				&stdout,
				&stderr,
				info,
				func(string) (string, string, error) { called = true; return "", "", nil },
				func(string) error { called = true; return checkHealth(resolveListenAddr()) },
				func() error {
					called = true
					_, err := loadConfig()
					return err
				},
			)
			if code != 0 || called || stdout.String() != cliHelp+"\n" || stderr.Len() != 0 {
				t.Fatalf("%s = (code=%d, called=%v, stdout=%q, stderr=%q)", arg, code, called, stdout.String(), stderr.String())
			}
		}
	})

	t.Run("subcommand help exits 0 and writes focused usage to stdout", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"check-config", "--help"}, checkConfigHelp + "\n"},
			{[]string{"check-config", "-h"}, checkConfigHelp + "\n"},
			{[]string{"healthcheck", "--help"}, healthcheckHelp + "\n"},
			{[]string{"healthcheck", "-h"}, healthcheckHelp + "\n"},
		} {
			var stdout, stderr bytes.Buffer
			called := false
			code := runCLI(
				tc.args,
				&stdout,
				&stderr,
				info,
				func(string) (string, string, error) { called = true; return "", "", nil },
				func(string) error { called = true; return nil },
				func() error { called = true; return nil },
			)
			if code != 0 || called || stdout.String() != tc.want || stderr.Len() != 0 {
				t.Fatalf("runCLI(%q) = (code=%d, called=%v, stdout=%q, stderr=%q)", tc.args, code, called, stdout.String(), stderr.String())
			}
		}
	})

	t.Run("unknown arguments exit 2 and report offending token plus usage on stderr", func(t *testing.T) {
		for _, tc := range []struct {
			args    []string
			wantErr string
		}{
			{[]string{"--unknown"}, "unknown flag: --unknown\n" + cliUsage + "\n"},
			{[]string{"check-config", "--unknown"}, "unknown flag: --unknown\n" + checkConfigUsage + "\n"},
			{[]string{"check-config", "extra"}, "unexpected argument: extra\n" + checkConfigUsage + "\n"},
			{[]string{"healthcheck", "--unknown"}, "unknown flag: --unknown\n" + healthcheckUsage + "\n"},
			{[]string{"version", "extra"}, "unexpected argument: extra\n" + cliUsage + "\n"},
			{[]string{"--help", "extra"}, "unexpected argument: extra\n" + cliUsage + "\n"},
			{[]string{"-h", "extra"}, "unexpected argument: extra\n" + cliUsage + "\n"},
			{[]string{"help", "extra"}, "unexpected argument: extra\n" + cliUsage + "\n"},
		} {
			var stdout, stderr bytes.Buffer
			called := false
			code := runCLI(
				tc.args,
				&stdout,
				&stderr,
				info,
				func(string) (string, string, error) { called = true; return "", "", nil },
				func(string) error { called = true; return nil },
				func() error { called = true; return nil },
			)
			if code != 2 || called || stdout.Len() != 0 || stderr.String() != tc.wantErr {
				t.Fatalf("runCLI(%q) = (code=%d, called=%v, stdout=%q, stderr=%q), want stderr=%q", tc.args, code, called, stdout.String(), stderr.String(), tc.wantErr)
			}
		}
	})

	t.Run("check-config, healthcheck, and server propagate status codes and envFile", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		var gotEnvFile string
		if code := runCLI([]string{"check-config", "--env-file", "/tmp/a.env"}, &stdout, &stderr, info, func(envFile string) (string, string, error) {
			gotEnvFile = envFile
			return "configuration valid", "", nil
		}, func(string) error { return errors.New("boom") }, func() error { return errors.New("boom") }); code != 0 || gotEnvFile != "/tmp/a.env" || stdout.String() != "configuration valid\n" || stderr.Len() != 0 {
			t.Fatalf("check-config ok = (code=%d, envFile=%q, stdout=%q, stderr=%q)", code, gotEnvFile, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"check-config"}, &stdout, &stderr, info, func(string) (string, string, error) {
			return "configuration valid", "note: hint", nil
		}, func(string) error { return nil }, func() error { return nil }); code != 0 || stdout.String() != "configuration valid\n" || stderr.String() != "note: hint\n" {
			t.Fatalf("check-config hint = (code=%d, stdout=%q, stderr=%q)", code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"check-config"}, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", &configError{err: errors.New("bad config")} }, func(string) error { return nil }, func() error { return nil }); code != exitCodeConfig || stdout.Len() != 0 || stderr.String() != "bad config\n" {
			t.Fatalf("check-config config fail = (code=%d, stdout=%q, stderr=%q), want (%d, \"\", \"bad config\\n\")", code, stdout.String(), stderr.String(), exitCodeConfig)
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"check-config", "--env-file", "/tmp/missing.env"}, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", errors.New("read failed") }, func(string) error { return nil }, func() error { return nil }); code != 1 || stdout.Len() != 0 || stderr.String() != "read failed\n" {
			t.Fatalf("check-config io fail = (code=%d, stdout=%q, stderr=%q), want (1, \"\", \"read failed\\n\")", code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		gotEnvFile = ""
		if code := runCLI([]string{"healthcheck", "--env-file=/tmp/b.env"}, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", errors.New("boom") }, func(envFile string) error {
			gotEnvFile = envFile
			return nil
		}, func() error { return errors.New("boom") }); code != 0 || gotEnvFile != "/tmp/b.env" || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("healthcheck ok = (code=%d, envFile=%q, stdout=%q, stderr=%q)", code, gotEnvFile, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"healthcheck"}, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", nil }, func(string) error { return errors.New("down") }, func() error { return nil }); code != 1 || stdout.Len() != 0 || stderr.String() != "down\n" {
			t.Fatalf("healthcheck fail = (code=%d, stdout=%q, stderr=%q), want (1, \"\", \"down\\n\")", code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(nil, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", errors.New("boom") }, func(string) error { return errors.New("down") }, func() error { return nil }); code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("serve ok = (code=%d, stdout=%q, stderr=%q), want (0, \"\", \"\")", code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(nil, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", nil }, func(string) error { return nil }, func() error { return errors.New("bind failed") }); code != 1 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("serve runtime fail = (code=%d, stdout=%q, stderr=%q), want (1, \"\", \"\")", code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(nil, &stdout, &stderr, info, func(string) (string, string, error) { return "", "", nil }, func(string) error { return nil }, func() error { return &configError{err: errors.New("invalid env")} }); code != exitCodeConfig || stdout.Len() != 0 || stderr.String() != "invalid env\n" {
			t.Fatalf("serve config fail = (code=%d, stdout=%q, stderr=%q), want (%d, \"\", \"invalid env\\n\")", code, stdout.String(), stderr.String(), exitCodeConfig)
		}
	})
}

func TestVersionLDFlags(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "gitrelay")
	const (
		injVer   = "v1.2.3"
		injSHA   = "0123456789abcdef0123456789abcdef01234567"
		injBuilt = "2026-11-27T15:00:00Z"
		wantOut  = "gitrelay v1.2.3 (commit 0123456789abcdef0123456789abcdef01234567, built 2026-11-27T15:00:00Z)\n"
	)
	ldflags := "-X main.version=" + injVer + " -X main.commit=" + injSHA + " -X main.buildTime=" + injBuilt
	build := exec.Command("go", "build", "-ldflags="+ldflags, "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build -ldflags failed: %v\n%s", err, out)
	}

	for _, arg := range []string{"--version", "version"} {
		stdout, stderr, exitCode := execBinary(t, bin, []string{"LISTEN_ADDR=invalid"}, arg)
		if exitCode != 0 || stdout != wantOut || stderr != "" {
			t.Fatalf("%s = (code=%d, stdout=%q, stderr=%q), want (0, %q, \"\")", arg, exitCode, stdout, stderr, wantOut)
		}
	}

	for _, badArgs := range [][]string{{"--unknown-flag"}, {"version", "extra"}} {
		stdout, stderr, exitCode := execBinary(t, bin, nil, badArgs...)
		if exitCode != 2 || stdout != "" || stderr == "" {
			t.Fatalf("%q = (code=%d, stdout=%q, stderr=%q), want exit 2 and stderr", badArgs, exitCode, stdout, stderr)
		}
	}
}

func execBinary(t *testing.T, bin string, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	code, stdout, stderr := runCommand(t, cmd, nil)
	return stdout, stderr, code
}

func TestChildProcess(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "help"} {
		code, stdout, stderr := runCoverChild(t, arg, []string{"LISTEN_ADDR=not-a-valid-addr"}, nil)
		if code != 0 || stdout != cliHelp+"\n" || stderr != "" {
			t.Fatalf("%s = (code=%d, stdout=%q, stderr=%q), want (0, cliHelp, \"\")", arg, code, stdout, stderr)
		}
	}

	code, stdout, stderr := runCoverChild(t, "--help extra", nil, nil)
	wantHelpExtraErr := "unexpected argument: extra\n" + cliUsage + "\n"
	if code != 2 || stdout != "" || stderr != wantHelpExtraErr {
		t.Fatalf("--help extra = (code=%d, stdout=%q, stderr=%q), want (2, \"\", %q)", code, stdout, stderr, wantHelpExtraErr)
	}

	code, stdout, stderr = runCoverChild(t, "check-config --help", nil, nil)
	if code != 0 || stdout != checkConfigHelp+"\n" || stderr != "" {
		t.Fatalf("check-config --help = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "healthcheck --help", nil, nil)
	if code != 0 || stdout != healthcheckHelp+"\n" || stderr != "" {
		t.Fatalf("healthcheck --help = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "check-config --unknown", nil, nil)
	wantUnknownFlag := "unknown flag: --unknown\n" + checkConfigUsage + "\n"
	if code != 2 || stdout != "" || stderr != wantUnknownFlag {
		t.Fatalf("check-config --unknown = (code=%d, stdout=%q, stderr=%q), want stderr=%q", code, stdout, stderr, wantUnknownFlag)
	}

	envDir := t.TempDir()
	validEnv := filepath.Join(envDir, "valid.env")
	if err := os.WriteFile(validEnv, []byte("LISTEN_ADDR=127.0.0.1:18080\nALLOWED_REPOS=my-org/*,golang/go\nGOMEMLIMIT=128MiB\nGOMAXPROCS=2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCoverChild(t, "check-config --env-file "+validEnv, []string{"LISTEN_ADDR=0.0.0.0:99999", "MAX_CONCURRENT=0"}, nil)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "configuration valid\n") || !strings.Contains(stdout, "LISTEN_ADDR=127.0.0.1:18080\n") || !strings.Contains(stdout, "ALLOWED_REPOS=1 owners, 1 repos\n") {
		t.Fatalf("check-config --env-file valid = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	badKeyEnv := filepath.Join(envDir, "badkey.env")
	if err := os.WriteFile(badKeyEnv, []byte("ENABLE_RAW=secret_val_123\nALLOW_REPOS=org/*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCoverChild(t, "check-config --env-file="+badKeyEnv, nil, nil)
	if code != exitCodeConfig || stdout != "" || !strings.Contains(stderr, `unknown configuration key "ENABLE_RAW"`) || !strings.Contains(stderr, `unknown configuration key "ALLOW_REPOS"`) || strings.Contains(stderr, "secret_val_123") {
		t.Fatalf("check-config --env-file badkey = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	missingEnv := filepath.Join(envDir, "missing.env")
	code, stdout, stderr = runCoverChild(t, "check-config --env-file "+missingEnv, nil, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, missingEnv) {
		t.Fatalf("check-config --env-file missing = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	hcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok\n")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(hcSrv.Close)
	hcEnv := filepath.Join(envDir, "hc.env")
	if err := os.WriteFile(hcEnv, []byte("LISTEN_ADDR="+strings.TrimPrefix(hcSrv.URL, "http://")+"\nFUTURE_KEY=true\nGOGC=50\nTZ=UTC\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCoverChild(t, "healthcheck --env-file "+hcEnv, []string{"LISTEN_ADDR=0.0.0.0:99999"}, nil)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("healthcheck --env-file ok = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "healthcheck --env-file "+missingEnv, nil, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, missingEnv) {
		t.Fatalf("healthcheck --env-file missing = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "healthcheck", []string{"LISTEN_ADDR=not-a-valid-addr"}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "invalid LISTEN_ADDR") {
		t.Fatalf("healthcheck invalid addr = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "healthcheck", []string{"LISTEN_ADDR="}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "invalid LISTEN_ADDR") {
		t.Fatalf("healthcheck empty addr = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	closed := reserveLoopbackAddr(t)
	code, stdout, stderr = runCoverChild(t, "healthcheck", []string{"LISTEN_ADDR=" + closed}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, closed) {
		t.Fatalf("healthcheck closed = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busyLn.Close() })
	code, stdout, stderr = runCoverChild(t, "check-config", []string{"LISTEN_ADDR=" + busyLn.Addr().String(), "MAX_CONCURRENT=12", "ALLOWED_REPOS=my-org/*,golang/go"}, nil)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "configuration valid\n") || !strings.Contains(stdout, "LISTEN_ADDR="+busyLn.Addr().String()+"\n") || !strings.Contains(stdout, "MAX_CONCURRENT=12\n") || !strings.Contains(stdout, "ALLOWED_REPOS=1 owners, 1 repos\n") || !strings.Contains(stdout, "REPO_POLICY_MODE=allowlist-only\n") {
		t.Fatalf("check-config valid = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "check-config", []string{"ALLOWED_REPOS=my-org/app", "BLOCKED_REPOS=my-org/*"}, nil)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "REPO_POLICY_MODE=deny-all\n") || !strings.Contains(stdout, "warning: ALLOWED_REPOS rule my-org/app is shadowed by BLOCKED_REPOS rule my-org/*\n") || !strings.Contains(stdout, "warning: all ALLOWED_REPOS rules are shadowed by BLOCKED_REPOS; relay denies all repositories\n") {
		t.Fatalf("check-config shadowed deny-all = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "check-config", []string{"ALLOWED_REPOS=my-org/*", "BLOCKED_REPOS=my-org/secret"}, nil)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "REPO_POLICY_MODE=allowlist-with-blocklist\n") || strings.Contains(stdout, "warning:") {
		t.Fatalf("check-config valid exception = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "check-config", []string{"LISTEN_ADDR=0.0.0.0:8080", "MAX_CONCURRENT=0", "REQUEST_BURST=10001", "ENABLE_PUSH=true"}, nil)
	wantMultiErr := strings.Join([]string{
		`LISTEN_ADDR must bind to a loopback host (127.0.0.1, ::1, or localhost), got "0.0.0.0"`,
		`MAX_CONCURRENT must be an integer from 1 to 10000, got "0"`,
		`REQUEST_BURST must be an integer from 1 to 10000, got "10001"`,
		`ENABLE_PUSH requires ENABLE_AUTH_PASSTHROUGH=true`,
	}, "\n") + "\n"
	if code != exitCodeConfig || stdout != "" || stderr != wantMultiErr {
		t.Fatalf("check-config invalid = (code=%d, stdout=%q, stderr=%q), want stderr=%q", code, stdout, stderr, wantMultiErr)
	}

	code, stdout, stderr = runCoverChild(t, "", []string{"LISTEN_ADDR=0.0.0.0:8080"}, nil)
	if code != exitCodeConfig || !strings.Contains(stdout, `"msg":"service stopped"`) || !strings.Contains(stdout, "loopback") || stderr != "LISTEN_ADDR must bind to a loopback host (127.0.0.1, ::1, or localhost), got \"0.0.0.0\"\n" {
		t.Fatalf("listen = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runCoverChild(t, "", []string{"LISTEN_ADDR=0.0.0.0:8080", "MAX_CONCURRENT=0", "REQUEST_BURST=10001", "ENABLE_PUSH=true"}, nil)
	if code != exitCodeConfig || !strings.Contains(stdout, `"msg":"service stopped"`) || stderr != wantMultiErr {
		t.Fatalf("serve multi-invalid = (code=%d, stdout=%q, stderr=%q), want stderr=%q", code, stdout, stderr, wantMultiErr)
	}

	addr := reserveLoopbackAddr(t)
	code, stdout, stderr = runCoverChild(t, "", []string{
		"LISTEN_ADDR=" + addr,
		"GIT_PUSH_MAX_BYTES=67108864",
		"ALLOWED_REPOS=My-Org/*,GoLang/Go.git",
		"BLOCKED_REPOS=My-Org/Secret-Repo",
	}, func(p *os.Process) {
		waitForHealthz(t, addr, 3*time.Second)
		if sigErr := p.Signal(syscall.SIGTERM); sigErr != nil {
			t.Fatal(sigErr)
		}
	})
	wantAllowDigest := repoRulesSHA256(map[string]struct{}{"my-org": {}}, map[string]struct{}{"golang/go": {}})
	wantBlockDigest := repoRulesSHA256(nil, map[string]struct{}{"my-org/secret-repo": {}})
	if code != 0 || !strings.Contains(stdout, "service started") || !strings.Contains(stdout, `"raw_download_enabled":false`) || !strings.Contains(stdout, `"release_metadata_enabled":false`) || !strings.Contains(stdout, `"landing_page_enabled":true`) || !strings.Contains(stdout, `"git_push_max_bytes":67108864`) || !strings.Contains(stdout, `"repo_allowlist_sha256":"`+wantAllowDigest+`"`) || !strings.Contains(stdout, `"repo_blocklist_sha256":"`+wantBlockDigest+`"`) || stderr != "" {
		t.Fatalf("serve = (code=%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}
	for _, secret := range []string{"my-org", "golang/go", "secret-repo"} {
		if strings.Contains(strings.ToLower(stdout), secret) {
			t.Fatalf("startup log leaked raw repository policy rule %q: %s", secret, stdout)
		}
	}
}

func TestCheckConfigDefaultEnvFileHint(t *testing.T) {
	origDefault := defaultEnvFilePath
	t.Cleanup(func() { defaultEnvFilePath = origDefault })

	envPath := filepath.Join(t.TempDir(), "gitrelay.env")
	if err := os.WriteFile(envPath, []byte("LISTEN_ADDR=127.0.0.1:18080\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("prints_hint_when_no_process_env_and_default_file_readable", func(t *testing.T) {
		cleanConfigEnv(t)
		defaultEnvFilePath = envPath
		summary, hint, err := checkConfig("")
		if err != nil {
			t.Fatalf("checkConfig() unexpected err = %v", err)
		}
		if !strings.Contains(summary, "configuration valid") {
			t.Fatalf("summary = %q", summary)
		}
		if !strings.Contains(hint, "--env-file "+envPath) || !strings.Contains(hint, "defaults") {
			t.Fatalf("hint = %q, want suggestion for --env-file %s", hint, envPath)
		}
	})

	t.Run("no_hint_when_process_env_is_set", func(t *testing.T) {
		cleanConfigEnv(t)
		defaultEnvFilePath = envPath
		t.Setenv("MAX_CONCURRENT", "4")
		_, hint, err := checkConfig("")
		if err != nil {
			t.Fatalf("checkConfig() unexpected err = %v", err)
		}
		if hint != "" {
			t.Fatalf("unexpected hint = %q", hint)
		}
	})

	t.Run("no_hint_when_default_file_missing", func(t *testing.T) {
		cleanConfigEnv(t)
		defaultEnvFilePath = filepath.Join(t.TempDir(), "absent.env")
		_, hint, err := checkConfig("")
		if err != nil {
			t.Fatalf("checkConfig() unexpected err = %v", err)
		}
		if hint != "" {
			t.Fatalf("unexpected hint = %q", hint)
		}
	})

	t.Run("no_hint_when_env_file_flag_used", func(t *testing.T) {
		cleanConfigEnv(t)
		defaultEnvFilePath = envPath
		summary, hint, err := checkConfig(envPath)
		if err != nil {
			t.Fatalf("checkConfig(envPath) unexpected err = %v", err)
		}
		if !strings.Contains(summary, "LISTEN_ADDR=127.0.0.1:18080") || hint != "" {
			t.Fatalf("summary=%q hint=%q", summary, hint)
		}
	})
}

func TestCheckHealth(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	}))
	t.Cleanup(okSrv.Close)
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(badSrv.Close)
	emptyBodySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(emptyBodySrv.Close)
	wrongBodySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(wrongBodySrv.Close)
	oversizedBodySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n"+strings.Repeat("x", 64))
	}))
	t.Cleanup(oversizedBodySrv.Close)
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, okSrv.URL+"/healthz", http.StatusFound)
	}))
	t.Cleanup(redirectSrv.Close)
	truncatedBodySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
			}
		}
	}))
	t.Cleanup(truncatedBodySrv.Close)
	closed := reserveLoopbackAddr(t)
	for _, tt := range []struct {
		name string
		addr string
		ok   bool
	}{
		{"empty", "", false},
		{"bad", "bad", false},
		{"non_loopback", "0.0.0.0:8080", false},
		{"closed", closed, false},
		{"status", strings.TrimPrefix(badSrv.URL, "http://"), false},
		{"empty_body", strings.TrimPrefix(emptyBodySrv.URL, "http://"), false},
		{"wrong_body", strings.TrimPrefix(wrongBodySrv.URL, "http://"), false},
		{"oversized_body", strings.TrimPrefix(oversizedBodySrv.URL, "http://"), false},
		{"truncated_body", strings.TrimPrefix(truncatedBodySrv.URL, "http://"), false},
		{"redirect", strings.TrimPrefix(redirectSrv.URL, "http://"), false},
		{"ok", strings.TrimPrefix(okSrv.URL, "http://"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := checkHealth(tt.addr)
			if (err == nil) != tt.ok {
				t.Fatalf("checkHealth(%q) err=%v", tt.addr, err)
			}
		})
	}
	t.Run("ignores_http_proxy", func(t *testing.T) {
		var proxyCalled atomic.Bool
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyCalled.Store(true)
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(proxySrv.Close)
		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("http_proxy", proxySrv.URL)
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		if err := checkHealth(strings.TrimPrefix(okSrv.URL, "http://")); err != nil {
			t.Fatalf("checkHealth with HTTP_PROXY set failed: %v", err)
		}
		if proxyCalled.Load() {
			t.Fatal("checkHealth contacted HTTP_PROXY instead of connecting directly")
		}
	})
}

func TestRunBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	t.Setenv("LISTEN_ADDR", ln.Addr().String())
	if err := run(slog.New(slog.NewJSONHandler(io.Discard, nil)), buildInfo{}); err == nil {
		t.Fatal("busy port accepted")
	}
}

type acceptFailListener struct{}

func (acceptFailListener) Accept() (net.Conn, error) {
	return nil, errors.New("accept failed")
}

func (acceptFailListener) Close() error { return nil }

func (acceptFailListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

func TestAcceptFailure(t *testing.T) {
	origListen := listenFn
	t.Cleanup(func() {
		listenFn = origListen
	})
	listenFn = func(string, string) (net.Listener, error) { return acceptFailListener{}, nil }
	t.Setenv("LISTEN_ADDR", "127.0.0.1:8080")
	err := run(slog.New(slog.NewJSONHandler(io.Discard, nil)), buildInfo{})
	if err == nil || !strings.Contains(err.Error(), "accept failed") {
		t.Fatalf("err=%v", err)
	}
	if errAfterShutdown(http.ErrServerClosed) != nil {
		t.Fatal("errAfterShutdown(ErrServerClosed) != nil")
	}
	other := errors.New("still open")
	if got := errAfterShutdown(other); got != other {
		t.Fatalf("errAfterShutdown=%v", got)
	}
}

func TestShutdownTimeout(t *testing.T) {
	origTimeout := shutdownTimeout
	t.Cleanup(func() {
		shutdownTimeout = origTimeout
	})
	shutdownTimeout = 200 * time.Millisecond
	addr := reserveLoopbackAddr(t)
	t.Setenv("LISTEN_ADDR", addr)
	var logs bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(slog.New(slog.NewJSONHandler(&logs, nil)), buildInfo{})
	}()
	waitForHealthz(t, addr, 3*time.Second)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: "+addr+"\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	proc, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("run err=%v logs=%s", err, logs.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not return")
	}
	if !strings.Contains(logs.String(), "graceful shutdown timed out") {
		t.Fatal(logs.String())
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, err = conn.Read(make([]byte, 8))
	var netErr net.Error
	if err == nil || (errors.As(err, &netErr) && netErr.Timeout()) {
		t.Fatalf("held conn read err=%v", err)
	}
}
