package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testConfig() config {
	return config{
		Concurrency:       8,
		RequestsPerSec:    10000,
		Burst:             10000,
		GitRequestBytes:   1024,
		GitPushBytes:      2048,
		EnableLandingPage: true,
	}
}

func localUpstream(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	return localTLSUpstream(t, false, handler)
}

func http2Upstream(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	return localTLSUpstream(t, true, handler)
}

func localTLSUpstream(t *testing.T, http2 bool, handler http.HandlerFunc) *http.Client {
	t.Helper()
	upstream := httptest.NewUnstartedServer(handler)
	upstream.EnableHTTP2 = http2
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	local, _ := url.Parse(upstream.URL)
	tr := upstream.Client().Transport.(*http.Transport).Clone()
	tr.DisableCompression = true
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			clone := r.Clone(r.Context())
			u := *r.URL
			u.Host, u.Scheme = local.Host, local.Scheme
			clone.URL = &u
			clone.Host = r.URL.Host
			resp, err := tr.RoundTrip(clone)
			if resp != nil {
				resp.Request = r
			}
			return resp, err
		}),
	}
}

func proxyRequest(t *testing.T, h http.Handler, method, path string, headers http.Header, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	maps.Copy(r.Header, headers)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, r)
	return out
}

const (
	infoRefsPath             = "/https://github.com/o/r.git/info/refs?service=git-upload-pack"
	uploadPackPath           = "/https://github.com/o/r.git/git-upload-pack"
	sentinelToken            = "ghp_sentinel"
	sentinelEncoded          = "eC1hY2Nlc3MtdG9rZW46Z2hwX3NlbnRpbmVs"
	sentinelAuthorization    = "Basic " + sentinelEncoded
	multiEndpointGitBody     = "0000"
	multiEndpointReleaseBody = "release-data"
	multiEndpointArchiveBody = "archive-data"
)

func newMultiEndpointUpstream(t *testing.T, wantAuth string) *http.Client {
	t.Helper()
	return localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != allowedUpstreamHost {
			t.Errorf("upstream host = %q, want canonical %q", r.Host, allowedUpstreamHost)
		}
		switch r.URL.Path {
		case "/o/r.git/info/refs":
			if wantAuth != "" && r.Header.Get("Authorization") != wantAuth {
				t.Errorf("Authorization = %q, want %q", r.Header.Get("Authorization"), wantAuth)
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = io.WriteString(w, multiEndpointGitBody)
		case "/o/r/releases/download/v1/app.tar.gz", "/o/r/releases/latest/download/app.tar.gz":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(multiEndpointReleaseBody)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, multiEndpointReleaseBody)
			}
		case "/o/r/archive/refs/heads/main.tar.gz":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(multiEndpointArchiveBody)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, multiEndpointArchiveBody)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func assertAbortAndUpstreamError(t *testing.T, h http.Handler, run func()) {
	t.Helper()
	func() {
		defer func() {
			if rec := recover(); rec != http.ErrAbortHandler {
				t.Fatalf("panic=%v, want http.ErrAbortHandler", rec)
			}
		}()
		run()
	}()
	metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_upstream_errors_total 1\n") {
		t.Fatalf("metrics missing upstream error count:\n%s", metrics.Body.String())
	}
}

func newExhaustedRateLimitHandler(t *testing.T, client *http.Client) http.Handler {
	t.Helper()
	cfg := testConfig()
	cfg.EnableReleaseDownload = true
	cfg.RequestsPerSec = 1
	cfg.Burst = 1
	h := newHandler(cfg, handlerOptions{Client: client})
	if rec := proxyRequest(t, h, http.MethodGet, "/invalid", nil, ""); rec.Code != http.StatusBadRequest { // exhaust burst
		t.Fatalf("exhaust burst request returned %d, want 400", rec.Code)
	}
	return h
}

func scriptUpstream(status int, respHdr http.Header, body string, saw func(*http.Request)) *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if saw != nil {
				saw(r)
			}
			hdr := make(http.Header, len(respHdr))
			for key, values := range respHdr {
				hdr[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
			}
			return &http.Response{
				StatusCode: status, Header: hdr, Body: io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)), Request: r,
			}, nil
		}),
	}
}

func newTestLogger() (*slog.Logger, *bytes.Buffer) {
	var logs bytes.Buffer
	return slog.New(slog.NewJSONHandler(&logs, nil)), &logs
}

func noUpstreamClient(t *testing.T, calls *atomic.Int64) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		if calls != nil {
			calls.Add(1)
		}
		t.Error("unexpected upstream call")
		return nil, errors.New("unexpected upstream call")
	})}
}

func errorClient(err error) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, err
	})}
}

func readerClient(contentType string, contentLength int64, body io.Reader) *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var hdr http.Header
			if contentType != "" {
				hdr = http.Header{"Content-Type": {contentType}}
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        hdr,
				Body:          io.NopCloser(body),
				ContentLength: contentLength,
				Request:       r,
			}, nil
		}),
	}
}

func chunkedStreamClient(totalSize, chunkSize int, contentType string) *http.Client {
	chunk := bytes.Repeat([]byte("x"), chunkSize)
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {contentType}},
				Body:          io.NopCloser(&chunkedReader{remaining: totalSize, chunkSize: chunkSize, chunk: chunk}),
				ContentLength: int64(totalSize),
				Request:       r,
			}, nil
		}),
	}
}

func TestProxyStripsCredentialsAndForwardsCompressionOpaquely(t *testing.T) {
	var gzBody bytes.Buffer
	gzw := gzip.NewWriter(&gzBody)
	io.WriteString(gzw, "compressed-refs")
	gzw.Close()
	wantRaw := gzBody.Bytes()

	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
			r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Referer") != "" ||
			r.Header.Get("Range") != "" || r.Header.Get("X-Secret") != "" ||
			r.Header.Get("Content-Encoding") != "" {
			t.Error("disallowed request headers forwarded")
		}
		if r.Header.Get("Accept-Encoding") != "deflate, gzip" {
			t.Errorf("Accept-Encoding = %q, want deflate, gzip", r.Header.Get("Accept-Encoding"))
		}
		if r.URL.Path != "/o/r.git/info/refs" {
			t.Errorf("upstream path = %q, want canonical /o/r.git/info/refs", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Set-Cookie", "session=secret")
		w.Header().Set("Connection", "X-Secret")
		w.Header().Set("X-Secret", "upstream-secret")
		w.Write(wantRaw)
	})
	logger, logs := newTestLogger()
	h := newHandler(testConfig(), handlerOptions{
		Client: client,
		Logger: logger,
	})
	headers := http.Header{
		"Authorization": {"Bearer secret"}, "Cookie": {"session=secret"},
		"Proxy-Authorization": {"Basic secret"}, "Referer": {"https://internal.example"},
		"Range": {"bytes=0-3"}, "Connection": {"X-Secret"}, "X-Secret": {"request-secret"},
		"Accept-Encoding": {"deflate, gzip"}, "Content-Encoding": {"gzip"},
	}
	got := proxyRequest(t, h, "GET", "/https://github.com/o/r/info/refs?service=git-upload-pack", headers, "")
	if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), wantRaw) {
		t.Fatalf("code=%d body=%x want=%x", got.Code, got.Body.Bytes(), wantRaw)
	}
	if got.Header().Get("Content-Encoding") != "gzip" || got.Header().Get("Content-Type") != "application/x-git-upload-pack-advertisement" {
		t.Fatal("git response headers lost", got.Header())
	}
	if got.Header().Get("X-Secret") != "" || got.Header().Get("Set-Cookie") != "" {
		t.Fatal("unsafe response headers forwarded", got.Header())
	}
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal("invalid json log", err, logs.String())
	}
	if entry["action"] != "info_refs" || entry["repo"] != "o/r" || entry["upstream_ms"] == nil {
		t.Fatalf("missing observability fields: %v", entry)
	}
}

func TestUnknownLengthStream(t *testing.T) {
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		io.WriteString(w, "chunked")
	})
	h := newHandler(testConfig(), handlerOptions{Client: client})
	out := proxyRequest(t, h, "GET", infoRefsPath, nil, "")
	if out.Code != 200 || out.Body.String() != "chunked" {
		t.Fatal("unknown-length stream changed", out.Code, out.Body.String())
	}
}

func TestRejectRedirectAndRedactLogs(t *testing.T) {
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://github.com/o/new.git/info/refs?sig=TOPSECRET")
		w.WriteHeader(302)
	})
	logger, logs := newTestLogger()
	h := newHandler(testConfig(), handlerOptions{
		Client: client,
		Logger: logger,
	})
	out := proxyRequest(t, h, "GET", infoRefsPath, nil, "")
	blob := logs.String() + out.Body.String() + out.Header().Get("Location")
	if out.Code != 502 || strings.Contains(blob, "TOPSECRET") || strings.Contains(blob, "new.git") ||
		!strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) ||
		strings.Contains(logs.String(), `upstream_redirect_loop`) {
		t.Fatal("redirect not rejected or log leaked", out.Code, logs.String(), out.Body.String(), out.Header())
	}
}

func TestEndpointsMethodsMetricsAndLimits(t *testing.T) {
	noUpstream := noUpstreamClient(t, nil)
	now := time.Unix(1700000000, 0)
	h := newHandler(testConfig(), handlerOptions{
		Client: noUpstream,
		Now:    func() time.Time { return now },
	})
	for _, method := range []string{http.MethodConnect, http.MethodPut, http.MethodDelete, http.MethodHead} {
		out := proxyRequest(t, h, method, infoRefsPath, nil, "")
		if out.Code != http.StatusMethodNotAllowed || out.Header().Get("Allow") != "GET, POST" {
			t.Fatalf("%s returned %d Allow=%q", method, out.Code, out.Header().Get("Allow"))
		}
	}
	if out := proxyRequest(t, h, "GET", "/healthz", nil, ""); out.Code != 200 || out.Body.String() != "ok\n" {
		t.Fatal("healthz failed", out.Code, out.Body.String())
	}
	if out := proxyRequest(t, h, "GET", "/https://github.com/o/r/archive/refs/heads/main.zip", nil, ""); out.Code != http.StatusForbidden {
		t.Fatalf("disabled archive path returned %d, want 403", out.Code)
	}
	if out := proxyRequest(t, h, "GET", "/https://github.com/o/r/tree/main", nil, ""); out.Code != http.StatusBadRequest {
		t.Fatalf("unsupported path returned %d, want 400", out.Code)
	}
	now = now.Add(42 * time.Second)
	metrics := proxyRequest(t, h, "GET", "/metrics", nil, "")
	if metrics.Code != 200 ||
		!strings.Contains(metrics.Body.String(), "gitrelay_rejected_method_total 4\n") ||
		!strings.Contains(metrics.Body.String(), "gitrelay_uptime_seconds 42\n") ||
		!strings.Contains(metrics.Body.String(), "gitrelay_active_requests 0\n") {
		t.Fatal("unexpected metrics output", metrics.Code, metrics.Body.String())
	}

	entered, release := make(chan struct{}), make(chan struct{})
	blockingClient := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, "0000")
	})
	c := testConfig()
	c.Concurrency = 1
	concHandler := newHandler(c, handlerOptions{Client: blockingClient})
	var firstCode int
	var wg sync.WaitGroup
	wg.Go(func() {
		firstCode = proxyRequest(t, concHandler, "GET", infoRefsPath, nil, "").Code
	})
	<-entered
	if out := proxyRequest(t, concHandler, "GET", infoRefsPath, nil, ""); out.Code != 429 {
		t.Fatalf("concurrency limit not enforced: got %d", out.Code)
	}
	if out := proxyRequest(t, concHandler, "GET", "/metrics", nil, ""); out.Code != http.StatusOK ||
		!strings.Contains(out.Body.String(), "gitrelay_active_requests 1\n") ||
		!strings.Contains(out.Body.String(), "gitrelay_rejected_concurrency_total 1\n") {
		t.Fatalf("metrics during concurrency saturation: code=%d\n%s", out.Code, out.Body.String())
	}
	close(release)
	wg.Wait()
	if firstCode != 200 {
		t.Fatalf("first in-flight request failed: %d", firstCode)
	}

	rateNow := time.Unix(1700000000, 0)
	rateCfg := config{Concurrency: 8, RequestsPerSec: 1, Burst: 1, GitRequestBytes: 1024}
	rateHandler := newHandler(rateCfg, handlerOptions{
		Client: noUpstream,
		Now:    func() time.Time { return rateNow },
	})
	if out := proxyRequest(t, rateHandler, "GET", "/invalid", nil, ""); out.Code != http.StatusBadRequest {
		t.Fatalf("initial burst request failed: %d", out.Code)
	}
	if out := proxyRequest(t, rateHandler, "GET", "/invalid", nil, ""); out.Code != http.StatusTooManyRequests {
		t.Fatalf("rate limit not enforced: got %d", out.Code)
	}
	if out := proxyRequest(t, rateHandler, "GET", "/metrics", nil, ""); out.Code != http.StatusOK ||
		!strings.Contains(out.Body.String(), "gitrelay_rejected_rate_limit_total 1\n") {
		t.Fatalf("metrics during rate-limit exhaustion: code=%d\n%s", out.Code, out.Body.String())
	}
	if out := proxyRequest(t, rateHandler, "POST", "/metrics", nil, ""); out.Code != http.StatusMethodNotAllowed || out.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST /metrics during rate-limit exhaustion: got %d allow=%q, want 405 GET", out.Code, out.Header().Get("Allow"))
	}
	if out := proxyRequest(t, rateHandler, "GET", "/metrics", nil, ""); out.Code != http.StatusOK ||
		!strings.Contains(out.Body.String(), "gitrelay_rejected_rate_limit_total 1\n") ||
		!strings.Contains(out.Body.String(), "gitrelay_rejected_method_total 1\n") {
		t.Fatalf("metrics after POST /metrics during rate-limit exhaustion: code=%d\n%s", out.Code, out.Body.String())
	}
	rateNow = rateNow.Add(time.Second)
	if out := proxyRequest(t, rateHandler, "GET", "/invalid", nil, ""); out.Code != http.StatusBadRequest {
		t.Fatalf("refilled token rejected: %d", out.Code)
	}
}

func TestOperationalEndpointsPreRateLimitDispatch(t *testing.T) {
	noUpstream := noUpstreamClient(t, nil)
	disallowedMethods := []string{
		http.MethodPost,
		http.MethodHead,
		http.MethodPut,
		http.MethodDelete,
		http.MethodOptions,
		http.MethodConnect,
	}
	operationalPaths := []string{"/healthz", "/metrics"}

	configs := []struct {
		name  string
		setup func(*config)
	}{
		{
			name:  "default",
			setup: func(*config) {},
		},
		{
			name: "release_download",
			setup: func(c *config) {
				c.EnableReleaseDownload = true
			},
		},
		{
			name: "archive_download",
			setup: func(c *config) {
				c.EnableArchiveDownload = true
			},
		},
		{
			name: "raw_download",
			setup: func(c *config) {
				c.EnableRawDownload = true
			},
		},
		{
			name: "release_metadata",
			setup: func(c *config) {
				c.EnableReleaseMetadata = true
			},
		},
		{
			name: "all_optional_flags",
			setup: func(c *config) {
				c.EnableReleaseDownload = true
				c.EnableArchiveDownload = true
				c.EnableRawDownload = true
				c.EnableReleaseMetadata = true
			},
		},
	}

	checkSecurityHeaders := func(t *testing.T, rec *httptest.ResponseRecorder, label string) {
		t.Helper()
		for k, want := range map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "default-src 'none'; sandbox",
			"Referrer-Policy":         "no-referrer",
			"Cache-Control":           "private, no-store",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Fatalf("%s missing/wrong header %s=%q, want %q", label, k, got, want)
			}
		}
	}

	for _, tc := range configs {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1700000000, 0)
			cfg := config{Concurrency: 8, RequestsPerSec: 1, Burst: 1, GitRequestBytes: 1024}
			tc.setup(&cfg)
			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{
				Client: noUpstream,
				Logger: logger,
				Now:    func() time.Time { return now },
			})

			// Non-GET probes with tokens available must return 405 with Allow: GET
			// and must not consume rate-limit tokens or reach parseTarget.
			var rejectedCount int
			for _, path := range operationalPaths {
				for _, method := range disallowedMethods {
					logs.Reset()
					rec := proxyRequest(t, h, method, path, nil, "")
					if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
						t.Fatalf("%s %s: status=%d allow=%q, want 405 %q", method, path, rec.Code, rec.Header().Get("Allow"), http.MethodGet)
					}
					checkSecurityHeaders(t, rec, method+" "+path)
					if !strings.Contains(logs.String(), `"error_kind":"method_not_allowed"`) {
						t.Fatalf("%s %s: expected error_kind=method_not_allowed in log: %s", method, path, logs.String())
					}
					rejectedCount++
				}
			}

			// The single initial burst token must still be intact for a non-operational request.
			if rec := proxyRequest(t, h, http.MethodGet, "/invalid", nil, ""); rec.Code != http.StatusBadRequest {
				t.Fatalf("expected burst token intact (400), got %d", rec.Code)
			}
			// Bucket is now exhausted: another non-operational request must return 429.
			if rec := proxyRequest(t, h, http.MethodGet, "/invalid", nil, ""); rec.Code != http.StatusTooManyRequests {
				t.Fatalf("expected rate-limit exhaustion (429), got %d", rec.Code)
			}

			// During rate-limit exhaustion, GET /healthz and GET /metrics still succeed with 200.
			if rec := proxyRequest(t, h, http.MethodGet, "/healthz", nil, ""); rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
				t.Fatalf("GET /healthz during exhaustion: status=%d body=%q", rec.Code, rec.Body.String())
			} else {
				checkSecurityHeaders(t, rec, "GET /healthz")
			}

			// During rate-limit exhaustion, non-GET operational probes still return 405 with Allow: GET (not 429).
			for _, path := range operationalPaths {
				for _, method := range disallowedMethods {
					rec := proxyRequest(t, h, method, path, nil, "")
					if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
						t.Fatalf("exhausted %s %s: status=%d allow=%q, want 405 %q", method, path, rec.Code, rec.Header().Get("Allow"), http.MethodGet)
					}
					rejectedCount++
				}
			}

			metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
			if metrics.Code != http.StatusOK {
				t.Fatalf("GET /metrics during exhaustion: status=%d", metrics.Code)
			}
			checkSecurityHeaders(t, metrics, "GET /metrics")
			wantRejectedMethod := fmt.Sprintf("gitrelay_rejected_method_total %d\n", rejectedCount)
			if !strings.Contains(metrics.Body.String(), wantRejectedMethod) ||
				!strings.Contains(metrics.Body.String(), "gitrelay_rejected_rate_limit_total 1\n") {
				t.Fatalf("unexpected metrics:\n%s", metrics.Body.String())
			}
		})
	}
}

func TestGitUploadPackGzipAndBodyLimits(t *testing.T) {
	var calls atomic.Int64
	var sawGzip atomic.Bool
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if r.Method == "POST" && r.Header.Get("Content-Encoding") == "gzip" {
			sawGzip.Store(true)
			if string(body) != "raw-gzip-payload" {
				t.Errorf("gzip body modified: %q", string(body))
			}
		} else if r.Method == "POST" && string(body) != "0000" {
			t.Error("git request body changed", string(body))
		}
		if r.Header.Get("Git-Protocol") != "version=2" {
			t.Error("git protocol header lost")
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		w.Header().Set("Content-Length", "4")
		io.WriteString(w, "0000")
	})
	h := newHandler(testConfig(), handlerOptions{Client: client})
	hdr := http.Header{"Content-Type": {"application/x-git-upload-pack-request"}, "Git-Protocol": {"version=2"}}
	if out := proxyRequest(t, h, "GET", infoRefsPath, hdr, ""); out.Code != 200 || out.Body.String() != "0000" {
		t.Fatal("info/refs failed", out.Code, out.Body.String())
	}
	if out := proxyRequest(t, h, "POST", uploadPackPath, hdr, "0000"); out.Code != 200 || out.Body.String() != "0000" {
		t.Fatal("identity POST failed", out.Code, out.Body.String())
	}
	gzHdr := hdr.Clone()
	gzHdr.Set("Content-Encoding", "gzip")
	if out := proxyRequest(t, h, "POST", "/https://github.com/o/r/git-upload-pack", gzHdr, "raw-gzip-payload"); out.Code != 200 {
		t.Fatalf("gzip POST rejected: %d %s", out.Code, out.Body.String())
	}
	if !sawGzip.Load() || calls.Load() != 3 {
		t.Fatalf("sawGzip=%v calls=%d", sawGzip.Load(), calls.Load())
	}
	brHdr := hdr.Clone()
	brHdr.Set("Content-Encoding", "br")
	if out := proxyRequest(t, h, "POST", uploadPackPath, brHdr, "0000"); out.Code != 415 {
		t.Fatal("unsupported content-encoding accepted", out.Code)
	}
	if out := proxyRequest(t, h, "POST", uploadPackPath, hdr, strings.Repeat("x", 1025)); out.Code != 413 {
		t.Fatal("git body limit not enforced", out.Code)
	}
	if out := proxyRequest(t, h, "POST", uploadPackPath, nil, "0000"); out.Code != 415 {
		t.Fatal("git content type not enforced", out.Code)
	}
	if out := proxyRequest(t, h, "POST", "/https://github.com/o/r.git/git-receive-pack", hdr, "0000"); out.Code != http.StatusForbidden {
		t.Fatalf("push returned %d, want 403", out.Code)
	}
}

func TestInterruptedUpstreamAborts(t *testing.T) {
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "short")
	})
	h := newHandler(testConfig(), handlerOptions{Client: client})
	assertAbortAndUpstreamError(t, h, func() {
		proxyRequest(t, h, "GET", infoRefsPath, nil, "")
	})
}

func TestCancellationReachesUpstream(t *testing.T) {
	started, cancelled := make(chan struct{}), make(chan struct{})
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(cancelled)
	})
	h := newHandler(testConfig(), handlerOptions{Client: client})
	proxy := httptest.NewServer(h)
	defer proxy.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", proxy.URL+infoRefsPath, nil)
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	resp.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream not cancelled")
	}
}

func TestLargeStreamWithoutWholeObjectBuffer(t *testing.T) {
	const size = 8 << 20
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		w.Header().Set("Content-Length", fmt.Sprint(size))
		chunk := make([]byte, 32<<10)
		for range size / len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	h := newHandler(testConfig(), handlerOptions{Client: client})
	proxy := httptest.NewServer(h)
	defer proxy.Close()
	req, _ := http.NewRequest("POST", proxy.URL+uploadPackPath, strings.NewReader("0000"))
	req.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil || n != size {
		t.Fatal("large stream truncated", n, err)
	}
}

func TestAuthPassthroughHeaders(t *testing.T) {
	challenges := []string{`Basic realm="GitHub"`, `Bearer realm="GitHub"`}
	upstreamHdr := http.Header{"WWW-Authenticate": challenges, "Set-Cookie": {"session=secret"}}
	clientHeaders := http.Header{
		"Authorization": {sentinelAuthorization}, "Cookie": {"session=secret"},
		"Proxy-Authorization": {"Basic secret"}, "Referer": {"https://internal.example"},
	}
	for _, tt := range []struct {
		name                                string
		allow, hop, wantAuth, wantChallenge bool
		upstreamStatus, wantStatus          int
		wantBody, wantErrorKind             string
	}{
		{"disabled", false, false, false, false, http.StatusUnauthorized, http.StatusForbidden, errAuthPassthroughDisabled.Error() + "\n", "feature_disabled"},
		{"challenge", true, false, true, true, http.StatusUnauthorized, http.StatusUnauthorized, "body", ""},
		{"ok", true, false, true, false, http.StatusOK, http.StatusOK, "body", ""},
		{"forbidden", true, false, true, false, http.StatusForbidden, http.StatusForbidden, "body", ""},
		{"server_error", true, false, true, false, http.StatusInternalServerError, http.StatusInternalServerError, "body", "upstream_5xx"},
		{"connection_hop", true, true, false, false, http.StatusOK, http.StatusOK, "body", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := scriptUpstream(tt.upstreamStatus, upstreamHdr, "body", func(r *http.Request) {
				gotAuth := r.Header.Values("Authorization")
				switch {
				case tt.wantAuth && (len(gotAuth) != 1 || gotAuth[0] != sentinelAuthorization):
					t.Errorf("Authorization = %#v", gotAuth)
				case !tt.wantAuth && len(gotAuth) != 0:
					t.Errorf("Authorization = %#v", gotAuth)
				}
				if r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Referer") != "" {
					t.Error("stripped request headers forwarded")
				}
			})
			cfg := testConfig()
			cfg.AuthPassthrough = tt.allow
			logger, logs := newTestLogger()
			hdr := clientHeaders.Clone()
			if tt.hop {
				hdr.Set("Connection", "Authorization")
			}
			got := proxyRequest(t, newHandler(cfg, handlerOptions{Client: client, Logger: logger}), "GET", infoRefsPath, hdr, "")
			if got.Code != tt.wantStatus || got.Body.String() != tt.wantBody {
				t.Fatalf("code=%d body=%q, want code=%d body=%q", got.Code, got.Body.String(), tt.wantStatus, tt.wantBody)
			}
			vals := got.Header().Values("WWW-Authenticate")
			if tt.wantChallenge {
				if len(vals) != 2 || vals[0] != challenges[0] || vals[1] != challenges[1] {
					t.Fatalf("WWW-Authenticate = %#v", vals)
				}
			} else if len(vals) != 0 {
				t.Fatalf("WWW-Authenticate = %#v", vals)
			}
			if got.Header().Get("Set-Cookie") != "" || got.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("Set-Cookie=%q Cache-Control=%q", got.Header().Get("Set-Cookie"), got.Header().Get("Cache-Control"))
			}
			text := logs.String()
			if tt.wantErrorKind != "" {
				if !strings.Contains(text, `"error_kind":"`+tt.wantErrorKind+`"`) {
					t.Fatalf("logs missing error_kind=%q: %s", tt.wantErrorKind, text)
				}
			} else if strings.Contains(text, `"error_kind":"feature_disabled"`) {
				t.Fatalf("unexpected feature_disabled error_kind in logs: %s", text)
			}
			assertNoSentinel(t, text, got)
		})
	}
}

func TestObjectDownload401NotRewrittenWhenAuthPassthroughDisabled(t *testing.T) {
	const upstreamBody = "upstream unauthorized"
	for _, tt := range []struct {
		name string
		path string
	}{
		{"release_download", "/https://github.com/o/r/releases/download/v1/app.tar.gz"},
		{"archive_download", "/https://github.com/o/r/archive/refs/tags/v1.tar.gz"},
		{"lfs_object_download", "/https://objects.githubusercontent.com/lfs/object-1?sig=test"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := scriptUpstream(
				http.StatusUnauthorized,
				http.Header{"WWW-Authenticate": {`Basic realm="GitHub"`}},
				upstreamBody,
				func(r *http.Request) {
					if r.Header.Get("Authorization") != "" {
						t.Errorf("Authorization unexpectedly forwarded: %q", r.Header.Get("Authorization"))
					}
				},
			)
			cfg := testConfig()
			cfg.AuthPassthrough = false
			cfg.EnableReleaseDownload = true
			cfg.EnableArchiveDownload = true
			cfg.EnableLFS = true
			logger, logs := newTestLogger()
			got := proxyRequest(t, newHandler(cfg, handlerOptions{Client: client, Logger: logger}), http.MethodGet, tt.path, http.Header{
				"Authorization": {sentinelAuthorization},
			}, "")
			if got.Code != http.StatusUnauthorized || got.Body.String() != upstreamBody {
				t.Fatalf("code=%d body=%q, want 401 %q", got.Code, got.Body.String(), upstreamBody)
			}
			if got.Header().Get("WWW-Authenticate") != "" {
				t.Fatalf("WWW-Authenticate=%q, want stripped", got.Header().Get("WWW-Authenticate"))
			}
			text := logs.String()
			if strings.Contains(text, `"error_kind":"feature_disabled"`) {
				t.Fatalf("object download 401 should not set feature_disabled: %s", text)
			}
			assertNoSentinel(t, text, got)
		})
	}
}

