package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseLFSTargetBoundaries(t *testing.T) {
	tests := []struct {
		method, path string
		allowLFS     bool
		ok           bool
		action       gitAction
		owner, repo  string
		wantURL      string
	}{
		{
			"POST", "/https://github.com/o/r.git/info/lfs/objects/batch",
			true, true, actionLFSBatch, "o", "r",
			"https://github.com/o/r.git/info/lfs/objects/batch",
		},
		{
			"POST", "/https://github.com/o/r/info/lfs/objects/batch",
			true, true, actionLFSBatch, "o", "r",
			"https://github.com/o/r.git/info/lfs/objects/batch",
		},
		{
			"POST", "/https:/github.com/o/my.repo/info/lfs/objects/batch",
			true, true, actionLFSBatch, "o", "my.repo",
			"https://github.com/o/my.repo.git/info/lfs/objects/batch",
		},
		{
			"POST", "/github.com/o/r.git/info/lfs/objects/batch",
			true, true, actionLFSBatch, "o", "r",
			"https://github.com/o/r.git/info/lfs/objects/batch",
		},
		{"POST", "/https://github.com/o/r.git/info/lfs/objects/batch", false, false, 0, "", "", ""},
		{"GET", "/https://github.com/o/r.git/info/lfs/objects/batch", true, false, 0, "", "", ""},
		{"POST", "/https://github.com/o/r.git/info/lfs/objects/batch?foo=1", true, false, 0, "", "", ""},
		{
			"GET", "/https://objects.githubusercontent.com/github-production-lfs-object-1/abc?X-Amz-Signature=sig1&X-Amz-Expires=300",
			true, true, actionLFSObjectDownload, "", "",
			"https://objects.githubusercontent.com/github-production-lfs-object-1/abc?X-Amz-Signature=sig1&X-Amz-Expires=300",
		},
		{
			"GET", "/https:/github-cloud.s3.amazonaws.com/alambic/media/1234/oid?X-Amz-Signature=sig2",
			true, true, actionLFSObjectDownload, "", "",
			"https://github-cloud.s3.amazonaws.com/alambic/media/1234/oid?X-Amz-Signature=sig2",
		},
		{
			"GET", "/https://media.githubusercontent.com/media/o/r/main/large.bin",
			true, true, actionLFSObjectDownload, "", "",
			"https://media.githubusercontent.com/media/o/r/main/large.bin",
		},
		{
			"GET", "/HTTPS://Objects.GitHubUserContent.com/bucket/item?sig=1",
			true, true, actionLFSObjectDownload, "", "",
			"https://objects.githubusercontent.com/bucket/item?sig=1",
		},
		{"GET", "/https://objects.githubusercontent.com/bucket/item?sig=1", false, false, 0, "", "", ""},
		{"POST", "/https://objects.githubusercontent.com/bucket/item?sig=1", true, false, 0, "", "", ""},
		{"PUT", "/https://objects.githubusercontent.com/bucket/item?sig=1", true, false, 0, "", "", ""},
		{"GET", "/https://objects.githubusercontent.com/", true, false, 0, "", "", ""},
		{"GET", "/https://objects.githubusercontent.com/a/../b", true, false, 0, "", "", ""},
		{"GET", "/https://objects.githubusercontent.com/a/%2e%2e/b", true, false, 0, "", "", ""},
		{"GET", "/https://objects.githubusercontent.com/a/%252e%252e/b", true, false, 0, "", "", ""},
		{"GET", "/http://objects.githubusercontent.com/bucket/item", true, false, 0, "", "", ""},
		{"GET", "/https://objects.githubusercontent.com:443/bucket/item", true, false, 0, "", "", ""},
		{"GET", "/https://u:p@objects.githubusercontent.com/bucket/item", true, false, 0, "", "", ""},
		{"GET", "/https://release-assets.githubusercontent.com/bucket/item", true, false, 0, "", "", ""},
		{"GET", "/https://codeload.github.com/o/r/tar.gz/main", true, false, 0, "", "", ""},
		{"GET", "/https://evil.example/bucket/item", true, false, 0, "", "", ""},
		{"GET", "/https://127.0.0.1/bucket/item", true, false, 0, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.method+"_"+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, false, tt.allowLFS)
			if (err == nil) != tt.ok {
				t.Fatalf("allowLFS=%v got=%+v err=%v", tt.allowLFS, got, err)
			}
			if tt.ok && (got.Action != tt.action || got.Owner != tt.owner || got.Repo != tt.repo || got.UpstreamURL.String() != tt.wantURL) {
				t.Fatalf("got=%+v url=%q want action=%d owner=%q repo=%q url=%q",
					got, got.UpstreamURL.String(), tt.action, tt.owner, tt.repo, tt.wantURL)
			}
		})
	}
}

