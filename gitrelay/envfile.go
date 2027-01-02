package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const maxEnvFileBytes = 1 << 20 // 1 MiB

var defaultEnvFilePath = "/etc/gitrelay/gitrelay.env"

var knownConfigKeys = []string{
	"LISTEN_ADDR",
	"MAX_CONCURRENT",
	"REQUESTS_PER_SECOND",
	"REQUEST_BURST",
	"GIT_REQUEST_MAX_BYTES",
	"GIT_PUSH_MAX_BYTES",
	"ENABLE_AUTH_PASSTHROUGH",
	"ENABLE_PUSH",
	"ENABLE_RELEASE_DOWNLOAD",
	"ENABLE_ARCHIVE_DOWNLOAD",
	"ENABLE_RAW_DOWNLOAD",
	"ENABLE_LFS",
	"ENABLE_RELEASE_METADATA",
	"ENABLE_LANDING_PAGE",
	"ALLOWED_REPOS",
	"BLOCKED_REPOS",
}

var allowedEnvFileKeys = func() map[string]struct{} {
	m := make(map[string]struct{}, len(knownConfigKeys)+2)
	for _, k := range knownConfigKeys {
		m[k] = struct{}{}
	}
	// Standard Go runtime tuning keys used alongside service variables in deploy/gitrelay.service.
	m["GOMEMLIMIT"] = struct{}{}
	m["GOMAXPROCS"] = struct{}{}
	return m
}()

func hasAnyConfigEnv(lookup func(string) (string, bool)) bool {
	for _, key := range knownConfigKeys {
		if _, ok := lookup(key); ok {
			return true
		}
	}
	return false
}

func isReadableRegularFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular()
}

// parseEnvFile reads and parses a systemd-style EnvironmentFile without shell execution,
// variable expansion, or glob expansion. When strictKeys is true, unknown keys are rejected;
// when false, unknown keys are ignored. Syntax and unknown-key errors never include raw values.
func parseEnvFile(path string, strictKeys bool) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read env file %q: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat env file %q: %w", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("read env file %q: path is a directory", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEnvFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read env file %q: %w", path, err)
	}
	if len(data) > maxEnvFileBytes {
		return nil, fmt.Errorf("read env file %q: file exceeds %d bytes", path, maxEnvFileBytes)
	}
	return parseEnvContent(path, data, strictKeys)
}

func parseEnvContent(path string, data []byte, strictKeys bool) (map[string]string, error) {
	content := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	values := make(map[string]string)
	var errs []error

	lines := strings.Split(content, "\n")
	for i, rawLine := range lines {
		lineNum := i + 1
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" || trimmed[0] == '#' || trimmed[0] == ';' {
			continue
		}
		rawKey, rawVal, ok := strings.Cut(trimmed, "=")
		if !ok {
			errs = append(errs, fmt.Errorf("%s:%d: malformed line: missing '='", path, lineNum))
			continue
		}
		key := strings.TrimRight(rawKey, " \t")
		if key == "" {
			errs = append(errs, fmt.Errorf("%s:%d: malformed line: empty key", path, lineNum))
			continue
		}
		if _, allowed := allowedEnvFileKeys[key]; !allowed {
			if strictKeys {
				errs = append(errs, fmt.Errorf("%s:%d: unknown configuration key %q", path, lineNum, key))
			}
			continue
		}
		val, err := parseEnvValue(rawVal)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s:%d: %s: %w", path, lineNum, key, err))
			continue
		}
		values[key] = val
	}
	if len(errs) > 0 {
		return values, &configError{err: errors.Join(errs...)}
	}
	return values, nil
}

func parseEnvValue(raw string) (string, error) {
	trimmed := strings.TrimLeft(raw, " \t")
	if trimmed == "" {
		return "", nil
	}
	switch trimmed[0] {
	case '\'':
		return parseSingleQuotedValue(trimmed[1:])
	case '"':
		return parseDoubleQuotedValue(trimmed[1:])
	default:
		return strings.TrimRight(trimmed, " \t"), nil
	}
}

func parseSingleQuotedValue(s string) (string, error) {
	val, rest, ok := strings.Cut(s, "'")
	if !ok {
		return "", errors.New("unterminated single-quoted value")
	}
	if strings.Trim(rest, " \t") != "" {
		return "", errors.New("unexpected characters after closing single quote")
	}
	return val, nil
}

func parseDoubleQuotedValue(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
			if i >= len(s) {
				return "", errors.New("unterminated double-quoted value")
			}
			switch s[i] {
			case '"', '\\', '$':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte('\\')
				b.WriteByte(s[i])
			}
		case '"':
			if strings.Trim(s[i+1:], " \t") != "" {
				return "", errors.New("unexpected characters after closing double quote")
			}
			return b.String(), nil
		default:
			b.WriteByte(s[i])
		}
	}
	return "", errors.New("unterminated double-quoted value")
}
