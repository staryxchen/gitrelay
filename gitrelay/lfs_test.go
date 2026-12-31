package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

func assertLFSBatchJSONError(t *testing.T, rec *httptest.ResponseRecorder, wantCode int, wantMessage string) {
	t.Helper()
	if rec.Code != wantCode {
		t.Fatalf("status=%d body=%q, want %d", rec.Code, rec.Body.String(), wantCode)
	}
	if got := rec.Header().Get("Content-Type"); got != lfsBatchMediaType {
		t.Fatalf("Content-Type=%q, want %q", got, lfsBatchMediaType)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want %q", got, "nosniff")
	}
	body := rec.Body.Bytes()
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length=%q, want %d (body=%q)", got, len(body), string(body))
	}
	if !json.Valid(body) {
		t.Fatalf("body is not valid JSON: %q", string(body))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var parsed lfsBatchErrorBody
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("decode JSON error body %q: %v", string(body), err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		t.Fatalf("unexpected trailing token in JSON error body %q: err=%v", string(body), err)
	}
	if parsed.Message != wantMessage {
		t.Fatalf("message=%q, want %q (body=%q)", parsed.Message, wantMessage, string(body))
	}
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
			"GET", "/https://github-cloud.githubusercontent.com/alambic/media/1234/oid?X-Amz-Signature=sig3",
			true, true, actionLFSObjectDownload, "", "",
			"https://github-cloud.githubusercontent.com/alambic/media/1234/oid?X-Amz-Signature=sig3",
		},
		{
			"GET", "/https:/github-cloud.s3.amazonaws.com/alambic/media/1234/oid?X-Amz-Signature=sig2",
			true, true, actionLFSObjectDownload, "", "",
			"https://github-cloud.s3.amazonaws.com/alambic/media/1234/oid?X-Amz-Signature=sig2",
		},
		{
			"GET", "/https://media.githubusercontent.com/media/o/r/main/large.bin",
			true, true, actionLFSObjectDownload, "o", "r",
			"https://media.githubusercontent.com/media/o/r/main/large.bin",
		},
		{
			"GET", "/https://media.githubusercontent.com/media/My-Org/My.Repo.git/refs/heads/main/dir/large.bin?token=sig1",
			true, true, actionLFSObjectDownload, "My-Org", "My.Repo",
			"https://media.githubusercontent.com/media/My-Org/My.Repo.git/refs/heads/main/dir/large.bin?token=sig1",
		},
		{
			"GET", "/https://media.githubusercontent.com/media/My-Org/My.Repo.GIT/main/large.bin",
			true, true, actionLFSObjectDownload, "My-Org", "My.Repo",
			"https://media.githubusercontent.com/media/My-Org/My.Repo.GIT/main/large.bin",
		},
		{"GET", "/https://media.githubusercontent.com/other/o/r/main/large.bin", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/MEDIA/o/r/main/large.bin", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o/r/main", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o/r", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/-bad/r/main/large.bin", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o/.git/main/large.bin", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o/r.git.git/main/large.bin", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o/r/main/../secret", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o/r/main/%2e%2e/secret", true, false, 0, "", "", ""},
		{"GET", "/https://media.githubusercontent.com/media/o%2Fr/r/main/large.bin", true, false, 0, "", "", ""},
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
			got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, false, false, tt.allowLFS, false)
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
	assertLFSBatchJSONError(t, rec, http.StatusForbidden, errLFSDisabled.Error())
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
			logger, logs := newTestLogger()
			h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})
			rec := postLFSBatch(t, h, http.Header{
				"Authorization": {"Basic dGVzdDp0b2tlbg=="},
			}, `{"operation":"download"}`)

			logOut := logs.String()
			if allowAuth {
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("status=%d, want 401", rec.Code)
				}
				if gotAuth != "Basic dGVzdDp0b2tlbg==" {
					t.Fatalf("gotAuth=%q, want forwarded", gotAuth)
				}
				if rec.Header().Get("WWW-Authenticate") != `Basic realm="GitHub"` {
					t.Fatalf("WWW-Authenticate=%q, want forwarded", rec.Header().Get("WWW-Authenticate"))
				}
				if strings.Contains(logOut, `"error_kind":"feature_disabled"`) {
					t.Fatalf("unexpected feature_disabled in logs: %s", logOut)
				}
			} else {
				assertLFSBatchJSONError(t, rec, http.StatusForbidden, errAuthPassthroughDisabled.Error())
				if gotAuth != "" {
					t.Fatalf("gotAuth=%q, want stripped", gotAuth)
				}
				if rec.Header().Get("WWW-Authenticate") != "" {
					t.Fatalf("WWW-Authenticate=%q, want stripped", rec.Header().Get("WWW-Authenticate"))
				}
				if !strings.Contains(logOut, `"status":403`) || !strings.Contains(logOut, `"error_kind":"feature_disabled"`) {
					t.Fatalf("logs missing 403/feature_disabled: %s", logOut)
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
		wantMessage     string
	}{
		{"wrong_content_type", "application/json", "", `{"operation":"download"}`, false, http.StatusUnsupportedMediaType, "expected uncompressed git-lfs json request"},
		{"missing_content_type", "", "", `{"operation":"download"}`, false, http.StatusUnsupportedMediaType, "expected uncompressed git-lfs json request"},
		{"compressed_body", lfsBatchMediaType, "gzip", `{"operation":"download"}`, false, http.StatusUnsupportedMediaType, "expected uncompressed git-lfs json request"},
		{"invalid_json", lfsBatchMediaType, "", `{not-json`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"non_object_array", lfsBatchMediaType, "", `[]`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"non_object_null", lfsBatchMediaType, "", `null`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"non_string_operation", lfsBatchMediaType, "", `{"operation":123}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"null_operation", lfsBatchMediaType, "", `{"operation":null}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"malformed_objects_value", lfsBatchMediaType, "", `{"operation":"download","objects":[{bad}]}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"missing_operation", lfsBatchMediaType, "", `{"objects":[]}`, false, http.StatusBadRequest, "unsupported git lfs batch operation"},
		{"unknown_operation", lfsBatchMediaType, "", `{"operation":"verify"}`, false, http.StatusBadRequest, "unsupported git lfs batch operation"},
		{"upload_disabled", lfsBatchMediaType, "", `{"operation":"upload"}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"upload_with_case_variant_download", lfsBatchMediaType, "", `{"operation":"upload","Operation":"download","objects":[{"oid":"0000000000000000000000000000000000000000000000000000000000000000","size":1}]}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"case_variant_download_then_upload", lfsBatchMediaType, "", `{"Operation":"download","operation":"upload"}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"duplicate_operation_upload_then_download", lfsBatchMediaType, "", `{"operation":"upload","operation":"download"}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"duplicate_operation_download_then_upload", lfsBatchMediaType, "", `{"operation":"download","operation":"upload"}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"case_variant_upload", lfsBatchMediaType, "", `{"Operation":"upload"}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"escaped_operation_upload", lfsBatchMediaType, "", `{"\u006fperation":"upload"}`, false, http.StatusForbidden, errLFSUploadDisabled.Error()},
		{"case_variant_download_only", lfsBatchMediaType, "", `{"Operation":"download"}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"uppercase_operation_download_only", lfsBatchMediaType, "", `{"OPERATION":"download"}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"download_with_case_variant_download", lfsBatchMediaType, "", `{"operation":"download","Operation":"download"}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"duplicate_operation_download", lfsBatchMediaType, "", `{"operation":"download","operation":"download"}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"escaped_operation_download", lfsBatchMediaType, "", `{"\u006fperation":"download"}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"duplicate_non_operation_key", lfsBatchMediaType, "", `{"operation":"download","objects":[],"objects":[]}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"trailing_json_object", lfsBatchMediaType, "", `{"operation":"download"}{"operation":"upload"}`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"trailing_garbage", lfsBatchMediaType, "", `{"operation":"download"} garbage`, false, http.StatusBadRequest, "invalid git lfs batch request"},
		{"too_large_known_len", lfsBatchMediaType, "", strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1), false, http.StatusRequestEntityTooLarge, "git lfs batch request body too large (limit: 1 MiB, 1048576 bytes)"},
		{"too_large_chunked", lfsBatchMediaType, "", strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1), true, http.StatusRequestEntityTooLarge, "git lfs batch request body too large (limit: 1 MiB, 1048576 bytes)"},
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
			assertLFSBatchJSONError(t, rec, tc.wantCode, tc.wantMessage)
		})
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream called %d times on invalid requests", upstreamCalls.Load())
	}

	// Request body read error returns 400 JSON error.
	t.Run("request_body_read_error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, lfsBatchTestURL, errReader{err: errors.New("boom")})
		req.Header.Set("Content-Type", lfsBatchMediaType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertLFSBatchJSONError(t, rec, http.StatusBadRequest, "failed to read git lfs batch request")
	})

	// Even with ENABLE_PUSH=true, upload batch is unconditionally rejected with 403 and PUT to storage stays 405.
	cfgPush := cfg
	cfgPush.AuthPassthrough = true
	cfgPush.EnablePush = true
	hPush := newHandler(cfgPush, handlerOptions{Client: client})
	rec := postLFSBatch(t, hPush, nil, `{"operation":"upload"}`)
	assertLFSBatchJSONError(t, rec, http.StatusForbidden, errLFSUploadDisabled.Error())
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

	t.Run("large_payload_64bit_sizes_and_ampersand", func(t *testing.T) {
		const (
			numObjects = 1000
			maxSize    = int64(9223372036854775807) // math.MaxInt64
		)
		var b bytes.Buffer
		b.Grow(numObjects*104 + 128)
		b.WriteString(`{"operation":"download","transfers":["basic"],"ref":{"name":"refs/heads/release&1"},"hash_algo":"sha256","objects":[`)
		for i := range numObjects {
			if i > 0 {
				b.WriteByte(',')
			}
			size := largeSize + int64(i)
			if i == numObjects-1 {
				size = maxSize
			}
			fmt.Fprintf(&b, `{"oid":"%064x","size":%d}`, i, size)
		}
		b.WriteString(`]}`)

		gotBody = nil
		gotContentLen = 0
		rec := postLFSBatch(t, h, nil, b.String())
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%q, want 200", rec.Code, rec.Body.String())
		}
		if gotContentLen != int64(len(gotBody)) {
			t.Fatalf("upstream ContentLength=%d, len(body)=%d", gotContentLen, len(gotBody))
		}
		if bytes.Contains(gotBody, []byte(`\u0026`)) {
			t.Fatalf("canonical request HTML-escaped '&'")
		}
		if !bytes.Contains(gotBody, []byte(`"refs/heads/release&1"`)) {
			t.Fatalf("canonical request missing unescaped '&' in ref name")
		}
		if !bytes.Contains(gotBody, []byte(strconv.FormatInt(largeSize, 10))) ||
			!bytes.Contains(gotBody, []byte(strconv.FormatInt(maxSize, 10))) {
			t.Fatalf("canonical request lost 64-bit size precision")
		}

		var largeParsed struct {
			Operation string `json:"operation"`
			Ref       struct {
				Name string `json:"name"`
			} `json:"ref"`
			Objects []struct {
				OID  string `json:"oid"`
				Size int64  `json:"size"`
			} `json:"objects"`
		}
		if err := json.Unmarshal(gotBody, &largeParsed); err != nil {
			t.Fatalf("unmarshal large forwarded body: %v", err)
		}
		if largeParsed.Operation != "download" || largeParsed.Ref.Name != "refs/heads/release&1" || len(largeParsed.Objects) != numObjects {
			t.Fatalf("unexpected large canonical request metadata: op=%q ref=%q objects=%d", largeParsed.Operation, largeParsed.Ref.Name, len(largeParsed.Objects))
		}
		if largeParsed.Objects[0].Size != largeSize || largeParsed.Objects[numObjects-1].Size != maxSize {
			t.Fatalf("unexpected boundary object sizes: first=%d last=%d", largeParsed.Objects[0].Size, largeParsed.Objects[numObjects-1].Size)
		}
	})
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
		{"media_malformed_prefix", "https://media.githubusercontent.com/other/o/r/main/large.bin"},
		{"media_missing_file_segment", "https://media.githubusercontent.com/media/o/r/main"},
		{"media_cross_repo_href", "https://media.githubusercontent.com/media/other-org/other-repo/main/large.bin"},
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
			assertLFSBatchJSONError(t, rec, http.StatusBadGateway, errInvalidLFSHref.Error())
			if tc.href != "" && strings.Contains(rec.Body.String(), tc.href) {
				t.Fatalf("error body leaked upstream href %q: %s", tc.href, rec.Body.String())
			}
			if dialedInvalid.Load() != 0 {
				t.Fatalf("invalid host was dialed %d times", dialedInvalid.Load())
			}
		})
	}

	badResponses := []struct {
		name        string
		headers     http.Header
		body        string
		wantMessage string
	}{
		{
			name: "compressed_upstream_response",
			headers: http.Header{
				"Content-Type":     {lfsBatchMediaType},
				"Content-Encoding": {"gzip"},
			},
			body:        `{"objects":[]}`,
			wantMessage: errInvalidLFSResponse.Error(),
		},
		{
			name:        "response_exceeds_4mib_cap",
			headers:     http.Header{"Content-Type": {lfsBatchMediaType}},
			body:        `{"pad":"` + strings.Repeat("a", int(lfsBatchMaxResponseBytes)) + `"}`,
			wantMessage: "upstream lfs batch response too large",
		},
		{
			name:        "malformed_upstream_json",
			headers:     http.Header{"Content-Type": {lfsBatchMediaType}},
			body:        `not json`,
			wantMessage: errInvalidLFSResponse.Error(),
		},
		{
			name:        "upstream_upload_action",
			headers:     http.Header{"Content-Type": {lfsBatchMediaType}},
			body:        `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"upload":{"href":"https://objects.githubusercontent.com/lfs/upload"}}}]}`,
			wantMessage: errInvalidLFSResponse.Error(),
		},
		{
			name:        "upstream_verify_action",
			headers:     http.Header{"Content-Type": {lfsBatchMediaType}},
			body:        `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"verify":{"href":"https://github.com/o/r.git/info/lfs/objects/verify"}}}]}`,
			wantMessage: errInvalidLFSResponse.Error(),
		},
		{
			name:        "upstream_download_and_verify_actions",
			headers:     http.Header{"Content-Type": {lfsBatchMediaType}},
			body:        `{"transfer":"basic","objects":[{"oid":"oid1","size":10,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/obj"},"verify":{"href":"https://github.com/o/r.git/info/lfs/objects/verify"}}}]}`,
			wantMessage: errInvalidLFSResponse.Error(),
		},
	}

	for _, tc := range badResponses {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(lfsTestConfig(), handlerOptions{
				Client: scriptUpstream(http.StatusOK, tc.headers, tc.body, nil),
			})
			rec := postLFSBatch(t, h, nil, `{"operation":"download"}`)
			assertLFSBatchJSONError(t, rec, http.StatusBadGateway, tc.wantMessage)
		})
	}

	t.Run("upstream_body_read_error", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
					Body:          io.NopCloser(errReader{err: errors.New("upstream reset")}),
					ContentLength: -1,
				}, nil
			}),
		}
		h := newHandler(lfsTestConfig(), handlerOptions{Client: client})
		rec := postLFSBatch(t, h, nil, `{"operation":"download"}`)
		assertLFSBatchJSONError(t, rec, http.StatusBadGateway, "upstream request failed")
	})

	t.Run("upstream_truncated_body", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
					Body:          io.NopCloser(strings.NewReader(`{"objects":[]}`)),
					ContentLength: 100,
				}, nil
			}),
		}
		h := newHandler(lfsTestConfig(), handlerOptions{Client: client})
		rec := postLFSBatch(t, h, nil, `{"operation":"download"}`)
		assertLFSBatchJSONError(t, rec, http.StatusBadGateway, "upstream request failed")
	})

	t.Run("upstream_transport_error", func(t *testing.T) {
		const sentinelAuth = "Basic U0VOVElORUxfVE9LRU4="
		const sentinelHref = "https://objects.githubusercontent.com/secret/path?X-Amz-Signature=SENTINEL_SIG"
		logger, logs := newTestLogger()
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, errors.New("dial failed for " + sentinelHref + " with " + sentinelAuth)
			}),
		}
		cfg := lfsTestConfig()
		cfg.AuthPassthrough = true
		h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})
		rec := postLFSBatch(t, h, http.Header{"Authorization": {sentinelAuth}}, `{"operation":"download"}`)
		assertLFSBatchJSONError(t, rec, http.StatusBadGateway, "upstream request failed")
		for _, forbidden := range []string{sentinelAuth, sentinelHref, "SENTINEL_SIG"} {
			if strings.Contains(rec.Body.String(), forbidden) {
				t.Fatalf("error response leaked %q: %s", forbidden, rec.Body.String())
			}
			if strings.Contains(logs.String(), forbidden) {
				t.Fatalf("logs leaked %q: %s", forbidden, logs.String())
			}
		}
		if !strings.Contains(logs.String(), `"error_kind":"upstream_error"`) {
			t.Fatalf("logs=%s, want error_kind=upstream_error", logs.String())
		}
	})

	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprintf("upstream_redirect_%d", status), func(t *testing.T) {
			const sentinelAuth = "Basic U0VOVElORUxfUkVESVJFQ1Q="
			const sentinelLoc = "https://github.com/other/repo.git/info/lfs/objects/batch?token=SENTINEL_LOC"
			logger, logs := newTestLogger()
			client := scriptUpstream(
				status,
				http.Header{"Location": {sentinelLoc}},
				"",
				nil,
			)
			cfg := lfsTestConfig()
			cfg.AuthPassthrough = true
			h := newHandler(cfg, handlerOptions{Client: client, Logger: logger})
			rec := postLFSBatch(t, h, http.Header{"Authorization": {sentinelAuth}}, `{"operation":"download"}`)
			assertLFSBatchJSONError(t, rec, http.StatusBadGateway, errUnsupportedRedirect.Error())
			for _, forbidden := range []string{sentinelAuth, sentinelLoc, "SENTINEL_LOC"} {
				if strings.Contains(rec.Body.String(), forbidden) {
					t.Fatalf("error response leaked %q: %s", forbidden, rec.Body.String())
				}
				if strings.Contains(logs.String(), forbidden) {
					t.Fatalf("logs leaked %q: %s", forbidden, logs.String())
				}
			}
			if !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
				t.Fatalf("logs=%s, want error_kind=upstream_redirect", logs.String())
			}
		})
	}
}