func TestForwardHeadersRejectsUntrustedUpstream(t *testing.T) {
	src := http.Header{"Authorization": {sentinelAuthorization, "Bearer second"}}
	for _, upstream := range []*url.URL{
		nil,
		{Scheme: "http", Host: "github.com"},
		{Scheme: "https", Host: "evil.example"},
	} {
		got := forwardHeaders(src, actionUploadPackRefs, upstream, true)
		if got.Get("Authorization") != "" {
			t.Errorf("upstream=%v Authorization=%q", upstream, got.Get("Authorization"))
		}
	}
	trusted := &url.URL{Scheme: "https", Host: "github.com"}
	got := forwardHeaders(src, actionUploadPackRefs, trusted, true)
	if vals := got.Values("Authorization"); len(vals) != 2 || vals[0] != sentinelAuthorization || vals[1] != "Bearer second" {
		t.Fatalf("trusted Authorization=%#v", vals)
	}
	if denied := forwardHeaders(src, actionUploadPackRefs, trusted, false); denied.Get("Authorization") != "" {
		t.Fatalf("allowAuth false Authorization=%q", denied.Get("Authorization"))
	}
}

func TestSentinelCredentialAbsentFromLogsAndErrors(t *testing.T) {
	auth := http.Header{"Authorization": {sentinelAuthorization}}
	noUpstream := noUpstreamClient(t, nil)
	sentinelErr := errorClient(errors.New("dial " + sentinelToken + " " + sentinelEncoded))
	const rewritten = "/https://github.com/o/new.git/info/refs?service=git-upload-pack"
	const crossHost = "https://evil.example/o/new.git/info/refs?service=git-upload-pack"
	for _, tt := range []struct {
		name, path, body, log, location, absent string
		client                                  *http.Client
		want                                    int
	}{
		{"400", "/https://github.com/o/r/tree/main", "unsupported GitHub path: only Git Smart HTTP endpoints are supported\n", `"error_kind":"invalid_target"`, "", "", noUpstream, http.StatusBadRequest},
		{"403", "/https://github.com/o/r/archive/refs/heads/main.zip", "archive downloads are disabled on this relay\n", `"error_kind":"feature_disabled"`, "", "", noUpstream, http.StatusForbidden},
		{"401", infoRefsPath, "", "", "", "", scriptUpstream(http.StatusUnauthorized, http.Header{"WWW-Authenticate": {`Basic realm="GitHub"`}}, "unauthorized", nil), http.StatusUnauthorized},
		{"500", infoRefsPath, "", `"msg":"upstream error response"`, "", "", scriptUpstream(http.StatusInternalServerError, nil, "upstream", nil), http.StatusInternalServerError},
		{"502_upstream_error", infoRefsPath, "upstream request failed\n", `"error_type":"*errors.errorString"`, "", "https://github.com", sentinelErr, http.StatusBadGateway},
		{"302_redirect", infoRefsPath, "", "", rewritten, "", scriptUpstream(http.StatusFound, http.Header{"Location": {"https://github.com/o/new.git/info/refs?service=git-upload-pack"}}, "redirected", nil), http.StatusFound},
		{"502_redirect", infoRefsPath, "unsupported upstream redirect\n", "", "", crossHost, scriptUpstream(http.StatusFound, http.Header{"Location": {crossHost}}, "redirected", nil), http.StatusBadGateway},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.AuthPassthrough = true
			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{Client: tt.client, Logger: logger})
			got := proxyRequest(t, h, http.MethodGet, tt.path, auth, "")
			if got.Code != tt.want || (tt.body != "" && got.Body.String() != tt.body) {
				t.Fatalf("code=%d body=%q", got.Code, got.Body.String())
			}
			if tt.location != "" && (got.Header().Get("Location") != tt.location || got.Body.String() != "") {
				t.Fatalf("location=%q body=%q", got.Header().Get("Location"), got.Body.String())
			}
			text := logs.String()
			if !strings.Contains(text, `"msg":"request"`) || (tt.log != "" && !strings.Contains(text, tt.log)) {
				t.Fatalf("logs=%s", text)
			}
			if strings.Contains(text, `"error_type":"*url.Error"`) {
				t.Fatalf("logged raw *url.Error: %s", text)
			}
			assertNoSentinel(t, text, got)
			if tt.absent != "" {
				blob := text + got.Body.String() + fmt.Sprint(got.Header())
				if strings.Contains(blob, tt.absent) || got.Header().Get("Location") != "" {
					t.Fatalf("location leaked status=%d logs=%s body=%q headers=%v", got.Code, text, got.Body.String(), got.Header())
				}
			}
		})
	}
}

func TestRedirectRewriteAndRejections(t *testing.T) {
	const (
		next  = "https://github.com/new/repo.git/info/refs?service=git-upload-pack"
		relay = "/" + next
	)
	security := func(t *testing.T, h http.Header) {
		t.Helper()
		if h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" ||
			h.Get("Referrer-Policy") != "no-referrer" ||
			h.Get("Cache-Control") != "private, no-store" ||
			h.Get("Set-Cookie") != "" || h.Get("WWW-Authenticate") != "" {
			t.Fatalf("headers=%v", h)
		}
	}
	redirectClient := func(status int, locations []string, body io.Reader) *http.Client {
		return &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hdr := http.Header{
					"Set-Cookie":       {"session=secret"},
					"WWW-Authenticate": {`Basic realm="upstream"`},
				}
				for _, loc := range locations {
					hdr.Add("Location", loc)
				}
				return &http.Response{
					StatusCode: status, Header: hdr, Body: io.NopCloser(body),
					ContentLength: -1, Request: r,
				}, nil
			}),
		}
	}
	logger, logs := newTestLogger()
	h := newHandler(testConfig(), handlerOptions{Logger: logger})
	errorsOf := func(t *testing.T) string {
		t.Helper()
		out := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
		for line := range strings.SplitSeq(out.Body.String(), "\n") {
			if strings.HasPrefix(line, "gitrelay_upstream_errors_total ") {
				return line
			}
		}
		t.Fatal("missing gitrelay_upstream_errors_total", out.Body.String())
		return ""
	}
	for _, tt := range []struct {
		code int
		loc  string
	}{
		{http.StatusMovedPermanently, "/new/repo/info/refs?service=git-upload-pack"},
		{http.StatusPermanentRedirect, "https://github.com/new/repo/info/refs?service=git-upload-pack"},
	} {
		body := &countingReader{r: bytes.NewReader(bytes.Repeat([]byte("x"), 8<<10))}
		h.client = redirectClient(tt.code, []string{tt.loc}, body)
		got := proxyRequest(t, h, http.MethodGet, infoRefsPath, nil, "")
		if got.Code != tt.code || got.Header().Get("Location") != relay || got.Body.Len() != 0 || body.n != 4<<10 {
			t.Fatalf("code=%d loc=%q body=%d read=%d wantCode=%d", got.Code, got.Header().Get("Location"), got.Body.Len(), body.n, tt.code)
		}
		security(t, got.Header())
	}
	if errorsOf(t) != "gitrelay_upstream_errors_total 0" {
		t.Fatal("valid rewrites counted as upstream errors")
	}

	h.client = redirectClient(http.StatusMovedPermanently, []string{"https://github.com/o/r.git/info/refs?service=git-upload-pack"}, strings.NewReader("loop"))
	looped := proxyRequest(t, h, http.MethodGet, infoRefsPath, nil, "")
	if looped.Code != http.StatusBadGateway || looped.Body.String() != "upstream redirect loop\n" || looped.Header().Get("Location") != "" {
		t.Fatalf("loop code=%d body=%q loc=%q", looped.Code, looped.Body.String(), looped.Header().Get("Location"))
	}
	security(t, looped.Header())

	h.client = redirectClient(http.StatusFound, []string{"https://github.com/new/repo.git/info/refs?service=git-receive-pack"}, strings.NewReader("push"))
	toPush := proxyRequest(t, h, http.MethodGet, infoRefsPath, nil, "")
	if toPush.Code != http.StatusBadGateway || toPush.Body.String() != "unsupported upstream redirect\n" || toPush.Header().Get("Location") != "" {
		t.Fatalf("toPush code=%d body=%q loc=%q", toPush.Code, toPush.Body.String(), toPush.Header().Get("Location"))
	}
	security(t, toPush.Header())

	h.client = redirectClient(http.StatusFound, []string{next, "https://github.com/other/repo.git/info/refs?service=git-upload-pack"}, strings.NewReader("multi"))
	multi := proxyRequest(t, h, http.MethodGet, infoRefsPath, nil, "")
	if multi.Code != http.StatusBadGateway || multi.Body.String() != "unsupported upstream redirect\n" || strings.Contains(multi.Body.String()+fmt.Sprint(multi.Header()), "other/repo") {
		t.Fatalf("multi code=%d body=%q headers=%v", multi.Code, multi.Body.String(), multi.Header())
	}

	postHdr := http.Header{"Content-Type": {"application/x-git-upload-pack-request"}}
	h.client = redirectClient(http.StatusTemporaryRedirect, []string{next}, strings.NewReader("post"))
	posted := proxyRequest(t, h, http.MethodPost, uploadPackPath, postHdr, "0000")
	if posted.Code != http.StatusBadGateway || posted.Body.String() != "unsupported upstream redirect\n" || posted.Header().Get("Location") != "" {
		t.Fatalf("post code=%d body=%q loc=%q", posted.Code, posted.Body.String(), posted.Header().Get("Location"))
	}
	loops, redirects := 0, 0
	for line := range strings.SplitSeq(logs.String(), "\n") {
		switch {
		case strings.Contains(line, `"error_kind":"upstream_redirect_loop"`):
			loops++
		case strings.Contains(line, `"error_kind":"upstream_redirect"`):
			redirects++
		}
	}
	if loops != 1 || redirects != 3 {
		t.Fatalf("logs=%s", logs.String())
	}
	if errorsOf(t) != "gitrelay_upstream_errors_total 4" {
		t.Fatal("rejected redirects did not increment upstream errors", errorsOf(t))
	}
}

func assertNoSentinel(t *testing.T, logs string, out *httptest.ResponseRecorder) {
	t.Helper()
	blob := logs + out.Body.String() + fmt.Sprint(out.Header())
	if strings.Contains(blob, sentinelToken) || strings.Contains(blob, sentinelEncoded) {
		t.Fatalf("credential leaked logs=%s body=%q headers=%v", logs, out.Body.String(), out.Header())
	}
}

func TestGitReceivePackHeadersLimitsAndMetrics(t *testing.T) {
	const (
		receiveRefs = "/https://github.com/o/r.git/info/refs?service=git-receive-pack"
		receivePack = "/https://github.com/o/r.git/git-receive-pack"
	)
	recvHdr := http.Header{
		"Content-Type":  {"application/x-git-receive-pack-request"},
		"Authorization": {sentinelAuthorization},
		"Git-Protocol":  {"version=2"},
	}
	uploadHdr := http.Header{
		"Content-Type":  {"application/x-git-upload-pack-request"},
		"Authorization": {sentinelAuthorization},
	}
	pushCfg := testConfig()
	pushCfg.EnablePush = true
	pushCfg.AuthPassthrough = true
	var upstreamCalls atomic.Int64
	noUpstream := noUpstreamClient(t, &upstreamCalls)

	t.Run("disabled", func(t *testing.T) {
		logger, logs := newTestLogger()
		h := newHandler(testConfig(), handlerOptions{Client: noUpstream, Logger: logger})
		refsOut := proxyRequest(t, h, http.MethodGet, receiveRefs, recvHdr, "")
		if refsOut.Code != http.StatusForbidden || refsOut.Body.String() != "git push is disabled on this relay\n" || refsOut.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("refs code=%d body=%q www-auth=%q", refsOut.Code, refsOut.Body.String(), refsOut.Header().Get("WWW-Authenticate"))
		}
		packOut := proxyRequest(t, h, http.MethodPost, receivePack, recvHdr, "0000")
		if packOut.Code != http.StatusForbidden || packOut.Body.String() != "git push is disabled on this relay\n" || packOut.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("pack code=%d body=%q www-auth=%q", packOut.Code, packOut.Body.String(), packOut.Header().Get("WWW-Authenticate"))
		}
		logText := logs.String()
		if !strings.Contains(logText, `"status":403`) || !strings.Contains(logText, `"error_kind":"feature_disabled"`) {
			t.Fatalf("logs=%s", logText)
		}
		assertNoSentinel(t, logText, refsOut)
		assertNoSentinel(t, logText, packOut)
		metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
		if upstreamCalls.Load() != 0 || !strings.Contains(metrics.Body.String(), "gitrelay_receive_pack_total 0\n") {
			t.Fatalf("calls=%d metrics=%s", upstreamCalls.Load(), metrics.Body.String())
		}
	})

	t.Run("identity_gzip_and_metrics", func(t *testing.T) {
		var gotBody atomic.Value
		var gotEncoding atomic.Value
		client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if r.Method == http.MethodPost {
				gotBody.Store(string(body))
				gotEncoding.Store(r.Header.Get("Content-Encoding"))
				if r.Header.Get("Content-Type") != "application/x-git-receive-pack-request" {
					t.Errorf("content-type %q", r.Header.Get("Content-Type"))
				}
				if r.URL.Path != "/o/r.git/git-receive-pack" {
					t.Errorf("path %s", r.URL.Path)
				}
			}
			if r.Header.Get("Git-Protocol") != "version=2" && r.Method == http.MethodPost {
				t.Error("git protocol header lost")
			}
			w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			io.WriteString(w, "0000")
		})
		logger, logs := newTestLogger()
		h := newHandler(pushCfg, handlerOptions{Client: client, Logger: logger})
		refs := proxyRequest(t, h, http.MethodGet, receiveRefs, recvHdr, "")
		if refs.Code != http.StatusOK {
			t.Fatalf("refs code=%d body=%s", refs.Code, refs.Body.String())
		}
		assertNoSentinel(t, logs.String(), refs)
		identity := proxyRequest(t, h, http.MethodPost, receivePack, recvHdr, "0000")
		if identity.Code != http.StatusOK || identity.Body.String() != "0000" || gotBody.Load() != "0000" || gotEncoding.Load() != "" {
			t.Fatalf("code=%d body=%q upstream=%v encoding=%v", identity.Code, identity.Body.String(), gotBody.Load(), gotEncoding.Load())
		}
		assertNoSentinel(t, logs.String(), identity)
		folded := recvHdr.Clone()
		folded.Set("Content-Encoding", "GZIP")
		foldedOut := proxyRequest(t, h, http.MethodPost, receivePack, folded, "folded")
		if foldedOut.Code != http.StatusOK || gotBody.Load() != "folded" || gotEncoding.Load() != "GZIP" {
			t.Fatalf("code=%d upstream=%v encoding=%v", foldedOut.Code, gotBody.Load(), gotEncoding.Load())
		}
		assertNoSentinel(t, logs.String(), foldedOut)
		text := logs.String()
		if !strings.Contains(text, `"action":"info_refs"`) || !strings.Contains(text, `"action":"receive_pack"`) {
			t.Fatalf("logs=%s", text)
		}
		metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
		if !strings.Contains(metrics.Body.String(), "gitrelay_receive_pack_total 2\n") ||
			!strings.Contains(metrics.Body.String(), "gitrelay_request_bytes_total 10\n") {
			t.Fatalf("metrics=%s", metrics.Body.String())
		}
	})

	t.Run("media_type", func(t *testing.T) {
		logger, logs := newTestLogger()
		h := newHandler(pushCfg, handlerOptions{Client: noUpstream, Logger: logger})
		wrong := proxyRequest(t, h, http.MethodPost, receivePack, uploadHdr, "0000")
		if wrong.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("wrong type code=%d", wrong.Code)
		}
		assertNoSentinel(t, logs.String(), wrong)
		br := recvHdr.Clone()
		br.Set("Content-Encoding", "br")
		unsupported := proxyRequest(t, h, http.MethodPost, receivePack, br, "0000")
		if unsupported.Code != http.StatusUnsupportedMediaType || upstreamCalls.Load() != 0 ||
			!strings.Contains(logs.String(), `"error_kind":"unsupported_media_type"`) {
			t.Fatalf("code=%d calls=%d logs=%s", unsupported.Code, upstreamCalls.Load(), logs.String())
		}
		assertNoSentinel(t, logs.String(), unsupported)
	})

	t.Run("unexpected_body", func(t *testing.T) {
		logger, logs := newTestLogger()
		h := newHandler(pushCfg, handlerOptions{Client: noUpstream, Logger: logger})
		out := proxyRequest(t, h, http.MethodGet, receiveRefs, recvHdr, "x")
		if out.Code != http.StatusBadRequest || upstreamCalls.Load() != 0 || !strings.Contains(logs.String(), `"error_kind":"unexpected_body"`) {
			t.Fatalf("code=%d calls=%d logs=%s", out.Code, upstreamCalls.Load(), logs.String())
		}
		assertNoSentinel(t, logs.String(), out)
	})

	t.Run("limits", func(t *testing.T) {
		var calls atomic.Int64
		client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		})
		logger, logs := newTestLogger()
		h := newHandler(pushCfg, handlerOptions{Client: client, Logger: logger})
		proxyChunked := func(path string, hdr http.Header, n int) *httptest.ResponseRecorder {
			t.Helper()
			r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(bytes.Repeat([]byte("x"), n)))
			r.ContentLength = -1
			r.TransferEncoding = []string{"chunked"}
			r.Header = hdr.Clone()
			out := httptest.NewRecorder()
			h.ServeHTTP(out, r)
			return out
		}
		for _, tt := range []struct {
			name, path string
			hdr        http.Header
			n          int
			chunked    bool
			want       int
			wantSubstr string
		}{
			{"upload_limit", uploadPackPath, uploadHdr, 1024, false, http.StatusOK, ""},
			{"upload_over", uploadPackPath, uploadHdr, 1025, false, http.StatusRequestEntityTooLarge, "0.00 MiB, 1024 bytes"},
			{"receive_limit", receivePack, recvHdr, 2048, false, http.StatusOK, ""},
			{"receive_over", receivePack, recvHdr, 2049, false, http.StatusRequestEntityTooLarge, "0.00 MiB, 2048 bytes"},
			{"chunked_upload_over", uploadPackPath, uploadHdr, 1025, true, http.StatusRequestEntityTooLarge, "0.00 MiB, 1024 bytes"},
			{"chunked_receive_between", receivePack, recvHdr, 1500, true, http.StatusOK, ""},
			{"chunked_receive_over", receivePack, recvHdr, 2049, true, http.StatusRequestEntityTooLarge, "0.00 MiB, 2048 bytes"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				before := calls.Load()
				var out *httptest.ResponseRecorder
				if tt.chunked {
					out = proxyChunked(tt.path, tt.hdr, tt.n)
				} else {
					out = proxyRequest(t, h, http.MethodPost, tt.path, tt.hdr, strings.Repeat("x", tt.n))
				}
				if out.Code != tt.want {
					t.Fatalf("code=%d body=%s", out.Code, out.Body.String())
				}
				if tt.wantSubstr != "" && !strings.Contains(out.Body.String(), tt.wantSubstr) {
					t.Fatalf("body=%q, want substring %q", out.Body.String(), tt.wantSubstr)
				}
				if !tt.chunked && tt.want == http.StatusRequestEntityTooLarge && calls.Load() != before {
					t.Fatalf("calls=%d want=%d", calls.Load(), before)
				}
				if tt.want != http.StatusOK {
					assertNoSentinel(t, logs.String(), out)
				}
			})
		}
		t.Run("default_mib_limits_in_413_body", func(t *testing.T) {
			defCfg := testConfig()
			defCfg.EnablePush = true
			defCfg.AuthPassthrough = true
			defCfg.GitRequestBytes = 32 << 20
			defCfg.GitPushBytes = 128 << 20
			defHandler := newHandler(defCfg, handlerOptions{Client: noUpstream})

			fetchReq := httptest.NewRequest(http.MethodPost, uploadPackPath, nil)
			fetchReq.Header = uploadHdr.Clone()
			fetchReq.ContentLength = (32 << 20) + 1
			fetchOut := httptest.NewRecorder()
			defHandler.ServeHTTP(fetchOut, fetchReq)
			if fetchOut.Code != http.StatusRequestEntityTooLarge ||
				fetchOut.Body.String() != "git request body too large (limit: 32 MiB, 33554432 bytes)\n" {
				t.Fatalf("fetch 413 code=%d body=%q", fetchOut.Code, fetchOut.Body.String())
			}

			pushReq := httptest.NewRequest(http.MethodPost, receivePack, nil)
			pushReq.Header = recvHdr.Clone()
			pushReq.ContentLength = (128 << 20) + 1
			pushOut := httptest.NewRecorder()
			defHandler.ServeHTTP(pushOut, pushReq)
			if pushOut.Code != http.StatusRequestEntityTooLarge ||
				pushOut.Body.String() != "git request body too large (limit: 128 MiB, 134217728 bytes)\n" {
				t.Fatalf("push 413 code=%d body=%q", pushOut.Code, pushOut.Body.String())
			}
		})
		if !strings.Contains(logs.String(), `"error_kind":"body_too_large"`) {
			t.Fatalf("logs=%s", logs.String())
		}
	})

	t.Run("redirect", func(t *testing.T) {
		const loc = "https://github.com/o/new.git/info/refs?service=git-receive-pack&sig=TOPSECRET"
		for _, tt := range []struct {
			name, method, path string
			status             int
			hdr                http.Header
			body               string
		}{
			{"refs", http.MethodGet, receiveRefs, http.StatusMovedPermanently, recvHdr, ""},
			{"pack", http.MethodPost, receivePack, http.StatusFound, recvHdr, "0000"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				client := scriptUpstream(tt.status, http.Header{"Location": {loc}}, "redirected", nil)
				logger, logs := newTestLogger()
				h := newHandler(pushCfg, handlerOptions{Client: client, Logger: logger})
				out := proxyRequest(t, h, tt.method, tt.path, tt.hdr, tt.body)
				blob := logs.String() + out.Body.String() + fmt.Sprint(out.Header())
				if out.Code != http.StatusBadGateway || out.Header().Get("Location") != "" ||
					!strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) ||
					strings.Contains(blob, "TOPSECRET") || strings.Contains(blob, "new.git") {
					t.Fatalf("code=%d loc=%q logs=%s body=%q", out.Code, out.Header().Get("Location"), logs.String(), out.Body.String())
				}
				assertNoSentinel(t, logs.String(), out)
			})
		}
	})
}

func TestLargePushStreamWithoutWholeObjectBuffer(t *testing.T) {
	const size = 8 << 20
	var got int64
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/o/r.git/git-receive-pack" {
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Error(err)
		}
		got = n
		w.WriteHeader(http.StatusOK)
	})
	cfg := testConfig()
	cfg.EnablePush = true
	cfg.GitRequestBytes = 1024
	cfg.GitPushBytes = 16 << 20
	h := newHandler(cfg, handlerOptions{Client: client})
	proxy := httptest.NewServer(h)
	defer proxy.Close()
	req, err := http.NewRequest(http.MethodPost, proxy.URL+"/https://github.com/o/r.git/git-receive-pack", bytes.NewReader(bytes.Repeat([]byte("a"), size)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || got != size {
		t.Fatalf("code=%d bytes=%d", resp.StatusCode, got)
	}
	metrics, err := proxy.Client().Get(proxy.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(metrics.Body)
	metrics.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "gitrelay_receive_pack_total 1\n") ||
		!strings.Contains(text, fmt.Sprintf("gitrelay_request_bytes_total %d\n", size)) {
		t.Fatalf("metrics=%s", text)
	}
}

func TestMustUpstreamRequestPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("mustUpstreamRequest did not panic")
		}
	}()
	mustUpstreamRequest(t.Context(), "G ET", "https://github.com/o/r.git/info/refs?service=git-upload-pack", nil)
}

func TestClientAbortAndUpstreamTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	logger, logs := newTestLogger()
	h := newHandler(testConfig(), handlerOptions{
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, r.Context().Err()
		})},
		Logger: logger,
	})
	req := httptest.NewRequest(http.MethodGet, infoRefsPath, nil).WithContext(ctx)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Code == http.StatusBadGateway || !strings.Contains(logs.String(), `"error_kind":"client_abort"`) {
		t.Fatalf("code=%d logs=%s", out.Code, logs.String())
	}
	metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_client_aborts_total 1\n") ||
		!strings.Contains(metrics.Body.String(), "gitrelay_upstream_errors_total 0\n") {
		t.Fatal(metrics.Body.String())
	}

	logs.Reset()
	h = newHandler(testConfig(), handlerOptions{
		Client: errorClient(os.ErrDeadlineExceeded),
		Logger: logger,
	})
	out = proxyRequest(t, h, http.MethodGet, infoRefsPath, nil, "")
	if out.Code != http.StatusGatewayTimeout || out.Body.String() != "upstream request timed out\n" ||
		!strings.Contains(logs.String(), `"error_kind":"upstream_timeout"`) ||
		!strings.Contains(logs.String(), `"error_type":"timeout"`) ||
		strings.Contains(logs.String(), `"*url.Error"`) ||
		strings.Contains(logs.String(), "service=git-upload-pack") {
		t.Fatalf("code=%d body=%q logs=%s", out.Code, out.Body.String(), logs.String())
	}
	metrics = proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_upstream_errors_total 1\n") {
		t.Fatal(metrics.Body.String())
	}

	logs.Reset()
	h = newHandler(testConfig(), handlerOptions{
		Client: errorClient(errors.New("connection refused")),
		Logger: logger,
	})
	out = proxyRequest(t, h, http.MethodGet, infoRefsPath, nil, "")
	if out.Code != http.StatusBadGateway || out.Body.String() != "upstream request failed\n" ||
		!strings.Contains(logs.String(), `"error_kind":"upstream_error"`) ||
		!strings.Contains(logs.String(), `"error_type":"*errors.errorString"`) ||
		strings.Contains(logs.String(), `"*url.Error"`) ||
		strings.Contains(logs.String(), "service=git-upload-pack") {
		t.Fatalf("non-timeout code=%d body=%q logs=%s", out.Code, out.Body.String(), logs.String())
	}
	metrics = proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_upstream_errors_total 1\n") {
		t.Fatal(metrics.Body.String())
	}
}

func TestFlushErrorAbortsStream(t *testing.T) {
	logger, logs := newTestLogger()
	h := newHandler(testConfig(), handlerOptions{
		Client: scriptUpstream(http.StatusOK, nil, "pack", nil),
		Logger: logger,
	})
	assertAbortAndUpstreamError(t, h, func() {
		h.ServeHTTP(&discardFlushWriter{failOn: 1}, httptest.NewRequest(http.MethodGet, infoRefsPath, nil))
	})
	if !strings.Contains(logs.String(), `"error_kind":"stream_interrupted"`) {
		t.Fatal(logs.String())
	}
}

func TestReleaseDownloadDisabledByDefault(t *testing.T) {
	logger, logs := newTestLogger()
	h := newHandler(testConfig(), handlerOptions{
		Client: localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("upstream called when release download disabled")
		}),
		Logger: logger,
	})
	for _, path := range []string{
		"/https://github.com/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz",
		"/https://github.com/boostorg/boost/releases/latest/download/boost-1.92.0-b2-nodocs.tar.xz",
	} {
		rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
		if rec.Code != http.StatusForbidden || rec.Body.String() != "release downloads are disabled on this relay\n" || rec.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("GET %s status=%d body=%q www-auth=%q", path, rec.Code, rec.Body.String(), rec.Header().Get("WWW-Authenticate"))
		}
	}
	if !strings.Contains(logs.String(), `"status":403`) || !strings.Contains(logs.String(), `"error_kind":"feature_disabled"`) {
		t.Fatalf("logs=%s", logs.String())
	}
	for _, malformed := range []string{
		"/https://github.com/o/r/releases/download/v1/a.zip?token=1",
		"/https://github.com/o/r.git/releases/download/v1/a.zip",
		"/https://github.com/o/r/releases/download/../a.zip",
	} {
		rec := proxyRequest(t, h, http.MethodGet, malformed, nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed GET %s status=%d, want 400", malformed, rec.Code)
		}
	}
	head := proxyRequest(t, h, http.MethodHead, "/https://github.com/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz", nil, "")
	if head.Code != http.StatusMethodNotAllowed || head.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("HEAD status=%d allow=%q", head.Code, head.Header().Get("Allow"))
	}
}