func TestLFSDisabledByDefault(t *testing.T) {
	var logs bytes.Buffer
	var upstreamCalls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
		}),
	}
	cfg := config{Concurrency: 4, RequestsPerSec: 100, Burst: 100, GitRequestBytes: 1 << 20}
	h := newHandler(cfg, handlerOptions{
		Client: client,
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})

	req := httptest.NewRequest(http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch", strings.NewReader(`{"operation":"download"}`))
	req.Header.Set("Content-Type", lfsBatchMediaType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%q, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), `"error_kind":"feature_disabled"`) {
		t.Fatalf("logs=%s, want error_kind=feature_disabled", logs.String())
	}

	reqObj := httptest.NewRequest(http.MethodGet, "/https://objects.githubusercontent.com/lfs/obj1?sig=abc", nil)
	recObj := httptest.NewRecorder()
	h.ServeHTTP(recObj, reqObj)
	if recObj.Code != http.StatusBadRequest {
		t.Fatalf("object status=%d, want 400", recObj.Code)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream called %d times when ENABLE_LFS=false", upstreamCalls.Load())
	}
}

func TestLFSBatchAndObjectDownloadEndToEnd(t *testing.T) {
	const (
		sentinelAuth  = "Basic U0VOVElORUxfTEZTX0FVVEg="
		sentinelSig   = "SENTINEL_PRESIGNED_SIG_XYZ"
		sentinelPath  = "SENTINEL_OBJECT_PATH_999"
		objectPayload = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	)

	var (
		logs           bytes.Buffer
		batchAcceptEnc string
		batchAuth      string
		objAuth        string
		objCookie      string
		objRange       string
		objIfRange     string
	)
	storageURLs := []string{
		"https://objects.githubusercontent.com/lfs/" + sentinelPath + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=" + sentinelSig,
		"https://github-cloud.s3.amazonaws.com/alambic/media/1/" + sentinelPath + "?X-Amz-Signature=" + sentinelSig,
		"https://media.githubusercontent.com/media/o/r/main/" + sentinelPath + "?token=" + sentinelSig,
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case allowedUpstreamHost:
				batchAcceptEnc = r.Header.Get("Accept-Encoding")
				batchAuth = r.Header.Get("Authorization")
				respJSON := `{"transfer":"basic","hash_algo":"sha256","objects":[` +
					`{"oid":"oid1","size":62,"authenticated":true,"actions":{"download":{"href":"` + storageURLs[0] + `","header":{"Accept":"application/octet-stream"},"expires_in":3600}}},` +
					`{"oid":"oid2","size":62,"actions":{"download":{"href":"` + storageURLs[1] + `"}}},` +
					`{"oid":"oid3","size":62,"actions":{"download":{"href":"` + storageURLs[2] + `"}}},` +
					`{"oid":"oid4","size":10,"error":{"code":404,"message":"not found"}}` +
					`]}`
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
					Body:          io.NopCloser(strings.NewReader(respJSON)),
					ContentLength: int64(len(respJSON)),
				}, nil
			case objectsUpstreamHost, lfsS3UpstreamHost, lfsMediaUpstreamHost:
				objAuth = r.Header.Get("Authorization")
				objCookie = r.Header.Get("Cookie")
				objRange = r.Header.Get("Range")
				objIfRange = r.Header.Get("If-Range")
				hdr := http.Header{
					"Content-Type":     {"application/octet-stream"},
					"Accept-Ranges":    {"bytes"},
					"ETag":             {`"etag-123"`},
					"Www-Authenticate": {`Basic realm="storage"`},
					"Set-Cookie":       {"storage_session=secret"},
				}
				if objRange == "bytes=0-9" {
					hdr.Set("Content-Range", "bytes 0-9/62")
					return &http.Response{
						StatusCode:    http.StatusPartialContent,
						Header:        hdr,
						Body:          io.NopCloser(strings.NewReader(objectPayload[:10])),
						ContentLength: 10,
					}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        hdr,
					Body:          io.NopCloser(strings.NewReader(objectPayload)),
					ContentLength: int64(len(objectPayload)),
				}, nil
			default:
				t.Fatalf("unexpected upstream host: %s", r.URL.Host)
				return nil, nil
			}
		}),
	}

	cfg := config{
		Concurrency:     4,
		RequestsPerSec:  100,
		Burst:           100,
		GitRequestBytes: 1 << 20,
		AuthPassthrough: true,
		EnableLFS:       true,
	}
	h := newHandler(cfg, handlerOptions{
		Client: client,
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})

	// 1. Batch download request
	batchReq := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
		strings.NewReader(`{"operation":"download","transfers":["basic"],"objects":[{"oid":"oid1","size":62}]}`))
	batchReq.Header.Set("Content-Type", lfsBatchMediaType+"; charset=utf-8")
	batchReq.Header.Set("Accept-Encoding", "gzip")
	batchReq.Header.Set("Authorization", sentinelAuth)
	batchRec := httptest.NewRecorder()
	h.ServeHTTP(batchRec, batchReq)

	if batchRec.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%q", batchRec.Code, batchRec.Body.String())
	}
	if batchAcceptEnc != "identity" {
		t.Fatalf("upstream Accept-Encoding=%q, want identity", batchAcceptEnc)
	}
	if batchAuth != sentinelAuth {
		t.Fatalf("upstream batch Authorization=%q, want %q", batchAuth, sentinelAuth)
	}

	var parsed struct {
		Transfer string `json:"transfer"`
		HashAlgo string `json:"hash_algo"`
		Objects  []struct {
			OID           string `json:"oid"`
			Size          int64  `json:"size"`
			Authenticated bool   `json:"authenticated"`
			Actions       *struct {
				Download *struct {
					Href      string            `json:"href"`
					Header    map[string]string `json:"header"`
					ExpiresIn int               `json:"expires_in"`
				} `json:"download"`
			} `json:"actions"`
			Error *struct {
				Code int `json:"code"`
			} `json:"error"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(batchRec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal batch response: %v (body=%s)", err, batchRec.Body.String())
	}
	if parsed.Transfer != "basic" || parsed.HashAlgo != "sha256" || len(parsed.Objects) != 4 {
		t.Fatalf("unexpected parsed batch response: %+v", parsed)
	}
	for i, wantOrig := range storageURLs {
		wantRewritten := "https://relay.example.com/" + wantOrig
		gotHref := parsed.Objects[i].Actions.Download.Href
		if gotHref != wantRewritten {
			t.Fatalf("object[%d] href=%q, want %q", i, gotHref, wantRewritten)
		}
	}
	if parsed.Objects[0].Actions.Download.Header["Accept"] != "application/octet-stream" ||
		parsed.Objects[0].Actions.Download.ExpiresIn != 3600 {
		t.Fatalf("object[0] extra download fields lost: %+v", parsed.Objects[0].Actions.Download)
	}
	if parsed.Objects[3].Error == nil || parsed.Objects[3].Error.Code != 404 {
		t.Fatalf("object[3] error field lost: %+v", parsed.Objects[3])
	}

	// 2. Fetch rewritten href (with Range & If-Range + credentials that must be stripped)
	for i := range storageURLs {
		href := parsed.Objects[i].Actions.Download.Href
		objReq := httptest.NewRequest(http.MethodGet, href, nil)
		objReq.Header.Set("Authorization", sentinelAuth)
		objReq.Header.Set("Cookie", "session=secret_cookie")
		if i == 0 {
			objReq.Header.Set("Range", "bytes=0-9")
			objReq.Header.Set("If-Range", `"etag-123"`)
		}
		objRec := httptest.NewRecorder()
		h.ServeHTTP(objRec, objReq)

		if objAuth != "" || objCookie != "" {
			t.Fatalf("credentials leaked to storage host: auth=%q cookie=%q", objAuth, objCookie)
		}
		if objRec.Header().Get("WWW-Authenticate") != "" || objRec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("sensitive headers copied from storage host: www-auth=%q set-cookie=%q",
				objRec.Header().Get("WWW-Authenticate"), objRec.Header().Get("Set-Cookie"))
		}
		if i == 0 {
			if objRec.Code != http.StatusPartialContent || objRec.Body.String() != objectPayload[:10] {
				t.Fatalf("range download status=%d body=%q", objRec.Code, objRec.Body.String())
			}
			if objRange != "bytes=0-9" || objIfRange != `"etag-123"` {
				t.Fatalf("range headers not forwarded: range=%q if-range=%q", objRange, objIfRange)
			}
			if objRec.Header().Get("Content-Range") != "bytes 0-9/62" {
				t.Fatalf("Content-Range=%q", objRec.Header().Get("Content-Range"))
			}
		} else {
			if objRec.Code != http.StatusOK || objRec.Body.String() != objectPayload {
				t.Fatalf("download[%d] status=%d body=%q", i, objRec.Code, objRec.Body.String())
			}
		}
	}

	// 3. Verify /metrics counters
	metricsRec := httptest.NewRecorder()
	h.ServeHTTP(metricsRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	metricsBody := metricsRec.Body.String()
	for _, want := range []string{
		"gitrelay_lfs_batch_total 1\n",
		"gitrelay_lfs_downloads_total 3\n",
	} {
		if !strings.Contains(metricsBody, want) {
			t.Fatalf("metrics missing %q:\n%s", want, metricsBody)
		}
	}

	// 4. Verify structured logs contain no sensitive data
	logOut := logs.String()
	for _, forbidden := range []string{
		sentinelAuth,
		sentinelSig,
		sentinelPath,
		"storage_session",
		"secret_cookie",
		"objects.githubusercontent.com",
		"github-cloud.s3.amazonaws.com",
		"media.githubusercontent.com",
	} {
		if strings.Contains(logOut, forbidden) {
			t.Fatalf("logs leaked %q:\n%s", forbidden, logOut)
		}
	}
	if !strings.Contains(logOut, `"action":"lfs_batch"`) || !strings.Contains(logOut, `"repo":"o/r"`) {
		t.Fatalf("logs missing lfs_batch action/repo:\n%s", logOut)
	}
	if !strings.Contains(logOut, `"action":"lfs_download"`) {
		t.Fatalf("logs missing lfs_download action:\n%s", logOut)
	}
}

func TestLFSAuth401AndPassthroughOff(t *testing.T) {
	for _, allowAuth := range []bool{false, true} {
		t.Run("auth_"+map[bool]string{false: "off", true: "on"}[allowAuth], func(t *testing.T) {
			var gotAuth string
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					gotAuth = r.Header.Get("Authorization")
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header: http.Header{
							"Www-Authenticate": {`Basic realm="GitHub"`},
							"Content-Type":     {lfsBatchMediaType},
						},
						Body:          io.NopCloser(strings.NewReader(`{"message":"Credentials needed"}`)),
						ContentLength: -1,
					}, nil
				}),
			}
			cfg := config{
				Concurrency:     4,
				RequestsPerSec:  100,
				Burst:           100,
				GitRequestBytes: 1 << 20,
				AuthPassthrough: allowAuth,
				EnableLFS:       true,
			}
			h := newHandler(cfg, handlerOptions{Client: client})
			req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
				strings.NewReader(`{"operation":"download"}`))
			req.Header.Set("Content-Type", lfsBatchMediaType)
			req.Header.Set("Authorization", "Basic dGVzdDp0b2tlbg==")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status=%d, want 401", rec.Code)
			}
			if allowAuth {
				if gotAuth != "Basic dGVzdDp0b2tlbg==" {
					t.Fatalf("gotAuth=%q, want forwarded", gotAuth)
				}
				if rec.Header().Get("WWW-Authenticate") != `Basic realm="GitHub"` {
					t.Fatalf("WWW-Authenticate=%q, want forwarded", rec.Header().Get("WWW-Authenticate"))
				}
			} else {
				if gotAuth != "" {
					t.Fatalf("gotAuth=%q, want stripped", gotAuth)
				}
				if rec.Header().Get("WWW-Authenticate") != "" {
					t.Fatalf("WWW-Authenticate=%q, want stripped", rec.Header().Get("WWW-Authenticate"))
				}
			}
		})
	}
}

func TestLFSBatchRequestValidationAndUploadPolicy(t *testing.T) {
	var upstreamCalls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
				Body:          io.NopCloser(strings.NewReader(`{"transfer":"basic","objects":[]}`)),
				ContentLength: -1,
			}, nil
		}),
	}
	cfg := config{Concurrency: 4, RequestsPerSec: 100, Burst: 100, GitRequestBytes: 1 << 20, EnableLFS: true}
	h := newHandler(cfg, handlerOptions{Client: client})

	cases := []struct {
		name            string
		contentType     string
		contentEncoding string
		body            string
		chunked         bool
		wantCode        int
	}{
		{"wrong_content_type", "application/json", "", `{"operation":"download"}`, false, http.StatusUnsupportedMediaType},
		{"missing_content_type", "", "", `{"operation":"download"}`, false, http.StatusUnsupportedMediaType},
		{"compressed_body", lfsBatchMediaType, "gzip", `{"operation":"download"}`, false, http.StatusUnsupportedMediaType},
		{"invalid_json", lfsBatchMediaType, "", `{not-json`, false, http.StatusBadRequest},
		{"missing_operation", lfsBatchMediaType, "", `{"objects":[]}`, false, http.StatusBadRequest},
		{"unknown_operation", lfsBatchMediaType, "", `{"operation":"verify"}`, false, http.StatusBadRequest},
		{"upload_disabled", lfsBatchMediaType, "", `{"operation":"upload"}`, false, http.StatusForbidden},
		{"too_large_known_len", lfsBatchMediaType, "", strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1), false, http.StatusRequestEntityTooLarge},
		{"too_large_chunked", lfsBatchMediaType, "", strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1), true, http.StatusRequestEntityTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader = strings.NewReader(tc.body)
			req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch", body)
			if tc.chunked {
				req.ContentLength = -1
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.contentEncoding != "" {
				req.Header.Set("Content-Encoding", tc.contentEncoding)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status=%d body=%q, want %d", rec.Code, rec.Body.String(), tc.wantCode)
			}
		})
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream called %d times on invalid requests", upstreamCalls.Load())
	}

	// Even with ENABLE_PUSH=true, upload batch is unconditionally rejected with 403 and PUT to storage stays 405.
	cfgPush := cfg
	cfgPush.AuthPassthrough = true
	cfgPush.EnablePush = true
	hPush := newHandler(cfgPush, handlerOptions{Client: client})
	req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
		strings.NewReader(`{"operation":"upload"}`))
	req.Header.Set("Content-Type", lfsBatchMediaType)
	rec := httptest.NewRecorder()
	hPush.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("upload batch with EnablePush=true status=%d body=%q, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), errLFSUploadDisabled.Error()) {
		t.Fatalf("upload batch with EnablePush=true body=%q, want %q", rec.Body.String(), errLFSUploadDisabled.Error())
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream called %d times on upload batch with EnablePush=true", upstreamCalls.Load())
	}
	putRec := httptest.NewRecorder()
	hPush.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "https://relay.example.com/https://objects.githubusercontent.com/lfs/obj", strings.NewReader("data")))
	if putRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT to storage host status=%d, want 405", putRec.Code)
	}
}

func TestLFSBatchResponseFailClosed(t *testing.T) {
	badHrefs := []struct {
		name string
		href string
	}{
		{"non_allowlisted_host", "https://evil.example/lfs/obj"},
		{"release_assets_host", "https://release-assets.githubusercontent.com/lfs/obj"},
		{"private_ip_loopback", "https://127.0.0.1/lfs/obj"},
		{"private_ip_rfc1918", "https://10.0.0.1/lfs/obj"},
		{"http_scheme", "http://objects.githubusercontent.com/lfs/obj"},
		{"userinfo", "https://user:pass@objects.githubusercontent.com/lfs/obj"},
		{"fragment", "https://objects.githubusercontent.com/lfs/obj#frag"},
		{"explicit_port", "https://objects.githubusercontent.com:443/lfs/obj"},
		{"path_traversal", "https://objects.githubusercontent.com/lfs/../secret"},
		{"encoded_traversal", "https://objects.githubusercontent.com/lfs/%2e%2e/secret"},
		{"double_encoded_traversal", "https://objects.githubusercontent.com/lfs/%252e%252e/secret"},
		{"empty_href", ""},
	}

	for _, tc := range badHrefs {
		t.Run(tc.name, func(t *testing.T) {
			var dialedInvalid atomic.Int32
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host != allowedUpstreamHost {
						dialedInvalid.Add(1)
					}
					respJSON := `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"download":{"href":` + mustJSONString(t, tc.href) + `}}}]}`
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
						Body:          io.NopCloser(strings.NewReader(respJSON)),
						ContentLength: int64(len(respJSON)),
					}, nil
				}),
			}
			cfg := config{Concurrency: 4, RequestsPerSec: 100, Burst: 100, GitRequestBytes: 1 << 20, EnableLFS: true}
			h := newHandler(cfg, handlerOptions{Client: client})
			req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
				strings.NewReader(`{"operation":"download"}`))
			req.Header.Set("Content-Type", lfsBatchMediaType)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status=%d body=%q, want 502", rec.Code, rec.Body.String())
			}
			if dialedInvalid.Load() != 0 {
				t.Fatalf("invalid host was dialed %d times", dialedInvalid.Load())
			}
		})
	}

	t.Run("compressed_upstream_response", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":     {lfsBatchMediaType},
						"Content-Encoding": {"gzip"},
					},
					Body: io.NopCloser(strings.NewReader(`{"objects":[]}`)),
				}, nil
			}),
		}
		h := newHandler(config{Concurrency: 4, RequestsPerSec: 100, Burst: 100, GitRequestBytes: 1 << 20, EnableLFS: true}, handlerOptions{Client: client})
		req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
			strings.NewReader(`{"operation":"download"}`))
		req.Header.Set("Content-Type", lfsBatchMediaType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", rec.Code)
		}
	})

	t.Run("response_exceeds_4mib_cap", func(t *testing.T) {
		oversized := `{"pad":"` + strings.Repeat("a", int(lfsBatchMaxResponseBytes)) + `"}`
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
					Body:          io.NopCloser(strings.NewReader(oversized)),
					ContentLength: int64(len(oversized)),
				}, nil
			}),
		}
		h := newHandler(config{Concurrency: 4, RequestsPerSec: 100, Burst: 100, GitRequestBytes: 1 << 20, EnableLFS: true}, handlerOptions{Client: client})
		req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
			strings.NewReader(`{"operation":"download"}`))
		req.Header.Set("Content-Type", lfsBatchMediaType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", rec.Code)
		}
	})

	t.Run("malformed_upstream_json", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
					Body:          io.NopCloser(strings.NewReader(`not json`)),
					ContentLength: -1,
				}, nil
			}),
		}
		h := newHandler(config{Concurrency: 4, RequestsPerSec: 100, Burst: 100, GitRequestBytes: 1 << 20, EnableLFS: true}, handlerOptions{Client: client})
		req := httptest.NewRequest(http.MethodPost, "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch",
			strings.NewReader(`{"operation":"download"}`))
		req.Header.Set("Content-Type", lfsBatchMediaType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", rec.Code)
		}
	})
}

func TestRewriteLFSBatchResponse(t *testing.T) {
	const (
		relayHost = "relay.example.com"
		validHref = "https://objects.githubusercontent.com/lfs/obj1?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=sig1"
	)

	t.Run("rewrites_href_preserves_unknown_keys_and_unescaped_ampersand", func(t *testing.T) {
		input := `{
			"transfer":"basic",
			"root_extra":{"nested":true},
			"objects":[
				{
					"oid":"oid1",
					"size":42,
					"obj_extra":[1,2,3],
					"actions":{
						"actions_extra":"keep-me",
						"verify":{"href":"https://github.com/o/r.git/info/lfs/verify"},
						"download":{
							"href":"` + validHref + `",
							"header":{"Accept":"application/octet-stream"},
							"expires_in":3600,
							"download_extra":"preserve-me"
						}
					}
				},
				{"oid":"oid2","size":10,"obj_untouched":true},
				{"oid":"oid3","size":11,"actions": null },
				{"oid":"oid4","size":12,"actions":{"verify":{"href":"https://example.com/v"}}},
				{"oid":"oid5","size":13,"actions":{"download": null ,"keep":"yes"}}
			]
		}`

		got, err := rewriteLFSBatchResponse(relayHost, []byte(input))
		if err != nil {
			t.Fatalf("rewriteLFSBatchResponse error = %v", err)
		}

		wantHref := "https://" + relayHost + "/" + validHref
		if !bytes.Contains(got, []byte(`"href":"`+wantHref+`"`)) {
			t.Fatalf("rewritten JSON missing unescaped href %q:\n%s", wantHref, string(got))
		}
		if bytes.Contains(got, []byte(`\u0026`)) {
			t.Fatalf("rewritten JSON escaped '&' as \\u0026:\n%s", string(got))
		}

		var root map[string]any
		if err := json.Unmarshal(got, &root); err != nil {
			t.Fatalf("unmarshal rewritten output: %v", err)
		}
		rootExtra, ok := root["root_extra"].(map[string]any)
		if !ok || rootExtra["nested"] != true {
			t.Fatalf("root_extra not preserved: %#v", root["root_extra"])
		}

		objs, ok := root["objects"].([]any)
		if !ok || len(objs) != 5 {
			t.Fatalf("unexpected objects: %#v", root["objects"])
		}

		obj0 := objs[0].(map[string]any)
		if objExtra, ok := obj0["obj_extra"].([]any); !ok || len(objExtra) != 3 {
			t.Fatalf("obj_extra not preserved: %#v", obj0["obj_extra"])
		}
		actions0 := obj0["actions"].(map[string]any)
		if actions0["actions_extra"] != "keep-me" {
			t.Fatalf("actions_extra not preserved: %#v", actions0["actions_extra"])
		}
		if verify0, ok := actions0["verify"].(map[string]any); !ok || verify0["href"] != "https://github.com/o/r.git/info/lfs/verify" {
			t.Fatalf("actions.verify not preserved: %#v", actions0["verify"])
		}
		download0 := actions0["download"].(map[string]any)
		if download0["href"] != wantHref {
			t.Fatalf("download.href = %q, want %q", download0["href"], wantHref)
		}
		if download0["download_extra"] != "preserve-me" {
			t.Fatalf("download_extra not preserved: %#v", download0["download_extra"])
		}

		// Untouched objects (absent or null actions/download) remain intact.
		obj1 := objs[1].(map[string]any)
		if obj1["oid"] != "oid2" || obj1["obj_untouched"] != true {
			t.Fatalf("obj1 altered: %#v", obj1)
		}
		obj2 := objs[2].(map[string]any)
		if obj2["oid"] != "oid3" || obj2["actions"] != nil {
			t.Fatalf("obj2 altered: %#v", obj2)
		}
		obj3 := objs[3].(map[string]any)
		if actions3, ok := obj3["actions"].(map[string]any); !ok || actions3["verify"] == nil {
			t.Fatalf("obj3 altered: %#v", obj3)
		}
		obj4 := objs[4].(map[string]any)
		if actions4, ok := obj4["actions"].(map[string]any); !ok || actions4["download"] != nil || actions4["keep"] != "yes" {
			t.Fatalf("obj4 altered: %#v", obj4)
		}
	})

	t.Run("absent_or_null_objects", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{"absent_objects", `{"transfer":"basic","extra":"a&b"}`},
			{"null_objects", `{"transfer":"basic","objects":null,"extra":"a&b"}`},
			{"null_objects_with_spaces", `{"transfer":"basic","objects":  null  ,"extra":"a&b"}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := rewriteLFSBatchResponse(relayHost, []byte(tc.body))
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !bytes.Contains(got, []byte(`"extra":"a&b"`)) {
					t.Fatalf("expected unescaped extra field in %s", string(got))
				}
			})
		}
	})

	t.Run("invalid_response_structure", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{"malformed_json", `{not json`},
			{"null_root", `null`},
			{"array_root", `[]`},
			{"string_root", `"hello"`},
			{"objects_not_array", `{"objects":{}}`},
			{"object_is_null", `{"objects":[null]}`},
			{"object_not_object", `{"objects":["bad"]}`},
			{"actions_not_object", `{"objects":[{"oid":"1","actions":[]}]}`},
			{"download_not_object", `{"objects":[{"oid":"1","actions":{"download":"bad"}}]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := rewriteLFSBatchResponse(relayHost, []byte(tc.body))
				if !errors.Is(err, errInvalidLFSResponse) {
					t.Fatalf("err = %v, want %v", err, errInvalidLFSResponse)
				}
			})
		}
	})

	t.Run("invalid_href", func(t *testing.T) {
		cases := []struct {
			name string
			host string
			body string
		}{
			{"missing_href", relayHost, `{"objects":[{"oid":"1","actions":{"download":{"expires_in":60}}}]}`},
			{"null_href", relayHost, `{"objects":[{"oid":"1","actions":{"download":{"href":null}}}]}`},
			{"non_string_href_number", relayHost, `{"objects":[{"oid":"1","actions":{"download":{"href":123}}}]}`},
			{"non_string_href_object", relayHost, `{"objects":[{"oid":"1","actions":{"download":{"href":{}}}}]}`},
			{"disallowed_href_host", relayHost, `{"objects":[{"oid":"1","actions":{"download":{"href":"https://evil.example/lfs/obj"}}}]}`},
			{"invalid_request_host", "bad host", `{"objects":[{"oid":"1","actions":{"download":{"href":"` + validHref + `"}}}]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := rewriteLFSBatchResponse(tc.host, []byte(tc.body))
				if !errors.Is(err, errInvalidLFSHref) {
					t.Fatalf("err = %v, want %v", err, errInvalidLFSHref)
				}
			})
		}
	})
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRewriteLFSBatchResponseEdgeCases(t *testing.T) {
	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name    string
			body    string
			wantErr error
		}{
			{"empty_body", "", errInvalidLFSResponse},
			{"root_null", "null", errInvalidLFSResponse},
			{"root_array", "[]", errInvalidLFSResponse},
			{"trailing_object", `{"objects":[]}{}`, errInvalidLFSResponse},
			{"trailing_null", `{"objects":[]} null`, errInvalidLFSResponse},
			{"trailing_garbage", `{"objects":[]} garbage`, errInvalidLFSResponse},
			{"objects_wrong_type", `{"objects":{}}`, errInvalidLFSResponse},
			{"object_null", `{"objects":[null]}`, errInvalidLFSResponse},
			{"object_wrong_type", `{"objects":["not-an-object"]}`, errInvalidLFSResponse},
			{"actions_wrong_type", `{"objects":[{"oid":"o1","size":1,"actions":[]}]}`, errInvalidLFSResponse},
			{"download_wrong_type", `{"objects":[{"oid":"o1","size":1,"actions":{"download":"bad"}}]}`, errInvalidLFSResponse},
			{"missing_href", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"expires_in":60}}}]}`, errInvalidLFSHref},
			{"null_href", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":null}}}]}`, errInvalidLFSHref},
			{"non_string_href_number", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":123}}}]}`, errInvalidLFSHref},
			{"non_string_href_object", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":{}}}}]}`, errInvalidLFSHref},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := rewriteLFSBatchResponse("relay.example.com", []byte(tc.body))
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v (got=%q), want %v", err, string(got), tc.wantErr)
				}
			})
		}
	})

	t.Run("passthrough_missing_or_null_optional_containers", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{"missing_objects", `{"transfer":"basic"}`},
			{"null_objects", `{"transfer":"basic","objects":null}`},
			{"trailing_whitespace", "{\"transfer\":\"basic\",\"objects\":[]} \n\t"},
			{"missing_actions", `{"objects":[{"oid":"o1","size":1}]}`},
			{"null_actions", `{"objects":[{"oid":"o1","size":1,"actions":null}]}`},
			{"missing_download", `{"objects":[{"oid":"o1","size":1,"actions":{"verify":{"href":"https://example.com/v"}}}]}`},
			{"null_download", `{"objects":[{"oid":"o1","size":1,"actions":{"download":null}}]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := rewriteLFSBatchResponse("relay.example.com", []byte(tc.body))
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !json.Valid(got) {
					t.Fatalf("output is not valid JSON: %s", string(got))
				}
			})
		}
	})

	t.Run("preserves_unknown_fields_unescaped_ampersands_and_64bit_sizes", func(t *testing.T) {
		const (
			largeSize1 = int64(9007199254740993)    // 2^53 + 1, loses precision in float64
			largeSize2 = int64(9223372036854775807) // math.MaxInt64
			rawHref    = "https://objects.githubusercontent.com/lfs/obj1?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=abc123&X-Amz-Expires=300"
		)
		input := fmt.Sprintf(
			`{"transfer":"basic","custom_root":{"k":"v"},"objects":[`+
				`{"oid":"oid1","size":%d,"custom_obj":true,"actions":{"verify":{"href":"https://github.com/verify"},"download":{"href":%q,"expires_in":3600,"custom_dl":"keep"}}},`+
				`{"oid":"oid2","size":%d,"error":{"code":404,"message":"missing"}}`+
				`]}`,
			largeSize1, rawHref, largeSize2,
		)

		out, err := rewriteLFSBatchResponse("relay.example.com", []byte(input))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Presigned query strings must stay HTML-unescaped (no \u0026).
		if bytes.Contains(out, []byte(`\u0026`)) {
			t.Fatalf("output HTML-escaped '&': %s", string(out))
		}
		wantHref := "https://relay.example.com/" + rawHref
		if !strings.Contains(string(out), `"`+wantHref+`"`) {
			t.Fatalf("rewritten href %q not found unescaped in output: %s", wantHref, string(out))
		}

		// 64-bit integer sizes must remain exact without float64 rounding.
		if !strings.Contains(string(out), strconv.FormatInt(largeSize1, 10)) ||
			!strings.Contains(string(out), strconv.FormatInt(largeSize2, 10)) {
			t.Fatalf("64-bit sizes not preserved verbatim in output: %s", string(out))
		}

		dec := json.NewDecoder(bytes.NewReader(out))
		dec.UseNumber()
		var parsed struct {
			Transfer   string            `json:"transfer"`
			CustomRoot map[string]string `json:"custom_root"`
			Objects    []struct {
				OID       string `json:"oid"`
				Size      int64  `json:"size"`
				CustomObj bool   `json:"custom_obj"`
				Actions   *struct {
					Verify *struct {
						Href string `json:"href"`
					} `json:"verify"`
					Download *struct {
						Href      string `json:"href"`
						ExpiresIn int    `json:"expires_in"`
						CustomDL  string `json:"custom_dl"`
					} `json:"download"`
				} `json:"actions"`
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			} `json:"objects"`
		}
		if err := dec.Decode(&parsed); err != nil {
			t.Fatalf("decode rewritten JSON: %v", err)
		}
		if parsed.Transfer != "basic" || parsed.CustomRoot["k"] != "v" || len(parsed.Objects) != 2 {
			t.Fatalf("unexpected root fields: %+v", parsed)
		}
		obj0 := parsed.Objects[0]
		if obj0.Size != largeSize1 || !obj0.CustomObj ||
			obj0.Actions == nil || obj0.Actions.Verify == nil || obj0.Actions.Verify.Href != "https://github.com/verify" ||
			obj0.Actions.Download == nil || obj0.Actions.Download.Href != wantHref ||
			obj0.Actions.Download.ExpiresIn != 3600 || obj0.Actions.Download.CustomDL != "keep" {
			t.Fatalf("unexpected object[0]: %+v", obj0)
		}
		obj1 := parsed.Objects[1]
		if obj1.Size != largeSize2 || obj1.Error == nil || obj1.Error.Code != 404 || obj1.Error.Message != "missing" {
			t.Fatalf("unexpected object[1]: %+v", obj1)
		}
	})
}

func makeLFSBatchPayload(n int) []byte {
	var b bytes.Buffer
	b.Grow(n * 320)
	b.WriteString(`{"transfer":"basic","hash_algo":"sha256","objects":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(
			&b,
			`{"oid":"%064x","size":%d,"authenticated":true,"actions":{"download":{"href":"https://objects.githubusercontent.com/github-production-lfs-object-1/%064x?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE&X-Amz-Date=20260101T000000Z&X-Amz-Expires=300&X-Amz-Signature=%064x","header":{"Accept":"application/octet-stream"},"expires_in":300}}}`,
			i, 1024+i, i, i,
		)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkRewriteLFSBatchResponse(b *testing.B) {
	for _, n := range []int{10, 100, 1000, 5000} {
		body := makeLFSBatchPayload(n)
		b.Run(fmt.Sprintf("objects=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			b.ResetTimer()
			for range b.N {
				out, err := rewriteLFSBatchResponse("relay.example.com", body)
				if err != nil {
					b.Fatal(err)
				}
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}
}