type errReader struct {
	err error
}

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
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
			{"escaped_unexpected_action_upload", `{"objects":[{"oid":"o1","size":1,"actions":{"\u0075pload":{"href":"https://objects.githubusercontent.com/lfs/u"}}}]}`, errInvalidLFSResponse},
			{"escaped_unexpected_action_verify", `{"objects":[{"oid":"o1","size":1,"actions":{"\u0076erify":{"href":"https://example.com/v"}}}]}`, errInvalidLFSResponse},
			{"escaped_href_forbidden_host", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://\u0065vil.example/lfs/o1"}}}]}`, errInvalidLFSHref},
			{"escaped_href_backslash", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/a\u005cb"}}}]}`, errInvalidLFSHref},
			{"escaped_href_newline", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/a\n"}}}]}`, errInvalidLFSHref},
			{"duplicate_objects", `{"objects":[],"objects":[]}`, errInvalidLFSResponse},
			{"duplicate_objects_null_and_escaped", `{"objects":null,"\u006fbjects":[]}`, errInvalidLFSResponse},
			{"duplicate_actions", `{"objects":[{"oid":"o1","size":1,"actions":null,"actions":{}}]}`, errInvalidLFSResponse},
			{"duplicate_actions_escaped", `{"objects":[{"oid":"o1","size":1,"actions":{},"a\u0063tions":{}}]}`, errInvalidLFSResponse},
			{"duplicate_actions_unicode_escaped", `{"objects":[{"oid":"o1","size":1,"actions":{},"actions":{}}]}`, errInvalidLFSResponse},
			{"duplicate_actions_leading_escaped", `{"objects":[{"oid":"o1","size":1,"actions":null,"\u0061ctions":{}}]}`, errInvalidLFSResponse},
			{"duplicate_download", `{"objects":[{"oid":"o1","size":1,"actions":{"download":null,"download":null}}]}`, errInvalidLFSResponse},
			{"duplicate_download_escaped", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/a"},"\u0064ownload":{"href":"https://objects.githubusercontent.com/lfs/b"}}}]}`, errInvalidLFSResponse},
			{"duplicate_href", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/a","href":"https://objects.githubusercontent.com/lfs/b"}}}]}`, errInvalidLFSHref},
			{"duplicate_href_escaped", `{"objects":[{"oid":"o1","size":1,"actions":{"download":{"href":"https://objects.githubusercontent.com/lfs/a","\u0068ref":"https://objects.githubusercontent.com/lfs/b"}}}]}`, errInvalidLFSHref},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := rewriteLFSBatchResponse("https", "relay.example.com", "o", "r", repoPolicy{}, []byte(tc.body))
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v (got=%q), want %v", err, string(got), tc.wantErr)
				}
			})
		}
		t.Run("invalid_request_scheme", func(t *testing.T) {
			got, err := rewriteLFSBatchResponse("ftp", "relay.example.com", "o", "r", repoPolicy{}, []byte(`{"objects":[]}`))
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
				in := []byte(tc.body)
				orig := string(in)
				got, err := rewriteLFSBatchResponse("https", "relay.example.com", "o", "r", repoPolicy{}, in)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !json.Valid(got) {
					t.Fatalf("output is not valid JSON: %s", string(got))
				}
				if len(got) > 0 {
					got[0] = 'X'
				}
				if string(in) != orig {
					t.Fatalf("modifying output mutated caller input: got %q, want %q", string(in), orig)
				}
			})
		}
	})

	t.Run("escaped_keys_and_escaped_href_values", func(t *testing.T) {
		input := `{"\u006fbjects":[{"oid":"o1","size":1,"\u0061ctions":{"\u0064ownload":{"\u0068ref":"https:\/\/objects.githubusercontent.com\/lfs\/obj1?a=1\u0026b=2","expires_in":60}}}]}`
		out, err := rewriteLFSBatchResponse("https", "relay.example.com", "o", "r", repoPolicy{}, []byte(input))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if bytes.Contains(out, []byte(`\u0026`)) {
			t.Fatalf("output HTML-escaped '&': %s", string(out))
		}
		var parsed struct {
			Objects []struct {
				Actions struct {
					Download struct {
						Href      string `json:"href"`
						ExpiresIn int    `json:"expires_in"`
					} `json:"download"`
				} `json:"actions"`
			} `json:"objects"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal output: %v (out=%s)", err, string(out))
		}
		want := "https://relay.example.com/https://objects.githubusercontent.com/lfs/obj1?a=1&b=2"
		if len(parsed.Objects) != 1 || parsed.Objects[0].Actions.Download.Href != want || parsed.Objects[0].Actions.Download.ExpiresIn != 60 {
			t.Fatalf("unexpected parsed output: %+v", parsed)
		}
	})

	t.Run("preserves_unknown_fields_unescaped_ampersands_and_64bit_sizes", func(t *testing.T) {
		const (
			largeSize1 = int64(9007199254740993)    // 2^53 + 1, loses precision in float64
			largeSize2 = int64(9223372036854775807) // math.MaxInt64
			rawHref    = "https://objects.githubusercontent.com/lfs/obj1?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=abc123&X-Amz-Expires=300"
		)
		input := fmt.Sprintf(
			`{"transfer":"basic","custom_root":{"k":"v","nested":[{"arr":[1,2,{"s":"quote\"brace}bracket]a&b"}]}]},"objects":[`+
				`{"oid":"oid1","size":%d,"custom_obj":true,"actions":{"download":{"href":%q,"expires_in":3600,"custom_dl":"keep","header":{"X-Note":"a&b\"}"}}}},`+
				`{"oid":"oid2","size":%d,"error":{"code":404,"message":"missing"}}`+
				`]}`,
			largeSize1, rawHref, largeSize2,
		)

		out, err := rewriteLFSBatchResponse("https", "relay.example.com", "o", "r", repoPolicy{}, []byte(input))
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
			Transfer   string         `json:"transfer"`
			CustomRoot map[string]any `json:"custom_root"`
			Objects    []struct {
				OID       string `json:"oid"`
				Size      int64  `json:"size"`
				CustomObj bool   `json:"custom_obj"`
				Actions   *struct {
					Download *struct {
						Href      string            `json:"href"`
						ExpiresIn int               `json:"expires_in"`
						CustomDL  string            `json:"custom_dl"`
						Header    map[string]string `json:"header"`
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
			obj0.Actions.Download.ExpiresIn != 3600 || obj0.Actions.Download.CustomDL != "keep" ||
			obj0.Actions.Download.Header["X-Note"] != `a&b"}` {
			t.Fatalf("unexpected object[0]: %+v", obj0)
		}
		obj1 := parsed.Objects[1]
		if obj1.Size != largeSize2 || obj1.Error == nil || obj1.Error.Code != 404 || obj1.Error.Message != "missing" {
			t.Fatalf("unexpected object[1]: %+v", obj1)
		}
	})
}