func TestReleaseDownloadStreamingAndGuardrails(t *testing.T) {
	const (
		tagPath           = "/https://github.com/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz"
		latestPath        = "/https://github.com/boostorg/boost/releases/latest/download/boost-1.92.0-b2-nodocs.tar.xz"
		slashedLatestPath = "/https://github.com/kubernetes-sigs/kustomize/releases/latest/download/checksums.txt"
		slashedTagPath    = "/https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt"
		slashedEncTagPath = "/https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2Fv5.8.3/checksums.txt"
		assetBody         = "0123456789abcdef"
		secretPAT         = "ghp_SUPER_SECRET_RELEASE_TOKEN"
		secretSig         = "SECRET_SAS_SIGNATURE_123"
	)
	upstream := http2Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("leaked credentials to %s: auth=%q cookie=%q", r.Host, r.Header.Get("Authorization"), r.Header.Get("Cookie"))
		}
		switch {
		case r.Host == "github.com" && r.URL.Path == "/boostorg/boost/releases/latest/download/boost-1.92.0-b2-nodocs.tar.xz":
			w.Header().Set("Location", "/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz")
			w.WriteHeader(http.StatusFound)
		case r.Host == "github.com" && r.URL.Path == "/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz":
			w.Header().Set("Location", "https://release-assets.githubusercontent.com/github-production-release-asset/7590028/uuid?sig="+secretSig)
			w.WriteHeader(http.StatusFound)
		case r.Host == "github.com" && r.URL.Path == "/kubernetes-sigs/kustomize/releases/latest/download/checksums.txt":
			w.Header().Set("Location", "/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt")
			w.WriteHeader(http.StatusFound)
		case r.Host == "github.com" && r.URL.Path == "/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt":
			w.Header().Set("Location", "https://release-assets.githubusercontent.com/github-production-release-asset/7590028/kustomize-checksums?sig="+secretSig)
			w.WriteHeader(http.StatusFound)
		case r.Host == "release-assets.githubusercontent.com":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Disposition", "attachment; filename=boost-1.92.0-b2-nodocs.tar.xz")
			w.Header().Set("ETag", `"etag-1"`)
			w.Header().Set("Last-Modified", "Wed, 12 Aug 2026 12:43:06 GMT")
			w.Header().Set("Set-Cookie", "session=should-strip")
			if r.Header.Get("Range") == "bytes=4-7" && r.Header.Get("If-Range") == `"etag-1"` {
				w.Header().Set("Content-Range", "bytes 4-7/16")
				w.Header().Set("Content-Length", "4")
				w.WriteHeader(http.StatusPartialContent)
				if r.Method != http.MethodHead {
					_, _ = io.WriteString(w, assetBody[4:8])
				}
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(assetBody)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, assetBody)
			}
		case r.Host == "github.com" && r.URL.Path == "/o/private/releases/download/v1/priv.bin":
			w.Header().Set("WWW-Authenticate", `Basic realm="github"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	cfg := testConfig()
	cfg.AuthPassthrough = true
	cfg.EnableReleaseDownload = true
	logger, logs := newTestLogger()
	h := newHandler(cfg, handlerOptions{
		Client: upstream,
		Logger: logger,
	})

	// 1-hop GET with Range/If-Range and credentials that must be stripped.
	reqHeaders := http.Header{
		"Authorization": {"Bearer " + secretPAT},
		"Cookie":        {"gh_sess=secret"},
		"Range":         {"bytes=4-7"},
		"If-Range":      {`"etag-1"`},
	}
	rec := proxyRequest(t, h, http.MethodGet, tagPath, reqHeaders, "")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "4567" {
		t.Fatalf("range GET status=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" ||
		rec.Header().Get("Content-Range") != "bytes 4-7/16" ||
		rec.Header().Get("Content-Disposition") != "attachment; filename=boost-1.92.0-b2-nodocs.tar.xz" ||
		rec.Header().Get("ETag") != `"etag-1"` ||
		rec.Header().Get("Last-Modified") != "Wed, 12 Aug 2026 12:43:06 GMT" ||
		rec.Header().Get("Set-Cookie") != "" ||
		rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unexpected headers: %+v", rec.Header())
	}

	// 2-hop latest GET.
	rec2 := proxyRequest(t, h, http.MethodGet, latestPath, http.Header{"Authorization": {"Bearer " + secretPAT}}, "")
	if rec2.Code != http.StatusOK || rec2.Body.String() != assetBody {
		t.Fatalf("2-hop GET status=%d body=%q", rec2.Code, rec2.Body.String())
	}

	// 2-hop latest GET redirecting to a slashed tag and then to release-assets.
	recSlashedLatest := proxyRequest(t, h, http.MethodGet, slashedLatestPath, http.Header{"Authorization": {"Bearer " + secretPAT}}, "")
	if recSlashedLatest.Code != http.StatusOK || recSlashedLatest.Body.String() != assetBody {
		t.Fatalf("2-hop slashed latest GET status=%d body=%q", recSlashedLatest.Code, recSlashedLatest.Body.String())
	}

	// Direct GET and HEAD on unencoded and %2F-encoded slashed tag release URLs.
	recSlashedTag := proxyRequest(t, h, http.MethodGet, slashedTagPath, nil, "")
	if recSlashedTag.Code != http.StatusOK || recSlashedTag.Body.String() != assetBody {
		t.Fatalf("slashed tag GET status=%d body=%q", recSlashedTag.Code, recSlashedTag.Body.String())
	}
	headSlashedEnc := proxyRequest(t, h, http.MethodHead, slashedEncTagPath, nil, "")
	if headSlashedEnc.Code != http.StatusOK || headSlashedEnc.Body.Len() != 0 || headSlashedEnc.Header().Get("Content-Length") != "16" {
		t.Fatalf("encoded slashed tag HEAD status=%d len=%d cl=%q", headSlashedEnc.Code, headSlashedEnc.Body.Len(), headSlashedEnc.Header().Get("Content-Length"))
	}

	// HEAD request must return Content-Length without triggering stream_interrupted.
	head := proxyRequest(t, h, http.MethodHead, tagPath, nil, "")
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != "16" {
		t.Fatalf("HEAD status=%d len=%d cl=%q", head.Code, head.Body.Len(), head.Header().Get("Content-Length"))
	}

	// 401 on release must NOT forward WWW-Authenticate even when AuthPassthrough is true.
	unauth := proxyRequest(t, h, http.MethodGet, "/https://github.com/o/private/releases/download/v1/priv.bin", nil, "")
	if unauth.Code != http.StatusUnauthorized || unauth.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("401 status=%d www-auth=%q", unauth.Code, unauth.Header().Get("WWW-Authenticate"))
	}

	// Disallowed method returns 405 with GET, HEAD, POST.
	badMethod := proxyRequest(t, h, http.MethodPut, tagPath, nil, "")
	if badMethod.Code != http.StatusMethodNotAllowed || badMethod.Header().Get("Allow") != "GET, HEAD, POST" {
		t.Fatalf("PUT status=%d allow=%q", badMethod.Code, badMethod.Header().Get("Allow"))
	}

	// HEAD on non-release paths returns 405 before rate-limit/concurrency accounting.
	for _, tc := range []struct {
		path  string
		allow string
	}{
		{"/healthz", "GET"},
		{"/metrics", "GET"},
		{infoRefsPath, "GET, POST"},
		{uploadPackPath, "GET, POST"},
		{"/https://github.com/o/r/archive/refs/heads/main.tar.gz", "GET, POST"},
		{"/https://github.com/o/r.git/info/refs", "GET, POST"},
	} {
		if r := proxyRequest(t, h, http.MethodHead, tc.path, nil, ""); r.Code != http.StatusMethodNotAllowed || r.Header().Get("Allow") != tc.allow {
			t.Fatalf("HEAD %s status=%d allow=%q, want 405 %q", tc.path, r.Code, r.Header().Get("Allow"), tc.allow)
		}
	}
	// Malformed release HEAD still returns 400 (also exercises collapsed https:/ prefix).
	if r := proxyRequest(t, h, http.MethodHead, "/https:/github.com/boostorg/boost/releases/download/v1/a.bin?extra=1", nil, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("malformed release HEAD status=%d, want 400", r.Code)
	}
	// Verify unrecognized HEAD bypasses rate limiting (returns 405, not 429).
	limited := newExhaustedRateLimitHandler(t, upstream)
	if r := proxyRequest(t, limited, http.MethodHead, "/https://github.com/o/r/archive/refs/heads/main.tar.gz", nil, ""); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("rate-exhausted HEAD archive status=%d, want 405", r.Code)
	}

	// Verify metrics and zero secret leakage in logs.
	metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_release_downloads_total 7\n") {
		t.Fatalf("metrics missing release_downloads_total 7:\n%s", metrics.Body.String())
	}
	logText := logs.String()
	for _, secret := range []string{secretPAT, secretSig, "gh_sess", "boost-1.92.0-b2-nodocs.tar.xz", "kustomize/v5.8.3", "checksums.txt"} {
		if strings.Contains(logText, secret) {
			t.Fatalf("log leaked %q:\n%s", secret, logText)
		}
	}
	if !strings.Contains(logText, `"action":"release_download"`) ||
		!strings.Contains(logText, `"repo":"boostorg/boost"`) ||
		!strings.Contains(logText, `"repo":"kubernetes-sigs/kustomize"`) {
		t.Fatalf("missing expected log fields:\n%s", logText)
	}
}

func TestReleaseDownloadRedirectErrors(t *testing.T) {
	cfg := testConfig()
	cfg.EnableReleaseDownload = true

	cases := []struct {
		name         string
		path         string
		newClient    func(*testing.T) *http.Client
		wantBody     string
		wantErrKind  string
		forbidOutput string
	}{
		{
			name: "too_many_hops",
			path: "/https://github.com/o/r/releases/latest/download/a.bin",
			newClient: func(t *testing.T) *http.Client {
				return localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/o/r/releases/latest/download/a.bin":
						w.Header().Set("Location", "https://github.com/o/r/releases/download/v1/a.bin")
					case "/o/r/releases/download/v1/a.bin":
						w.Header().Set("Location", "https://github.com/o/r/releases/download/v2/a.bin")
					default:
						w.Header().Set("Location", "https://release-assets.githubusercontent.com/asset/1")
					}
					w.WriteHeader(http.StatusFound)
				})
			},
			wantBody:    "upstream redirect limit exceeded\n",
			wantErrKind: "upstream_redirect_limit",
		},
		{
			name: "disallowed_host",
			path: "/https://github.com/o/r/releases/download/v1/a.bin",
			newClient: func(t *testing.T) *http.Client {
				return localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", "https://evil.example/asset?sig=LEAK")
					w.WriteHeader(http.StatusFound)
				})
			},
			wantBody:     "unsupported upstream redirect\n",
			wantErrKind:  "upstream_redirect",
			forbidOutput: "evil.example",
		},
		{
			name: "redirect_loop",
			path: "/https://github.com/o/r/releases/download/v1/a.bin",
			newClient: func(t *testing.T) *http.Client {
				return localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", "https://github.com/o/r/releases/download/v1/a.bin")
					w.WriteHeader(http.StatusFound)
				})
			},
			wantBody:    "upstream redirect loop\n",
			wantErrKind: "upstream_redirect_loop",
		},
		{
			name: "upstream_network_error",
			path: "/https://github.com/o/r/releases/download/v1/a.bin",
			newClient: func(*testing.T) *http.Client {
				return errorClient(errors.New("dial failed"))
			},
			wantBody:    "upstream request failed\n",
			wantErrKind: "upstream_error",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{
				Logger: logger,
				Client: tc.newClient(t),
			})
			rec := proxyRequest(t, h, http.MethodGet, tc.path, nil, "")
			wantErrLog := fmt.Sprintf(`"error_kind":%q`, tc.wantErrKind)
			if rec.Code != http.StatusBadGateway || rec.Body.String() != tc.wantBody || !strings.Contains(logs.String(), wantErrLog) {
				t.Fatalf("status=%d body=%q logs=%s", rec.Code, rec.Body.String(), logs.String())
			}
			if tc.forbidOutput != "" && (strings.Contains(logs.String(), tc.forbidOutput) || strings.Contains(rec.Body.String(), tc.forbidOutput)) {
				t.Fatalf("redirect target leaked: body=%q logs=%s", rec.Body.String(), logs.String())
			}
		})
	}
}

func TestArchiveDownloadStreamingAndGuardrails(t *testing.T) {
	const (
		archivePath = "/https://github.com/o/r/archive/refs/heads/feat/sub.tar.gz"
		archiveBody = "fake-tar-gz-stream-data"
		secretPAT   = "ghp_ARCHIVE_SECRET_TOKEN"
	)
	upstream := http2Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("leaked credentials to %s", r.Host)
		}
		switch {
		case r.Host == "github.com" && r.URL.Path == "/o/r/archive/refs/heads/feat/sub.tar.gz":
			w.Header().Set("Location", "https://codeload.github.com/o/r/tar.gz/refs/heads/feat/sub")
			w.WriteHeader(http.StatusFound)
		case r.Host == "codeload.github.com" && r.URL.Path == "/o/r/tar.gz/refs/heads/feat/sub":
			w.Header().Set("Content-Type", "application/x-gzip")
			w.Header().Set("Content-Disposition", "attachment; filename=r-feat-sub.tar.gz")
			w.Header().Set("ETag", `"archive-etag"`)
			w.Header().Set("Set-Cookie", "sess=strip")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, archiveBody)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// Disabled by default.
	disabledLogger, disabledLogs := newTestLogger()
	disabled := newHandler(testConfig(), handlerOptions{
		Client: upstream,
		Logger: disabledLogger,
	})
	if r := proxyRequest(t, disabled, http.MethodGet, archivePath, nil, ""); r.Code != http.StatusForbidden ||
		r.Body.String() != "archive downloads are disabled on this relay\n" ||
		r.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("disabled archive GET status=%d body=%q www-auth=%q", r.Code, r.Body.String(), r.Header().Get("WWW-Authenticate"))
	}
	if !strings.Contains(disabledLogs.String(), `"status":403`) || !strings.Contains(disabledLogs.String(), `"error_kind":"feature_disabled"`) {
		t.Fatalf("disabled archive logs=%s", disabledLogs.String())
	}
	for _, malformed := range []string{
		archivePath + "?token=1",
		"/https://github.com/o/r.git/archive/refs/heads/main.tar.gz",
		"/https://github.com/o/r/archive/refs/../main.tar.gz",
	} {
		if r := proxyRequest(t, disabled, http.MethodGet, malformed, nil, ""); r.Code != http.StatusBadRequest {
			t.Fatalf("malformed archive GET %s status=%d, want 400", malformed, r.Code)
		}
	}
	if head := proxyRequest(t, disabled, http.MethodHead, archivePath, nil, ""); head.Code != http.StatusMethodNotAllowed || head.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("disabled archive HEAD status=%d allow=%q", head.Code, head.Header().Get("Allow"))
	}

	cfg := testConfig()
	cfg.AuthPassthrough = true
	cfg.EnableArchiveDownload = true
	logger, logs := newTestLogger()
	h := newHandler(cfg, handlerOptions{
		Client: upstream,
		Logger: logger,
	})

	// Streamed GET without Content-Length and with credentials stripped.
	rec := proxyRequest(t, h, http.MethodGet, archivePath, http.Header{
		"Authorization": {"Bearer " + secretPAT},
		"Cookie":        {"gh_sess=secret"},
	}, "")
	if rec.Code != http.StatusOK || rec.Body.String() != archiveBody {
		t.Fatalf("archive GET status=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Disposition") != "attachment; filename=r-feat-sub.tar.gz" ||
		rec.Header().Get("ETag") != `"archive-etag"` ||
		rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("unexpected headers: %+v", rec.Header())
	}

	// HEAD on archive succeeds; malformed archive HEAD returns 400; release HEAD returns 405 when release is disabled.
	if head := proxyRequest(t, h, http.MethodHead, archivePath, nil, ""); head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("archive HEAD status=%d len=%d", head.Code, head.Body.Len())
	}
	if bad := proxyRequest(t, h, http.MethodHead, archivePath+"?extra=1", nil, ""); bad.Code != http.StatusBadRequest {
		t.Fatalf("malformed archive HEAD status=%d, want 400", bad.Code)
	}
	if rel := proxyRequest(t, h, http.MethodHead, "/https://github.com/o/r/releases/download/v1/a.bin", nil, ""); rel.Code != http.StatusMethodNotAllowed {
		t.Fatalf("release HEAD when only archive enabled: status=%d, want 405", rel.Code)
	}

	metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_archive_downloads_total 2\n") {
		t.Fatalf("metrics missing archive_downloads_total 2:\n%s", metrics.Body.String())
	}
	logText := logs.String()
	for _, secret := range []string{secretPAT, "gh_sess", "codeload.github.com", "sub.tar.gz"} {
		if strings.Contains(logText, secret) {
			t.Fatalf("log leaked %q:\n%s", secret, logText)
		}
	}
	if !strings.Contains(logText, `"action":"archive_download"`) || !strings.Contains(logText, `"repo":"o/r"`) {
		t.Fatalf("missing archive log fields:\n%s", logText)
	}
}

func TestRawDownloadStreaming(t *testing.T) {
	const (
		secretPAT   = "ghp_raw_secret_token_999"
		rawBody     = "#!/bin/sh\necho hello-raw\n"
		partialBody = "#!/bin/sh"
		rawHostPath = "/https://raw.githubusercontent.com/o/r/main/scripts/install.sh"
		ghRawPath   = "/https://github.com/o/r/raw/main/scripts/install.sh"
		ghBlobPath  = "/https://github.com/o/r/blob/main/scripts/install.sh"
	)

	upstream := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
				t.Errorf("credentials leaked to %s: auth=%q cookie=%q", req.URL, req.Header.Get("Authorization"), req.Header.Get("Cookie"))
			}
			switch req.URL.String() {
			case "https://raw.githubusercontent.com/o/r/main/scripts/install.sh":
				hdr := http.Header{
					"Content-Type":     {"text/plain; charset=utf-8"},
					"Accept-Ranges":    {"bytes"},
					"Etag":             {`"raw-etag"`},
					"Set-Cookie":       {"raw_sess=secret"},
					"WWW-Authenticate": {`Basic realm="github"`},
				}
				if req.Header.Get("Range") == "bytes=0-8" {
					hdr.Set("Content-Range", "bytes 0-8/25")
					hdr.Set("Content-Length", strconv.Itoa(len(partialBody)))
					return &http.Response{
						StatusCode:    http.StatusPartialContent,
						Header:        hdr,
						ContentLength: int64(len(partialBody)),
						Body:          io.NopCloser(strings.NewReader(partialBody)),
					}, nil
				}
				hdr.Set("Content-Length", strconv.Itoa(len(rawBody)))
				var body io.ReadCloser = io.NopCloser(strings.NewReader(rawBody))
				if req.Method == http.MethodHead {
					body = http.NoBody
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        hdr,
					ContentLength: int64(len(rawBody)),
					Body:          body,
				}, nil
			case "https://github.com/o/r/raw/main/scripts/install.sh":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://raw.githubusercontent.com/o/r/main/scripts/install.sh"},
					},
					Body: http.NoBody,
				}, nil
			case "https://github.com/o/r/raw/hop1/scripts/install.sh":
				return &http.Response{
					StatusCode: http.StatusMovedPermanently,
					Header: http.Header{
						"Location": {"https://github.com/o/r/raw/main/scripts/install.sh"},
					},
					Body: http.NoBody,
				}, nil
			case "https://github.com/o/r/raw/too-many/scripts/install.sh":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://github.com/o/r/raw/hop1/scripts/install.sh"},
					},
					Body: http.NoBody,
				}, nil
			case "https://github.com/o/r/raw/loop/scripts/install.sh":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://github.com/o/r/raw/loop/scripts/install.sh"},
					},
					Body: http.NoBody,
				}, nil
			case "https://github.com/o/r/raw/bad-host/scripts/install.sh":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://codeload.github.com/o/r/tar.gz/main"},
					},
					Body: http.NoBody,
				}, nil
			case "https://github.com/o/r/raw/bad-query/scripts/install.sh":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://raw.githubusercontent.com/o/r/main/scripts/install.sh?token=secret"},
					},
					Body: http.NoBody,
				}, nil
			default:
				return nil, fmt.Errorf("unexpected upstream URL: %s", req.URL)
			}
		}),
	}

	// Disabled by default: valid GET returns 403 (feature_disabled), malformed GET returns 400, and HEAD returns 405 before rate limit/slots.
	disabledCfg := testConfig()
	disabledLogger, disabledLogs := newTestLogger()
	disabled := newHandler(disabledCfg, handlerOptions{
		Client: noUpstreamClient(t, nil),
		Logger: disabledLogger,
	})
	for _, p := range []string{rawHostPath, ghRawPath, ghBlobPath} {
		r := proxyRequest(t, disabled, http.MethodGet, p, nil, "")
		if r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "raw downloads are disabled on this relay") {
			t.Fatalf("disabled GET %s status=%d body=%q, want 403 feature_disabled", p, r.Code, r.Body.String())
		}
		if r := proxyRequest(t, disabled, http.MethodHead, p, nil, ""); r.Code != http.StatusMethodNotAllowed || r.Header().Get("Allow") != "GET, POST" {
			t.Fatalf("disabled HEAD %s status=%d allow=%q", p, r.Code, r.Header().Get("Allow"))
		}
	}
	if !strings.Contains(disabledLogs.String(), `"error_kind":"feature_disabled"`) {
		t.Fatalf("disabled raw logs missing feature_disabled:\n%s", disabledLogs.String())
	}
	for _, p := range []string{
		rawHostPath + "?token=1",
		"/https://raw.githubusercontent.com/o/r/main",
		"/https://github.com/o/r/raw/main",
		ghBlobPath + "?plain=1",
		"/https://github.com/o/r/blob/main",
		"/https://github.com/o/r.git/blob/main/scripts/install.sh",
	} {
		if r := proxyRequest(t, disabled, http.MethodGet, p, nil, ""); r.Code != http.StatusBadRequest {
			t.Fatalf("disabled malformed GET %s status=%d, want 400", p, r.Code)
		}
	}

	cfg := testConfig()
	cfg.AuthPassthrough = true
	cfg.EnableRawDownload = true
	logger, logs := newTestLogger()
	h := newHandler(cfg, handlerOptions{
		Client: upstream,
		Logger: logger,
	})

	// Direct raw.githubusercontent.com GET 200 with credentials stripped and sensitive response headers omitted.
	rec := proxyRequest(t, h, http.MethodGet, rawHostPath, http.Header{
		"Authorization": {"Bearer " + secretPAT},
		"Cookie":        {"gh_sess=secret"},
	}, "")
	if rec.Code != http.StatusOK || rec.Body.String() != rawBody {
		t.Fatalf("raw host GET status=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("ETag") != `"raw-etag"` ||
		rec.Header().Get("Accept-Ranges") != "bytes" ||
		rec.Header().Get("Set-Cookie") != "" ||
		rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("unexpected raw host headers: %+v", rec.Header())
	}

	// Range GET 206.
	part := proxyRequest(t, h, http.MethodGet, rawHostPath, http.Header{
		"Range":    {"bytes=0-8"},
		"If-Range": {`"raw-etag"`},
	}, "")
	if part.Code != http.StatusPartialContent || part.Body.String() != partialBody || part.Header().Get("Content-Range") != "bytes 0-8/25" {
		t.Fatalf("raw host Range status=%d body=%q cr=%q", part.Code, part.Body.String(), part.Header().Get("Content-Range"))
	}

	// Direct /blob/ rewrite to raw.githubusercontent.com: GET 200 (0 redirect hops, credentials stripped) and Range 206.
	blobRec := proxyRequest(t, h, http.MethodGet, ghBlobPath, http.Header{
		"Authorization": {"Bearer " + secretPAT},
		"Cookie":        {"gh_sess=secret"},
	}, "")
	if blobRec.Code != http.StatusOK || blobRec.Body.String() != rawBody {
		t.Fatalf("blob GET status=%d body=%q", blobRec.Code, blobRec.Body.String())
	}
	if blobRec.Header().Get("ETag") != `"raw-etag"` ||
		blobRec.Header().Get("Accept-Ranges") != "bytes" ||
		blobRec.Header().Get("Set-Cookie") != "" ||
		blobRec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("unexpected blob headers: %+v", blobRec.Header())
	}
	blobPart := proxyRequest(t, h, http.MethodGet, ghBlobPath, http.Header{
		"Range":    {"bytes=0-8"},
		"If-Range": {`"raw-etag"`},
	}, "")
	if blobPart.Code != http.StatusPartialContent || blobPart.Body.String() != partialBody || blobPart.Header().Get("Content-Range") != "bytes 0-8/25" {
		t.Fatalf("blob Range status=%d body=%q cr=%q", blobPart.Code, blobPart.Body.String(), blobPart.Header().Get("Content-Range"))
	}

	// HEAD on raw.githubusercontent.com, github.com /raw/ (1-hop redirect), and github.com /blob/ (direct rewrite).
	for _, p := range []string{rawHostPath, ghRawPath, ghBlobPath} {
		head := proxyRequest(t, h, http.MethodHead, p, nil, "")
		if head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Fatalf("raw HEAD %s status=%d len=%d", p, head.Code, head.Body.Len())
		}
	}

	// 2-hop redirect: github.com /raw/hop1 -> github.com /raw/main -> raw.githubusercontent.com.
	twoHop := proxyRequest(t, h, http.MethodGet, "/https://github.com/o/r/raw/hop1/scripts/install.sh", http.Header{
		"Authorization": {"Bearer " + secretPAT},
	}, "")
	if twoHop.Code != http.StatusOK || twoHop.Body.String() != rawBody {
		t.Fatalf("raw 2-hop GET status=%d body=%q", twoHop.Code, twoHop.Body.String())
	}

	// Invalid redirects: >2 hops, self-loop, non-allowlisted host, query string -> 502.
	for _, p := range []string{
		"/https://github.com/o/r/raw/too-many/scripts/install.sh",
		"/https://github.com/o/r/raw/loop/scripts/install.sh",
		"/https://github.com/o/r/raw/bad-host/scripts/install.sh",
		"/https://github.com/o/r/raw/bad-query/scripts/install.sh",
	} {
		bad := proxyRequest(t, h, http.MethodGet, p, nil, "")
		if bad.Code != http.StatusBadGateway {
			t.Fatalf("raw bad redirect %s status=%d, want 502", p, bad.Code)
		}
	}

	// HEAD gating: disallowed methods return Allow: GET, HEAD, POST; HEAD on other routes returns 405.
	if put := proxyRequest(t, h, http.MethodPut, rawHostPath, nil, ""); put.Code != http.StatusMethodNotAllowed || put.Header().Get("Allow") != "GET, HEAD, POST" {
		t.Fatalf("PUT status=%d allow=%q", put.Code, put.Header().Get("Allow"))
	}
	for _, p := range []string{
		"/healthz",
		"/metrics",
		"/https://github.com/o/r.git/info/refs?service=git-upload-pack",
		"/https://github.com/o/r/releases/download/v1/a.bin",
		"/https://github.com/o/r/archive/refs/heads/main.tar.gz",
		"/https://github.com/o/r/tree/main",
		"/https://github.com/o/r/BLOB/main/scripts/install.sh",
	} {
		if r := proxyRequest(t, h, http.MethodHead, p, nil, ""); r.Code != http.StatusMethodNotAllowed {
			t.Fatalf("HEAD %s when only raw enabled: status=%d, want 405", p, r.Code)
		}
	}

	metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	if !strings.Contains(metrics.Body.String(), "gitrelay_raw_downloads_total 12\n") {
		t.Fatalf("metrics missing raw_downloads_total 12:\n%s", metrics.Body.String())
	}

	t.Run("blob_repo_policy", func(t *testing.T) {
		policyCfg := testConfig()
		policyCfg.EnableRawDownload = true
		allowedOwners, allowedRepos, err := parseRepoRules("ALLOWED_REPOS", "o/*")
		if err != nil {
			t.Fatal(err)
		}
		blockedOwners, blockedRepos, err := parseRepoRules("BLOCKED_REPOS", "o/blocked")
		if err != nil {
			t.Fatal(err)
		}
		policyCfg.RepoPolicy = repoPolicy{
			allowedOwners: allowedOwners,
			allowedRepos:  allowedRepos,
			blockedOwners: blockedOwners,
			blockedRepos:  blockedRepos,
		}
		ph := newHandler(policyCfg, handlerOptions{Client: upstream})
		if rec := proxyRequest(t, ph, http.MethodGet, ghBlobPath, nil, ""); rec.Code != http.StatusOK || rec.Body.String() != rawBody {
			t.Fatalf("allowed blob GET status=%d body=%q", rec.Code, rec.Body.String())
		}
		for _, denied := range []string{
			"/https://github.com/o/blocked/blob/main/scripts/install.sh",
			"/https://github.com/other/r/blob/main/scripts/install.sh",
		} {
			rec := proxyRequest(t, ph, http.MethodGet, denied, nil, "")
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "repository not allowed") {
				t.Fatalf("denied blob GET %s status=%d body=%q, want 403 repository not allowed", denied, rec.Code, rec.Body.String())
			}
		}
	})

	logText := logs.String()
	for _, secret := range []string{secretPAT, "gh_sess", "install.sh", "raw.githubusercontent.com", "codeload.github.com", "token=secret"} {
		if strings.Contains(logText, secret) {
			t.Fatalf("log leaked %q:\n%s", secret, logText)
		}
	}
	if !strings.Contains(logText, `"action":"raw_download"`) || !strings.Contains(logText, `"repo":"o/r"`) {
		t.Fatalf("missing raw log fields:\n%s", logText)
	}
}

type chunkedReader struct {
	remaining int
	chunkSize int
	chunk     []byte
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.chunkSize, r.remaining)
	copy(p[:n], r.chunk[:n])
	r.remaining -= n
	return n, nil
}

type countingFlushResponseWriter struct {
	http.ResponseWriter
	flushes *atomic.Int64
}

func (w *countingFlushResponseWriter) FlushError() error {
	w.flushes.Add(1)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *countingFlushResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type discardFlushWriter struct {
	header  http.Header
	status  int
	bytes   int64
	flushes atomic.Int64
	failOn  int64 // 1-based flush call to fail on; 0 disables failure
}

func (w *discardFlushWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *discardFlushWriter) Write(p []byte) (int, error) {
	w.bytes += int64(len(p))
	return len(p), nil
}

func (w *discardFlushWriter) WriteHeader(code int) { w.status = code }

func (w *discardFlushWriter) FlushError() error {
	n := w.flushes.Add(1)
	if w.failOn > 0 && n == w.failOn {
		return errors.New("flush failed")
	}
	return nil
}

type steppedChunkReader struct {
	steps []struct {
		data  string
		onEnd func()
	}
	idx int
}

func (r *steppedChunkReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.steps) {
		return 0, io.EOF
	}
	step := r.steps[r.idx]
	r.idx++
	n := copy(p, step.data)
	if step.onEnd != nil {
		step.onEnd()
	}
	return n, nil
}

func TestFlushWriterCoalesces16MiBIn4KiBChunks(t *testing.T) {
	const (
		totalSize = 16 << 20
		chunkSize = 4 << 10
	)
	client := chunkedStreamClient(totalSize, chunkSize, "application/octet-stream")

	t.Run("git_smart_http", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		h := newHandler(testConfig(), handlerOptions{
			Client: client,
			Now:    func() time.Time { return now },
		})
		out := &discardFlushWriter{}
		h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, infoRefsPath, nil))
		if out.status != http.StatusOK || out.bytes != totalSize {
			t.Fatalf("status=%d bytes=%d, want 200 and %d", out.status, out.bytes, totalSize)
		}
		if got := out.flushes.Load(); got > 514 {
			t.Fatalf("flushes=%d, want <= 514", got)
		}
	})

	t.Run("public_download_skips_clock", func(t *testing.T) {
		var nowCalls atomic.Int64
		now := time.Unix(1700000000, 0)
		cfg := testConfig()
		cfg.EnableReleaseDownload = true
		h := newHandler(cfg, handlerOptions{
			Client: client,
			Now: func() time.Time {
				nowCalls.Add(1)
				return now
			},
		})
		out := &discardFlushWriter{}
		h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/https://github.com/o/r/releases/download/v1/asset.bin", nil))
		if out.status != http.StatusOK || out.bytes != totalSize {
			t.Fatalf("status=%d bytes=%d, want 200 and %d", out.status, out.bytes, totalSize)
		}
		if got := out.flushes.Load(); got > 514 {
			t.Fatalf("flushes=%d, want <= 514", got)
		}
		if calls := nowCalls.Load(); calls > 10 {
			t.Fatalf("public download called now %d times, want <= 10 (no per-write clock calls)", calls)
		}
	})
}

func TestFlushWriterGitIntervalFlush(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1700000000, 0)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	out := httptest.NewRecorder()
	var flushes atomic.Int64
	cw := &countingFlushResponseWriter{ResponseWriter: out, flushes: &flushes}

	var flushAfterChunk1, flushAfterChunk2, flushAfterChunk3 int64
	reader := &steppedChunkReader{
		steps: []struct {
			data  string
			onEnd func()
		}{
			{data: "chunk1-", onEnd: func() {}},
			{data: "chunk2-", onEnd: func() {
				// Before chunk2 is written, chunk1's write already ran and flushed immediately.
				flushAfterChunk1 = flushes.Load()
				advance(25 * time.Millisecond)
			}},
			{data: "chunk3-", onEnd: func() {
				// Chunk2 wrote at +25ms (< 50ms), so it must not have flushed yet.
				flushAfterChunk2 = flushes.Load()
				advance(25 * time.Millisecond) // now +50ms since chunk1 flush
			}},
			{data: "chunk4", onEnd: func() {
				// Chunk3 wrote at +50ms (>= 50ms), so it must have flushed.
				flushAfterChunk3 = flushes.Load()
				advance(10 * time.Millisecond) // +10ms since chunk3 flush; chunk4 waits for EOF flush
			}},
		},
	}

	client := readerClient("application/x-git-upload-pack-advertisement", -1, reader)

	h := newHandler(testConfig(), handlerOptions{Client: client, Now: nowFn})
	h.ServeHTTP(cw, httptest.NewRequest(http.MethodGet, infoRefsPath, nil))

	if out.Code != http.StatusOK || out.Body.String() != "chunk1-chunk2-chunk3-chunk4" {
		t.Fatalf("code=%d body=%q", out.Code, out.Body.String())
	}
	if flushAfterChunk1 != 1 {
		t.Fatalf("flushes after chunk1=%d, want 1 (immediate first-write flush)", flushAfterChunk1)
	}
	if flushAfterChunk2 != 1 {
		t.Fatalf("flushes after chunk2=%d, want 1 (coalesced under 50ms)", flushAfterChunk2)
	}
	if flushAfterChunk3 != 2 {
		t.Fatalf("flushes after chunk3=%d, want 2 (flushed at 50ms interval)", flushAfterChunk3)
	}
	if got := flushes.Load(); got != 3 {
		t.Fatalf("total flushes=%d, want 3 (initial + 50ms interval + EOF trailing flush)", got)
	}
}

func TestFlushWriterTrailingFlushErrorAndEmptyBody(t *testing.T) {
	t.Run("trailing_flush_error_aborts_stream", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		reader := &steppedChunkReader{
			steps: []struct {
				data  string
				onEnd func()
			}{
				{data: "head"},
				{data: "tail"},
			},
		}
		client := readerClient("", 8, reader)
		logger, logs := newTestLogger()
		h := newHandler(testConfig(), handlerOptions{
			Client: client,
			Logger: logger,
			Now:    func() time.Time { return now },
		})
		out := &discardFlushWriter{failOn: 2} // first write flush succeeds; EOF trailing flush fails
		assertAbortAndUpstreamError(t, h, func() {
			h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, infoRefsPath, nil))
		})
		if out.flushes.Load() != 2 {
			t.Fatalf("flushes=%d, want 2", out.flushes.Load())
		}
		if !strings.Contains(logs.String(), `"error_kind":"stream_interrupted"`) {
			t.Fatalf("logs=%s", logs.String())
		}
	})

	t.Run("empty_body_skips_flush", func(t *testing.T) {
		h := newHandler(testConfig(), handlerOptions{
			Client: scriptUpstream(http.StatusOK, nil, "", nil),
		})
		out := &discardFlushWriter{}
		h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, infoRefsPath, nil))
		if out.status != http.StatusOK || out.bytes != 0 || out.flushes.Load() != 0 {
			t.Fatalf("status=%d bytes=%d flushes=%d, want 200/0/0", out.status, out.bytes, out.flushes.Load())
		}
	})
}

func BenchmarkStream16MiB(b *testing.B) {
	const totalSize = 16 << 20
	for _, chunkSize := range []int{4 << 10, 16 << 10} {
		b.Run(fmt.Sprintf("%dKiB", chunkSize>>10), func(b *testing.B) {
			client := chunkedStreamClient(totalSize, chunkSize, "application/x-git-upload-pack-result")
			cfg := testConfig()
			cfg.RequestsPerSec = 1_000_000
			cfg.Burst = 1_000_000
			h := newHandler(cfg, handlerOptions{Client: client})
			var totalFlushes atomic.Int64
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(&countingFlushResponseWriter{ResponseWriter: w, flushes: &totalFlushes}, r)
			}))
			defer proxy.Close()

			b.SetBytes(totalSize)
			b.ReportAllocs()
			for b.Loop() {
				req, err := http.NewRequest(http.MethodGet, proxy.URL+infoRefsPath, nil)
				if err != nil {
					b.Fatal(err)
				}
				resp, err := proxy.Client().Do(req)
				if err != nil {
					b.Fatal(err)
				}
				n, err := io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err != nil || n != totalSize {
					b.Fatalf("n=%d err=%v", n, err)
				}
			}
			b.ReportMetric(float64(totalFlushes.Load())/float64(b.N), "flushes/op")
		})
	}
}

func TestReleaseDownloadRedirectDrainsBodyForKeepAlive(t *testing.T) {
	const (
		latestPath = "/https://github.com/o/r/releases/latest/download/app.tar.gz"
		tagPath    = "/o/r/releases/download/v1.0.0/app.tar.gz"
		assetBody  = "release-binary-payload"
	)

	newTwoHostClient := func(t *testing.T, githubHandler, assetHandler http.HandlerFunc) (*http.Client, *atomic.Int64) {
		t.Helper()
		githubSrv := httptest.NewUnstartedServer(githubHandler)
		githubSrv.EnableHTTP2 = false
		githubSrv.StartTLS()
		t.Cleanup(githubSrv.Close)

		assetSrv := httptest.NewUnstartedServer(assetHandler)
		assetSrv.EnableHTTP2 = false
		assetSrv.StartTLS()
		t.Cleanup(assetSrv.Close)

		var dials atomic.Int64
		var dialer net.Dialer
		tr := &http.Transport{
			DisableCompression: true,
			TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				dials.Add(1)
				switch addr {
				case "github.com:443":
					return dialer.DialContext(ctx, network, githubSrv.Listener.Addr().String())
				case "release-assets.githubusercontent.com:443":
					return dialer.DialContext(ctx, network, assetSrv.Listener.Addr().String())
				default:
					return nil, fmt.Errorf("unexpected dial addr: %s", addr)
				}
			},
		}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: tr,
		}, &dials
	}

	t.Run("reuses_connections_across_2_hop_redirects", func(t *testing.T) {
		const htmlRedirectBody = "<html><body>You are being <a href=\"https://github.com\">redirected</a>.</body></html>"
		client, dials := newTwoHostClient(t,
			func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/o/r/releases/latest/download/app.tar.gz":
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					w.Header().Set("Location", tagPath)
					w.WriteHeader(http.StatusFound)
					if r.Method != http.MethodHead {
						_, _ = io.WriteString(w, htmlRedirectBody)
					}
				case tagPath:
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					w.Header().Set("Location", "https://release-assets.githubusercontent.com/assets/app.tar.gz")
					w.WriteHeader(http.StatusFound)
					if r.Method != http.MethodHead {
						_, _ = io.WriteString(w, htmlRedirectBody)
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			},
			func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(assetBody)))
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = io.WriteString(w, assetBody)
				}
			},
		)

		cfg := testConfig()
		cfg.EnableReleaseDownload = true
		h := newHandler(cfg, handlerOptions{Client: client})

		for i := range 5 {
			rec := proxyRequest(t, h, http.MethodGet, latestPath, nil, "")
			if rec.Code != http.StatusOK || rec.Body.String() != assetBody {
				t.Fatalf("download %d: status=%d body=%q", i, rec.Code, rec.Body.String())
			}
		}
		if head := proxyRequest(t, h, http.MethodHead, latestPath, nil, ""); head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Fatalf("HEAD download: status=%d body_len=%d", head.Code, head.Body.Len())
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("TCP dials = %d, want 2 (1 per upstream host)", got)
		}
	})

	t.Run("oversized_redirect_body_bounded", func(t *testing.T) {
		largeBody := strings.Repeat("x", 32<<10)
		client, _ := newTwoHostClient(t,
			func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/o/r/releases/latest/download/app.tar.gz":
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					w.Header().Set("Location", "https://release-assets.githubusercontent.com/assets/app.tar.gz")
					w.WriteHeader(http.StatusFound)
					_, _ = io.WriteString(w, largeBody)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			},
			func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(assetBody)))
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, assetBody)
			},
		)

		cfg := testConfig()
		cfg.EnableReleaseDownload = true
		h := newHandler(cfg, handlerOptions{Client: client})

		rec := proxyRequest(t, h, http.MethodGet, latestPath, nil, "")
		if rec.Code != http.StatusOK || rec.Body.String() != assetBody {
			t.Fatalf("oversized redirect download: status=%d body=%q", rec.Code, rec.Body.String())
		}
	})
}

func TestMixedCaseUpstreamSchemeAndHost(t *testing.T) {
	upstream := newMultiEndpointUpstream(t, sentinelAuthorization)

	cfg := testConfig()
	cfg.AuthPassthrough = true
	cfg.EnableReleaseDownload = true
	cfg.EnableArchiveDownload = true
	h := newHandler(cfg, handlerOptions{Client: upstream})

	for _, path := range []string{
		"/https://GitHub.com/o/r.git/info/refs?service=git-upload-pack",
		"/HTTPS://GITHUB.COM/o/r/info/refs?service=git-upload-pack",
		"/Https:/GitHub.com/o/r.git/info/refs?service=git-upload-pack",
	} {
		rec := proxyRequest(t, h, http.MethodGet, path, http.Header{"Authorization": {sentinelAuthorization}}, "")
		if rec.Code != http.StatusOK || rec.Body.String() != multiEndpointGitBody {
			t.Fatalf("GET %s status=%d body=%q", path, rec.Code, rec.Body.String())
		}
	}

	for _, tc := range []struct {
		method, path, wantBody string
	}{
		{http.MethodGet, "/HTTPS://GitHub.com/o/r/releases/download/v1/app.tar.gz", multiEndpointReleaseBody},
		{http.MethodHead, "/HTTPS://GitHub.com/o/r/releases/download/v1/app.tar.gz", ""},
		{http.MethodHead, "/Https:/GITHUB.COM/o/r/releases/download/v1/app.tar.gz", ""},
		{http.MethodGet, "/HTTPS://GitHub.com/o/r/archive/refs/heads/main.tar.gz", multiEndpointArchiveBody},
		{http.MethodHead, "/HTTPS://GitHub.com/o/r/archive/refs/heads/main.tar.gz", ""},
		{http.MethodHead, "/Https:/GITHUB.COM/o/r/archive/refs/heads/main.tar.gz", ""},
	} {
		rec := proxyRequest(t, h, tc.method, tc.path, nil, "")
		if rec.Code != http.StatusOK || rec.Body.String() != tc.wantBody {
			t.Fatalf("%s %s status=%d body=%q, want 200 %q", tc.method, tc.path, rec.Code, rec.Body.String(), tc.wantBody)
		}
	}

	for _, path := range []string{
		"/HTTPS://GitHub.com:443/o/r/releases/download/v1/app.tar.gz",
		"/HTTPS://GitHub.com:8443/o/r/archive/refs/heads/main.tar.gz",
		"/HTTPS://GitHub.com.evil.test/o/r/releases/download/v1/app.tar.gz",
		"/HTTP://GitHub.com/o/r/releases/download/v1/app.tar.gz",
		"/HTTPS://u:p@GitHub.com/o/r/releases/download/v1/app.tar.gz",
		"/HTTPS:///GitHub.com/o/r/releases/download/v1/app.tar.gz",
		"/HTTPS://GitHub.com/o/r/RELEASES/download/v1/app.tar.gz",
		"/HTTPS://GitHub.com/o/r/ARCHIVE/refs/heads/main.tar.gz",
	} {
		if head := proxyRequest(t, h, http.MethodHead, path, nil, ""); head.Code != http.StatusMethodNotAllowed || head.Header().Get("Allow") != "GET, POST" {
			t.Fatalf("HEAD %s status=%d allow=%q, want 405 GET, POST", path, head.Code, head.Header().Get("Allow"))
		}
		if get := proxyRequest(t, h, http.MethodGet, path, nil, ""); get.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d, want 400", path, get.Code)
		}
	}
}

func TestSchemeLessGitHubPaths(t *testing.T) {
	upstream := newMultiEndpointUpstream(t, "")

	cfg := testConfig()
	cfg.EnableReleaseDownload = true
	cfg.EnableArchiveDownload = true
	h := newHandler(cfg, handlerOptions{Client: upstream})

	for _, tc := range []struct {
		method, path, wantBody string
	}{
		{http.MethodGet, "/github.com/o/r.git/info/refs?service=git-upload-pack", multiEndpointGitBody},
		{http.MethodGet, "/GitHub.com/o/r.git/info/refs?service=git-upload-pack", multiEndpointGitBody},
		{http.MethodGet, "/github.com/o/r/releases/download/v1/app.tar.gz", multiEndpointReleaseBody},
		{http.MethodGet, "/GITHUB.COM/o/r/releases/download/v1/app.tar.gz", multiEndpointReleaseBody},
		{http.MethodHead, "/github.com/o/r/releases/download/v1/app.tar.gz", ""},
		{http.MethodHead, "/GitHub.com/o/r/releases/download/v1/app.tar.gz", ""},
		{http.MethodHead, "/github.com/o/r/releases/latest/download/app.tar.gz", ""},
		{http.MethodGet, "/github.com/o/r/archive/refs/heads/main.tar.gz", multiEndpointArchiveBody},
		{http.MethodHead, "/github.com/o/r/archive/refs/heads/main.tar.gz", ""},
		{http.MethodHead, "/GitHub.com/o/r/archive/refs/heads/main.tar.gz", ""},
	} {
		rec := proxyRequest(t, h, tc.method, tc.path, nil, "")
		if rec.Code != http.StatusOK || rec.Body.String() != tc.wantBody {
			t.Fatalf("%s %s status=%d body=%q, want 200 %q", tc.method, tc.path, rec.Code, rec.Body.String(), tc.wantBody)
		}
	}

	// Malformed scheme-less release HEAD returns 400 (passes checkMethod, fails parseTarget).
	if bad := proxyRequest(t, h, http.MethodHead, "/github.com/o/r/releases/download/v1/app.tar.gz?extra=1", nil, ""); bad.Code != http.StatusBadRequest {
		t.Fatalf("malformed scheme-less release HEAD status=%d, want 400", bad.Code)
	}

	// Disallowed scheme-less HEAD paths must return 405 before rate-limit accounting.
	limited := newExhaustedRateLimitHandler(t, upstream)

	for _, path := range []string{
		"/github.com/o/r.git/info/refs?service=git-upload-pack",
		"/github.com/o/r/archive/refs/heads/main.tar.gz", // archive disabled
		"/github.com",
		"/github.com.evil.test/o/r/releases/download/v1/app.tar.gz",
		"/GitHub.com.evil.test/o/r/releases/download/v1/app.tar.gz",
		"/github.com:443/o/r/releases/download/v1/app.tar.gz",
		"/github.com@evil.test/o/r/releases/download/v1/app.tar.gz",
		"/GitHub.com/o/r/RELEASES/download/v1/app.tar.gz",
	} {
		if head := proxyRequest(t, limited, http.MethodHead, path, nil, ""); head.Code != http.StatusMethodNotAllowed || head.Header().Get("Allow") != "GET, POST" {
			t.Fatalf("rate-exhausted HEAD %s status=%d allow=%q, want 405 GET, POST", path, head.Code, head.Header().Get("Allow"))
		}
	}

	// Double-slash path must also return 405 on HEAD before rate limiting and 400 on GET.
	doubleSlashHead := httptest.NewRecorder()
	limited.ServeHTTP(doubleSlashHead, &http.Request{
		Method: http.MethodHead,
		URL:    &url.URL{Path: "//github.com/o/r/releases/download/v1/app.tar.gz"},
		Header: make(http.Header),
	})
	if doubleSlashHead.Code != http.StatusMethodNotAllowed || doubleSlashHead.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("double-slash HEAD status=%d allow=%q, want 405 GET, POST", doubleSlashHead.Code, doubleSlashHead.Header().Get("Allow"))
	}
	doubleSlashGet := httptest.NewRecorder()
	h.ServeHTTP(doubleSlashGet, &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Path: "//github.com/o/r/releases/download/v1/app.tar.gz"},
		Header: make(http.Header),
	})
	if doubleSlashGet.Code != http.StatusBadRequest {
		t.Fatalf("double-slash GET status=%d, want 400", doubleSlashGet.Code)
	}
}

type customUpstreamErr struct{}

func (customUpstreamErr) Error() string { return "secret-custom-error-with-url" }

func TestClassifyUpstreamError(t *testing.T) {
	wrapURL := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://github.com/o/r.git/info/refs?service=git-upload-pack&sig=SECRET", Err: err}
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil_error", nil, "unknown"},
		{"nil_url_inner", &url.Error{Op: "Get", URL: "https://github.com/o/r", Err: nil}, "*url.Error"},
		{"non_public_ip", wrapURL(errNonPublicIP), "non_public_ip"},
		{"invalid_dial_addr", wrapURL(errInvalidDialAddr), "invalid_dial_addr"},
		{"dns_no_addrs", wrapURL(errDNSNoAddrs), "dns_no_addrs"},
		{"dns_lookup", wrapURL(&net.DNSError{Err: "no such host", Name: "github.com"}), "dns"},
		{"dns_timeout", wrapURL(&net.DNSError{Err: "i/o timeout", Name: "github.com", IsTimeout: true}), "timeout"},
		{"dial_op_wrapped", wrapURL(fmt.Errorf("connect upstream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")})), "dial"},
		{"dial_timeout_wrapped", wrapURL(fmt.Errorf("connect upstream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded})), "timeout"},
		{"network_read_op", wrapURL(&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}), "network"},
		{"context_deadline", wrapURL(context.DeadlineExceeded), "timeout"},
		{"os_deadline", wrapURL(os.ErrDeadlineExceeded), "timeout"},
		{"tls_cert_verify", wrapURL(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), "tls"},
		{"tls_record_header", wrapURL(tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}), "tls"},
		{"tls_alert", wrapURL(tls.AlertError(40)), "tls"},
		{"tls_ech_rejection", wrapURL(&tls.ECHRejectionError{}), "tls"},
		{"x509_hostname", wrapURL(x509.HostnameError{Host: "github.com"}), "tls"},
		{"x509_cert_invalid", wrapURL(x509.CertificateInvalidError{Reason: x509.Expired}), "tls"},
		{"x509_unknown_authority", wrapURL(x509.UnknownAuthorityError{}), "tls"},
		{"x509_system_roots", wrapURL(x509.SystemRootsError{Err: errors.New("no roots")}), "tls"},
		{"x509_constraint_violation", wrapURL(x509.ConstraintViolationError{}), "tls"},
		{"x509_insecure_algorithm", wrapURL(x509.InsecureAlgorithmError(x509.MD5WithRSA)), "tls"},
		{"eof", wrapURL(io.EOF), "eof"},
		{"unexpected_eof", wrapURL(io.ErrUnexpectedEOF), "eof"},
		{"fallback_error_string", wrapURL(errors.New("unexpected upstream failure")), "*errors.errorString"},
		{"fallback_custom_type", wrapURL(customUpstreamErr{}), "main.customUpstreamErr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyUpstreamError(tc.err); got != tc.want {
				t.Fatalf("classifyUpstreamError(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestUpstreamFailureLogsClassifiedErrorType(t *testing.T) {
	auth := http.Header{"Authorization": {sentinelAuthorization}}
	for _, tc := range []struct {
		name     string
		err      error
		wantCode int
		wantKind string
		wantType string
	}{
		{"non_public_ip", errNonPublicIP, http.StatusBadGateway, "upstream_error", "non_public_ip"},
		{"invalid_dial_addr", errInvalidDialAddr, http.StatusBadGateway, "upstream_error", "invalid_dial_addr"},
		{"dns_no_addrs", errDNSNoAddrs, http.StatusBadGateway, "upstream_error", "dns_no_addrs"},
		{"dns_lookup", &net.DNSError{Err: "no such host", Name: "github.com"}, http.StatusBadGateway, "upstream_error", "dns"},
		{"dial_wrapped", fmt.Errorf("connect upstream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), http.StatusBadGateway, "upstream_error", "dial"},
		{"network_read", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}, http.StatusBadGateway, "upstream_error", "network"},
		{"tls_handshake", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, http.StatusBadGateway, "upstream_error", "tls"},
		{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout, "upstream_timeout", "timeout"},
		{"dial_timeout_wrapped", fmt.Errorf("connect upstream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}), http.StatusBadGateway, "upstream_error", "timeout"},
		{"eof", io.ErrUnexpectedEOF, http.StatusBadGateway, "upstream_error", "eof"},
		{"fallback", customUpstreamErr{}, http.StatusBadGateway, "upstream_error", "main.customUpstreamErr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.AuthPassthrough = true
			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{Client: errorClient(tc.err), Logger: logger})
			rec := proxyRequest(t, h, http.MethodGet, infoRefsPath, auth, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("code=%d, want %d (body=%q)", rec.Code, tc.wantCode, rec.Body.String())
			}
			text := logs.String()
			wantKind := fmt.Sprintf(`"error_kind":%q`, tc.wantKind)
			wantType := fmt.Sprintf(`"error_type":%q`, tc.wantType)
			if !strings.Contains(text, `"msg":"upstream request failed"`) ||
				!strings.Contains(text, wantKind) ||
				!strings.Contains(text, wantType) {
				t.Fatalf("logs=%s, want %s and %s", text, wantKind, wantType)
			}
			if strings.Contains(text, `"error_type":"*url.Error"`) {
				t.Fatalf("logged raw *url.Error: %s", text)
			}
			if strings.Contains(text, "https://github.com") || strings.Contains(text, "service=git-upload-pack") {
				t.Fatalf("URL or query leaked in logs: %s", text)
			}
			assertNoSentinel(t, text, rec)
		})
	}

	t.Run("public_download_redirect_hop_error", func(t *testing.T) {
		const secretSig = "SECRET_SAS_HOP_SIG"
		cfg := testConfig()
		cfg.EnableReleaseDownload = true
		logger, logs := newTestLogger()
		calls := 0
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://release-assets.githubusercontent.com/asset/1?sig=" + secretSig}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				}
				return nil, errNonPublicIP
			}),
		}
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})
		rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/o/r/releases/download/v1/app.tar.gz", auth, "")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("code=%d, want 502", rec.Code)
		}
		text := logs.String()
		if !strings.Contains(text, `"error_type":"non_public_ip"`) ||
			strings.Contains(text, `"error_type":"*url.Error"`) ||
			strings.Contains(text, secretSig) ||
			strings.Contains(text, "release-assets.githubusercontent.com") {
			t.Fatalf("logs=%s", text)
		}
		assertNoSentinel(t, text, rec)
	})
}

func TestLFSBatchRewriteSchemeAndCasing(t *testing.T) {
	const (
		batchPath    = "/https://github.com/o/r.git/info/lfs/objects/batch"
		rawHref      = "HTTPS://Objects.GitHubUserContent.com/lfs/obj1?X-Amz-Signature=AbC123"
		normHref     = "https://objects.githubusercontent.com/lfs/obj1?X-Amz-Signature=AbC123"
		upstreamResp = `{"transfer":"basic","objects":[{"oid":"oid1","size":42,"actions":{"download":{"href":"` + rawHref + `"}}}]}`
	)

	client := scriptUpstream(
		http.StatusOK,
		http.Header{"Content-Type": {lfsBatchMediaType}},
		upstreamResp,
		nil,
	)
	cfg := testConfig()
	cfg.EnableLFS = true
	h := newHandler(cfg, handlerOptions{Client: client})

	cases := []struct {
		name       string
		host       string
		withTLS    bool
		xfp        []string
		wantScheme string
	}{
		{"loopback_ipv4_port", "127.0.0.1:18080", false, nil, "http"},
		{"loopback_ipv4_no_port", "127.0.0.1", false, nil, "http"},
		{"loopback_localhost_port", "localhost:8080", false, nil, "http"},
		{"loopback_localhost_mixed_case", "LocalHost:8080", false, nil, "http"},
		{"loopback_localhost_no_port", "LOCALHOST", false, nil, "http"},
		{"loopback_ipv6_bracketed_port", "[::1]:8080", false, nil, "http"},
		{"loopback_ipv6_bracketed_no_port", "[::1]", false, nil, "http"},
		{"loopback_ipv6_unbracketed", "::1", false, nil, "http"},
		{"loopback_with_xfp_http", "127.0.0.1:18080", false, []string{"http"}, "http"},
		{"loopback_with_xfp_http_then_https", "127.0.0.1:18080", false, []string{"http, https"}, "http"},
		{"loopback_with_xfp_https", "127.0.0.1:18080", false, []string{"https"}, "https"},
		{"loopback_with_xfp_https_uppercase", "localhost:8080", false, []string{"HTTPS"}, "https"},
		{"loopback_with_xfp_https_then_http", "127.0.0.1:18080", false, []string{" https , http"}, "https"},
		{"loopback_with_xfp_multi_header", "127.0.0.1:18080", false, []string{"https", "http"}, "https"},
		{"loopback_with_tls", "127.0.0.1:18080", true, nil, "https"},
		{"loopback_with_tls_and_xfp_http", "127.0.0.1:18080", true, []string{"http"}, "https"},
		{"non_loopback_no_xfp", "relay.example.com", false, nil, "https"},
		{"non_loopback_spoofed_xfp_http", "relay.example.com", false, []string{"http"}, "https"},
		{"non_loopback_port_spoofed_xfp_http", "relay.example.com:8443", false, []string{"http"}, "https"},
		{"non_loopback_localhost_subdomain", "localhost.example.com", false, []string{"http"}, "https"},
		{"non_loopback_bracketed_localhost", "[localhost]:8080", false, []string{"http"}, "https"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://example.invalid"+batchPath, strings.NewReader(`{"operation":"download"}`))
			req.Host = tc.host
			req.Header.Set("Content-Type", lfsBatchMediaType)
			for _, v := range tc.xfp {
				req.Header.Add("X-Forwarded-Proto", v)
			}
			if tc.withTLS {
				req.TLS = &tls.ConnectionState{}
			} else {
				req.TLS = nil
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%q, want 200", rec.Code, rec.Body.String())
			}

			var parsed struct {
				Objects []struct {
					Actions struct {
						Download struct {
							Href string `json:"href"`
						} `json:"download"`
					} `json:"actions"`
				} `json:"objects"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("unmarshal response: %v (body=%s)", err, rec.Body.String())
			}
			wantHref := tc.wantScheme + "://" + tc.host + "/" + normHref
			if len(parsed.Objects) != 1 || parsed.Objects[0].Actions.Download.Href != wantHref {
				t.Fatalf("got href=%q, want %q", parsed.Objects[0].Actions.Download.Href, wantHref)
			}
		})
	}

	t.Run("upstream_http_href_still_fails_closed_on_loopback", func(t *testing.T) {
		httpClient := scriptUpstream(
			http.StatusOK,
			http.Header{"Content-Type": {lfsBatchMediaType}},
			`{"transfer":"basic","objects":[{"oid":"oid1","size":42,"actions":{"download":{"href":"http://objects.githubusercontent.com/lfs/obj1"}}}]}`,
			nil,
		)
		hHTTP := newHandler(cfg, handlerOptions{Client: httpClient})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18080"+batchPath, strings.NewReader(`{"operation":"download"}`))
		req.Header.Set("Content-Type", lfsBatchMediaType)
		rec := httptest.NewRecorder()
		hHTTP.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d body=%q, want 502", rec.Code, rec.Body.String())
		}
	})
}

