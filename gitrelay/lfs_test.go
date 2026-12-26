package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const lfsBatchTestURL = "https://relay.example.com/https://github.com/o/r.git/info/lfs/objects/batch"

func lfsTestConfig() config {
	cfg := testConfig()
	cfg.EnableLFS = true
	return cfg
}

func postLFSBatch(t *testing.T, h http.Handler, headers http.Header, body string) *httptest.ResponseRecorder {
	t.Helper()
	hdr := http.Header{"Content-Type": {lfsBatchMediaType}}
	for k, v := range headers {
		hdr[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
	}
	return proxyRequest(t, h, http.MethodPost, lfsBatchTestURL, hdr, body)
}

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
	logger, logs := newTestLogger()
	var upstreamCalls atomic.Int64
	h := newHandler(testConfig(), handlerOptions{
		Client: noUpstreamClient(t, &upstreamCalls),
		Logger: logger,
	})

	rec := postLFSBatch(t, h, nil, `{"operation":"download"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%q, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), `"error_kind":"feature_disabled"`) {
		t.Fatalf("logs=%s, want error_kind=feature_disabled", logs.String())
	}

	recObj := proxyRequest(t, h, http.MethodGet, "/https://objects.githubusercontent.com/lfs/obj1?sig=abc", nil, "")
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

	logger, logs := newTestLogger()
	var (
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

	cfg := lfsTestConfig()
	cfg.AuthPassthrough = true
	h := newHandler(cfg, handlerOptions{
		Client: client,
		Logger: logger,
	})

	// 1. Batch download request
	batchRec := postLFSBatch(t, h, http.Header{
		"Content-Type":    {lfsBatchMediaType + "; charset=utf-8"},
		"Accept-Encoding": {"gzip"},
		"Authorization":   {sentinelAuth},
	}, `{"operation":"download","transfers":["basic"],"objects":[{"oid":"oid1","size":62}]}`)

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
		hdr := http.Header{
			"Authorization": {sentinelAuth},
			"Cookie":        {"session=secret_cookie"},
		}
		if i == 0 {
			hdr.Set("Range", "bytes=0-9")
			hdr.Set("If-Range", `"etag-123"`)
		}
		objRec := proxyRequest(t, h, http.MethodGet, href, hdr, "")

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
	metricsRec := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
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
			client := scriptUpstream(
				http.StatusUnauthorized,
				http.Header{
					"Www-Authenticate": {`Basic realm="GitHub"`},
					"Content-Type":     {lfsBatchMediaType},
				},
				`{"message":"Credentials needed"}`,
				func(r *http.Request) {
					gotAuth = r.Header.Get("Authorization")
				},
			)
			cfg := lfsTestConfig()
			cfg.AuthPassthrough = allowAuth
			h := newHandler(cfg, handlerOptions{Client: client})
			rec := postLFSBatch(t, h, http.Header{
				"Authorization": {"Basic dGVzdDp0b2tlbg=="},
			}, `{"operation":"download"}`)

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
	var upstreamCalls atomic.Int64
	client := noUpstreamClient(t, &upstreamCalls)
	cfg := lfsTestConfig()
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
		{"non_object_array", lfsBatchMediaType, "", `[]`, false, http.StatusBadRequest},
		{"non_object_null", lfsBatchMediaType, "", `null`, false, http.StatusBadRequest},
		{"non_string_operation", lfsBatchMediaType, "", `{"operation":123}`, false, http.StatusBadRequest},
		{"missing_operation", lfsBatchMediaType, "", `{"objects":[]}`, false, http.StatusBadRequest},
		{"unknown_operation", lfsBatchMediaType, "", `{"operation":"verify"}`, false, http.StatusBadRequest},
		{"upload_disabled", lfsBatchMediaType, "", `{"operation":"upload"}`, false, http.StatusForbidden},
		{"upload_with_case_variant_download", lfsBatchMediaType, "", `{"operation":"upload","Operation":"download","objects":[{"oid":"0000000000000000000000000000000000000000000000000000000000000000","size":1}]}`, false, http.StatusForbidden},
		{"case_variant_download_then_upload", lfsBatchMediaType, "", `{"Operation":"download","operation":"upload"}`, false, http.StatusForbidden},
		{"duplicate_operation_upload_then_download", lfsBatchMediaType, "", `{"operation":"upload","operation":"download"}`, false, http.StatusForbidden},
		{"duplicate_operation_download_then_upload", lfsBatchMediaType, "", `{"operation":"download","operation":"upload"}`, false, http.StatusForbidden},
		{"case_variant_upload", lfsBatchMediaType, "", `{"Operation":"upload"}`, false, http.StatusForbidden},
		{"escaped_operation_upload", lfsBatchMediaType, "", `{"\u006fperation":"upload"}`, false, http.StatusForbidden},
		{"case_variant_download_only", lfsBatchMediaType, "", `{"Operation":"download"}`, false, http.StatusBadRequest},
		{"uppercase_operation_download_only", lfsBatchMediaType, "", `{"OPERATION":"download"}`, false, http.StatusBadRequest},
		{"download_with_case_variant_download", lfsBatchMediaType, "", `{"operation":"download","Operation":"download"}`, false, http.StatusBadRequest},
		{"duplicate_operation_download", lfsBatchMediaType, "", `{"operation":"download","operation":"download"}`, false, http.StatusBadRequest},
		{"escaped_operation_download", lfsBatchMediaType, "", `{"\u006fperation":"download"}`, false, http.StatusBadRequest},
		{"duplicate_non_operation_key", lfsBatchMediaType, "", `{"operation":"download","objects":[],"objects":[]}`, false, http.StatusBadRequest},
		{"trailing_json_object", lfsBatchMediaType, "", `{"operation":"download"}{"operation":"upload"}`, false, http.StatusBadRequest},
		{"trailing_garbage", lfsBatchMediaType, "", `{"operation":"download"} garbage`, false, http.StatusBadRequest},
		{"too_large_known_len", lfsBatchMediaType, "", strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1), false, http.StatusRequestEntityTooLarge},
		{"too_large_chunked", lfsBatchMediaType, "", strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1), true, http.StatusRequestEntityTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := http.Header{}
			if tc.contentType != "" {
				hdr.Set("Content-Type", tc.contentType)
			}
			if tc.contentEncoding != "" {
				hdr.Set("Content-Encoding", tc.contentEncoding)
			}
			var rec *httptest.ResponseRecorder
			if tc.chunked {
				req := httptest.NewRequest(http.MethodPost, lfsBatchTestURL, strings.NewReader(tc.body))
				req.ContentLength = -1
				req.Header = hdr
				rec = httptest.NewRecorder()
				h.ServeHTTP(rec, req)
			} else {
				rec = proxyRequest(t, h, http.MethodPost, lfsBatchTestURL, hdr, tc.body)
			}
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
	rec := postLFSBatch(t, hPush, nil, `{"operation":"upload"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("upload batch with EnablePush=true status=%d body=%q, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), errLFSUploadDisabled.Error()) {
		t.Fatalf("upload batch with EnablePush=true body=%q, want %q", rec.Body.String(), errLFSUploadDisabled.Error())
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream called %d times on upload batch with EnablePush=true", upstreamCalls.Load())
	}
	putRec := proxyRequest(t, hPush, http.MethodPut, "https://relay.example.com/https://objects.githubusercontent.com/lfs/obj", nil, "data")
	if putRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT to storage host status=%d, want 405", putRec.Code)
	}
}

func TestLFSBatchRequestCanonicalForwarding(t *testing.T) {
	const largeSize = int64(9007199254740993) // 2^53 + 1
	var gotBody []byte
	var gotContentLen int64
	client := scriptUpstream(
		http.StatusOK,
		http.Header{"Content-Type": {lfsBatchMediaType}},
		`{"transfer":"basic","objects":[]}`,
		func(r *http.Request) {
			var err error
			gotBody, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upstream body: %v", err)
			}
			gotContentLen = r.ContentLength
		},
	)
	h := newHandler(lfsTestConfig(), handlerOptions{Client: client})

	rawReq := fmt.Sprintf(
		"{\n  \"objects\": [{\"oid\": \"a\\\\b\", \"size\": %d}],\n  \"transfers\": [\"basic\"],\n  \"ref\": {\"name\": \"refs/heads/a&b\"},\n  \"hash_algo\": \"sha256\",\n  \"operation\": \"download\"\n} \n",
		largeSize,
	)
	rec := postLFSBatch(t, h, nil, rawReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q, want 200", rec.Code, rec.Body.String())
	}
	if gotContentLen != int64(len(gotBody)) {
		t.Fatalf("upstream ContentLength=%d, len(body)=%d", gotContentLen, len(gotBody))
	}
	if bytes.Contains(gotBody, []byte(`\u0026`)) {
		t.Fatalf("canonical request HTML-escaped '&': %s", string(gotBody))
	}
	if !strings.Contains(string(gotBody), strconv.FormatInt(largeSize, 10)) {
		t.Fatalf("canonical request lost 64-bit size precision: %s", string(gotBody))
	}

	var parsed struct {
		Operation string   `json:"operation"`
		Transfers []string `json:"transfers"`
		HashAlgo  string   `json:"hash_algo"`
		Ref       struct {
			Name string `json:"name"`
		} `json:"ref"`
		Objects []struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(gotBody, &parsed); err != nil {
		t.Fatalf("unmarshal forwarded body: %v (body=%s)", err, string(gotBody))
	}
	if parsed.Operation != "download" || len(parsed.Transfers) != 1 || parsed.Transfers[0] != "basic" ||
		parsed.HashAlgo != "sha256" || parsed.Ref.Name != "refs/heads/a&b" ||
		len(parsed.Objects) != 1 || parsed.Objects[0].OID != `a\b` || parsed.Objects[0].Size != largeSize {
		t.Fatalf("unexpected canonical request: %+v", parsed)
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
			respJSON := `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"download":{"href":` + mustJSONString(t, tc.href) + `}}}]}`
			client := scriptUpstream(
				http.StatusOK,
				http.Header{"Content-Type": {lfsBatchMediaType}},
				respJSON,
				func(r *http.Request) {
					if r.URL.Host != allowedUpstreamHost {
						dialedInvalid.Add(1)
					}
				},
			)
			h := newHandler(lfsTestConfig(), handlerOptions{Client: client})
			rec := postLFSBatch(t, h, nil, `{"operation":"download"}`)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status=%d body=%q, want 502", rec.Code, rec.Body.String())
			}
			if dialedInvalid.Load() != 0 {
				t.Fatalf("invalid host was dialed %d times", dialedInvalid.Load())
			}
		})
	}

	badResponses := []struct {
		name    string
		headers http.Header
		body    string
	}{
		{
			name: "compressed_upstream_response",
			headers: http.Header{
				"Content-Type":     {lfsBatchMediaType},
				"Content-Encoding": {"gzip"},
			},
			body: `{"objects":[]}`,
		},
		{
			name:    "response_exceeds_4mib_cap",
			headers: http.Header{"Content-Type": {lfsBatchMediaType}},
			body:    `{"pad":"` + strings.Repeat("a", int(lfsBatchMaxResponseBytes)) + `"}`,
		},
		{
			name:    "malformed_upstream_json",
			headers: http.Header{"Content-Type": {lfsBatchMediaType}},
			body:    `not json`,
		},
		{
			name:    "upstream_upload_action",
			headers: http.Header{"Content-Type": {lfsBatchMediaType}},
			body:    `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"upload":{"href":"https://objects.githubusercontent.com/lfs/upload"}}}]}`,
		},
		{
			name:    "upstream_verify_action",
			headers: http.Header{"Content-Type": {lfsBatchMediaType}},
			body:    `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"verify":{"href":"https://github.com/o/r.git/info/lfs/objects/verify"}}}]}`,
		},
		{
			name:    "upstream_download_and_verify_actions",
			headers: http.Header{"Content-Type": {lfsBatchMediaType}},
			body:    `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/obj"},"verify":{"href":"https://github.com/o/r.git/info/lfs/objects/verify"}}}]}`,
		},
	}

	for _, tc := range badResponses {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(lfsTestConfig(), handlerOptions{
				Client: scriptUpstream(http.StatusOK, tc.headers, tc.body, nil),
			})
			rec := postLFSBatch(t, h, nil, `{"operation":"download"}`)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status=%d, want 502", rec.Code)
			}
		})
	}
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
			{"unexpected_action_upload", `{"objects":[{"oid":"o1","size":1,"actions":{"upload":{"href":"https://objects.githubusercontent.com/lfs/u"}}}]}`, errInvalidLFSResponse},
			{"unexpected_action_verify", `{"objects":[{"oid":"o1","size":1,"actions":{"verify":{"href":"https://example.com/v"}}}]}`, errInvalidLFSResponse},
			{"unexpected_action_other", `{"objects":[{"oid":"o1","size":1,"actions":{"custom":{"href":"https://objects.githubusercontent.com/lfs/c"}}}]}`, errInvalidLFSResponse},
			{"download_with_verify", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/d"},"verify":{"href":"https://example.com/v"}}}]}`, errInvalidLFSResponse},
			{"download_wrong_type", `{"objects":[{"oid":"o1","size":1,"actions":{"download":"bad"}}]}`, errInvalidLFSResponse},
			{"missing_href", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"expires_in":60}}}]}`, errInvalidLFSHref},
			{"null_href", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":null}}}]}`, errInvalidLFSHref},
			{"non_string_href_number", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":123}}}]}`, errInvalidLFSHref},
			{"non_string_href_object", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":{}}}}]}`, errInvalidLFSHref},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := rewriteLFSBatchResponse("https", "relay.example.com", []byte(tc.body))
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v (got=%q), want %v", err, string(got), tc.wantErr)
				}
			})
		}
		t.Run("invalid_request_scheme", func(t *testing.T) {
			got, err := rewriteLFSBatchResponse("ftp", "relay.example.com", []byte(`{"objects":[]}`))
			if !errors.Is(err, errInvalidLFSHref) {
				t.Fatalf("err=%v (got=%q), want %v", err, string(got), errInvalidLFSHref)
			}
		})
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
			{"empty_actions", `{"objects":[{"oid":"o1","size":1,"actions":{}}]}`},
			{"null_download", `{"objects":[{"oid":"o1","size":1,"actions":{"download":null}}]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := rewriteLFSBatchResponse("https", "relay.example.com", []byte(tc.body))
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
				`{"oid":"oid1","size":%d,"custom_obj":true,"actions":{"download":{"href":%q,"expires_in":3600,"custom_dl":"keep"}}},`+
				`{"oid":"oid2","size":%d,"error":{"code":404,"message":"missing"}}`+
				`]}`,
			largeSize1, rawHref, largeSize2,
		)

		out, err := rewriteLFSBatchResponse("https", "relay.example.com", []byte(input))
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
			obj0.Actions == nil ||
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

func TestRewriteLFSDownloadHref(t *testing.T) {
	validCases := []struct {
		name          string
		requestScheme string
		requestHost   string
		rawHref       string
		want          string
	}{
		{
			name:          "loopback_ipv4_http",
			requestScheme: "http",
			requestHost:   "127.0.0.1:18080",
			rawHref:       "https://objects.githubusercontent.com/lfs/obj1?X-Amz-Signature=AbC",
			want:          "http://127.0.0.1:18080/https://objects.githubusercontent.com/lfs/obj1?X-Amz-Signature=AbC",
		},
		{
			name:          "loopback_localhost_http",
			requestScheme: "http",
			requestHost:   "localhost:8080",
			rawHref:       "https://github-cloud.s3.amazonaws.com/alambic/media/1/obj2?sig=1",
			want:          "http://localhost:8080/https://github-cloud.s3.amazonaws.com/alambic/media/1/obj2?sig=1",
		},
		{
			name:          "loopback_ipv6_http",
			requestScheme: "http",
			requestHost:   "[::1]:8080",
			rawHref:       "https://media.githubusercontent.com/media/o/r/main/large.bin",
			want:          "http://[::1]:8080/https://media.githubusercontent.com/media/o/r/main/large.bin",
		},
		{
			name:          "non_loopback_https",
			requestScheme: "https",
			requestHost:   "relay.example.com",
			rawHref:       "https://objects.githubusercontent.com/lfs/obj1?sig=1",
			want:          "https://relay.example.com/https://objects.githubusercontent.com/lfs/obj1?sig=1",
		},
		{
			name:          "mixed_case_objects_host_and_scheme",
			requestScheme: "https",
			requestHost:   "relay.example.com",
			rawHref:       "HTTPS://Objects.GitHubUserContent.com/bucket/Item?X-Amz-Signature=AbC123",
			want:          "https://relay.example.com/https://objects.githubusercontent.com/bucket/Item?X-Amz-Signature=AbC123",
		},
		{
			name:          "mixed_case_s3_host_loopback_http",
			requestScheme: "http",
			requestHost:   "127.0.0.1:18080",
			rawHref:       "HtTpS://GitHub-Cloud.S3.AmazonAWS.COM/alambic/media/1/obj",
			want:          "http://127.0.0.1:18080/https://github-cloud.s3.amazonaws.com/alambic/media/1/obj",
		},
		{
			name:          "mixed_case_media_host",
			requestScheme: "https",
			requestHost:   "relay.example.com",
			rawHref:       "HTTPS://Media.GitHubUserContent.Com/media/o/r/main/file.bin",
			want:          "https://relay.example.com/https://media.githubusercontent.com/media/o/r/main/file.bin",
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rewriteLFSDownloadHref(tc.requestScheme, tc.requestHost, tc.rawHref)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name          string
		requestScheme string
		requestHost   string
		rawHref       string
	}{
		{"empty_scheme", "", "127.0.0.1:18080", "https://objects.githubusercontent.com/lfs/obj"},
		{"ftp_scheme", "ftp", "127.0.0.1:18080", "https://objects.githubusercontent.com/lfs/obj"},
		{"uppercase_http_scheme", "HTTP", "127.0.0.1:18080", "https://objects.githubusercontent.com/lfs/obj"},
		{"uppercase_https_scheme", "HTTPS", "relay.example.com", "https://objects.githubusercontent.com/lfs/obj"},
		{"javascript_scheme", "javascript", "relay.example.com", "https://objects.githubusercontent.com/lfs/obj"},
		{"upstream_http_scheme", "http", "127.0.0.1:18080", "http://objects.githubusercontent.com/lfs/obj"},
		{"upstream_http_uppercase", "http", "127.0.0.1:18080", "HTTP://Objects.GitHubUserContent.com/lfs/obj"},
		{"mixed_case_disallowed_host", "https", "relay.example.com", "HTTPS://Evil.Example/lfs/obj"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			got, err := rewriteLFSDownloadHref(tc.requestScheme, tc.requestHost, tc.rawHref)
			if !errors.Is(err, errInvalidLFSHref) {
				t.Fatalf("err=%v (got=%q), want %v", err, got, errInvalidLFSHref)
			}
		})
	}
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
				out, err := rewriteLFSBatchResponse("https", "relay.example.com", body)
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