func TestIsLFSBatchRoute(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		want   bool
	}{
		{"full_https_with_git", http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch", true},
		{"full_https_without_git", http.MethodPost, "/https://github.com/o/r/info/lfs/objects/batch", true},
		{"collapsed_https", http.MethodPost, "/https:/github.com/o/my.repo/info/lfs/objects/batch", true},
		{"host_only", http.MethodPost, "/github.com/o/r.git/info/lfs/objects/batch", true},
		{"mixed_case_prefix", http.MethodPost, "/HTTPS://GitHub.COM/o/r.git/info/lfs/objects/batch", true},
		{"get_method", http.MethodGet, "/https://github.com/o/r.git/info/lfs/objects/batch", false},
		{"with_query", http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch?foo=1", false},
		{"extra_segment", http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch/extra", false},
		{"trailing_slash", http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch/", false},
		{"empty_owner", http.MethodPost, "/https://github.com//r.git/info/lfs/objects/batch", false},
		{"empty_repo", http.MethodPost, "/https://github.com/o//info/lfs/objects/batch", false},
		{"empty_middle_segment", http.MethodPost, "/https://github.com/o/r.git//info/lfs/objects/batch", false},
		{"lfs_storage_host", http.MethodPost, "/https://objects.githubusercontent.com/o/r/info/lfs/objects/batch", false},
		{"lfs_object_download", http.MethodGet, "/https://objects.githubusercontent.com/lfs/obj1?sig=abc", false},
		{"git_upload_pack", http.MethodPost, "/https://github.com/o/r.git/git-upload-pack", false},
		{"git_info_refs", http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-upload-pack", false},
		{"release_download", http.MethodGet, "/https://github.com/o/r/releases/download/v1/asset.tar.gz", false},
		{"archive_download", http.MethodGet, "/https://github.com/o/r/archive/refs/heads/main.tar.gz", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "https://relay.example.com"+tt.target, nil)
			if got := isLFSBatchRoute(r); got != tt.want {
				t.Fatalf("isLFSBatchRoute(%s %s) = %v, want %v", tt.method, tt.target, got, tt.want)
			}
		})
	}
}

func assertPlainText429(t *testing.T, rec *httptest.ResponseRecorder, wantMessage string) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%q, want 429", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After=%q, want %q", got, "1")
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type=%q, want %q", got, "text/plain; charset=utf-8")
	}
	if got := strings.TrimSpace(rec.Body.String()); got != wantMessage {
		t.Fatalf("body=%q, want %q", rec.Body.String(), wantMessage)
	}
}