func TestLFSBatchStalledBodyReadTimeoutDoesNotExhaustSlots(t *testing.T) {
	const batchPath = "/https://github.com/o/r.git/info/lfs/objects/batch"

	var upstreamBatchCalls atomic.Int64
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/o/r.git/info/lfs/objects/batch" {
			upstreamBatchCalls.Add(1)
			t.Errorf("stalled LFS batch request unexpectedly reached upstream")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = io.WriteString(w, "0000")
	})

	logger, logs := newTestLogger()
	cfg := testConfig()
	cfg.EnableLFS = true
	cfg.Concurrency = 2
	h := newHandler(cfg, handlerOptions{
		Client:              client,
		Logger:              logger,
		LFSBatchReadTimeout: 200 * time.Millisecond,
	})

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	reqHeaders := fmt.Sprintf(
		"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: 64\r\n\r\n",
		batchPath,
		srv.Listener.Addr().String(),
		lfsBatchMediaType,
	)

	conns := make([]net.Conn, cfg.Concurrency)
	for i := range conns {
		conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial stalled conn %d: %v", i, err)
		}
		conns[i] = conn
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := io.WriteString(conn, reqHeaders); err != nil {
			t.Fatalf("write headers on conn %d: %v", i, err)
		}
	}

	// Give the server goroutines a moment to enter io.ReadAll on the stalled bodies.
	time.Sleep(40 * time.Millisecond)

	// While all MAX_CONCURRENT stalled LFS batch POSTs are in progress,
	// neither invalid probes nor valid upstream requests should hit HTTP 429.
	probeResp, err := srv.Client().Get(srv.URL + "/invalid-probe-path")
	if err != nil {
		t.Fatalf("probe invalid path while stalled: %v", err)
	}
	_ = probeResp.Body.Close()
	if probeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("probe invalid path while stalled: got %d, want 400", probeResp.StatusCode)
	}

	validResp, err := srv.Client().Get(srv.URL + infoRefsPath)
	if err != nil {
		t.Fatalf("probe valid info/refs while stalled: %v", err)
	}
	validBody, _ := io.ReadAll(validResp.Body)
	_ = validResp.Body.Close()
	if validResp.StatusCode != http.StatusOK || string(validBody) != "0000" {
		t.Fatalf("probe valid info/refs while stalled: status=%d body=%q, want 200 \"0000\"", validResp.StatusCode, string(validBody))
	}

	// Both stalled LFS batch requests must time out with HTTP 408 Request Timeout.
	for i, conn := range conns {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read timeout response on conn %d: %v", i, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("conn %d status=%d body=%q, want 408", i, resp.StatusCode, string(body))
		}
		if got := resp.Header.Get("Content-Type"); got != lfsBatchMediaType {
			t.Fatalf("conn %d Content-Type=%q, want %q", i, got, lfsBatchMediaType)
		}
		var errBody lfsBatchErrorBody
		if err := json.Unmarshal(body, &errBody); err != nil || errBody.Message != "git lfs batch request body read timed out" {
			t.Fatalf("conn %d unexpected error body: %q (err=%v)", i, string(body), err)
		}
	}

	// Subsequent requests after timeout must also succeed without 429 slot exhaustion.
	afterResp, err := srv.Client().Get(srv.URL + "/invalid-probe-path")
	if err != nil {
		t.Fatalf("probe invalid path after timeout: %v", err)
	}
	_ = afterResp.Body.Close()
	if afterResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("probe invalid path after timeout: got %d, want 400", afterResp.StatusCode)
	}

	metricsResp, err := srv.Client().Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	metricsBody, _ := io.ReadAll(metricsResp.Body)
	_ = metricsResp.Body.Close()
	for _, want := range []string{
		"gitrelay_active_requests 0\n",
		"gitrelay_rejected_concurrency_total 0\n",
		"gitrelay_lfs_batch_total 2\n",
	} {
		if !strings.Contains(string(metricsBody), want) {
			t.Fatalf("metrics missing %q:\n%s", want, string(metricsBody))
		}
	}
	if upstreamBatchCalls.Load() != 0 {
		t.Fatalf("upstreamBatchCalls=%d, want 0", upstreamBatchCalls.Load())
	}
	srv.Close()
	if !strings.Contains(logs.String(), `"error_kind":"request_timeout"`) {
		t.Fatalf("logs missing error_kind=request_timeout:\n%s", logs.String())
	}
}

func TestLFSBatchPreSlotReadConcurrencyLimit(t *testing.T) {
	const batchPath = "/https://github.com/o/r.git/info/lfs/objects/batch"

	var upstreamBatchCalls atomic.Int64
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/o/r.git/info/lfs/objects/batch" {
			upstreamBatchCalls.Add(1)
			w.Header().Set("Content-Type", lfsBatchMediaType)
			_, _ = io.WriteString(w, `{"transfer":"basic","objects":[]}`)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = io.WriteString(w, "0000")
	})

	logger, logs := newTestLogger()
	cfg := testConfig()
	cfg.EnableLFS = true
	cfg.Concurrency = 2
	h := newHandler(cfg, handlerOptions{
		Client:              client,
		Logger:              logger,
		LFSBatchReadTimeout: 300 * time.Millisecond,
	})

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	reqHeaders := fmt.Sprintf(
		"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: 64\r\n\r\n",
		batchPath,
		srv.Listener.Addr().String(),
		lfsBatchMediaType,
	)

	conns := make([]net.Conn, cfg.Concurrency)
	for i := range conns {
		conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial stalled conn %d: %v", i, err)
		}
		conns[i] = conn
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := io.WriteString(conn, reqHeaders); err != nil {
			t.Fatalf("write headers on conn %d: %v", i, err)
		}
	}

	// Wait until both stalled requests have acquired the pre-slot LFS read semaphore.
	deadline := time.Now().Add(2 * time.Second)
	for len(h.lfsReadSlots) < cfg.Concurrency {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for lfsReadSlots to fill: len=%d, want %d", len(h.lfsReadSlots), cfg.Concurrency)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// An additional LFS batch request must be rejected immediately with 429 JSON error.
	excessReq, err := http.NewRequest(http.MethodPost, srv.URL+batchPath, strings.NewReader(`{"operation":"download"}`))
	if err != nil {
		t.Fatalf("new excess request: %v", err)
	}
	excessReq.Header.Set("Content-Type", lfsBatchMediaType)
	excessResp, err := srv.Client().Do(excessReq)
	if err != nil {
		t.Fatalf("send excess LFS batch request: %v", err)
	}
	excessBody, _ := io.ReadAll(excessResp.Body)
	_ = excessResp.Body.Close()
	if excessResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("excess status=%d body=%q, want 429", excessResp.StatusCode, string(excessBody))
	}
	if got := excessResp.Header.Get("Content-Type"); got != lfsBatchMediaType {
		t.Fatalf("excess Content-Type=%q, want %q", got, lfsBatchMediaType)
	}
	if got := excessResp.Header.Get("Retry-After"); got != "1" {
		t.Fatalf("excess Retry-After=%q, want %q", got, "1")
	}
	var errBody lfsBatchErrorBody
	if err := json.Unmarshal(excessBody, &errBody); err != nil || errBody.Message != "concurrent request limit exceeded" {
		t.Fatalf("excess unexpected error body: %q (err=%v)", string(excessBody), err)
	}

	// Normal upstream h.slots traffic must remain unaffected while lfsReadSlots is full.
	validResp, err := srv.Client().Get(srv.URL + infoRefsPath)
	if err != nil {
		t.Fatalf("probe valid info/refs while lfsReadSlots full: %v", err)
	}
	validBody, _ := io.ReadAll(validResp.Body)
	_ = validResp.Body.Close()
	if validResp.StatusCode != http.StatusOK || string(validBody) != "0000" {
		t.Fatalf("probe valid info/refs while lfsReadSlots full: status=%d body=%q, want 200 \"0000\"", validResp.StatusCode, string(validBody))
	}

	// Wait for the stalled reads to time out and release their lfsReadSlots tokens.
	for i, conn := range conns {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read timeout response on conn %d: %v", i, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("conn %d status=%d, want 408", i, resp.StatusCode)
		}
	}

	// After stalled reads finish, a subsequent valid LFS batch request must succeed.
	okReq, err := http.NewRequest(http.MethodPost, srv.URL+batchPath, strings.NewReader(`{"operation":"download"}`))
	if err != nil {
		t.Fatalf("new follow-up request: %v", err)
	}
	okReq.Header.Set("Content-Type", lfsBatchMediaType)
	okResp, err := srv.Client().Do(okReq)
	if err != nil {
		t.Fatalf("send follow-up LFS batch request: %v", err)
	}
	_, _ = io.ReadAll(okResp.Body)
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("follow-up LFS batch status=%d, want 200", okResp.StatusCode)
	}

	metricsResp, err := srv.Client().Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	metricsBody, _ := io.ReadAll(metricsResp.Body)
	_ = metricsResp.Body.Close()
	for _, want := range []string{
		"gitrelay_active_requests 0\n",
		"gitrelay_rejected_concurrency_total 1\n",
	} {
		if !strings.Contains(string(metricsBody), want) {
			t.Fatalf("metrics missing %q:\n%s", want, string(metricsBody))
		}
	}
	if upstreamBatchCalls.Load() != 1 {
		t.Fatalf("upstreamBatchCalls=%d, want 1", upstreamBatchCalls.Load())
	}
	srv.Close()
	if !strings.Contains(logs.String(), `"error_kind":"concurrency_limited"`) {
		t.Fatalf("logs missing error_kind=concurrency_limited:\n%s", logs.String())
	}
}

func TestLFSBatchClearsReadDeadlineForKeepAliveReuse(t *testing.T) {
	const (
		batchPath    = "/https://github.com/o/r.git/info/lfs/objects/batch"
		reqBody      = `{"operation":"download"}`
		upstreamResp = `{"transfer":"basic","objects":[{"oid":"oid1","size":42,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/obj1"}}}]}`
	)

	client := scriptUpstream(
		http.StatusOK,
		http.Header{"Content-Type": {lfsBatchMediaType}},
		upstreamResp,
		nil,
	)
	cfg := testConfig()
	cfg.EnableLFS = true
	h := newHandler(cfg, handlerOptions{
		Client:              client,
		LFSBatchReadTimeout: 100 * time.Millisecond,
	})

	srv := httptest.NewUnstartedServer(h)
	srv.Config.IdleTimeout = 5 * time.Second
	srv.Start()
	t.Cleanup(srv.Close)

	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	br := bufio.NewReader(conn)

	rawReq := fmt.Sprintf(
		"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s",
		batchPath,
		srv.Listener.Addr().String(),
		lfsBatchMediaType,
		len(reqBody),
		reqBody,
	)

	sendAndCheck := func(attempt int) {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.WriteString(conn, rawReq); err != nil {
			t.Fatalf("attempt %d write: %v", attempt, err)
		}
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("attempt %d read response: %v", attempt, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("attempt %d status=%d body=%q, want 200", attempt, resp.StatusCode, string(body))
		}
	}

	sendAndCheck(1)
	// Wait longer than LFSBatchReadTimeout (100ms) but well below IdleTimeout (5s).
	// If the read deadline was not cleared, the keep-alive connection would time out.
	time.Sleep(200 * time.Millisecond)
	sendAndCheck(2)
}

func TestReleaseMetadataDisabledByDefault(t *testing.T) {
	logger, logs := newTestLogger()
	var upstreamCalls atomic.Int64
	h := newHandler(testConfig(), handlerOptions{
		Client: noUpstreamClient(t, &upstreamCalls),
		Logger: logger,
	})

	rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", nil, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%q, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), `"error_kind":"feature_disabled"`) {
		t.Fatalf("logs missing feature_disabled: %s", logs.String())
	}

	logs.Reset()
	bad := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/issues", nil, "")
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%q, want 400", bad.Code, bad.Body.String())
	}
	if !strings.Contains(logs.String(), `"error_kind":"invalid_target"`) {
		t.Fatalf("logs missing invalid_target: %s", logs.String())
	}

	headRec := proxyRequest(t, h, http.MethodHead, "/https://api.github.com/repos/o/r/releases/latest", nil, "")
	if headRec.Code != http.StatusMethodNotAllowed || headRec.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("HEAD disabled: status=%d allow=%q, want 405 GET, POST", headRec.Code, headRec.Header().Get("Allow"))
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream called %d times, want 0", upstreamCalls.Load())
	}
}

func TestReleaseMetadataRoutesHeadersAndMetrics(t *testing.T) {
	const (
		secretTag        = "v9.9.9-secret-tag"
		secretSlashedTag = "pkg-secret/sub-secret/v9.9.9-secret"
		linkHeader       = `<https://api.github.com/repositories/123456/releases?per_page=10&page=3>; rel="next", <https://api.github.com/repositories/123456/releases?per_page=10&page=5>; rel="last"`
	)
	var (
		gotRequests int
		gotPaths    []string
	)
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		gotRequests++
		gotPaths = append(gotPaths, r.URL.Path)
		if r.Host != apiUpstreamHost {
			t.Errorf("upstream Host = %q, want %q", r.Host, apiUpstreamHost)
		}
		if r.Header.Get("Cookie") != "" {
			t.Errorf("Cookie leaked to upstream: %q", r.Header.Get("Cookie"))
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("Authorization leaked to upstream: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Custom-Drop") != "" {
			t.Errorf("unexpected header forwarded: %q", r.Header.Get("X-Custom-Drop"))
		}
		if r.Header.Get("Accept") != "application/vnd.github+json" ||
			r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" ||
			r.Header.Get("If-None-Match") != `"etag-req"` ||
			r.Header.Get("If-Modified-Since") != "Mon, 01 Jan 2026 00:00:00 GMT" {
			t.Errorf("missing expected API headers: %v", r.Header)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("ETag", `"etag-resp"`)
		w.Header().Set("Last-Modified", "Tue, 02 Jan 2026 00:00:00 GMT")
		w.Header().Set("X-RateLimit-Limit", "60")
		w.Header().Set("X-RateLimit-Remaining", "59")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.Header().Set("Retry-After", "60")
		w.Header().Set("Link", linkHeader)
		w.Header().Set("Set-Cookie", "gh_sess=secret")
		w.Header().Set("X-Upstream-Secret", "dropme")
		body := `{"tag_name":"` + secretTag + `"}`
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, body)
		}
	})

	cfg := testConfig()
	cfg.EnableReleaseMetadata = true
	logger, logs := newTestLogger()
	h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

	hdr := make(http.Header)
	hdr.Set("Accept", "application/vnd.github+json")
	hdr.Set("Accept-Encoding", "gzip")
	hdr.Set("X-GitHub-Api-Version", "2022-11-28")
	hdr.Set("If-None-Match", `"etag-req"`)
	hdr.Set("If-Modified-Since", "Mon, 01 Jan 2026 00:00:00 GMT")
	hdr.Set("Authorization", "Bearer "+sentinelToken)
	hdr.Set("Cookie", "session=secret")
	hdr.Set("X-Custom-Drop", "nope")

	paths := []string{
		"/https://api.github.com/repos/o/r/releases",
		"/https://api.github.com/repos/o/r/releases?per_page=10&page=2",
		"/https://api.github.com/repos/o/r/releases/latest",
		"/api.github.com/repos/o/r/releases/tags/" + secretTag,
		"/https://api.github.com/repos/o/r/releases/tags/" + secretSlashedTag,
		"/api.github.com/repos/o/r/releases/tags/pkg-secret%2Fsub-secret%2Fv9.9.9-secret",
		"/https://api.github.com/repos/o/r/releases/12345",
		"/https://api.github.com/repos/o/r/tags?per_page=5",
	}
	for _, p := range paths {
		rec := proxyRequest(t, h, http.MethodGet, p, hdr, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%q", p, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("ETag") != `"etag-resp"` ||
			rec.Header().Get("Last-Modified") != "Tue, 02 Jan 2026 00:00:00 GMT" ||
			rec.Header().Get("X-RateLimit-Limit") != "60" ||
			rec.Header().Get("X-RateLimit-Remaining") != "59" ||
			rec.Header().Get("X-RateLimit-Reset") != "1700000000" ||
			rec.Header().Get("Retry-After") != "60" ||
			rec.Header().Get("Link") != linkHeader {
			t.Fatalf("GET %s: missing API response headers: %v", p, rec.Header())
		}
		if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("X-Upstream-Secret") != "" {
			t.Fatalf("GET %s: leaked disallowed response headers: %v", p, rec.Header())
		}
	}

	headRec := proxyRequest(t, h, http.MethodHead, "/https://api.github.com/repos/o/r/releases/latest", hdr, "")
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD API: status=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}
	if headRec.Header().Get("Link") != linkHeader {
		t.Fatalf("HEAD API: Link=%q, want %q", headRec.Header().Get("Link"), linkHeader)
	}
	headSlashedRec := proxyRequest(t, h, http.MethodHead, "/https://api.github.com/repos/o/r/releases/tags/pkg-secret%2Fsub-secret%2Fv9.9.9-secret", hdr, "")
	if headSlashedRec.Code != http.StatusOK || headSlashedRec.Body.Len() != 0 {
		t.Fatalf("HEAD slashed tag API: status=%d bodyLen=%d", headSlashedRec.Code, headSlashedRec.Body.Len())
	}
	if headSlashedRec.Header().Get("Link") != linkHeader {
		t.Fatalf("HEAD slashed tag API: Link=%q, want %q", headSlashedRec.Header().Get("Link"), linkHeader)
	}

	wantSlashedPath := "/repos/o/r/releases/tags/" + secretSlashedTag
	var slashedMatches int
	for _, p := range gotPaths {
		if p == wantSlashedPath {
			slashedMatches++
		}
	}
	if slashedMatches != 3 {
		t.Fatalf("upstream received %d requests for %q, want 3 (got paths=%v)", slashedMatches, wantSlashedPath, gotPaths)
	}

	// HEAD must remain blocked on /healthz, /metrics, and Git Smart HTTP routes.
	for _, tc := range []struct {
		path      string
		wantAllow string
	}{
		{"/healthz", "GET"},
		{"/metrics", "GET"},
		{infoRefsPath, "GET, POST"},
	} {
		rec := proxyRequest(t, h, http.MethodHead, tc.path, nil, "")
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != tc.wantAllow {
			t.Fatalf("HEAD %s: status=%d allow=%q, want 405 %q", tc.path, rec.Code, rec.Header().Get("Allow"), tc.wantAllow)
		}
	}

	// POST, PUT, unsupported API paths, and GET with body must fail cleanly.
	if rec := proxyRequest(t, h, http.MethodPost, "/https://api.github.com/repos/o/r/releases/latest", nil, ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST API: status=%d allow=%q, want 405 GET, HEAD", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := proxyRequest(t, h, http.MethodPut, "/https://api.github.com/repos/o/r/releases/latest", nil, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT API: status=%d, want 405", rec.Code)
	}
	if rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", nil, "unexpected"); rec.Code != http.StatusBadRequest {
		t.Fatalf("GET API with body: status=%d, want 400", rec.Code)
	}
	if rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/issues", nil, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /issues: status=%d, want 400", rec.Code)
	}
	if rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/users/o", nil, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /users/o: status=%d, want 400", rec.Code)
	}

	// Verify /metrics increments gitrelay_release_metadata_requests_total.
	metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
	wantMetric := fmt.Sprintf("gitrelay_release_metadata_requests_total %d\n", len(paths)+3) // 8 GET + 2 HEAD + 1 GET with body
	if !strings.Contains(metrics.Body.String(), wantMetric) {
		t.Fatalf("metrics missing %q:\n%s", wantMetric, metrics.Body.String())
	}

	// Verify log privacy: action="release_metadata", repo="o/r", no tag/path/token/cookie/Link.
	logText := logs.String()
	if !strings.Contains(logText, `"action":"release_metadata"`) || !strings.Contains(logText, `"repo":"o/r"`) {
		t.Fatalf("logs missing action/repo: %s", logText)
	}
	for _, forbidden := range []string{secretTag, secretSlashedTag, "pkg-secret", "sub-secret", sentinelToken, "session=secret", "releases/latest", "per_page", "repositories/123456"} {
		if strings.Contains(logText, forbidden) {
			t.Fatalf("logs leaked %q: %s", forbidden, logText)
		}
	}
}