func TestLFSBatchRateLimit429(t *testing.T) {
	batchPaths := []struct {
		name string
		path string
	}{
		{"full_https_git", "/https://github.com/o/r.git/info/lfs/objects/batch"},
		{"full_https_no_git", "/https://github.com/o/r/info/lfs/objects/batch"},
		{"collapsed_https", "/https:/github.com/o/r.git/info/lfs/objects/batch"},
		{"host_only", "/github.com/o/r/info/lfs/objects/batch"},
	}

	for _, enableLFS := range []bool{true, false} {
		t.Run(fmt.Sprintf("enable_lfs=%v", enableLFS), func(t *testing.T) {
			now := time.Unix(1700000000, 0)
			logger, logs := newTestLogger()
			var upstreamCalls atomic.Int64
			cfg := testConfig()
			cfg.EnableLFS = enableLFS
			cfg.RequestsPerSec = 1
			cfg.Burst = 1
			h := newHandler(cfg, handlerOptions{
				Client: noUpstreamClient(t, &upstreamCalls),
				Logger: logger,
				Now:    func() time.Time { return now },
			})

			// Exhaust the single burst token.
			if rec := proxyRequest(t, h, http.MethodGet, "/invalid", nil, ""); rec.Code != http.StatusBadRequest {
				t.Fatalf("initial burst request status=%d, want 400", rec.Code)
			}

			hdr := http.Header{"Content-Type": {lfsBatchMediaType}}
			for _, tc := range batchPaths {
				t.Run(tc.name, func(t *testing.T) {
					rec := proxyRequest(t, h, http.MethodPost, "https://relay.example.com"+tc.path, hdr, `{"operation":"download"}`)
					assertLFSBatchJSONError(t, rec, http.StatusTooManyRequests, "request rate exceeded")
					if got := rec.Header().Get("Retry-After"); got != "1" {
						t.Fatalf("Retry-After=%q, want %q", got, "1")
					}
				})
			}

			// Non-batch routes must stay text/plain on 429.
			nonBatchCases := []struct {
				name   string
				method string
				path   string
			}{
				{"git_info_refs", http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-upload-pack"},
				{"git_upload_pack", http.MethodPost, "/https://github.com/o/r.git/git-upload-pack"},
				{"release_download", http.MethodGet, "/https://github.com/o/r/releases/download/v1/a.tar.gz"},
				{"archive_download", http.MethodGet, "/https://github.com/o/r/archive/refs/heads/main.tar.gz"},
				{"lfs_object_download", http.MethodGet, "/https://objects.githubusercontent.com/lfs/obj1?sig=abc"},
				{"batch_get", http.MethodGet, "/https://github.com/o/r.git/info/lfs/objects/batch"},
				{"batch_with_query", http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch?foo=1"},
			}
			for _, tc := range nonBatchCases {
				t.Run("plain_"+tc.name, func(t *testing.T) {
					rec := proxyRequest(t, h, tc.method, "https://relay.example.com"+tc.path, nil, "")
					assertPlainText429(t, rec, "request rate exceeded")
				})
			}

			wantRejected := len(batchPaths) + len(nonBatchCases)
			metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
			wantMetric := fmt.Sprintf("gitrelay_rejected_rate_limit_total %d\n", wantRejected)
			if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), wantMetric) {
				t.Fatalf("metrics=%s, want %q", metrics.Body.String(), wantMetric)
			}
			if !strings.Contains(logs.String(), `"error_kind":"rate_limited"`) {
				t.Fatalf("logs=%s, want error_kind=rate_limited", logs.String())
			}
			if upstreamCalls.Load() != 0 {
				t.Fatalf("upstream called %d times during rate-limit rejections", upstreamCalls.Load())
			}
		})
	}
}

func TestLFSBatchConcurrencyLimit429(t *testing.T) {
	batchPaths := []struct {
		name string
		path string
	}{
		{"full_https_git", "/https://github.com/o/r.git/info/lfs/objects/batch"},
		{"full_https_no_git", "/https://github.com/o/r/info/lfs/objects/batch"},
		{"collapsed_https", "/https:/github.com/o/r.git/info/lfs/objects/batch"},
		{"host_only", "/github.com/o/r/info/lfs/objects/batch"},
	}

	for _, enableLFS := range []bool{true, false} {
		t.Run(fmt.Sprintf("enable_lfs=%v", enableLFS), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			blockingClient := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-release
				_, _ = io.WriteString(w, "0000")
			})

			logger, logs := newTestLogger()
			cfg := testConfig()
			cfg.EnableLFS = enableLFS
			cfg.Concurrency = 1
			h := newHandler(cfg, handlerOptions{
				Client: blockingClient,
				Logger: logger,
			})

			var firstCode int
			var wg sync.WaitGroup
			wg.Go(func() {
				firstCode = proxyRequest(t, h, http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-upload-pack", nil, "").Code
			})
			<-entered

			hdr := http.Header{"Content-Type": {lfsBatchMediaType}}
			wantRejected := 0
			for _, tc := range batchPaths {
				t.Run(tc.name, func(t *testing.T) {
					rec := proxyRequest(t, h, http.MethodPost, "https://relay.example.com"+tc.path, hdr, `{"operation":"download"}`)
					if enableLFS {
						assertLFSBatchJSONError(t, rec, http.StatusTooManyRequests, "concurrent request limit exceeded")
						if got := rec.Header().Get("Retry-After"); got != "1" {
							t.Fatalf("Retry-After=%q, want %q", got, "1")
						}
					} else {
						assertLFSBatchJSONError(t, rec, http.StatusForbidden, errLFSDisabled.Error())
					}
				})
				if enableLFS {
					wantRejected++
				}
			}

			// Non-batch valid routes must stay text/plain on concurrency 429;
			// invalid/disabled targets fail before acquiring upstream slots.
			nonBatchCases := []struct {
				name       string
				method     string
				path       string
				wantStatus int
			}{
				{"git_info_refs", http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-upload-pack", http.StatusTooManyRequests},
				{"lfs_object_download", http.MethodGet, "/https://objects.githubusercontent.com/lfs/obj1?sig=abc", map[bool]int{true: http.StatusTooManyRequests, false: http.StatusBadRequest}[enableLFS]},
				{"batch_with_query", http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch?foo=1", http.StatusBadRequest},
			}
			for _, tc := range nonBatchCases {
				t.Run("plain_"+tc.name, func(t *testing.T) {
					rec := proxyRequest(t, h, tc.method, "https://relay.example.com"+tc.path, nil, "")
					if tc.wantStatus == http.StatusTooManyRequests {
						assertPlainText429(t, rec, "concurrent request limit exceeded")
					} else if rec.Code != tc.wantStatus {
						t.Fatalf("status=%d body=%q, want %d", rec.Code, rec.Body.String(), tc.wantStatus)
					}
				})
				if tc.wantStatus == http.StatusTooManyRequests {
					wantRejected++
				}
			}

			metrics := proxyRequest(t, h, http.MethodGet, "/metrics", nil, "")
			wantMetric := fmt.Sprintf("gitrelay_rejected_concurrency_total %d\n", wantRejected)
			if metrics.Code != http.StatusOK ||
				!strings.Contains(metrics.Body.String(), "gitrelay_active_requests 1\n") ||
				!strings.Contains(metrics.Body.String(), wantMetric) {
				t.Fatalf("metrics=%s, want active=1 and %q", metrics.Body.String(), wantMetric)
			}

			close(release)
			wg.Wait()
			if firstCode != http.StatusOK {
				t.Fatalf("first in-flight request status=%d, want 200", firstCode)
			}
			if !strings.Contains(logs.String(), `"error_kind":"concurrency_limited"`) {
				t.Fatalf("logs=%s, want error_kind=concurrency_limited", logs.String())
			}
		})
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) {
	panic("simulated body read panic")
}

func TestLFSReadSlotsCapAndRelease(t *testing.T) {
	t.Run("capacity_clamped_to_maxLFSBatchReadSlots", func(t *testing.T) {
		for _, tc := range []struct {
			concurrency int
			wantCap     int
		}{
			{1, 1},
			{2, 2},
			{8, 8},
			{16, 16},
			{64, maxLFSBatchReadSlots},
		} {
			cfg := lfsTestConfig()
			cfg.Concurrency = tc.concurrency
			h := newHandler(cfg, handlerOptions{})
			if got := cap(h.lfsReadSlots); got != tc.wantCap {
				t.Fatalf("Concurrency=%d: cap(lfsReadSlots)=%d, want %d", tc.concurrency, got, tc.wantCap)
			}
		}
	})

	t.Run("released_on_all_errors_and_before_upstream_slot", func(t *testing.T) {
		var (
			upstreamEntered   = make(chan struct{})
			upstreamRelease   = make(chan struct{})
			readSlotsInFlight atomic.Int64
			slotsInFlight     atomic.Int64
		)
		var h *handler
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				readSlotsInFlight.Store(int64(len(h.lfsReadSlots)))
				slotsInFlight.Store(int64(len(h.slots)))
				close(upstreamEntered)
				<-upstreamRelease
				body := `{"transfer":"basic","objects":[]}`
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {lfsBatchMediaType}},
					Body:          io.NopCloser(strings.NewReader(body)),
					ContentLength: int64(len(body)),
				}, nil
			}),
		}

		cfg := lfsTestConfig()
		cfg.Concurrency = 1
		h = newHandler(cfg, handlerOptions{Client: client})

		// 1. Read error
		reqErr := httptest.NewRequest(http.MethodPost, lfsBatchTestURL, errReader{err: errors.New("read failed")})
		reqErr.Header.Set("Content-Type", lfsBatchMediaType)
		recErr := httptest.NewRecorder()
		h.ServeHTTP(recErr, reqErr)
		assertLFSBatchJSONError(t, recErr, http.StatusBadRequest, "failed to read git lfs batch request")
		if len(h.lfsReadSlots) != 0 {
			t.Fatalf("lfsReadSlots leaked after read error: len=%d", len(h.lfsReadSlots))
		}

		// 2. MaxBytesError (chunked body exceeding 1 MiB)
		reqBig := httptest.NewRequest(http.MethodPost, lfsBatchTestURL, strings.NewReader(strings.Repeat("a", int(lfsBatchMaxRequestBytes)+1)))
		reqBig.ContentLength = -1
		reqBig.Header.Set("Content-Type", lfsBatchMediaType)
		recBig := httptest.NewRecorder()
		h.ServeHTTP(recBig, reqBig)
		assertLFSBatchJSONError(t, recBig, http.StatusRequestEntityTooLarge, "git lfs batch request body too large (limit: 1 MiB, 1048576 bytes)")
		if len(h.lfsReadSlots) != 0 {
			t.Fatalf("lfsReadSlots leaked after MaxBytesError: len=%d", len(h.lfsReadSlots))
		}

		// 3. Invalid JSON
		recBadJSON := postLFSBatch(t, h, nil, `{invalid`)
		assertLFSBatchJSONError(t, recBadJSON, http.StatusBadRequest, "invalid git lfs batch request")
		if len(h.lfsReadSlots) != 0 {
			t.Fatalf("lfsReadSlots leaked after invalid JSON: len=%d", len(h.lfsReadSlots))
		}

		// 4. Upload disabled
		recUpload := postLFSBatch(t, h, nil, `{"operation":"upload"}`)
		assertLFSBatchJSONError(t, recUpload, http.StatusForbidden, errLFSUploadDisabled.Error())
		if len(h.lfsReadSlots) != 0 {
			t.Fatalf("lfsReadSlots leaked after upload disabled: len=%d", len(h.lfsReadSlots))
		}

		// 5. Client abort
		abortCtx, cancel := context.WithCancel(context.Background())
		cancel()
		reqAbort := httptest.NewRequest(http.MethodPost, lfsBatchTestURL, errReader{err: context.Canceled}).WithContext(abortCtx)
		reqAbort.Header.Set("Content-Type", lfsBatchMediaType)
		recAbort := httptest.NewRecorder()
		h.ServeHTTP(recAbort, reqAbort)
		if len(h.lfsReadSlots) != 0 {
			t.Fatalf("lfsReadSlots leaked after client abort: len=%d", len(h.lfsReadSlots))
		}

		// 6. Panic during body read
		func() {
			defer func() { _ = recover() }()
			reqPanic := httptest.NewRequest(http.MethodPost, lfsBatchTestURL, panicReader{})
			reqPanic.Header.Set("Content-Type", lfsBatchMediaType)
			h.ServeHTTP(httptest.NewRecorder(), reqPanic)
		}()
		if len(h.lfsReadSlots) != 0 {
			t.Fatalf("lfsReadSlots leaked after panic: len=%d", len(h.lfsReadSlots))
		}

		// 7. Valid request releases lfsReadSlots before acquiring h.slots
		var recOK *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Go(func() {
			recOK = postLFSBatch(t, h, nil, `{"operation":"download"}`)
		})
		<-upstreamEntered
		if readSlotsInFlight.Load() != 0 {
			t.Fatalf("lfsReadSlots still held during upstream call: len=%d, want 0", readSlotsInFlight.Load())
		}
		if slotsInFlight.Load() != 1 {
			t.Fatalf("h.slots not held during upstream call: len=%d, want 1", slotsInFlight.Load())
		}
		close(upstreamRelease)
		wg.Wait()
		if recOK.Code != http.StatusOK {
			t.Fatalf("valid LFS batch status=%d body=%q, want 200", recOK.Code, recOK.Body.String())
		}
		if len(h.lfsReadSlots) != 0 || len(h.slots) != 0 {
			t.Fatalf("slots leaked after valid request: lfsReadSlots=%d slots=%d", len(h.lfsReadSlots), len(h.slots))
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
			name:          "mixed_case_github_cloud_host",
			requestScheme: "https",
			requestHost:   "relay.example.com",
			rawHref:       "HTTPS://GitHub-Cloud.GitHubUserContent.Com/alambic/media/1/obj?X-Amz-Signature=sig",
			want:          "https://relay.example.com/https://github-cloud.githubusercontent.com/alambic/media/1/obj?X-Amz-Signature=sig",
		},
		{
			name:          "mixed_case_media_host",
			requestScheme: "https",
			requestHost:   "relay.example.com",
			rawHref:       "HTTPS://Media.GitHubUserContent.Com/media/o/r/main/file.bin",
			want:          "https://relay.example.com/https://media.githubusercontent.com/media/o/r/main/file.bin",
		},
		{
			name:          "media_host_case_and_git_suffix_match",
			requestScheme: "https",
			requestHost:   "relay.example.com",
			rawHref:       "https://media.githubusercontent.com/media/O/R.git/main/file.bin",
			want:          "https://relay.example.com/https://media.githubusercontent.com/media/O/R.git/main/file.bin",
		},
	}

	policy := mustRepoPolicy(t, "o/r", "")
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rewriteLFSDownloadHref(tc.requestScheme, tc.requestHost, tc.rawHref, "o", "r", policy)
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
		{"media_malformed_path", "https", "relay.example.com", "https://media.githubusercontent.com/notmedia/o/r/main/file.bin"},
		{"media_mismatched_repo", "https", "relay.example.com", "https://media.githubusercontent.com/media/other/repo/main/file.bin"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			got, err := rewriteLFSDownloadHref(tc.requestScheme, tc.requestHost, tc.rawHref, "o", "r", policy)
			if !errors.Is(err, errInvalidLFSHref) {
				t.Fatalf("err=%v (got=%q), want %v", err, got, errInvalidLFSHref)
			}
		})
	}

	t.Run("invalid_media_policy_denied_without_expected_repo", func(t *testing.T) {
		got, err := rewriteLFSDownloadHref("https", "relay.example.com", "https://media.githubusercontent.com/media/blocked-org/repo/main/file.bin", "", "", policy)
		if !errors.Is(err, errInvalidLFSHref) {
			t.Fatalf("err=%v (got=%q), want %v", err, got, errInvalidLFSHref)
		}
	})
}