func TestLinkHeaderDroppedOnNonMetadataRoutesAndOmittedWhenAbsent(t *testing.T) {
	const linkHeader = `<https://api.github.com/repositories/123456/releases?per_page=10&page=2>; rel="next"`

	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == apiUpstreamHost {
			// Simulate single-page / 304 release metadata response without Link header.
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("ETag", `"etag-single"`)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[]`)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Link", linkHeader)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "payload")
	})

	cfg := testConfig()
	cfg.EnableReleaseMetadata = true
	cfg.EnableReleaseDownload = true
	h := newHandler(cfg, handlerOptions{Client: client})

	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "git smart http", path: infoRefsPath},
		{name: "release object download", path: "/https://github.com/o/r/releases/download/v1.0.0/app.tar.gz"},
	} {
		rec := proxyRequest(t, h, http.MethodGet, tc.path, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%q, want 200", tc.name, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Values("Link"); len(got) != 0 {
			t.Fatalf("%s: Link header leaked: %v", tc.name, got)
		}
	}

	// Release metadata response without upstream Link header must omit Link.
	metaRec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", nil, "")
	if metaRec.Code != http.StatusOK {
		t.Fatalf("metadata without Link: status=%d body=%q, want 200", metaRec.Code, metaRec.Body.String())
	}
	if _, exists := metaRec.Header()["Link"]; exists {
		t.Fatalf("metadata without Link: unexpected Link header present: %v", metaRec.Header()["Link"])
	}
}

func TestReleaseMetadataAuthAndRedirects(t *testing.T) {
	t.Run("auth_passthrough_enabled_still_strips_credentials_and_preserves_401", func(t *testing.T) {
		var sawAuth, sawCookie string
		client := scriptUpstream(http.StatusUnauthorized, http.Header{
			"WWW-Authenticate": {`Bearer realm="api.github.com"`},
			"Set-Cookie":       {"gh_sess=secret"},
			"Content-Type":     {"application/json"},
		}, `{"message":"Requires authentication"}`, func(r *http.Request) {
			sawAuth = r.Header.Get("Authorization")
			sawCookie = r.Header.Get("Cookie")
		})
		cfg := testConfig()
		cfg.EnableReleaseMetadata = true
		cfg.AuthPassthrough = true
		logger, logs := newTestLogger()
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

		rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", http.Header{
			"Authorization": {"Bearer " + sentinelToken},
			"Cookie":        {"session=secret"},
		}, "")
		if sawAuth != "" {
			t.Fatalf("upstream Authorization = %q, want empty", sawAuth)
		}
		if sawCookie != "" {
			t.Fatalf("upstream Cookie = %q, want empty", sawCookie)
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("WWW-Authenticate leaked: %q", rec.Header().Get("WWW-Authenticate"))
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("Set-Cookie leaked: %q", rec.Header().Get("Set-Cookie"))
		}
		if strings.Contains(logs.String(), sentinelToken) {
			t.Fatalf("logs leaked token: %s", logs.String())
		}
	})

	t.Run("auth_passthrough_disabled_strips_credentials_and_preserves_401", func(t *testing.T) {
		var sawAuth, sawCookie string
		client := scriptUpstream(http.StatusUnauthorized, http.Header{
			"WWW-Authenticate": {`Bearer realm="api.github.com"`},
			"Set-Cookie":       {"gh_sess=secret"},
		}, `{"message":"Requires authentication"}`, func(r *http.Request) {
			sawAuth = r.Header.Get("Authorization")
			sawCookie = r.Header.Get("Cookie")
		})
		cfg := testConfig()
		cfg.EnableReleaseMetadata = true
		cfg.AuthPassthrough = false
		logger, logs := newTestLogger()
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

		rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", http.Header{
			"Authorization": {"Bearer " + sentinelToken},
			"Cookie":        {"session=secret"},
		}, "")
		if sawAuth != "" {
			t.Fatalf("upstream Authorization = %q, want empty", sawAuth)
		}
		if sawCookie != "" {
			t.Fatalf("upstream Cookie = %q, want empty", sawCookie)
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("WWW-Authenticate leaked: %q", rec.Header().Get("WWW-Authenticate"))
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("Set-Cookie leaked: %q", rec.Header().Get("Set-Cookie"))
		}
		if strings.Contains(logs.String(), sentinelToken) {
			t.Fatalf("logs leaked token: %s", logs.String())
		}
	})

	t.Run("3xx_redirects_rejected_with_502_and_never_followed", func(t *testing.T) {
		for _, status := range []int{
			http.StatusMovedPermanently,
			http.StatusFound,
			http.StatusSeeOther,
			http.StatusTemporaryRedirect,
			http.StatusPermanentRedirect,
		} {
			t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
				var calls int
				client := scriptUpstream(status, http.Header{
					"Location": {"https://evil.example/steal-token"},
				}, "", func(r *http.Request) {
					calls++
					if r.URL.Host != apiUpstreamHost {
						t.Errorf("redirect followed to %q", r.URL.Host)
					}
				})
				cfg := testConfig()
				cfg.EnableReleaseMetadata = true
				cfg.AuthPassthrough = true
				logger, logs := newTestLogger()
				h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

				rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", http.Header{
					"Authorization": {"Bearer " + sentinelToken},
				}, "")
				if calls != 1 {
					t.Fatalf("upstream calls=%d, want 1", calls)
				}
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status=%d, want 502", rec.Code)
				}
				if rec.Header().Get("Location") != "" {
					t.Fatalf("Location leaked: %q", rec.Header().Get("Location"))
				}
				if !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
					t.Fatalf("logs missing upstream_redirect: %s", logs.String())
				}
				if strings.Contains(logs.String(), "evil.example") || strings.Contains(logs.String(), sentinelToken) {
					t.Fatalf("logs leaked redirect target or token: %s", logs.String())
				}
			})
		}
	})

	t.Run("304_not_modified_allowed_without_location", func(t *testing.T) {
		client := scriptUpstream(http.StatusNotModified, http.Header{
			"ETag":                  {`"v1"`},
			"X-RateLimit-Remaining": {"59"},
		}, "", nil)
		cfg := testConfig()
		cfg.EnableReleaseMetadata = true
		h := newHandler(cfg, handlerOptions{Client: client})

		rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", http.Header{
			"If-None-Match": {`"v1"`},
		}, "")
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d bodyLen=%d, want 304 empty", rec.Code, rec.Body.Len())
		}
		if rec.Header().Get("ETag") != `"v1"` {
			t.Fatalf("ETag=%q, want %q", rec.Header().Get("ETag"), `"v1"`)
		}
	})
}

func TestReleaseMetadataResponseSizeCeiling(t *testing.T) {
	t.Run("known_content_length_over_4MiB_returns_502", func(t *testing.T) {
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {"application/json"}},
					Body:          io.NopCloser(bytes.NewReader(nil)),
					ContentLength: releaseMetadataMaxResponseBytes + 1,
					Request:       r,
				}, nil
			}),
		}
		cfg := testConfig()
		cfg.EnableReleaseMetadata = true
		logger, logs := newTestLogger()
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

		rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases", nil, "")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", rec.Code)
		}
		if !strings.Contains(logs.String(), `"error_kind":"release_metadata_too_large"`) {
			t.Fatalf("logs missing release_metadata_too_large: %s", logs.String())
		}
	})

	t.Run("chunked_stream_at_4MiB_succeeds", func(t *testing.T) {
		payload := bytes.Repeat([]byte("a"), releaseMetadataMaxResponseBytes)
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {"application/json"}},
					Body:          io.NopCloser(bytes.NewReader(payload)),
					ContentLength: -1,
					Request:       r,
				}, nil
			}),
		}
		cfg := testConfig()
		cfg.EnableReleaseMetadata = true
		h := newHandler(cfg, handlerOptions{Client: client})

		rec := proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases", nil, "")
		if rec.Code != http.StatusOK || rec.Body.Len() != releaseMetadataMaxResponseBytes {
			t.Fatalf("status=%d len=%d, want 200 and %d", rec.Code, rec.Body.Len(), releaseMetadataMaxResponseBytes)
		}
	})

	t.Run("chunked_stream_over_4MiB_aborts_and_records_upstream_error", func(t *testing.T) {
		payload := bytes.Repeat([]byte("a"), releaseMetadataMaxResponseBytes+1)
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {"application/json"}},
					Body:          io.NopCloser(bytes.NewReader(payload)),
					ContentLength: -1,
					Request:       r,
				}, nil
			}),
		}
		cfg := testConfig()
		cfg.EnableReleaseMetadata = true
		logger, logs := newTestLogger()
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

		assertAbortAndUpstreamError(t, h, func() {
			proxyRequest(t, h, http.MethodGet, "/https://api.github.com/repos/o/r/releases", nil, "")
		})
		if !strings.Contains(logs.String(), `"error_kind":"release_metadata_too_large"`) {
			t.Fatalf("logs missing release_metadata_too_large: %s", logs.String())
		}
	})
}

func TestLandingPage(t *testing.T) {
	t.Run("default_enabled_headers_and_body", func(t *testing.T) {
		cleanConfigEnv(t)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, &calls)})

		req := httptest.NewRequest(http.MethodGet, "http://internal-secret.corp/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200; body=%q", rec.Code, rec.Body.String())
		}
		if calls.Load() != 0 {
			t.Fatalf("upstream calls=%d, want 0", calls.Load())
		}
		for name, want := range map[string]string{
			"Content-Type":            "text/plain; charset=utf-8",
			"Cache-Control":           "private, no-store",
			"Content-Security-Policy": "default-src 'none'; sandbox",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
		} {
			if got := rec.Header().Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		body := rec.Body.String()
		for _, want := range []string{
			"service: gitrelay",
			"clone_fetch: enabled",
			"auth_passthrough: disabled",
			"push: disabled",
			"release_download: disabled",
			"archive_download: disabled",
			"raw_download: disabled",
			"lfs: disabled",
			"release_metadata: disabled",
			"repo_allowlist: disabled",
			"repo_blocklist: disabled",
			"git_smart_http: https://relay.example.com/https://github.com/<owner>/<repo>.git",
			"git_clone: git clone https://relay.example.com/https://github.com/<owner>/<repo>.git",
			`git_instead_of: git config --global url."https://relay.example.com/https://github.com/".insteadOf "https://github.com/"`,
			"  - GitHub web pages (HTML)\n",
			"  - Private repository authentication (Authorization passthrough disabled)\n",
			"  - git push (git-receive-pack)\n",
			"  - Public release asset downloads\n",
			"  - Archive downloads\n",
			"  - raw.githubusercontent.com\n",
			"  - Git LFS downloads, uploads, and non-GitHub LFS servers\n",
			"  - api.github.com\n",
			"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts\n",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("landing page body missing %q:\n%s", want, body)
			}
		}
		for _, forbidden := range []string{
			"<html",
			"<script",
			"<style",
			"internal-secret.corp",
			"https://<relay>/",
			"OWNER/REPO",
			"curl ",
			"releases/download/",
			"releases/latest/download/",
			"/archive/",
			"/info/lfs/objects/batch",
			"api.github.com/repos/",
			"Private repository release assets",
			"403 repository not allowed",
		} {
			if strings.Contains(strings.ToLower(body), strings.ToLower(forbidden)) {
				t.Errorf("landing page body unexpectedly contains %q:\n%s", forbidden, body)
			}
		}
	})

	t.Run("capability_flags_and_routes_reflect_config", func(t *testing.T) {
		cfg := testConfig()
		cfg.AuthPassthrough = true
		cfg.EnablePush = true
		cfg.EnableReleaseDownload = true
		cfg.EnableArchiveDownload = true
		cfg.EnableRawDownload = true
		cfg.EnableLFS = true
		cfg.EnableReleaseMetadata = true
		allowedOwners, allowedRepos, err := parseRepoRules("ALLOWED_REPOS", "secret-org/*,other-org/private-repo")
		if err != nil {
			t.Fatal(err)
		}
		blockedOwners, blockedRepos, err := parseRepoRules("BLOCKED_REPOS", "blocked-org/*,secret-org/blocked-repo")
		if err != nil {
			t.Fatal(err)
		}
		cfg.RepoPolicy = repoPolicy{
			allowedOwners: allowedOwners,
			allowedRepos:  allowedRepos,
			blockedOwners: blockedOwners,
			blockedRepos:  blockedRepos,
		}
		h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil)})

		rec := proxyRequest(t, h, http.MethodGet, "/", nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200", rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			"clone_fetch: enabled",
			"auth_passthrough: enabled",
			"push: enabled",
			"release_download: enabled",
			"archive_download: enabled",
			"raw_download: enabled",
			"lfs: enabled",
			"release_metadata: enabled",
			"repo_allowlist: enabled",
			"repo_blocklist: enabled",
			"git_smart_http: https://relay.example.com/https://github.com/<owner>/<repo>.git",
			"release_download: https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>",
			"release_latest: https://relay.example.com/https://github.com/<owner>/<repo>/releases/latest/download/<asset>",
			"archive_download: https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz (or .zip)",
			"raw_download: https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>",
			"raw_github: https://relay.example.com/https://github.com/<owner>/<repo>/raw/<ref>/<path>",
			"raw_blob: https://relay.example.com/https://github.com/<owner>/<repo>/blob/<ref>/<path> (rewritten to raw.githubusercontent.com)",
			"lfs_batch: POST https://relay.example.com/https://github.com/<owner>/<repo>.git/info/lfs/objects/batch (operation: download only)",
			"release_metadata_list: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases[?per_page=<n>&page=<n>]",
			"release_metadata_latest: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest",
			"release_metadata_tag: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/tags/<tag>",
			"release_metadata_id: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/<id>",
			"release_metadata_tags: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/tags[?per_page=<n>&page=<n>]",
			"git_clone: git clone https://relay.example.com/https://github.com/<owner>/<repo>.git",
			`git_instead_of: git config --global url."https://relay.example.com/https://github.com/".insteadOf "https://github.com/"`,
			"release_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>",
			"archive_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz",
			"raw_download: curl -fsS https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>",
			"release_metadata: curl -fsS https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest",
			"  - Git LFS uploads and non-GitHub LFS servers\n",
			"  - api.github.com endpoints outside the five read-only release and tag routes\n",
			"  - Private repository release assets, archive downloads, raw downloads, and release/tag metadata\n",
			"  - Repositories disallowed by relay policy (returns 403 repository not allowed)\n",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("landing page body missing %q:\n%s", want, body)
			}
		}
		for _, forbidden := range []string{
			"https://<relay>/",
			"owner/repo",
			"secret-org",
			"other-org",
			"private-repo",
			"blocked-org",
			"blocked-repo",
			"git push (git-receive-pack)",
			"Authorization passthrough disabled",
			"Public release asset downloads",
			"  - Archive downloads\n",
			"  - raw.githubusercontent.com\n",
		} {
			if strings.Contains(strings.ToLower(body), strings.ToLower(forbidden)) {
				t.Errorf("landing page body unexpectedly contains %q:\n%s", forbidden, body)
			}
		}
	})

	t.Run("unsupported_entries_match_feature_flag_combinations", func(t *testing.T) {
		baseExamples := []string{
			"  git_clone: git clone https://relay.example.com/https://github.com/<owner>/<repo>.git",
			`  git_instead_of: git config --global url."https://relay.example.com/https://github.com/".insteadOf "https://github.com/"`,
		}
		for _, tc := range []struct {
			name            string
			authPassthrough bool
			enablePush      bool
			releaseDownload bool
			archiveDownload bool
			rawDownload     bool
			lfs             bool
			releaseMetadata bool
			allowlist       bool
			blocklist       bool
			wantExamples    []string
			wantUnsupported []string
		}{
			{
				name:         "all_disabled",
				wantExamples: baseExamples,
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Public release asset downloads",
					"  - Archive downloads",
					"  - raw.githubusercontent.com",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "auth_and_push_enabled",
				authPassthrough: true,
				enablePush:      true,
				wantExamples:    baseExamples,
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Public release asset downloads",
					"  - Archive downloads",
					"  - raw.githubusercontent.com",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "release_only",
				releaseDownload: true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  release_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Archive downloads",
					"  - raw.githubusercontent.com",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com",
					"  - Private repository release assets",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "archive_only",
				archiveDownload: true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  archive_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Public release asset downloads",
					"  - raw.githubusercontent.com",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com",
					"  - Private repository archive downloads",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "release_and_archive",
				releaseDownload: true,
				archiveDownload: true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  release_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>",
					"  archive_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - raw.githubusercontent.com",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com",
					"  - Private repository release assets and archive downloads",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:        "raw_only",
				rawDownload: true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  raw_download: curl -fsS https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Public release asset downloads",
					"  - Archive downloads",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com",
					"  - Private repository raw downloads",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:         "lfs_only",
				lfs:          true,
				wantExamples: baseExamples,
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Public release asset downloads",
					"  - Archive downloads",
					"  - raw.githubusercontent.com",
					"  - Git LFS uploads and non-GitHub LFS servers",
					"  - api.github.com",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "release_metadata_only",
				releaseMetadata: true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  release_metadata: curl -fsS https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Public release asset downloads",
					"  - Archive downloads",
					"  - raw.githubusercontent.com",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com endpoints outside the five read-only release and tag routes",
					"  - Private repository release/tag metadata",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "three_public_features",
				releaseDownload: true,
				rawDownload:     true,
				releaseMetadata: true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  release_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>",
					"  raw_download: curl -fsS https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>",
					"  release_metadata: curl -fsS https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Private repository authentication (Authorization passthrough disabled)",
					"  - git push (git-receive-pack)",
					"  - Archive downloads",
					"  - Git LFS downloads, uploads, and non-GitHub LFS servers",
					"  - api.github.com endpoints outside the five read-only release and tag routes",
					"  - Private repository release assets, raw downloads, and release/tag metadata",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
			{
				name:            "all_enabled_with_repo_policy",
				authPassthrough: true,
				enablePush:      true,
				releaseDownload: true,
				archiveDownload: true,
				rawDownload:     true,
				lfs:             true,
				releaseMetadata: true,
				allowlist:       true,
				blocklist:       true,
				wantExamples: append(append([]string(nil), baseExamples...),
					"  release_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>",
					"  archive_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz",
					"  raw_download: curl -fsS https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>",
					"  release_metadata: curl -fsS https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest",
				),
				wantUnsupported: []string{
					"  - GitHub web pages (HTML)",
					"  - Git LFS uploads and non-GitHub LFS servers",
					"  - api.github.com endpoints outside the five read-only release and tag routes",
					"  - Private repository release assets, archive downloads, raw downloads, and release/tag metadata",
					"  - Repositories disallowed by relay policy (returns 403 repository not allowed)",
					"  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts",
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := testConfig()
				cfg.AuthPassthrough = tc.authPassthrough
				cfg.EnablePush = tc.enablePush
				cfg.EnableReleaseDownload = tc.releaseDownload
				cfg.EnableArchiveDownload = tc.archiveDownload
				cfg.EnableRawDownload = tc.rawDownload
				cfg.EnableLFS = tc.lfs
				cfg.EnableReleaseMetadata = tc.releaseMetadata
				if tc.allowlist {
					owners, repos, err := parseRepoRules("ALLOWED_REPOS", "corp-allow/*")
					if err != nil {
						t.Fatal(err)
					}
					cfg.RepoPolicy.allowedOwners = owners
					cfg.RepoPolicy.allowedRepos = repos
				}
				if tc.blocklist {
					owners, repos, err := parseRepoRules("BLOCKED_REPOS", "corp-deny/*")
					if err != nil {
						t.Fatal(err)
					}
					cfg.RepoPolicy.blockedOwners = owners
					cfg.RepoPolicy.blockedRepos = repos
				}
				h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil)})

				req := httptest.NewRequest(http.MethodGet, "http://internal-secret.corp/", nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d, want 200; body=%q", rec.Code, rec.Body.String())
				}
				body := rec.Body.String()
				if strings.Contains(strings.ToLower(body), "internal-secret.corp") {
					t.Errorf("landing page unexpectedly reflected request Host:\n%s", body)
				}
				if strings.Contains(body, "https://<relay>/") || strings.Contains(body, "OWNER/REPO") {
					t.Errorf("landing page contains inconsistent placeholder syntax:\n%s", body)
				}
				if !tc.releaseMetadata && strings.Contains(strings.ToLower(body), "api.github.com/repos/") {
					t.Errorf("landing page unexpectedly contains api.github.com/repos/ when release_metadata is disabled:\n%s", body)
				}
				if tc.releaseMetadata && !strings.Contains(body, "api.github.com/repos/") {
					t.Errorf("landing page missing api.github.com/repos/ when release_metadata is enabled:\n%s", body)
				}

				_, afterExamples, ok := strings.Cut(body, "\nexamples (replace relay.example.com with your relay host):\n")
				if !ok {
					t.Fatalf("landing page missing examples section:\n%s", body)
				}
				examplesSection, unsupportedSection, ok := strings.Cut(afterExamples, "\nunsupported:\n")
				if !ok {
					t.Fatalf("landing page missing unsupported section:\n%s", body)
				}
				wantExamplesBlock := strings.Join(tc.wantExamples, "\n") + "\n"
				if examplesSection != wantExamplesBlock {
					t.Errorf("examples section mismatch:\ngot:\n%s\nwant:\n%s", examplesSection, wantExamplesBlock)
				}
				wantBlock := strings.Join(tc.wantUnsupported, "\n") + "\n"
				if unsupportedSection != wantBlock {
					t.Errorf("unsupported section mismatch:\ngot:\n%s\nwant:\n%s", unsupportedSection, wantBlock)
				}
			})
		}
	})

	t.Run("repo_policy_flags_toggle_independently_without_leaking_rules", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			allowedRepos  string
			blockedRepos  string
			wantAllowlist string
			wantBlocklist string
			forbidden     []string
		}{
			{
				name:          "allowlist_only",
				allowedRepos:  "corp-allow/*,team-a/service-x",
				wantAllowlist: "repo_allowlist: enabled",
				wantBlocklist: "repo_blocklist: disabled",
				forbidden:     []string{"corp-allow", "team-a", "service-x"},
			},
			{
				name:          "blocklist_only",
				blockedRepos:  "corp-deny/*,team-b/secret-y",
				wantAllowlist: "repo_allowlist: disabled",
				wantBlocklist: "repo_blocklist: enabled",
				forbidden:     []string{"corp-deny", "team-b", "secret-y"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cleanConfigEnv(t)
				if tc.allowedRepos != "" {
					t.Setenv("ALLOWED_REPOS", tc.allowedRepos)
				}
				if tc.blockedRepos != "" {
					t.Setenv("BLOCKED_REPOS", tc.blockedRepos)
				}
				cfg, err := loadConfig()
				if err != nil {
					t.Fatal(err)
				}
				h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil)})

				rec := proxyRequest(t, h, http.MethodGet, "/", nil, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d, want 200", rec.Code)
				}
				body := rec.Body.String()
				if !strings.Contains(body, tc.wantAllowlist) {
					t.Errorf("landing page body missing %q:\n%s", tc.wantAllowlist, body)
				}
				if !strings.Contains(body, tc.wantBlocklist) {
					t.Errorf("landing page body missing %q:\n%s", tc.wantBlocklist, body)
				}
				if !strings.Contains(body, "  - Repositories disallowed by relay policy (returns 403 repository not allowed)\n") {
					t.Errorf("landing page body missing repo policy unsupported notice:\n%s", body)
				}
				for _, secret := range tc.forbidden {
					if strings.Contains(strings.ToLower(body), secret) {
						t.Errorf("landing page body unexpectedly leaked repo policy rule %q:\n%s", secret, body)
					}
				}
			})
		}
	})

	t.Run("disabled_returns_400_invalid_upstream_url", func(t *testing.T) {
		cfg := testConfig()
		cfg.EnableLandingPage = false
		h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil)})

		rec := proxyRequest(t, h, http.MethodGet, "/", nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "invalid upstream URL") {
			t.Fatalf("body=%q, want invalid upstream URL", rec.Body.String())
		}
	})

	t.Run("query_parameters_return_400_without_reflection_or_redirect", func(t *testing.T) {
		h := newHandler(testConfig(), handlerOptions{Client: noUpstreamClient(t, nil)})

		for _, path := range []string{"/?q=https://github.com/owner/repo", "/?"} {
			rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET %s status=%d, want 400", path, rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Fatalf("GET %s unexpected Location=%q", path, loc)
			}
			body := rec.Body.String()
			if !strings.Contains(body, "invalid upstream URL") {
				t.Fatalf("GET %s body=%q, want invalid upstream URL", path, body)
			}
			if strings.Contains(body, "owner/repo") || strings.Contains(body, "q=") {
				t.Fatalf("GET %s reflected query parameters in body=%q", path, body)
			}
		}
	})

	t.Run("head_and_post_root_preserve_existing_behavior", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			enableDownloads  bool
			wantHeadAllowHdr string
		}{
			{"default", false, "GET, POST"},
			{"downloads_enabled", true, "GET, POST"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := testConfig()
				cfg.EnableReleaseDownload = tc.enableDownloads
				cfg.EnableArchiveDownload = tc.enableDownloads
				cfg.EnableRawDownload = tc.enableDownloads
				cfg.EnableReleaseMetadata = tc.enableDownloads
				h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil)})

				headRec := proxyRequest(t, h, http.MethodHead, "/", nil, "")
				if headRec.Code != http.StatusMethodNotAllowed {
					t.Fatalf("HEAD / status=%d, want 405", headRec.Code)
				}
				if got := headRec.Header().Get("Allow"); got != tc.wantHeadAllowHdr {
					t.Fatalf("HEAD / Allow=%q, want %q", got, tc.wantHeadAllowHdr)
				}

				postRec := proxyRequest(t, h, http.MethodPost, "/", nil, "")
				if postRec.Code != http.StatusBadRequest {
					t.Fatalf("POST / status=%d, want 400", postRec.Code)
				}
				if !strings.Contains(postRec.Body.String(), "invalid upstream URL") {
					t.Fatalf("POST / body=%q, want invalid upstream URL", postRec.Body.String())
				}
			})
		}
	})

	t.Run("rejects_unexpected_request_body", func(t *testing.T) {
		h := newHandler(testConfig(), handlerOptions{Client: noUpstreamClient(t, nil)})

		t.Run("content_length", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://relay.example.com/", strings.NewReader("unexpected"))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET / with body status=%d, want 400", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), "request body is not supported") {
				t.Fatalf("body=%q, want request body is not supported", rec.Body.String())
			}
		})

		t.Run("transfer_encoding", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://relay.example.com/", nil)
			req.TransferEncoding = []string{"chunked"}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET / with chunked Transfer-Encoding status=%d, want 400", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), "request body is not supported") {
				t.Fatalf("body=%q, want request body is not supported", rec.Body.String())
			}
		})
	})

	t.Run("rate_limit_enforced", func(t *testing.T) {
		cfg := testConfig()
		cfg.RequestsPerSec = 1
		cfg.Burst = 1
		now := time.Unix(1000, 0)
		h := newHandler(cfg, handlerOptions{
			Client: noUpstreamClient(t, nil),
			Now:    func() time.Time { return now },
		})

		first := proxyRequest(t, h, http.MethodGet, "/", nil, "")
		if first.Code != http.StatusOK {
			t.Fatalf("first GET / status=%d, want 200", first.Code)
		}
		second := proxyRequest(t, h, http.MethodGet, "/", nil, "")
		if second.Code != http.StatusTooManyRequests {
			t.Fatalf("second GET / status=%d, want 429", second.Code)
		}
		if second.Header().Get("Retry-After") != "1" {
			t.Fatalf("Retry-After=%q, want 1", second.Header().Get("Retry-After"))
		}
		if h.stats.rejectedRateLimit.Load() != 1 {
			t.Fatalf("rejectedRateLimit=%d, want 1", h.stats.rejectedRateLimit.Load())
		}
	})

	t.Run("does_not_consume_upstream_slots", func(t *testing.T) {
		cfg := testConfig()
		cfg.Concurrency = 1
		h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil)})

		// Occupy the single upstream concurrency slot.
		h.slots <- struct{}{}
		rec := proxyRequest(t, h, http.MethodGet, "/", nil, "")
		<-h.slots

		if rec.Code != http.StatusOK {
			t.Fatalf("GET / under full upstream concurrency status=%d, want 200", rec.Code)
		}
		if h.stats.rejectedConcurrency.Load() != 0 {
			t.Fatalf("rejectedConcurrency=%d, want 0", h.stats.rejectedConcurrency.Load())
		}
	})
}

func TestGitStalledBodyReadTimeoutReleasesSlots(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		contentType string
		enablePush  bool
		metricName  string
	}{
		{
			name:        "upload_pack",
			path:        "/https://github.com/o/r.git/git-upload-pack",
			contentType: "application/x-git-upload-pack-request",
			metricName:  "gitrelay_upload_pack_total",
		},
		{
			name:        "receive_pack",
			path:        "/https://github.com/o/r.git/git-receive-pack",
			contentType: "application/x-git-receive-pack-request",
			enablePush:  true,
			metricName:  "gitrelay_receive_pack_total",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					_, _ = io.Copy(io.Discard, r.Body)
					w.WriteHeader(http.StatusOK)
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				_, _ = io.WriteString(w, "0000")
			})

			logger, logs := newTestLogger()
			cfg := testConfig()
			cfg.Concurrency = 8
			cfg.Burst = 20
			if tc.enablePush {
				cfg.EnablePush = true
				cfg.AuthPassthrough = true
			}
			h := newHandler(cfg, handlerOptions{
				Client:             client,
				Logger:             logger,
				GitBodyReadTimeout: 150 * time.Millisecond,
			})

			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)

			rawReq := fmt.Sprintf(
				"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: 64\r\n\r\n0",
				tc.path,
				srv.Listener.Addr().String(),
				tc.contentType,
			)

			conns := make([]net.Conn, cfg.Concurrency)
			for i := range conns {
				conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
				if err != nil {
					t.Fatalf("dial stalled conn %d: %v", i, err)
				}
				conns[i] = conn
				t.Cleanup(func() { _ = conn.Close() })
				if _, err := io.WriteString(conn, rawReq); err != nil {
					t.Fatalf("write stalled request on conn %d: %v", i, err)
				}
			}

			for i, conn := range conns {
				_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatalf("read timeout response on conn %d: %v", i, err)
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusRequestTimeout {
					t.Fatalf("conn %d status=%d body=%q, want 408", i, resp.StatusCode, string(body))
				}
				if !resp.Close {
					t.Fatalf("conn %d resp.Close=false, want true (Connection: close)", i)
				}
				if !strings.Contains(string(body), "git request body read timed out") {
					t.Fatalf("conn %d unexpected body: %q", i, string(body))
				}
			}

			// After all stalled connections time out, slots must be released so a legitimate info/refs succeeds.
			validResp, err := srv.Client().Get(srv.URL + infoRefsPath)
			if err != nil {
				t.Fatalf("GET info/refs after timeout: %v", err)
			}
			validBody, _ := io.ReadAll(validResp.Body)
			_ = validResp.Body.Close()
			if validResp.StatusCode != http.StatusOK || string(validBody) != "0000" {
				t.Fatalf("GET info/refs after timeout: status=%d body=%q, want 200 \"0000\"", validResp.StatusCode, string(validBody))
			}

			metricsResp, err := srv.Client().Get(srv.URL + "/metrics")
			if err != nil {
				t.Fatalf("GET /metrics: %v", err)
			}
			metricsBody, _ := io.ReadAll(metricsResp.Body)
			_ = metricsResp.Body.Close()
			for _, want := range []string{
				"gitrelay_active_requests 0\n",
				"gitrelay_upstream_errors_total 0\n",
				fmt.Sprintf("%s %d\n", tc.metricName, cfg.Concurrency),
			} {
				if !strings.Contains(string(metricsBody), want) {
					t.Fatalf("metrics missing %q:\n%s", want, string(metricsBody))
				}
			}

			srv.Close()
			if !strings.Contains(logs.String(), `"error_kind":"request_timeout"`) {
				t.Fatalf("logs missing error_kind=request_timeout:\n%s", logs.String())
			}
		})
	}
}

func TestGitStreamingBodyWithinIdleDeadlineSucceeds(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		contentType string
		respType    string
		enablePush  bool
	}{
		{
			name:        "upload_pack",
			path:        "/https://github.com/o/r.git/git-upload-pack",
			contentType: "application/x-git-upload-pack-request",
			respType:    "application/x-git-upload-pack-result",
		},
		{
			name:        "receive_pack",
			path:        "/https://github.com/o/r.git/git-receive-pack",
			contentType: "application/x-git-receive-pack-request",
			respType:    "application/x-git-receive-pack-result",
			enablePush:  true,
		},
	}

	chunks := []string{"0009want ", "0009have ", "0009done\n", "0000"}
	wantBody := strings.Join(chunks, "")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody atomic.Value
			client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("upstream read body: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				gotBody.Store(string(b))
				w.Header().Set("Content-Type", tc.respType)
				_, _ = io.WriteString(w, "ok")
			})

			cfg := testConfig()
			if tc.enablePush {
				cfg.EnablePush = true
				cfg.AuthPassthrough = true
			}
			h := newHandler(cfg, handlerOptions{
				Client:             client,
				GitBodyReadTimeout: 150 * time.Millisecond,
			})

			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)

			conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			headers := fmt.Sprintf(
				"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
				tc.path,
				srv.Listener.Addr().String(),
				tc.contentType,
				len(wantBody),
			)
			if _, err := io.WriteString(conn, headers); err != nil {
				t.Fatalf("write headers: %v", err)
			}

			// Send 4 chunks spaced 60ms apart (~180ms total > 150ms per-read idle timeout).
			for i, chunk := range chunks {
				if i > 0 {
					time.Sleep(60 * time.Millisecond)
				}
				if _, err := io.WriteString(conn, chunk); err != nil {
					t.Fatalf("write chunk %d: %v", i, err)
				}
			}

			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || string(respBody) != "ok" {
				t.Fatalf("status=%d body=%q, want 200 \"ok\"", resp.StatusCode, string(respBody))
			}
			if got, _ := gotBody.Load().(string); got != wantBody {
				t.Fatalf("upstream body=%q, want %q", got, wantBody)
			}
		})
	}
}

func TestGitBodyClearsReadDeadlineForKeepAliveReuse(t *testing.T) {
	const (
		uploadPath = "/https://github.com/o/r.git/git-upload-pack"
		reqBody    = "0000"
	)

	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = io.WriteString(w, "0000")
	})

	h := newHandler(testConfig(), handlerOptions{
		Client:             client,
		GitBodyReadTimeout: 100 * time.Millisecond,
	})

	srv := httptest.NewUnstartedServer(h)
	srv.Config.IdleTimeout = 5 * time.Second
	srv.Start()
	t.Cleanup(srv.Close)

	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	br := bufio.NewReader(conn)

	rawReq := fmt.Sprintf(
		"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: %d\r\n\r\n%s",
		uploadPath,
		srv.Listener.Addr().String(),
		len(reqBody),
		reqBody,
	)

	sendAndCheck := func(attempt int) {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.WriteString(conn, rawReq); err != nil {
			t.Fatalf("attempt %d write: %v", attempt, err)
		}
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("attempt %d read response: %v", attempt, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("attempt %d status=%d body=%q, want 200", attempt, resp.StatusCode, string(body))
		}
	}

	sendAndCheck(1)
	// Wait longer than GitBodyReadTimeout (100ms) but well below IdleTimeout (5s).
	// If the read deadline was not cleared, the keep-alive connection would time out.
	time.Sleep(200 * time.Millisecond)
	sendAndCheck(2)
}

func TestGitSlowDripBodyTimeoutReleasesSlots(t *testing.T) {
	cases := []struct {
		name         string
		path         string
		contentType  string
		enablePush   bool
		metricName   string
		initialBurst int
	}{
		{
			name:        "upload_pack",
			path:        "/https://github.com/o/r.git/git-upload-pack",
			contentType: "application/x-git-upload-pack-request",
			metricName:  "gitrelay_upload_pack_total",
		},
		{
			name:        "receive_pack",
			path:        "/https://github.com/o/r.git/git-receive-pack",
			contentType: "application/x-git-receive-pack-request",
			enablePush:  true,
			metricName:  "gitrelay_receive_pack_total",
		},
		{
			name:         "upload_pack_burst_then_slow_drip",
			path:         "/https://github.com/o/r.git/git-upload-pack",
			contentType:  "application/x-git-upload-pack-request",
			metricName:   "gitrelay_upload_pack_total",
			initialBurst: 4 << 10,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					_, _ = io.Copy(io.Discard, r.Body)
					w.WriteHeader(http.StatusOK)
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				_, _ = io.WriteString(w, "0000")
			})

			logger, logs := newTestLogger()
			cfg := testConfig()
			cfg.Concurrency = 2
			cfg.Burst = 20
			cfg.GitRequestBytes = 64 << 10
			cfg.GitPushBytes = 64 << 10
			if tc.enablePush {
				cfg.EnablePush = true
				cfg.AuthPassthrough = true
			}
			h := newHandler(cfg, handlerOptions{
				Client:             client,
				Logger:             logger,
				GitBodyReadTimeout: 200 * time.Millisecond,
			})

			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)

			headers := fmt.Sprintf(
				"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nTransfer-Encoding: chunked\r\n\r\n",
				tc.path,
				srv.Listener.Addr().String(),
				tc.contentType,
			)

			conns := make([]net.Conn, cfg.Concurrency)
			stopDrip := make(chan struct{})
			var wg sync.WaitGroup
			t.Cleanup(func() {
				select {
				case <-stopDrip:
				default:
					close(stopDrip)
				}
				wg.Wait()
			})

			for i := range conns {
				conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
				if err != nil {
					t.Fatalf("dial slow-drip conn %d: %v", i, err)
				}
				conns[i] = conn
				t.Cleanup(func() { _ = conn.Close() })
				if _, err := io.WriteString(conn, headers); err != nil {
					t.Fatalf("write headers on conn %d: %v", i, err)
				}
				if tc.initialBurst > 0 {
					burst := fmt.Sprintf("%x\r\n%s\r\n", tc.initialBurst, strings.Repeat("a", tc.initialBurst))
					if _, err := io.WriteString(conn, burst); err != nil {
						t.Fatalf("write initial burst on conn %d: %v", i, err)
					}
				}
				wg.Add(1)
				go func(c net.Conn) {
					defer wg.Done()
					ticker := time.NewTicker(80 * time.Millisecond)
					defer ticker.Stop()
					for {
						if _, err := io.WriteString(c, "1\r\na\r\n"); err != nil {
							return
						}
						select {
						case <-stopDrip:
							return
						case <-ticker.C:
						}
					}
				}(conn)
			}

			for i, conn := range conns {
				_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatalf("read timeout response on conn %d: %v", i, err)
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusRequestTimeout {
					t.Fatalf("conn %d status=%d body=%q, want 408", i, resp.StatusCode, string(body))
				}
				if !resp.Close {
					t.Fatalf("conn %d resp.Close=false, want true (Connection: close)", i)
				}
				if !strings.Contains(string(body), "git request body read timed out") {
					t.Fatalf("conn %d unexpected body: %q", i, string(body))
				}
			}
			close(stopDrip)
			wg.Wait()

			// After all slow-drip connections time out, slots must be released so a legitimate info/refs succeeds.
			validResp, err := srv.Client().Get(srv.URL + infoRefsPath)
			if err != nil {
				t.Fatalf("GET info/refs after slow-drip timeout: %v", err)
			}
			validBody, _ := io.ReadAll(validResp.Body)
			_ = validResp.Body.Close()
			if validResp.StatusCode != http.StatusOK || string(validBody) != "0000" {
				t.Fatalf("GET info/refs after slow-drip timeout: status=%d body=%q, want 200 \"0000\"", validResp.StatusCode, string(validBody))
			}

			metricsResp, err := srv.Client().Get(srv.URL + "/metrics")
			if err != nil {
				t.Fatalf("GET /metrics: %v", err)
			}
			metricsBody, _ := io.ReadAll(metricsResp.Body)
			_ = metricsResp.Body.Close()
			for _, want := range []string{
				"gitrelay_active_requests 0\n",
				"gitrelay_upstream_errors_total 0\n",
				fmt.Sprintf("%s %d\n", tc.metricName, cfg.Concurrency),
			} {
				if !strings.Contains(string(metricsBody), want) {
					t.Fatalf("metrics missing %q:\n%s", want, string(metricsBody))
				}
			}

			srv.Close()
			if !strings.Contains(logs.String(), `"error_kind":"request_timeout"`) {
				t.Fatalf("logs missing error_kind=request_timeout:\n%s", logs.String())
			}
		})
	}
}

func TestGitBodyMaxDurationTimeoutReleasesSlots(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		contentType string
		enablePush  bool
		metricName  string
	}{
		{
			name:        "upload_pack",
			path:        "/https://github.com/o/r.git/git-upload-pack",
			contentType: "application/x-git-upload-pack-request",
			metricName:  "gitrelay_upload_pack_total",
		},
		{
			name:        "receive_pack",
			path:        "/https://github.com/o/r.git/git-receive-pack",
			contentType: "application/x-git-receive-pack-request",
			enablePush:  true,
			metricName:  "gitrelay_receive_pack_total",
		},
	}

	chunkPayload := strings.Repeat("b", 512)
	chunkWire := fmt.Sprintf("%x\r\n%s\r\n", len(chunkPayload), chunkPayload)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					_, _ = io.Copy(io.Discard, r.Body)
					w.WriteHeader(http.StatusOK)
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				_, _ = io.WriteString(w, "0000")
			})

			logger, logs := newTestLogger()
			cfg := testConfig()
			cfg.Concurrency = 2
			cfg.Burst = 20
			cfg.GitRequestBytes = 64 << 10
			cfg.GitPushBytes = 64 << 10
			if tc.enablePush {
				cfg.EnablePush = true
				cfg.AuthPassthrough = true
			}
			h := newHandler(cfg, handlerOptions{
				Client:                    client,
				Logger:                    logger,
				GitBodyReadTimeout:        200 * time.Millisecond,
				GitUploadPackMaxDuration:  250 * time.Millisecond,
				GitReceivePackMaxDuration: 250 * time.Millisecond,
			})

			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)

			headers := fmt.Sprintf(
				"POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nTransfer-Encoding: chunked\r\n\r\n",
				tc.path,
				srv.Listener.Addr().String(),
				tc.contentType,
			)

			conns := make([]net.Conn, cfg.Concurrency)
			stopStream := make(chan struct{})
			var wg sync.WaitGroup
			t.Cleanup(func() {
				select {
				case <-stopStream:
				default:
					close(stopStream)
				}
				wg.Wait()
			})

			for i := range conns {
				conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
				if err != nil {
					t.Fatalf("dial conn %d: %v", i, err)
				}
				conns[i] = conn
				t.Cleanup(func() { _ = conn.Close() })
				if _, err := io.WriteString(conn, headers); err != nil {
					t.Fatalf("write headers on conn %d: %v", i, err)
				}
				wg.Add(1)
				go func(c net.Conn) {
					defer wg.Done()
					// 512 bytes every 60ms (~8.5 KiB/s) stays well above the 1 KiB/s throughput floor
					// and below the 200ms idle timeout, so only the 250ms total duration cap triggers.
					ticker := time.NewTicker(60 * time.Millisecond)
					defer ticker.Stop()
					for {
						if _, err := io.WriteString(c, chunkWire); err != nil {
							return
						}
						select {
						case <-stopStream:
							return
						case <-ticker.C:
						}
					}
				}(conn)
			}

			for i, conn := range conns {
				_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatalf("read timeout response on conn %d: %v", i, err)
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusRequestTimeout {
					t.Fatalf("conn %d status=%d body=%q, want 408", i, resp.StatusCode, string(body))
				}
				if !resp.Close {
					t.Fatalf("conn %d resp.Close=false, want true (Connection: close)", i)
				}
				if !strings.Contains(string(body), "git request body read timed out") {
					t.Fatalf("conn %d unexpected body: %q", i, string(body))
				}
			}
			close(stopStream)
			wg.Wait()

			validResp, err := srv.Client().Get(srv.URL + infoRefsPath)
			if err != nil {
				t.Fatalf("GET info/refs after max-duration timeout: %v", err)
			}
			validBody, _ := io.ReadAll(validResp.Body)
			_ = validResp.Body.Close()
			if validResp.StatusCode != http.StatusOK || string(validBody) != "0000" {
				t.Fatalf("GET info/refs after max-duration timeout: status=%d body=%q, want 200 \"0000\"", validResp.StatusCode, string(validBody))
			}

			metricsResp, err := srv.Client().Get(srv.URL + "/metrics")
			if err != nil {
				t.Fatalf("GET /metrics: %v", err)
			}
			metricsBody, _ := io.ReadAll(metricsResp.Body)
			_ = metricsResp.Body.Close()
			for _, want := range []string{
				"gitrelay_active_requests 0\n",
				"gitrelay_upstream_errors_total 0\n",
				fmt.Sprintf("%s %d\n", tc.metricName, cfg.Concurrency),
			} {
				if !strings.Contains(string(metricsBody), want) {
					t.Fatalf("metrics missing %q:\n%s", want, string(metricsBody))
				}
			}

			srv.Close()
			if !strings.Contains(logs.String(), `"error_kind":"request_timeout"`) {
				t.Fatalf("logs missing error_kind=request_timeout:\n%s", logs.String())
			}
		})
	}
}

func TestIdleTimeoutReaderHardDeadlineAndThroughput(t *testing.T) {
	newReader := func(src io.Reader, timeout, maxDuration time.Duration, minBytesPerSec int64, nowFn func() time.Time) *idleTimeoutReader {
		return &idleTimeoutReader{
			r:              src,
			rc:             http.NewResponseController(httptest.NewRecorder()),
			timeout:        timeout,
			maxDuration:    maxDuration,
			minBytesPerSec: minBytesPerSec,
			now:            nowFn,
		}
	}

	t.Run("pre_read_hard_deadline", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		src := &steppedChunkReader{
			steps: []struct {
				data  string
				onEnd func()
			}{
				{data: "first"},
				{data: "second"},
			},
		}
		r := newReader(src, 10*time.Second, 30*time.Second, 0, func() time.Time { return now })

		buf := make([]byte, 32)
		n, err := r.Read(buf)
		if err != nil || string(buf[:n]) != "first" {
			t.Fatalf("first Read=(%d, %v, %q), want (5, nil, %q)", n, err, string(buf[:n]), "first")
		}
		if r.timedOut.Load() {
			t.Fatal("timedOut=true after first read, want false")
		}

		now = now.Add(30 * time.Second)
		n, err = r.Read(buf)
		if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("second Read=(%d, %v), want (0, os.ErrDeadlineExceeded)", n, err)
		}
		if !r.timedOut.Load() {
			t.Fatal("timedOut=false after pre-read hardDeadline, want true")
		}
		if src.idx != 1 {
			t.Fatalf("underlying Read calls=%d, want 1 (must not read past hardDeadline)", src.idx)
		}
	})

	t.Run("post_read_hard_deadline", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		src := &steppedChunkReader{
			steps: []struct {
				data  string
				onEnd func()
			}{
				{
					data: "slow-chunk",
					onEnd: func() {
						now = now.Add(30 * time.Second)
					},
				},
			},
		}
		r := newReader(src, 10*time.Second, 30*time.Second, 0, func() time.Time { return now })

		buf := make([]byte, 32)
		n, err := r.Read(buf)
		if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("Read=(%d, %v), want (0, os.ErrDeadlineExceeded)", n, err)
		}
		if !r.timedOut.Load() {
			t.Fatal("timedOut=false after post-read hardDeadline, want true")
		}
	})

	t.Run("throughput_just_above_threshold_resets_window", func(t *testing.T) {
		now := time.Unix(1700000000, 0)
		const (
			timeout        = 10 * time.Second
			minBytesPerSec = 1024
		)
		src := &steppedChunkReader{
			steps: []struct {
				data  string
				onEnd func()
			}{
				// t=0s: initial chunk inside grace window.
				{data: strings.Repeat("a", 1024)},
				// t=20s: grace window elapsed (20s * 1024 B/s = 20480 B required); 1024+19457 = 20481 B (1 B above floor).
				{data: strings.Repeat("b", 19457)},
				// t=30s: next 10s window (10240 B required); exact threshold resets window again.
				{data: strings.Repeat("c", 10240)},
				// t=40s: next 10s window; 10239 B (1 B below floor) proves prior window bytes were reset.
				{data: strings.Repeat("d", 10239)},
			},
		}
		r := newReader(src, timeout, 5*time.Minute, minBytesPerSec, func() time.Time { return now })

		buf := make([]byte, 32<<10)
		if n, err := r.Read(buf); err != nil || n != 1024 {
			t.Fatalf("read 1=(%d, %v), want (1024, nil)", n, err)
		}

		now = now.Add(2 * timeout)
		if n, err := r.Read(buf); err != nil || n != 19457 {
			t.Fatalf("read 2 (just above floor)=(%d, %v), want (19457, nil)", n, err)
		}
		if r.timedOut.Load() || r.windowBytes != 0 || !r.windowStart.Equal(now) {
			t.Fatalf("after read 2: timedOut=%v windowBytes=%d windowStart=%v, want false/0/%v", r.timedOut.Load(), r.windowBytes, r.windowStart, now)
		}

		now = now.Add(timeout)
		if n, err := r.Read(buf); err != nil || n != 10240 {
			t.Fatalf("read 3 (at floor)=(%d, %v), want (10240, nil)", n, err)
		}
		if r.timedOut.Load() || r.windowBytes != 0 || !r.windowStart.Equal(now) {
			t.Fatalf("after read 3: timedOut=%v windowBytes=%d windowStart=%v, want false/0/%v", r.timedOut.Load(), r.windowBytes, r.windowStart, now)
		}

		now = now.Add(timeout)
		n, err := r.Read(buf)
		if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read 4 (below floor)=(%d, %v), want (0, os.ErrDeadlineExceeded)", n, err)
		}
		if !r.timedOut.Load() {
			t.Fatal("timedOut=false after below-floor window, want true")
		}
	})
}

func mustRepoPolicy(t *testing.T, allowed, blocked string) repoPolicy {
	t.Helper()
	ao, ar, err := parseRepoRules("ALLOWED_REPOS", allowed)
	if err != nil {
		t.Fatalf("parseRepoRules(ALLOWED_REPOS=%q): %v", allowed, err)
	}
	bo, br, err := parseRepoRules("BLOCKED_REPOS", blocked)
	if err != nil {
		t.Fatalf("parseRepoRules(BLOCKED_REPOS=%q): %v", blocked, err)
	}
	return repoPolicy{
		allowedOwners: ao,
		allowedRepos:  ar,
		blockedOwners: bo,
		blockedRepos:  br,
	}
}

func TestRepoPolicyEnforcement(t *testing.T) {
	t.Run("allowlist_only_across_routes", func(t *testing.T) {
		var upstreamCalls atomic.Int64
		client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			upstreamCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		})
		logger, logs := newTestLogger()
		cfg := testConfig()
		cfg.EnableReleaseDownload = true
		cfg.EnableArchiveDownload = true
		cfg.EnableLFS = true
		cfg.EnableReleaseMetadata = true
		cfg.RepoPolicy = mustRepoPolicy(t, "my-org/*,golang/go", "")
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

		// Allowed requests across Git Smart HTTP, Release, Archive, LFS batch, Release Metadata.
		allowedReqs := []struct {
			method, path string
			headers      http.Header
			body         string
		}{
			{http.MethodGet, "/https://github.com/My-Org/App.git/info/refs?service=git-upload-pack", nil, ""},
			{http.MethodPost, "/https://github.com/golang/go.git/git-upload-pack", http.Header{"Content-Type": {"application/x-git-upload-pack-request"}}, "0000"},
			{http.MethodGet, "/https://github.com/my-org/app/releases/download/v1.0.0/app.tar.gz", nil, ""},
			{http.MethodGet, "/https://github.com/golang/go/archive/refs/tags/go1.26.0.tar.gz", nil, ""},
			{http.MethodGet, "/https://api.github.com/repos/my-org/app/releases/latest", nil, ""},
		}
		for _, tc := range allowedReqs {
			rec := proxyRequest(t, h, tc.method, tc.path, tc.headers, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s status=%d body=%q, want 200", tc.method, tc.path, rec.Code, rec.Body.String())
			}
		}
		wantCalls := int64(len(allowedReqs))
		if got := upstreamCalls.Load(); got != wantCalls {
			t.Fatalf("upstream calls = %d, want %d", got, wantCalls)
		}

		// Disallowed requests must be rejected before dialing upstream or incrementing per-action counters.
		disallowedReqs := []struct {
			method, path string
			headers      http.Header
			body         string
		}{
			{http.MethodGet, "/https://github.com/other-org/repo.git/info/refs?service=git-upload-pack", http.Header{"Authorization": {sentinelAuthorization}, "Cookie": {"session=secret"}}, ""},
			{http.MethodPost, "/https://github.com/golang/tools.git/git-upload-pack", http.Header{"Content-Type": {"application/x-git-upload-pack-request"}}, "0000"},
			{http.MethodGet, "/https://github.com/other-org/repo/releases/download/v1.0.0/app.tar.gz", nil, ""},
			{http.MethodGet, "/https://github.com/other-org/repo/archive/refs/heads/main.tar.gz", nil, ""},
			{http.MethodPost, "/https://github.com/other-org/repo.git/info/lfs/objects/batch", http.Header{"Content-Type": {lfsBatchMediaType}}, `{"operation":"download","objects":[]}`},
			{http.MethodGet, "/https://api.github.com/repos/other-org/repo/releases/latest", nil, ""},
		}
		for _, tc := range disallowedReqs {
			logs.Reset()
			rec := proxyRequest(t, h, tc.method, tc.path, tc.headers, tc.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s status=%d body=%q, want 403", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if strings.HasSuffix(tc.path, "/info/lfs/objects/batch") {
				if ct := rec.Header().Get("Content-Type"); ct != lfsBatchMediaType {
					t.Fatalf("%s %s Content-Type=%q, want %q", tc.method, tc.path, ct, lfsBatchMediaType)
				}
				if strings.TrimSpace(rec.Body.String()) != `{"message":"repository not allowed"}` {
					t.Fatalf("%s %s body=%q, want %q", tc.method, tc.path, rec.Body.String(), `{"message":"repository not allowed"}`)
				}
			} else {
				if strings.TrimSpace(rec.Body.String()) != "repository not allowed" {
					t.Fatalf("%s %s body=%q, want %q", tc.method, tc.path, rec.Body.String(), "repository not allowed")
				}
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
					t.Fatalf("%s %s Content-Type=%q, want text/plain", tc.method, tc.path, ct)
				}
			}
			logOut := logs.String()
			if !strings.Contains(logOut, `"error_kind":"repo_not_allowed"`) {
				t.Fatalf("%s %s logs missing error_kind=repo_not_allowed: %s", tc.method, tc.path, logOut)
			}
			for _, secret := range []string{sentinelToken, sentinelEncoded, "session=secret", "service=git-upload-pack"} {
				if strings.Contains(logOut, secret) || strings.Contains(rec.Body.String(), secret) {
					t.Fatalf("%s %s leaked %q in logs or body", tc.method, tc.path, secret)
				}
			}
		}
		if got := upstreamCalls.Load(); got != wantCalls {
			t.Fatalf("disallowed requests contacted upstream: calls=%d, want %d", got, wantCalls)
		}

		metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
		body := metrics.Body.String()
		wantRejected := fmt.Sprintf("gitrelay_rejected_repo_policy_total %d\n", len(disallowedReqs))
		if !strings.Contains(body, "# TYPE gitrelay_rejected_repo_policy_total counter\n"+wantRejected) {
			t.Fatalf("metrics missing %q:\n%s", wantRejected, body)
		}
		// Per-action counters should only reflect the allowed requests (1 each, 0 for lfs_batch).
		for _, wantLine := range []string{
			"gitrelay_info_refs_total 1\n",
			"gitrelay_upload_pack_total 1\n",
			"gitrelay_release_downloads_total 1\n",
			"gitrelay_archive_downloads_total 1\n",
			"gitrelay_lfs_batch_total 0\n",
			"gitrelay_release_metadata_requests_total 1\n",
		} {
			if !strings.Contains(body, wantLine) {
				t.Fatalf("metrics missing %q:\n%s", wantLine, body)
			}
		}
	})

	t.Run("blocklist_only", func(t *testing.T) {
		var calls atomic.Int64
		client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		cfg := testConfig()
		cfg.RepoPolicy = mustRepoPolicy(t, "", "bad-org/*,good-org/secret.git")
		h := newHandler(cfg, handlerOptions{Client: client})

		if rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/good-org/public.git/info/refs?service=git-upload-pack", nil, ""); rec.Code != http.StatusOK {
			t.Fatalf("unblocked repo status=%d, want 200", rec.Code)
		}
		for _, path := range []string{
			"/https://github.com/bad-org/any.git/info/refs?service=git-upload-pack",
			"/https://github.com/good-org/secret.git/info/refs?service=git-upload-pack",
			"/https://github.com/good-org/secret.GIT/info/refs?service=git-upload-pack",
		} {
			rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
			if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "repository not allowed" {
				t.Fatalf("%s status=%d body=%q, want 403 repository not allowed", path, rec.Code, rec.Body.String())
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("upstream calls = %d, want 1", calls.Load())
		}
	})

	t.Run("deny_overrides_allow_precedence", func(t *testing.T) {
		var calls atomic.Int64
		client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		cfg := testConfig()
		cfg.EnableReleaseDownload = true
		cfg.EnableArchiveDownload = true
		cfg.RepoPolicy = mustRepoPolicy(t, "my-org/*", "my-org/huge-assets")
		h := newHandler(cfg, handlerOptions{Client: client})

		if rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/my-org/app.git/info/refs?service=git-upload-pack", nil, ""); rec.Code != http.StatusOK {
			t.Fatalf("allowed org repo status=%d, want 200", rec.Code)
		}
		for _, path := range []string{
			"/https://github.com/my-org/huge-assets.git/info/refs?service=git-upload-pack",
			"/https://github.com/my-org/huge-assets.GIT/info/refs?service=git-upload-pack",
			"/https://github.com/my-org/huge-assets/releases/download/v1/big.bin",
			"/https://github.com/my-org/huge-assets/archive/refs/heads/main.zip",
			"/https://github.com/other-org/app.git/info/refs?service=git-upload-pack",
		} {
			rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
			if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "repository not allowed" {
				t.Fatalf("%s status=%d body=%q, want 403 repository not allowed", path, rec.Code, rec.Body.String())
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("upstream calls = %d, want 1", calls.Load())
		}
	})

	t.Run("lfs_media_host_enforces_repo_policy", func(t *testing.T) {
		var calls atomic.Int64
		client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "lfs-media-data")
		})
		logger, logs := newTestLogger()
		cfg := testConfig()
		cfg.EnableLFS = true
		cfg.EnableRawDownload = false
		cfg.RepoPolicy = mustRepoPolicy(t, "allowed-org/allowed-repo", "other-org/*")
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

		// Allowed media.githubusercontent.com downloads (including case variants and .git suffix).
		allowedPaths := []string{
			"/https://media.githubusercontent.com/media/allowed-org/allowed-repo/main/README.md",
			"/https://media.githubusercontent.com/media/Allowed-Org/Allowed-Repo.git/main/assets/file.bin",
		}
		for _, path := range allowedPaths {
			rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
			if rec.Code != http.StatusOK || rec.Body.String() != "lfs-media-data" {
				t.Fatalf("%s status=%d body=%q, want 200 lfs-media-data", path, rec.Code, rec.Body.String())
			}
		}
		if got := calls.Load(); got != int64(len(allowedPaths)) {
			t.Fatalf("upstream calls = %d, want %d", got, len(allowedPaths))
		}

		// Disallowed repositories (blocked or outside allowlist, with case/suffix variations) must return 403 with 0 upstream calls.
		disallowedPaths := []string{
			"/https://media.githubusercontent.com/media/other-org/sample-repo/main/README.md",
			"/https://media.githubusercontent.com/media/Other-Org/Sample-Repo.git/main/README.md",
			"/https://media.githubusercontent.com/media/Other-Org/Sample-Repo.GIT/main/README.md",
			"/https://media.githubusercontent.com/media/allowed-org/other-repo/main/README.md",
		}
		for _, path := range disallowedPaths {
			logs.Reset()
			rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
			if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "repository not allowed" {
				t.Fatalf("%s status=%d body=%q, want 403 repository not allowed", path, rec.Code, rec.Body.String())
			}
			if !strings.Contains(logs.String(), `"error_kind":"repo_not_allowed"`) {
				t.Fatalf("%s logs missing error_kind=repo_not_allowed: %s", path, logs.String())
			}
		}

		// Malformed media.githubusercontent.com paths must return 400 with 0 upstream calls.
		malformedPaths := []string{
			"/https://media.githubusercontent.com/other/allowed-org/allowed-repo/main/README.md",
			"/https://media.githubusercontent.com/media/allowed-org/allowed-repo/main",
			"/https://media.githubusercontent.com/media/allowed-org/allowed-repo/main/%2e%2e/secret",
		}
		for _, path := range malformedPaths {
			rec := proxyRequest(t, h, http.MethodGet, path, nil, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status=%d body=%q, want 400", path, rec.Code, rec.Body.String())
			}
		}

		if got := calls.Load(); got != int64(len(allowedPaths)) {
			t.Fatalf("disallowed or malformed media requests contacted upstream: calls=%d, want %d", got, len(allowedPaths))
		}

		metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
		body := metrics.Body.String()
		for _, wantLine := range []string{
			fmt.Sprintf("gitrelay_lfs_downloads_total %d\n", len(allowedPaths)),
			fmt.Sprintf("gitrelay_rejected_repo_policy_total %d\n", len(disallowedPaths)),
		} {
			if !strings.Contains(body, wantLine) {
				t.Fatalf("metrics missing %q:\n%s", wantLine, body)
			}
		}
	})
}

func TestRepoPolicyBlocksDisallowedRedirects(t *testing.T) {
	policy := mustRepoPolicy(t, "my-org/*", "my-org/blocked")

	t.Run("git_info_refs_redirect_to_disallowed_repo", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			location string
		}{
			{"blocked_repo", "https://github.com/my-org/blocked.git/info/refs?service=git-upload-pack"},
			{"non_allowlisted_repo", "https://github.com/evil-org/transferred.git/info/refs?service=git-upload-pack"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := scriptUpstream(http.StatusMovedPermanently, http.Header{"Location": {tc.location}}, "", nil)
				logger, logs := newTestLogger()
				cfg := testConfig()
				cfg.RepoPolicy = policy
				h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

				rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/my-org/old.git/info/refs?service=git-upload-pack", nil, "")
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status=%d body=%q, want 502", rec.Code, rec.Body.String())
				}
				if rec.Header().Get("Location") != "" {
					t.Fatalf("unexpected Location header leaked: %q", rec.Header().Get("Location"))
				}
				if strings.Contains(rec.Body.String(), "blocked") || strings.Contains(rec.Body.String(), "evil-org") ||
					strings.Contains(logs.String(), "blocked") || strings.Contains(logs.String(), "evil-org") {
					t.Fatalf("disallowed redirect target leaked in body=%q or logs=%s", rec.Body.String(), logs.String())
				}
				if !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
					t.Fatalf("logs missing error_kind=upstream_redirect: %s", logs.String())
				}
			})
		}
	})

	t.Run("release_and_archive_redirect_to_disallowed_repo", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			reqPath  string
			location string
		}{
			{
				"release_to_blocked",
				"/https://github.com/my-org/old/releases/latest/download/app.tar.gz",
				"https://github.com/my-org/blocked/releases/download/v1/app.tar.gz",
			},
			{
				"release_to_non_allowlisted",
				"/https://github.com/my-org/old/releases/latest/download/app.tar.gz",
				"https://github.com/other-org/repo/releases/download/v1/app.tar.gz",
			},
			{
				"archive_to_blocked",
				"/https://github.com/my-org/old/archive/refs/heads/main.tar.gz",
				"https://github.com/my-org/blocked/archive/refs/heads/main.tar.gz",
			},
			{
				"archive_to_non_allowlisted",
				"/https://github.com/my-org/old/archive/refs/heads/main.tar.gz",
				"https://github.com/other-org/repo/archive/refs/heads/main.tar.gz",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int64
				client := scriptUpstream(http.StatusFound, http.Header{"Location": {tc.location}}, "", func(*http.Request) {
					calls.Add(1)
				})
				logger, logs := newTestLogger()
				cfg := testConfig()
				cfg.EnableReleaseDownload = true
				cfg.EnableArchiveDownload = true
				cfg.RepoPolicy = policy
				h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})

				rec := proxyRequest(t, h, http.MethodGet, tc.reqPath, nil, "")
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status=%d body=%q, want 502", rec.Code, rec.Body.String())
				}
				if calls.Load() != 1 {
					t.Fatalf("upstream calls=%d, want 1 (must not follow disallowed redirect)", calls.Load())
				}
				if strings.Contains(rec.Body.String(), "blocked") || strings.Contains(rec.Body.String(), "other-org") ||
					strings.Contains(logs.String(), "blocked") || strings.Contains(logs.String(), "other-org") {
					t.Fatalf("disallowed redirect target leaked in body=%q or logs=%s", rec.Body.String(), logs.String())
				}
				if !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
					t.Fatalf("logs missing error_kind=upstream_redirect: %s", logs.String())
				}
			})
		}
	})
}

func TestObjectDownloadConditionalHeadersAnd304(t *testing.T) {
	const (
		reqETag    = `"obj-etag-1"`
		reqModTime = "Mon, 01 Jan 2026 00:00:00 GMT"
		respETag   = `"obj-etag-1"`
		respMod    = "Tue, 02 Jan 2026 00:00:00 GMT"
		secretPAT  = "ghp_CONDITIONAL_SECRET_TOKEN"
	)

	t.Run("release_304_across_redirects", func(t *testing.T) {
		var hops int
		upstream := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hops++
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Errorf("credentials leaked on hop %d to %s", hops, r.URL.Host)
				}
				if r.Header.Get("If-None-Match") != reqETag || r.Header.Get("If-Modified-Since") != reqModTime {
					t.Errorf("hop %d (%s) missing conditional headers: If-None-Match=%q If-Modified-Since=%q",
						hops, r.URL.Host, r.Header.Get("If-None-Match"), r.Header.Get("If-Modified-Since"))
				}
				switch r.URL.String() {
				case "https://github.com/o/r/releases/latest/download/app.tar.gz":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"/o/r/releases/download/v1.0.0/app.tar.gz"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				case "https://github.com/o/r/releases/download/v1.0.0/app.tar.gz":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://release-assets.githubusercontent.com/github-production-release-asset/1/app.tar.gz?sig=secret"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				case "https://release-assets.githubusercontent.com/github-production-release-asset/1/app.tar.gz?sig=secret":
					return &http.Response{
						StatusCode: http.StatusNotModified,
						Header: http.Header{
							"Etag":          {respETag},
							"Last-Modified": {respMod},
							"Set-Cookie":    {"gh_sess=secret"},
						},
						Body:    http.NoBody,
						Request: r,
					}, nil
				default:
					t.Fatalf("unexpected upstream URL: %s", r.URL.String())
					return nil, nil
				}
			}),
		}

		cfg := testConfig()
		cfg.AuthPassthrough = true
		cfg.EnableReleaseDownload = true
		h := newHandler(cfg, handlerOptions{Client: upstream})

		rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/o/r/releases/latest/download/app.tar.gz", http.Header{
			"If-None-Match":     {reqETag},
			"If-Modified-Since": {reqModTime},
			"Authorization":     {"Bearer " + secretPAT},
			"Cookie":            {"session=secret"},
		}, "")
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d bodyLen=%d, want 304 empty", rec.Code, rec.Body.Len())
		}
		if hops != 3 {
			t.Fatalf("hops=%d, want 3", hops)
		}
		if rec.Header().Get("ETag") != respETag || rec.Header().Get("Last-Modified") != respMod {
			t.Fatalf("missing validator headers: ETag=%q Last-Modified=%q", rec.Header().Get("ETag"), rec.Header().Get("Last-Modified"))
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("Set-Cookie leaked: %q", rec.Header().Get("Set-Cookie"))
		}
	})

	t.Run("archive_304_across_redirect", func(t *testing.T) {
		var hops int
		upstream := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hops++
				if r.Header.Get("If-None-Match") != reqETag || r.Header.Get("If-Modified-Since") != reqModTime {
					t.Errorf("hop %d (%s) missing conditional headers: If-None-Match=%q If-Modified-Since=%q",
						hops, r.URL.Host, r.Header.Get("If-None-Match"), r.Header.Get("If-Modified-Since"))
				}
				switch r.URL.String() {
				case "https://github.com/o/r/archive/refs/tags/v1.0.0.tar.gz":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://codeload.github.com/o/r/tar.gz/refs/tags/v1.0.0"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				case "https://codeload.github.com/o/r/tar.gz/refs/tags/v1.0.0":
					return &http.Response{
						StatusCode: http.StatusNotModified,
						Header: http.Header{
							"Etag":          {respETag},
							"Last-Modified": {respMod},
						},
						Body:    http.NoBody,
						Request: r,
					}, nil
				default:
					t.Fatalf("unexpected upstream URL: %s", r.URL.String())
					return nil, nil
				}
			}),
		}

		cfg := testConfig()
		cfg.EnableArchiveDownload = true
		h := newHandler(cfg, handlerOptions{Client: upstream})

		rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/o/r/archive/refs/tags/v1.0.0.tar.gz", http.Header{
			"If-None-Match":     {reqETag},
			"If-Modified-Since": {reqModTime},
		}, "")
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d bodyLen=%d, want 304 empty", rec.Code, rec.Body.Len())
		}
		if hops != 2 {
			t.Fatalf("hops=%d, want 2", hops)
		}
		if rec.Header().Get("ETag") != respETag || rec.Header().Get("Last-Modified") != respMod {
			t.Fatalf("missing validator headers: ETag=%q Last-Modified=%q", rec.Header().Get("ETag"), rec.Header().Get("Last-Modified"))
		}
	})

	t.Run("raw_304_across_redirect", func(t *testing.T) {
		var hops int
		upstream := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hops++
				if r.Header.Get("If-None-Match") != reqETag || r.Header.Get("If-Modified-Since") != reqModTime {
					t.Errorf("hop %d (%s) missing conditional headers: If-None-Match=%q If-Modified-Since=%q",
						hops, r.URL.Host, r.Header.Get("If-None-Match"), r.Header.Get("If-Modified-Since"))
				}
				switch r.URL.String() {
				case "https://github.com/o/r/raw/main/scripts/install.sh":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://raw.githubusercontent.com/o/r/main/scripts/install.sh"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				case "https://raw.githubusercontent.com/o/r/main/scripts/install.sh":
					return &http.Response{
						StatusCode: http.StatusNotModified,
						Header: http.Header{
							"Etag":          {respETag},
							"Last-Modified": {respMod},
						},
						Body:    http.NoBody,
						Request: r,
					}, nil
				default:
					t.Fatalf("unexpected upstream URL: %s", r.URL.String())
					return nil, nil
				}
			}),
		}

		cfg := testConfig()
		cfg.EnableRawDownload = true
		h := newHandler(cfg, handlerOptions{Client: upstream})

		rec := proxyRequest(t, h, http.MethodGet, "/https://github.com/o/r/raw/main/scripts/install.sh", http.Header{
			"If-None-Match":     {reqETag},
			"If-Modified-Since": {reqModTime},
		}, "")
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d bodyLen=%d, want 304 empty", rec.Code, rec.Body.Len())
		}
		if hops != 2 {
			t.Fatalf("hops=%d, want 2", hops)
		}
		if rec.Header().Get("ETag") != respETag || rec.Header().Get("Last-Modified") != respMod {
			t.Fatalf("missing validator headers: ETag=%q Last-Modified=%q", rec.Header().Get("ETag"), rec.Header().Get("Last-Modified"))
		}
	})

	t.Run("lfs_object_304", func(t *testing.T) {
		var calls int
		upstream := scriptUpstream(http.StatusNotModified, http.Header{
			"ETag":          {respETag},
			"Last-Modified": {respMod},
			"Set-Cookie":    {"lfs_sess=secret"},
		}, "", func(r *http.Request) {
			calls++
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Errorf("credentials leaked to LFS storage host %s", r.URL.Host)
			}
			if r.Header.Get("If-None-Match") != reqETag || r.Header.Get("If-Modified-Since") != reqModTime {
				t.Errorf("LFS request missing conditional headers: If-None-Match=%q If-Modified-Since=%q",
					r.Header.Get("If-None-Match"), r.Header.Get("If-Modified-Since"))
			}
		})

		cfg := testConfig()
		cfg.AuthPassthrough = true
		cfg.EnableLFS = true
		h := newHandler(cfg, handlerOptions{Client: upstream})

		rec := proxyRequest(t, h, http.MethodGet, "/https://objects.githubusercontent.com/github-production-lfs-file/oid123?sig=secret", http.Header{
			"If-None-Match":     {reqETag},
			"If-Modified-Since": {reqModTime},
			"Authorization":     {"Bearer " + secretPAT},
			"Cookie":            {"session=secret"},
		}, "")
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d bodyLen=%d, want 304 empty", rec.Code, rec.Body.Len())
		}
		if calls != 1 {
			t.Fatalf("calls=%d, want 1", calls)
		}
		if rec.Header().Get("ETag") != respETag || rec.Header().Get("Last-Modified") != respMod {
			t.Fatalf("missing validator headers: ETag=%q Last-Modified=%q", rec.Header().Get("ETag"), rec.Header().Get("Last-Modified"))
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("Set-Cookie leaked: %q", rec.Header().Get("Set-Cookie"))
		}
	})

	t.Run("304_with_location_rejected_502", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			reqPath  string
			location string
		}{
			{
				name:     "release",
				reqPath:  "/https://github.com/o/r/releases/download/v1.0.0/app.tar.gz",
				location: "https://release-assets.githubusercontent.com/github-production-release-asset/1/app.tar.gz",
			},
			{
				name:     "archive",
				reqPath:  "/https://github.com/o/r/archive/refs/tags/v1.0.0.tar.gz",
				location: "https://codeload.github.com/o/r/tar.gz/refs/tags/v1.0.0",
			},
			{
				name:     "raw",
				reqPath:  "/https://github.com/o/r/raw/main/scripts/install.sh",
				location: "https://raw.githubusercontent.com/o/r/main/scripts/install.sh",
			},
			{
				name:     "lfs_object",
				reqPath:  "/https://objects.githubusercontent.com/github-production-lfs-file/oid123?sig=secret",
				location: "https://objects.githubusercontent.com/github-production-lfs-file/other",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				upstream := scriptUpstream(http.StatusNotModified, http.Header{
					"Location": {tc.location},
					"ETag":     {respETag},
				}, "", nil)
				logger, logs := newTestLogger()
				cfg := testConfig()
				cfg.EnableReleaseDownload = true
				cfg.EnableArchiveDownload = true
				cfg.EnableRawDownload = true
				cfg.EnableLFS = true
				h := newHandler(cfg, handlerOptions{Client: upstream, Logger: logger})

				rec := proxyRequest(t, h, http.MethodGet, tc.reqPath, http.Header{
					"If-None-Match": {reqETag},
				}, "")
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status=%d body=%q, want 502", rec.Code, rec.Body.String())
				}
				if rec.Header().Get("Location") != "" {
					t.Fatalf("Location leaked: %q", rec.Header().Get("Location"))
				}
				if !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
					t.Fatalf("logs missing error_kind=upstream_redirect: %s", logs.String())
				}
				if h.stats.upstreamErrors.Load() != 1 {
					t.Fatalf("upstreamErrors=%d, want 1", h.stats.upstreamErrors.Load())
				}
			})
		}
	})
}

func TestRouteMethodMismatch405AndAllow(t *testing.T) {
	tests := []struct {
		name              string
		method            string
		path              string
		enablePush        bool
		enableRelease     bool
		enableArchive     bool
		enableRaw         bool
		enableLFS         bool
		enableReleaseMeta bool
		wantAllow         string
		wantBodyContains  string
		forbid            []string
	}{
		{
			name:             "post_info_refs_with_service",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo.git/info/refs?service=git-upload-pack",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "post_info_refs_without_service",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo.git/info/refs",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "get_upload_pack",
			method:           http.MethodGet,
			path:             "/https://github.com/secret-org/secret-repo.git/git-upload-pack",
			wantAllow:        "POST",
			wantBodyContains: "allowed: POST",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "get_receive_pack_disabled",
			method:           http.MethodGet,
			path:             "/https://github.com/secret-org/secret-repo.git/git-receive-pack",
			wantAllow:        "POST",
			wantBodyContains: "allowed: POST",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "get_receive_pack_enabled",
			method:           http.MethodGet,
			path:             "/https://github.com/secret-org/secret-repo.git/git-receive-pack",
			enablePush:       true,
			wantAllow:        "POST",
			wantBodyContains: "allowed: POST",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "get_lfs_batch_disabled",
			method:           http.MethodGet,
			path:             "/https://github.com/secret-org/secret-repo.git/info/lfs/objects/batch",
			wantAllow:        "POST",
			wantBodyContains: "allowed: POST",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "get_lfs_batch_enabled",
			method:           http.MethodGet,
			path:             "/https://github.com/secret-org/secret-repo.git/info/lfs/objects/batch",
			enableLFS:        true,
			wantAllow:        "POST",
			wantBodyContains: "allowed: POST",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:             "post_lfs_storage_enabled",
			method:           http.MethodPost,
			path:             "/https://objects.githubusercontent.com/bucket/secret-object?sig=secret-sig",
			enableLFS:        true,
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-object", "secret-sig"},
		},
		{
			name:             "post_release_disabled",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo/releases/download/v1/secret.zip",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo", "secret.zip"},
		},
		{
			name:             "post_release_enabled",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo/releases/download/v1/secret.zip",
			enableRelease:    true,
			wantAllow:        "GET, HEAD",
			wantBodyContains: "allowed: GET, HEAD",
			forbid:           []string{"secret-org", "secret-repo", "secret.zip"},
		},
		{
			name:             "post_archive_disabled",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo/archive/refs/heads/main.tar.gz",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:             "post_archive_enabled",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo/archive/refs/heads/main.tar.gz",
			enableArchive:    true,
			wantAllow:        "GET, HEAD",
			wantBodyContains: "allowed: GET, HEAD",
			forbid:           []string{"secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:             "post_github_raw_disabled",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo/raw/main/secret.txt",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:             "post_github_raw_enabled",
			method:           http.MethodPost,
			path:             "/https://github.com/secret-org/secret-repo/raw/main/secret.txt",
			enableRaw:        true,
			wantAllow:        "GET, HEAD",
			wantBodyContains: "allowed: GET, HEAD",
			forbid:           []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:             "post_raw_host_disabled",
			method:           http.MethodPost,
			path:             "/https://raw.githubusercontent.com/secret-org/secret-repo/main/secret.txt",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:             "post_raw_host_enabled",
			method:           http.MethodPost,
			path:             "/https://raw.githubusercontent.com/secret-org/secret-repo/main/secret.txt",
			enableRaw:        true,
			wantAllow:        "GET, HEAD",
			wantBodyContains: "allowed: GET, HEAD",
			forbid:           []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:             "post_api_metadata_disabled",
			method:           http.MethodPost,
			path:             "/https://api.github.com/repos/secret-org/secret-repo/releases/latest",
			wantAllow:        "GET",
			wantBodyContains: "allowed: GET",
			forbid:           []string{"secret-org", "secret-repo"},
		},
		{
			name:              "post_api_metadata_enabled",
			method:            http.MethodPost,
			path:              "/https://api.github.com/repos/secret-org/secret-repo/releases/latest",
			enableReleaseMeta: true,
			wantAllow:         "GET, HEAD",
			wantBodyContains:  "allowed: GET, HEAD",
			forbid:            []string{"secret-org", "secret-repo"},
		},
	}

	authHdr := http.Header{"Authorization": {sentinelAuthorization}, "Cookie": {"session=secret"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.EnablePush = tt.enablePush
			if tt.enablePush {
				cfg.AuthPassthrough = true
			}
			cfg.EnableReleaseDownload = tt.enableRelease
			cfg.EnableArchiveDownload = tt.enableArchive
			cfg.EnableRawDownload = tt.enableRaw
			cfg.EnableLFS = tt.enableLFS
			cfg.EnableReleaseMetadata = tt.enableReleaseMeta

			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil), Logger: logger})

			rec := proxyRequest(t, h, tt.method, tt.path, authHdr, "")
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status=%d body=%q, want 405", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Allow"); got != tt.wantAllow {
				t.Fatalf("Allow=%q, want %q", got, tt.wantAllow)
			}
			if !strings.Contains(rec.Body.String(), tt.wantBodyContains) {
				t.Fatalf("body=%q missing %q", rec.Body.String(), tt.wantBodyContains)
			}
			logText := logs.String()
			if !strings.Contains(logText, `"error_kind":"method_not_allowed"`) {
				t.Fatalf("logs missing error_kind=method_not_allowed: %s", logText)
			}
			assertNoSentinel(t, logText, rec)
			for _, forbidden := range tt.forbid {
				if strings.Contains(rec.Body.String(), forbidden) || strings.Contains(logText, forbidden) {
					t.Fatalf("leaked %q in body=%q or logs=%s", forbidden, rec.Body.String(), logText)
				}
			}

			metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
			if !strings.Contains(metrics.Body.String(), "gitrelay_rejected_method_total 1\n") {
				t.Fatalf("metrics missing gitrelay_rejected_method_total 1:\n%s", metrics.Body.String())
			}
		})
	}
}

func TestActionableURLHints400(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		enablePush    bool
		enableRelease bool
		enableRaw     bool
		enableLFS     bool
		wantBody      string
		forbid        []string
	}{
		{
			name:     "bare_repo_default",
			path:     "/https://github.com/secret-org/secret-repo",
			wantBody: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)\n",
			forbid:   []string{"download", "LFS", "secret-org", "secret-repo"},
		},
		{
			name:     "bare_repo_dotgit_default",
			path:     "/https://github.com/secret-org/secret-repo.git",
			wantBody: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)\n",
			forbid:   []string{"download", "LFS", "secret-org", "secret-repo"},
		},
		{
			name:          "bare_repo_with_release_enabled",
			path:          "/https://github.com/secret-org/secret-repo",
			enableRelease: true,
			wantBody:      "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or enabled download endpoint after <owner>/<repo>\n",
			forbid:        []string{"LFS", "secret-org", "secret-repo"},
		},
		{
			name:      "bare_repo_with_lfs_enabled",
			path:      "/https://github.com/secret-org/secret-repo",
			enableLFS: true,
			wantBody:  "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or Git LFS endpoint after <owner>/<repo>\n",
			forbid:    []string{"download", "secret-org", "secret-repo"},
		},
		{
			name:     "info_refs_missing_service_push_disabled",
			path:     "/https://github.com/secret-org/secret-repo.git/info/refs",
			wantBody: "missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack\n",
			forbid:   []string{"git-receive-pack", "secret-org", "secret-repo"},
		},
		{
			name:       "info_refs_missing_service_push_enabled",
			path:       "/https://github.com/secret-org/secret-repo.git/info/refs",
			enablePush: true,
			wantBody:   "missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack or ?service=git-receive-pack\n",
			forbid:     []string{"secret-org", "secret-repo"},
		},
		{
			name:     "bare_repo_trailing_slash_default",
			path:     "/https://github.com/secret-org/secret-repo/",
			wantBody: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)\n",
			forbid:   []string{"empty upstream path component", "download", "LFS", "secret-org", "secret-repo"},
		},
		{
			name:     "unsupported_github_path_default",
			path:     "/https://github.com/secret-org/secret-repo/tree/main",
			wantBody: "unsupported GitHub path: only Git Smart HTTP endpoints are supported\n",
			forbid:   []string{"HTTP method", "download", "LFS", "secret-org", "secret-repo"},
		},
		{
			name:          "unsupported_github_path_with_release_and_lfs",
			path:          "/https://github.com/secret-org/secret-repo/tree/main",
			enableRelease: true,
			enableLFS:     true,
			wantBody:      "unsupported GitHub path: only Git Smart HTTP, enabled download, and Git LFS endpoints are supported\n",
			forbid:        []string{"HTTP method", "secret-org", "secret-repo"},
		},
		{
			name:     "missing_host_prefix",
			path:     "/secret-org/secret-repo.git/info/refs?service=git-upload-pack",
			wantBody: "invalid upstream URL scheme: prefix requests with /https://github.com/<owner>/<repo>/...; only https://github.com URLs are supported\n",
			forbid:   []string{"secret-org", "secret-repo"},
		},
		{
			name:     "malformed_api_metadata_path",
			path:     "/https://api.github.com/repos/secret-org/secret-repo/issues",
			wantBody: "unsupported GitHub API path: expected /repos/<owner>/<repo>/releases, /releases/latest, /releases/tags/<tag>, /releases/<id>, or /tags\n",
			forbid:   []string{"secret-org", "secret-repo", "issues"},
		},
		{
			name:     "malformed_raw_host_path",
			path:     "/https://raw.githubusercontent.com/secret-org/secret-repo/main",
			wantBody: "invalid raw file download path: expected /<owner>/<repo>/<ref>/<path>\n",
			forbid:   []string{"secret-org", "secret-repo", "main"},
		},
		{
			name:     "info_refs_unknown_service_no_echo",
			path:     "/https://github.com/secret-org/secret-repo.git/info/refs?service=secret-svc",
			wantBody: "missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack\n",
			forbid:   []string{"secret-svc", "secret-org", "secret-repo"},
		},
	}

	authHdr := http.Header{"Authorization": {sentinelAuthorization}, "Cookie": {"session=secret"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.EnablePush = tt.enablePush
			if tt.enablePush {
				cfg.AuthPassthrough = true
			}
			cfg.EnableReleaseDownload = tt.enableRelease
			cfg.EnableRawDownload = tt.enableRaw
			cfg.EnableLFS = tt.enableLFS

			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{Client: noUpstreamClient(t, nil), Logger: logger})

			rec := proxyRequest(t, h, http.MethodGet, tt.path, authHdr, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%q, want 400", rec.Code, rec.Body.String())
			}
			if rec.Body.String() != tt.wantBody {
				t.Fatalf("body=%q, want %q", rec.Body.String(), tt.wantBody)
			}
			if rec.Header().Get("Allow") != "" {
				t.Fatalf("unexpected Allow header on 400: %q", rec.Header().Get("Allow"))
			}
			logText := logs.String()
			if !strings.Contains(logText, `"error_kind":"invalid_target"`) {
				t.Fatalf("logs missing error_kind=invalid_target: %s", logText)
			}
			assertNoSentinel(t, logText, rec)
			for _, forbidden := range tt.forbid {
				if strings.Contains(rec.Body.String(), forbidden) || strings.Contains(logText, forbidden) {
					t.Fatalf("leaked %q in body=%q or logs=%s", forbidden, rec.Body.String(), logText)
				}
			}
		})
	}
}