func TestRewriteLFSBatchResponseAllocs(t *testing.T) {
	const numObjects = 100
	body := makeLFSBatchPayload(numObjects)
	allocs := testing.AllocsPerRun(20, func() {
		out, err := rewriteLFSBatchResponse("https", "relay.example.com", "o", "r", repoPolicy{}, body)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(out) == 0 {
			t.Fatal("empty output")
		}
	})
	const maxAllocsPerObject = 10
	if allocs > float64(numObjects*maxAllocsPerObject) {
		t.Fatalf("rewriteLFSBatchResponse allocated %.1f allocs/run for %d objects (%.2f/obj), want <= %d (<= %d/obj)",
			allocs, numObjects, allocs/numObjects, numObjects*maxAllocsPerObject, maxAllocsPerObject)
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

func makeLFSBatchRequestPayload(n int) []byte {
	var b bytes.Buffer
	b.Grow(n*96 + 128)
	b.WriteString(`{"operation":"download","transfers":["basic"],"ref":{"name":"refs/heads/a&b"},"hash_algo":"sha256","objects":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"oid":"%064x","size":%d}`, i, 1024+i)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkParseLFSBatchRequest(b *testing.B) {
	for _, n := range []int{10, 100, 1000, 10000} {
		body := makeLFSBatchRequestPayload(n)
		b.Run(fmt.Sprintf("objects=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			b.ResetTimer()
			for range b.N {
				out, err := parseLFSBatchRequest(body)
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

func BenchmarkRewriteLFSBatchResponse(b *testing.B) {
	for _, n := range []int{10, 100, 1000, 5000} {
		body := makeLFSBatchPayload(n)
		b.Run(fmt.Sprintf("objects=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			b.ResetTimer()
			for range b.N {
				out, err := rewriteLFSBatchResponse("https", "relay.example.com", "o", "r", repoPolicy{}, body)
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
