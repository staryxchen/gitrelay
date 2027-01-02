package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestParseTargetBoundaries(t *testing.T) {
	tests := []struct {
		method, path string
		ok           bool
		action       gitAction
		owner, repo  string
		wantURL      string
		allowPush    bool
		allowRelease bool
	}{
		{
			"GET", "/https://github.com/o/r.git/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/https://github.com/o/r/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/https:/github.com/o/my.repo/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "my.repo",
			"https://github.com/o/my.repo.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/https://github.com/o/my%2Erepo.git/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "my.repo",
			"https://github.com/o/my.repo.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"POST", "/https://github.com/o/r.git/git-upload-pack",
			true, actionUploadPack, "o", "r",
			"https://github.com/o/r.git/git-upload-pack", false, false,
		},
		{
			"POST", "/https://github.com/o/r/git-upload-pack",
			true, actionUploadPack, "o", "r",
			"https://github.com/o/r.git/git-upload-pack", false, false,
		},
		{"GET", "/https://github.com/o/.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/%2e.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/%2e%2e.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r.git.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https:///github.com/o/r/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https:/evil.test/o/r/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r/releases/download/v1/a.zip", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r/releases/latest/download/a.zip", false, 0, "", "", "", false, false},
		{"HEAD", "/https://github.com/o/r/archive/refs/heads/main.tar.gz", false, 0, "", "", "", false, false},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/a.txt", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r.git/info/refs?service=git-receive-pack", false, 0, "", "", "", false, false},
		{"POST", "/https://github.com/o/r.git/git-receive-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r", false, 0, "", "", "", false, false},
		{"GET", "/https://api.github.com/repos/o/r", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com.evil.test/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com:443/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://u:p@github.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/http://github.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://127.0.0.1/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r.git/info/%2e%2e/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://github.com/o/r%5c.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/https://codeload.github.com/o/r/zip/main", false, 0, "", "", "", false, false},
		{"POST", "/https://github.com/o/r.git/git-upload-pack?extra=1", false, 0, "", "", "", false, false},
		{"HEAD", "/https://github.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"DELETE", "/https://github.com/o/r.git/git-upload-pack", false, 0, "", "", "", false, false},
		{
			"GET", "/https://github.com/o/r.git/info/refs?service=git-receive-pack",
			true, actionReceivePackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-receive-pack", true, false,
		},
		{
			"POST", "/https://github.com/o/r.git/git-receive-pack",
			true, actionReceivePack, "o", "r",
			"https://github.com/o/r.git/git-receive-pack", true, false,
		},
		{
			"GET", "/https:/github.com/o/my.repo/info/refs?service=git-receive-pack",
			true, actionReceivePackRefs, "o", "my.repo",
			"https://github.com/o/my.repo.git/info/refs?service=git-receive-pack", true, false,
		},
		{"POST", "/https://github.com/o/r.git/info/refs?service=git-receive-pack", false, 0, "", "", "", true, false},
		{"GET", "/https://github.com/o/r.git/git-receive-pack", false, 0, "", "", "", true, false},
		{"HEAD", "/https://github.com/o/r.git/info/refs?service=git-receive-pack", false, 0, "", "", "", true, false},
		{"POST", "/https://github.com/o/r.git/git-receive-pack?extra=1", false, 0, "", "", "", true, false},
		{"GET", "/https://github.com/o/r.git/info/refs?service=git-receive-pack&extra=1", false, 0, "", "", "", true, false},
		{"GET", "/https://github.com/o/r.git/info/refs/?service=git-upload-pack", false, 0, "", "", "", false, false},
		{
			"GET", "/https://github.com/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz",
			true, actionReleaseDownload, "boostorg", "boost",
			"https://github.com/boostorg/boost/releases/download/boost-1.92.0/boost-1.92.0-b2-nodocs.tar.xz", false, true,
		},
		{
			"HEAD", "/https:/github.com/o/r/releases/download/v1.0+build.1/tool_linux_amd64.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1.0+build.1/tool_linux_amd64.tar.gz", false, true,
		},
		{
			"GET", "/https://github.com/o/r/releases/download/v1%2Bbuild/app%401.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1+build/app@1.tar.gz", false, true,
		},
		{
			"GET", "/https://github.com/o/r/releases/latest/download/app%2B1.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/latest/download/app+1.tar.gz", false, true,
		},
		{
			"GET", "/https://github.com/o/r/releases/download/v1.0-%E4%B8%AD%E6%96%87/my%20app%20(1).tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1.0-%E4%B8%AD%E6%96%87/my%20app%20%281%29.tar.gz", false, true,
		},
		{
			"GET", "/https://github.com/o/r/releases/download/v1%23build/app%3F1.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1%23build/app%3F1.tar.gz", false, true,
		},
		{
			"GET", "/https://github.com/o/r/releases/latest/download/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/latest/download/app.tar.gz", false, true,
		},
		{
			"HEAD", "/https://github.com/o/r/releases/latest/download/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/latest/download/app.tar.gz", false, true,
		},
		{"POST", "/https://github.com/o/r/releases/download/v1/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1/a.zip?token=secret", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/latest/download/a.zip?foo=1", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r.git/releases/download/v1/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/../a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1/..", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1/.", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1%2f../a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1%5c/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/%252e%252e/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/%ff/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1%7f/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/latest/download/%2e%2e", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/tag/v1", false, 0, "", "", "", false, true},
		{
			"GET", "/https://github.com/o/r/releases/download/v1/sub/a.zip",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1/sub/a.zip", false, true,
		},
		{
			"GET", "/https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt",
			true, actionReleaseDownload, "kubernetes-sigs", "kustomize",
			"https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt", false, true,
		},
		{
			"HEAD", "/https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2Fv5.8.3/checksums.txt",
			true, actionReleaseDownload, "kubernetes-sigs", "kustomize",
			"https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt", false, true,
		},
		{
			"GET", "/github.com/o/r/releases/download/pkg%2fsub/v1.0.0/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/pkg/sub/v1.0.0/app.tar.gz", false, true,
		},
		{"GET", "/https://github.com/o/r/releases/download/v1%2f%2e%2e/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/..%2Fv1/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1/../a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1/./a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1%252fv2/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/%2Fv1/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1%2F/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1%2F%2Fv2/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/v1/sub%2Fa.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/latest/download/sub/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/latest/download/a%2Fb.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download" + strings.Repeat("/t", maxReleasePathSegments-5) + "/a.zip", true, actionReleaseDownload, "o", "r", "https://github.com/o/r/releases/download" + strings.Repeat("/t", maxReleasePathSegments-5) + "/a.zip", false, true},
		{"GET", "/https://github.com/o/r/releases/download/" + strings.TrimPrefix(strings.Repeat("%2Ft", maxReleasePathSegments-5), "%2F") + "/a.zip", true, actionReleaseDownload, "o", "r", "https://github.com/o/r/releases/download" + strings.Repeat("/t", maxReleasePathSegments-5) + "/a.zip", false, true},
		{"GET", "/https://github.com/o/r/releases/download" + strings.Repeat("/t", maxReleasePathSegments-4) + "/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/" + strings.TrimPrefix(strings.Repeat("%2Ft", maxReleasePathSegments-4), "%2F") + "/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/" + strings.TrimPrefix(strings.Repeat("%2Ft", maxReleasePathSegments-3), "%2F") + "/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/releases/download/" + strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 150) + "/a.zip", false, 0, "", "", "", false, true},
		{"GET", "/https://github.com/o/r/archive/refs/tags/v1.tar.gz", false, 0, "", "", "", false, true},
		{"HEAD", "/https://github.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, true},
		{
			"GET", "/https://GitHub.com/o/r.git/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/HTTPS://GITHUB.COM/o/r/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/Https:/GitHub.com/o/my.repo/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "my.repo",
			"https://github.com/o/my.repo.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"POST", "/HTTPS://GitHub.com/o/r.git/git-upload-pack",
			true, actionUploadPack, "o", "r",
			"https://github.com/o/r.git/git-upload-pack", false, false,
		},
		{
			"POST", "/HTTPS:/GITHUB.COM/o/r.git/git-receive-pack",
			true, actionReceivePack, "o", "r",
			"https://github.com/o/r.git/git-receive-pack", true, false,
		},
		{
			"GET", "/HTTPS://GitHub.com/o/r/releases/download/v1.0.0/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1.0.0/app.tar.gz", false, true,
		},
		{
			"HEAD", "/Https:/GITHUB.COM/o/r/releases/latest/download/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/latest/download/app.tar.gz", false, true,
		},
		{"GET", "/HTTPS:///GitHub.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/HTTPS://GitHub.com:443/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/HTTPS://GitHub.com:8443/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/HTTPS://GitHub.com.evil.test/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/HTTP://GitHub.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/HTTPS://u:p@GitHub.com/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/HTTPS://GitHub.com/o/r/RELEASES/download/v1/a.zip", false, 0, "", "", "", false, true},
		{
			"GET", "/github.com/o/r.git/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/github.com/o/r/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"POST", "/github.com/o/r.git/git-upload-pack",
			true, actionUploadPack, "o", "r",
			"https://github.com/o/r.git/git-upload-pack", false, false,
		},
		{
			"GET", "/github.com/o/r.git/info/refs?service=git-receive-pack",
			true, actionReceivePackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-receive-pack", true, false,
		},
		{
			"POST", "/github.com/o/r.git/git-receive-pack",
			true, actionReceivePack, "o", "r",
			"https://github.com/o/r.git/git-receive-pack", true, false,
		},
		{"GET", "/github.com/o/r.git/info/refs?service=git-receive-pack", false, 0, "", "", "", false, false},
		{
			"GET", "/github.com/o/r/releases/download/v1.0.0/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1.0.0/app.tar.gz", false, true,
		},
		{
			"HEAD", "/github.com/o/r/releases/latest/download/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/latest/download/app.tar.gz", false, true,
		},
		{"GET", "/github.com/o/r/releases/download/v1.0.0/app.tar.gz", false, 0, "", "", "", false, false},
		{"GET", "/github.com", false, 0, "", "", "", false, false},
		{"GET", "/GitHub.com", false, 0, "", "", "", false, false},
		{"GET", "/github.com.evil.test/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/GitHub.com.evil.test/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/github.com:443/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{"GET", "/github.com@evil.test/o/r.git/info/refs?service=git-upload-pack", false, 0, "", "", "", false, false},
		{
			"GET", "/GitHub.com/o/r.git/info/refs?service=git-upload-pack",
			true, actionUploadPackRefs, "o", "r",
			"https://github.com/o/r.git/info/refs?service=git-upload-pack", false, false,
		},
		{
			"GET", "/GITHUB.COM/o/r/releases/download/v1.0.0/app.tar.gz",
			true, actionReleaseDownload, "o", "r",
			"https://github.com/o/r/releases/download/v1.0.0/app.tar.gz", false, true,
		},
		{"GET", "/GitHub.com/o/r/RELEASES/download/v1/a.zip", false, 0, "", "", "", false, true},
	}
	for _, tt := range tests {
		name := tt.method + " " + tt.path
		if tt.allowPush {
			name = "push " + name
		}
		if tt.allowRelease {
			name = "release " + name
		}
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, tt.allowPush, tt.allowRelease, false, false, false, false)
			if (err == nil) != tt.ok {
				t.Fatalf("push=%v release=%v target=%+v err=%v", tt.allowPush, tt.allowRelease, got, err)
			}
			if tt.path == "/https://github.com/o/r.git/info/refs/?service=git-upload-pack" && (err == nil || err.Error() != "empty upstream path component") {
				t.Fatalf("err=%v", err)
			}
			if tt.ok && (got.Action != tt.action || got.Owner != tt.owner || got.Repo != tt.repo || got.UpstreamURL.String() != tt.wantURL) {
				t.Fatalf("got=%+v url=%q, want owner=%q repo=%q action=%d url=%q",
					got, got.UpstreamURL.String(), tt.owner, tt.repo, tt.action, tt.wantURL)
			}
		})
	}
	_, err := parseTarget(http.MethodGet, "/https://github.com/o/r.git/info/refs\n", "service=git-upload-pack", false, false, false, false, false, false)
	if err == nil || err.Error() != "invalid upstream URL: expected an https://github.com URL" {
		t.Fatalf("newline path err=%v", err)
	}
	_, err = parseTarget(http.MethodGet, "//github.com/o/r.git/info/refs", "service=git-upload-pack", false, false, false, false, false, false)
	if err == nil || err.Error() != "invalid upstream URL scheme: prefix requests with /https://github.com/<owner>/<repo>/...; only https://github.com URLs are supported" {
		t.Fatalf("double-slash path err=%v", err)
	}
	if _, ok := decodePathSegment("%zz"); ok {
		t.Fatal("invalid percent escape accepted")
	}
	direct, err := parseUpstreamURL(http.MethodGet, &url.URL{
		Scheme:   "HTTPS",
		Host:     "GitHub.com",
		Path:     "/o/r.git/info/refs",
		RawQuery: "service=git-upload-pack",
	}, false, false, false, false, false, false)
	if err != nil || direct.UpstreamURL.Scheme != "https" || direct.UpstreamURL.Host != allowedUpstreamHost {
		t.Fatalf("direct parseUpstreamURL got=%+v err=%v", direct, err)
	}
}

func TestParseTargetErrorMessages(t *testing.T) {
	tests := []struct {
		name                 string
		method               string
		path                 string
		allowPush            bool
		allowRelease         bool
		allowArchive         bool
		allowRaw             bool
		allowLFS             bool
		allowReleaseMetadata bool
		wantAllow            string
		wantErr              string
		forbid               []string
	}{
		{
			name:    "bare_repo_url",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/linux",
			wantErr: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)",
			forbid:  []string{"invalid owner or repository", "download", "LFS", "torvalds", "linux"},
		},
		{
			name:    "bare_repo_url_with_dotgit",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/linux.git",
			wantErr: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)",
			forbid:  []string{"invalid owner or repository", "download", "LFS", "torvalds", "linux"},
		},
		{
			name:         "bare_repo_url_download_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/torvalds/linux",
			allowRelease: true,
			wantErr:      "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or enabled download endpoint after <owner>/<repo>",
			forbid:       []string{"LFS", "torvalds", "linux"},
		},
		{
			name:     "bare_repo_url_lfs_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/torvalds/linux",
			allowLFS: true,
			wantErr:  "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or Git LFS endpoint after <owner>/<repo>",
			forbid:   []string{"download", "torvalds", "linux"},
		},
		{
			name:     "bare_repo_url_download_and_lfs_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/torvalds/linux",
			allowRaw: true,
			allowLFS: true,
			wantErr:  "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP, enabled download, or Git LFS endpoint after <owner>/<repo>",
			forbid:   []string{"torvalds", "linux"},
		},
		{
			name:    "bare_repo_url_trailing_slash",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/linux/",
			wantErr: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)",
			forbid:  []string{"empty upstream path component", "download", "LFS", "torvalds", "linux"},
		},
		{
			name:    "bare_repo_url_with_dotgit_trailing_slash",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/linux.git/",
			wantErr: "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)",
			forbid:  []string{"empty upstream path component", "download", "LFS", "torvalds", "linux"},
		},
		{
			name:         "bare_repo_url_trailing_slash_download_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/torvalds/linux/",
			allowRelease: true,
			wantErr:      "missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or enabled download endpoint after <owner>/<repo>",
			forbid:       []string{"empty upstream path component", "LFS", "torvalds", "linux"},
		},
		{
			name:    "bare_repo_url_double_trailing_slash",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/linux//",
			wantErr: "empty upstream path component",
			forbid:  []string{"torvalds", "linux"},
		},
		{
			name:    "invalid_owner_bare_repo_trailing_slash",
			method:  http.MethodGet,
			path:    "/https://github.com/-bad/linux/",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "invalid_repo_dotdot_bare_trailing_slash",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/../",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "owner_only_url",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "invalid_owner_bare_repo",
			method:  http.MethodGet,
			path:    "/https://github.com/-bad/linux",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "invalid_repo_dotdot_bare",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/..",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "invalid_repo_dotgit_only",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/.git",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "invalid_repo_double_dotgit",
			method:  http.MethodGet,
			path:    "/https://github.com/torvalds/linux.git.git",
			wantErr: "invalid owner or repository",
		},
		{
			name:    "non_https_scheme",
			method:  http.MethodGet,
			path:    "/http://github.com/torvalds/linux.git/info/refs?service=git-upload-pack",
			wantErr: "invalid upstream URL scheme: prefix requests with /https://github.com/<owner>/<repo>/...; only https://github.com URLs are supported",
			forbid:  []string{"torvalds", "linux"},
		},
		{
			name:                 "non_https_scheme_all_hosts_enabled",
			method:               http.MethodGet,
			path:                 "/http://raw.githubusercontent.com/secret-org/secret-repo/main/a.txt",
			allowRaw:             true,
			allowLFS:             true,
			allowReleaseMetadata: true,
			wantErr:              "invalid upstream URL scheme: prefix requests with /https://github.com/<owner>/<repo>/...; only https://github.com, https://raw.githubusercontent.com, https://api.github.com, and allowed Git LFS storage hosts are supported",
			forbid:               []string{"secret-org", "secret-repo"},
		},
		{
			name:    "missing_host_prefix",
			method:  http.MethodGet,
			path:    "/secret-org/secret-repo.git/info/refs?service=git-upload-pack",
			wantErr: "invalid upstream URL scheme: prefix requests with /https://github.com/<owner>/<repo>/...; only https://github.com URLs are supported",
			forbid:  []string{"secret-org", "secret-repo"},
		},
		{
			name:    "userinfo_rejected_without_echo",
			method:  http.MethodGet,
			path:    "/https://alice:secretpat@github.com/o/r.git/info/refs?service=git-upload-pack",
			wantErr: "upstream URL must not include userinfo; only https://github.com URLs are supported",
			forbid:  []string{"alice", "secretpat"},
		},
		{
			name:                 "userinfo_rejected_with_raw_and_api_enabled",
			method:               http.MethodGet,
			path:                 "/https://alice:secretpat@api.github.com/repos/o/r/releases",
			allowRaw:             true,
			allowReleaseMetadata: true,
			wantErr:              "upstream URL must not include userinfo; only https://github.com, https://raw.githubusercontent.com, and https://api.github.com URLs are supported",
			forbid:               []string{"alice", "secretpat"},
		},
		{
			name:    "backslash_in_path",
			method:  http.MethodGet,
			path:    "/https://github.com/o/r%5c.git/info/refs?service=git-upload-pack",
			wantErr: "upstream URL path contains disallowed characters; only https://github.com URLs are supported",
		},
		{
			name:     "backslash_in_path_with_raw_and_lfs_enabled",
			method:   http.MethodGet,
			path:     "/https://raw.githubusercontent.com/secret-org/r/main/bad%5cfile.txt",
			allowRaw: true,
			allowLFS: true,
			wantErr:  "upstream URL path contains disallowed characters; only https://github.com, https://raw.githubusercontent.com, and allowed Git LFS storage hosts are supported",
			forbid:   []string{"secret-org", "bad"},
		},
		{
			name:    "disallowed_host_lfs_off",
			method:  http.MethodGet,
			path:    "/https://evil.example/o/r/main/a.txt",
			wantErr: "disallowed upstream host: only https://github.com URLs are supported",
			forbid:  []string{"evil.example"},
		},
		{
			name:     "disallowed_host_raw_only",
			method:   http.MethodGet,
			path:     "/https://evil.example/o/r/main/a.txt",
			allowRaw: true,
			wantErr:  "disallowed upstream host: only https://github.com and https://raw.githubusercontent.com URLs are supported",
			forbid:   []string{"evil.example"},
		},
		{
			name:                 "disallowed_host_api_only",
			method:               http.MethodGet,
			path:                 "/https://evil.example/repos/o/r/releases",
			allowReleaseMetadata: true,
			wantErr:              "disallowed upstream host: only https://github.com and https://api.github.com URLs are supported",
			forbid:               []string{"evil.example"},
		},
		{
			name:                 "disallowed_host_raw_and_api",
			method:               http.MethodGet,
			path:                 "/https://evil.example/o/r/main/a.txt",
			allowRaw:             true,
			allowReleaseMetadata: true,
			wantErr:              "disallowed upstream host: only https://github.com, https://raw.githubusercontent.com, and https://api.github.com URLs are supported",
			forbid:               []string{"evil.example"},
		},
		{
			name:     "disallowed_host_lfs_on",
			method:   http.MethodGet,
			path:     "/https://evil.example/bucket/item",
			allowLFS: true,
			wantErr:  "disallowed upstream host: only https://github.com and allowed Git LFS storage hosts are supported",
			forbid:   []string{"evil.example"},
		},
		{
			name:     "disallowed_host_raw_and_lfs",
			method:   http.MethodGet,
			path:     "/https://evil.example/bucket/item",
			allowRaw: true,
			allowLFS: true,
			wantErr:  "disallowed upstream host: only https://github.com, https://raw.githubusercontent.com, and allowed Git LFS storage hosts are supported",
			forbid:   []string{"evil.example"},
		},
		{
			name:                 "disallowed_host_api_and_lfs",
			method:               http.MethodGet,
			path:                 "/https://evil.example/bucket/item",
			allowLFS:             true,
			allowReleaseMetadata: true,
			wantErr:              "disallowed upstream host: only https://github.com, https://api.github.com, and allowed Git LFS storage hosts are supported",
			forbid:               []string{"evil.example"},
		},
		{
			name:                 "disallowed_host_all_enabled",
			method:               http.MethodGet,
			path:                 "/https://evil.example/bucket/item",
			allowRaw:             true,
			allowLFS:             true,
			allowReleaseMetadata: true,
			wantErr:              "disallowed upstream host: only https://github.com, https://raw.githubusercontent.com, https://api.github.com, and allowed Git LFS storage hosts are supported",
			forbid:               []string{"evil.example"},
		},
		{
			name:      "lfs_storage_wrong_method",
			method:    http.MethodPost,
			path:      "/https://objects.githubusercontent.com/bucket/item?sig=secret",
			allowLFS:  true,
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for Git LFS object download; allowed: GET",
			forbid:    []string{"objects.githubusercontent.com", "secret"},
		},
		{
			name:                 "api_metadata_wrong_method_enabled",
			method:               http.MethodPost,
			path:                 "/https://api.github.com/repos/secret-org/secret-repo/releases/latest",
			allowReleaseMetadata: true,
			wantAllow:            "GET, HEAD",
			wantErr:              "unsupported HTTP method for GitHub API metadata; allowed: GET, HEAD",
			forbid:               []string{"secret-org", "secret-repo"},
		},
		{
			name:      "api_metadata_wrong_method_disabled",
			method:    http.MethodPost,
			path:      "/https://api.github.com/repos/secret-org/secret-repo/releases/latest",
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for GitHub API metadata; allowed: GET",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:      "raw_host_wrong_method_enabled",
			method:    http.MethodPost,
			path:      "/https://raw.githubusercontent.com/secret-org/secret-repo/main/secret.txt",
			allowRaw:  true,
			wantAllow: "GET, HEAD",
			wantErr:   "unsupported HTTP method for raw file download; allowed: GET, HEAD",
			forbid:    []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:      "raw_host_wrong_method_disabled",
			method:    http.MethodPost,
			path:      "/https://raw.githubusercontent.com/secret-org/secret-repo/main/secret.txt",
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for raw file download; allowed: GET",
			forbid:    []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:     "lfs_storage_unsafe_path",
			method:   http.MethodGet,
			path:     "/https://objects.githubusercontent.com/a/../b?sig=secret",
			allowLFS: true,
			wantErr:  "invalid Git LFS object download path",
			forbid:   []string{"objects.githubusercontent.com", "secret"},
		},
		{
			name:         "release_wrong_method_enabled",
			method:       http.MethodPost,
			path:         "/https://github.com/secret-org/secret-repo/releases/download/v1/a.zip",
			allowRelease: true,
			wantAllow:    "GET, HEAD",
			wantErr:      "unsupported HTTP method for release download; allowed: GET, HEAD",
			forbid:       []string{"secret-org", "secret-repo", "a.zip"},
		},
		{
			name:      "release_wrong_method_disabled",
			method:    http.MethodPost,
			path:      "/https://github.com/secret-org/secret-repo/releases/download/v1/a.zip",
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for release download; allowed: GET",
			forbid:    []string{"secret-org", "secret-repo", "a.zip"},
		},
		{
			name:         "release_query_params_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/o/r/releases/download/v1/a.zip?token=supersecret",
			allowRelease: true,
			wantErr:      "query parameters are not supported for release download",
			forbid:       []string{"token", "supersecret", "a.zip"},
		},
		{
			name:    "release_query_params_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/o/r/releases/latest/download/a.zip?token=supersecret",
			wantErr: "query parameters are not supported for release download",
			forbid:  []string{"token", "supersecret", "a.zip"},
		},
		{
			name:         "release_dotgit_suffix_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/secret-org/secret-repo.git/releases/download/v1/a.zip",
			allowRelease: true,
			wantErr:      "repository .git suffix is not supported for release download",
			forbid:       []string{"secret-org", "secret-repo", "a.zip"},
		},
		{
			name:    "release_dotgit_suffix_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo.git/releases/download/v1/a.zip",
			wantErr: "repository .git suffix is not supported for release download",
			forbid:  []string{"secret-org", "secret-repo", "a.zip"},
		},
		{
			name:         "release_invalid_path_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/secret-org/secret-repo/releases/tag/v1.0.0",
			allowRelease: true,
			wantErr:      "invalid release download path: expected /<owner>/<repo>/releases/download/<tag>/<asset> or /<owner>/<repo>/releases/latest/download/<asset>",
			forbid:       []string{"secret-org", "secret-repo", "v1.0.0"},
		},
		{
			name:    "release_invalid_path_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo/releases/download/../a.zip",
			wantErr: "invalid release download path: release downloads are disabled on this relay",
			forbid:  []string{"expected", "secret-org", "secret-repo", "a.zip"},
		},
		{
			name:         "archive_wrong_method_enabled",
			method:       http.MethodPost,
			path:         "/https://github.com/secret-org/secret-repo/archive/refs/heads/main.tar.gz",
			allowArchive: true,
			wantAllow:    "GET, HEAD",
			wantErr:      "unsupported HTTP method for archive download; allowed: GET, HEAD",
			forbid:       []string{"secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:      "archive_wrong_method_disabled",
			method:    http.MethodPost,
			path:      "/https://github.com/secret-org/secret-repo/archive/refs/heads/main.tar.gz",
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for archive download; allowed: GET",
			forbid:    []string{"secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:         "archive_query_params_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/o/r/archive/refs/heads/main.tar.gz?token=supersecret",
			allowArchive: true,
			wantErr:      "query parameters are not supported for archive download",
			forbid:       []string{"token", "supersecret", "main.tar.gz"},
		},
		{
			name:    "archive_query_params_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/o/r/archive/refs/heads/main.zip?token=supersecret",
			wantErr: "query parameters are not supported for archive download",
			forbid:  []string{"token", "supersecret", "main.zip"},
		},
		{
			name:         "archive_dotgit_suffix_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/secret-org/secret-repo.git/archive/refs/heads/main.tar.gz",
			allowArchive: true,
			wantErr:      "repository .git suffix is not supported for archive download",
			forbid:       []string{"secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:    "archive_dotgit_suffix_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo.git/archive/refs/heads/main.tar.gz",
			wantErr: "repository .git suffix is not supported for archive download",
			forbid:  []string{"secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:         "archive_invalid_path_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/secret-org/secret-repo/archive/refs/heads/main.tgz",
			allowArchive: true,
			wantErr:      "invalid archive download path: expected /<owner>/<repo>/archive/<ref>.tar.gz or .zip",
			forbid:       []string{"secret-org", "secret-repo", "main.tgz"},
		},
		{
			name:    "archive_invalid_path_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo/archive/refs/../main.tar.gz",
			wantErr: "invalid archive download path: archive downloads are disabled on this relay",
			forbid:  []string{"expected", "secret-org", "secret-repo", "main.tar.gz"},
		},
		{
			name:      "github_raw_wrong_method_enabled",
			method:    http.MethodPost,
			path:      "/https://github.com/secret-org/secret-repo/raw/main/secret.txt",
			allowRaw:  true,
			wantAllow: "GET, HEAD",
			wantErr:   "unsupported HTTP method for raw file download; allowed: GET, HEAD",
			forbid:    []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:      "github_raw_wrong_method_disabled",
			method:    http.MethodPost,
			path:      "/https://github.com/secret-org/secret-repo/raw/main/secret.txt",
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for raw file download; allowed: GET",
			forbid:    []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:     "github_raw_query_params_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/o/r/raw/main/secret.txt?token=supersecret",
			allowRaw: true,
			wantErr:  "query parameters are not supported for raw file download",
			forbid:   []string{"token", "supersecret", "secret.txt"},
		},
		{
			name:    "github_raw_query_params_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/o/r/raw/main/secret.txt?token=supersecret",
			wantErr: "query parameters are not supported for raw file download",
			forbid:  []string{"token", "supersecret", "secret.txt"},
		},
		{
			name:     "github_raw_dotgit_suffix_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/secret-org/secret-repo.git/raw/main/secret.txt",
			allowRaw: true,
			wantErr:  "repository .git suffix is not supported for raw file download",
			forbid:   []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:    "github_raw_dotgit_suffix_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo.git/raw/main/secret.txt",
			wantErr: "repository .git suffix is not supported for raw file download",
			forbid:  []string{"secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:     "github_raw_invalid_path_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/secret-org/secret-repo/raw/main",
			allowRaw: true,
			wantErr:  "invalid raw file download path: expected /<owner>/<repo>/raw/<ref>/<path>",
			forbid:   []string{"secret-org", "secret-repo", "main"},
		},
		{
			name:    "github_raw_invalid_path_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo/raw/main/../secret.txt",
			wantErr: "invalid raw file download path: raw downloads are disabled on this relay",
			forbid:  []string{"expected", "secret-org", "secret-repo", "secret.txt"},
		},
		{
			name:     "github_blob_invalid_path_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/secret-org/secret-repo/blob/main",
			allowRaw: true,
			wantErr:  "invalid raw file download path: expected /<owner>/<repo>/blob/<ref>/<path>",
			forbid:   []string{"secret-org", "secret-repo", "main"},
		},
		{
			name:    "github_blob_invalid_path_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo/blob/main",
			wantErr: "invalid raw file download path: raw downloads are disabled on this relay",
			forbid:  []string{"expected", "secret-org", "secret-repo", "main"},
		},
		{
			name:     "raw_host_invalid_path_enabled",
			method:   http.MethodGet,
			path:     "/https://raw.githubusercontent.com/secret-org/secret-repo/main",
			allowRaw: true,
			wantErr:  "invalid raw file download path: expected /<owner>/<repo>/<ref>/<path>",
			forbid:   []string{"secret-org", "secret-repo", "main"},
		},
		{
			name:    "raw_host_invalid_path_disabled",
			method:  http.MethodGet,
			path:    "/https://raw.githubusercontent.com/secret-org/secret-repo/main",
			wantErr: "invalid raw file download path: raw downloads are disabled on this relay",
			forbid:  []string{"expected", "secret-org", "secret-repo", "main"},
		},
		{
			name:                 "api_metadata_unsupported_prefix",
			method:               http.MethodGet,
			path:                 "/https://api.github.com/users/secret-org",
			allowReleaseMetadata: true,
			wantErr:              "unsupported GitHub API path: expected /repos/<owner>/<repo>/releases, /releases/latest, /releases/tags/<tag>, /releases/<id>, or /tags",
			forbid:               []string{"secret-org", "users"},
		},
		{
			name:    "api_metadata_unsupported_prefix_disabled",
			method:  http.MethodGet,
			path:    "/https://api.github.com/users/secret-org",
			wantErr: "unsupported GitHub API path: release metadata proxy is disabled on this relay",
			forbid:  []string{"expected", "secret-org", "users"},
		},
		{
			name:                 "api_metadata_unsupported_endpoint",
			method:               http.MethodGet,
			path:                 "/https://api.github.com/repos/secret-org/secret-repo/issues",
			allowReleaseMetadata: true,
			wantErr:              "unsupported GitHub API path: expected /repos/<owner>/<repo>/releases, /releases/latest, /releases/tags/<tag>, /releases/<id>, or /tags",
			forbid:               []string{"secret-org", "secret-repo", "issues"},
		},
		{
			name:    "api_metadata_unsupported_endpoint_disabled",
			method:  http.MethodGet,
			path:    "/https://api.github.com/repos/secret-org/secret-repo/issues",
			wantErr: "unsupported GitHub API path: release metadata proxy is disabled on this relay",
			forbid:  []string{"expected", "secret-org", "secret-repo", "issues"},
		},
		{
			name:      "info_refs_wrong_method",
			method:    http.MethodPost,
			path:      "/https://github.com/secret-org/secret-repo.git/info/refs?service=git-upload-pack",
			wantAllow: "GET",
			wantErr:   "unsupported HTTP method for Git Smart HTTP info/refs; allowed: GET",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:    "info_refs_missing_service_push_disabled",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo.git/info/refs",
			wantErr: "missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack",
			forbid:  []string{"git-receive-pack", "secret-org", "secret-repo"},
		},
		{
			name:      "info_refs_missing_service_push_enabled",
			method:    http.MethodGet,
			path:      "/https://github.com/secret-org/secret-repo.git/info/refs",
			allowPush: true,
			wantErr:   "missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack or ?service=git-receive-pack",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:    "info_refs_invalid_service_no_echo",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo.git/info/refs?service=secret-svc",
			wantErr: "missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack",
			forbid:  []string{"secret-svc", "secret-org", "secret-repo"},
		},
		{
			name:      "upload_pack_wrong_method",
			method:    http.MethodGet,
			path:      "/https://github.com/secret-org/secret-repo.git/git-upload-pack",
			wantAllow: "POST",
			wantErr:   "unsupported HTTP method for git-upload-pack; allowed: POST",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:    "upload_pack_query_rejected",
			method:  http.MethodPost,
			path:    "/https://github.com/secret-org/secret-repo.git/git-upload-pack?token=supersecret",
			wantErr: "query parameters are not supported for git-upload-pack",
			forbid:  []string{"token", "supersecret", "secret-org", "secret-repo"},
		},
		{
			name:      "receive_pack_wrong_method_disabled",
			method:    http.MethodGet,
			path:      "/https://github.com/secret-org/secret-repo.git/git-receive-pack",
			wantAllow: "POST",
			wantErr:   "unsupported HTTP method for git-receive-pack; allowed: POST",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:      "receive_pack_wrong_method_enabled",
			method:    http.MethodGet,
			path:      "/https://github.com/secret-org/secret-repo.git/git-receive-pack",
			allowPush: true,
			wantAllow: "POST",
			wantErr:   "unsupported HTTP method for git-receive-pack; allowed: POST",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:      "lfs_batch_wrong_method_disabled",
			method:    http.MethodGet,
			path:      "/https://github.com/secret-org/secret-repo.git/info/lfs/objects/batch",
			wantAllow: "POST",
			wantErr:   "unsupported HTTP method for Git LFS batch API; allowed: POST",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:      "lfs_batch_wrong_method_enabled",
			method:    http.MethodGet,
			path:      "/https://github.com/secret-org/secret-repo.git/info/lfs/objects/batch",
			allowLFS:  true,
			wantAllow: "POST",
			wantErr:   "unsupported HTTP method for Git LFS batch API; allowed: POST",
			forbid:    []string{"secret-org", "secret-repo"},
		},
		{
			name:    "unsupported_github_path_default",
			method:  http.MethodGet,
			path:    "/https://github.com/secret-org/secret-repo/tree/main/docs",
			wantErr: "unsupported GitHub path: only Git Smart HTTP endpoints are supported",
			forbid:  []string{"HTTP method", "download", "LFS", "secret-org", "secret-repo", "docs"},
		},
		{
			name:         "unsupported_github_path_download_enabled",
			method:       http.MethodGet,
			path:         "/https://github.com/secret-org/secret-repo/tree/main/docs",
			allowRelease: true,
			wantErr:      "unsupported GitHub path: only Git Smart HTTP and enabled download endpoints are supported",
			forbid:       []string{"HTTP method", "LFS", "secret-org", "secret-repo", "docs"},
		},
		{
			name:     "unsupported_github_path_lfs_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/secret-org/secret-repo/tree/main/docs",
			allowLFS: true,
			wantErr:  "unsupported GitHub path: only Git Smart HTTP and Git LFS endpoints are supported",
			forbid:   []string{"HTTP method", "download", "secret-org", "secret-repo", "docs"},
		},
		{
			name:     "unsupported_github_path_download_and_lfs_enabled",
			method:   http.MethodGet,
			path:     "/https://github.com/secret-org/secret-repo/tree/main/docs",
			allowRaw: true,
			allowLFS: true,
			wantErr:  "unsupported GitHub path: only Git Smart HTTP, enabled download, and Git LFS endpoints are supported",
			forbid:   []string{"HTTP method", "secret-org", "secret-repo", "docs"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			_, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, tt.allowPush, tt.allowRelease, tt.allowArchive, tt.allowRaw, tt.allowLFS, tt.allowReleaseMetadata)
			if err == nil {
				t.Fatalf("expected error %q, got nil", tt.wantErr)
			}
			if errors.Is(err, errFeatureDisabled) {
				t.Fatalf("expected error %q, got errFeatureDisabled: %v", tt.wantErr, err)
			}
			var methodErr methodNotAllowedError
			gotMethodErr := errors.As(err, &methodErr)
			if tt.wantAllow != "" {
				if !gotMethodErr {
					t.Fatalf("expected methodNotAllowedError with Allow=%q, got %T: %v", tt.wantAllow, err, err)
				}
				if methodErr.allow != tt.wantAllow {
					t.Fatalf("allow=%q, want %q", methodErr.allow, tt.wantAllow)
				}
			} else if gotMethodErr {
				t.Fatalf("expected 400 error %q, got methodNotAllowedError(%q): %v", tt.wantErr, methodErr.allow, err)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("err=%q, want %q", err.Error(), tt.wantErr)
			}
			for _, forbidden := range tt.forbid {
				if strings.Contains(err.Error(), forbidden) {
					t.Fatalf("err=%q unexpectedly contains %q", err.Error(), forbidden)
				}
			}
		})
	}

	t.Run("invalid_url_parse_capability_aware", func(t *testing.T) {
		for _, tc := range []struct {
			name                 string
			allowRaw             bool
			allowLFS             bool
			allowReleaseMetadata bool
			want                 string
		}{
			{
				name: "default_off",
				want: "invalid upstream URL: expected an https://github.com URL",
			},
			{
				name:     "raw_only",
				allowRaw: true,
				want:     "invalid upstream URL: only https://github.com and https://raw.githubusercontent.com URLs are supported",
			},
			{
				name:                 "all_enabled",
				allowRaw:             true,
				allowLFS:             true,
				allowReleaseMetadata: true,
				want:                 "invalid upstream URL: only https://github.com, https://raw.githubusercontent.com, https://api.github.com, and allowed Git LFS storage hosts are supported",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := parseTarget(http.MethodGet, "/https://secret-host.example/secret-org/r\n", "token=supersecret", false, false, false, tc.allowRaw, tc.allowLFS, tc.allowReleaseMetadata)
				if err == nil || err.Error() != tc.want {
					t.Fatalf("err=%v, want %q", err, tc.want)
				}
				for _, forbidden := range []string{"secret-host", "secret-org", "supersecret"} {
					if strings.Contains(err.Error(), forbidden) {
						t.Fatalf("err=%q leaked %q", err.Error(), forbidden)
					}
				}
			})
		}
	})

	t.Run("fragment_rejected_without_echo", func(t *testing.T) {
		for _, tc := range []struct {
			name                 string
			allowRaw             bool
			allowLFS             bool
			allowReleaseMetadata bool
			want                 string
		}{
			{
				name: "default_off",
				want: "upstream URL must not include a fragment; only https://github.com URLs are supported",
			},
			{
				name:                 "all_enabled",
				allowRaw:             true,
				allowLFS:             true,
				allowReleaseMetadata: true,
				want:                 "upstream URL must not include a fragment; only https://github.com, https://raw.githubusercontent.com, https://api.github.com, and allowed Git LFS storage hosts are supported",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := parseUpstreamURL(http.MethodGet, &url.URL{
					Scheme:   "https",
					Host:     "github.com",
					Path:     "/o/r.git/info/refs",
					RawQuery: "service=git-upload-pack",
					Fragment: "secret-frag",
				}, false, false, false, tc.allowRaw, tc.allowLFS, tc.allowReleaseMetadata)
				if err == nil || err.Error() != tc.want {
					t.Fatalf("err=%v, want %q", err, tc.want)
				}
				if strings.Contains(err.Error(), "secret-frag") {
					t.Fatalf("err=%q leaked fragment", err.Error())
				}
			})
		}
	})
}

func TestParseTargetFeatureDisabled(t *testing.T) {
	disabledCases := []struct {
		method, path string
		wantMsg      string
	}{
		{http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-receive-pack", "git push is disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/info/refs?service=git-receive-pack", "git push is disabled on this relay"},
		{http.MethodPost, "/https://github.com/o/r.git/git-receive-pack", "git push is disabled on this relay"},
		{http.MethodPost, "/https:/github.com/o/r/git-receive-pack", "git push is disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/releases/download/v1/a.zip", "release downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/checksums.txt", "release downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2Fv5.8.3/checksums.txt", "release downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/releases/latest/download/a.zip", "release downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/archive/refs/heads/main.tar.gz", "archive downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/archive/a52073a.zip", "archive downloads are disabled on this relay"},
		{http.MethodGet, "/https://raw.githubusercontent.com/o/r/main/a.txt", "raw downloads are disabled on this relay"},
		{http.MethodGet, "/raw.githubusercontent.com/o/r/main/a.txt", "raw downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/raw/main/a.txt", "raw downloads are disabled on this relay"},
		{http.MethodGet, "/github.com/o/r/raw/refs/heads/main/dir/a.txt", "raw downloads are disabled on this relay"},
		{http.MethodGet, "/https://github.com/o/r/blob/main/a.txt", "raw downloads are disabled on this relay"},
		{http.MethodGet, "/github.com/o/r/blob/refs/heads/main/dir/a.txt", "raw downloads are disabled on this relay"},
		{http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch", "git lfs is disabled on this relay"},
		{http.MethodPost, "/https://github.com/o/r/info/lfs/objects/batch", "git lfs is disabled on this relay"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/releases", "release metadata proxy is disabled on this relay"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest", "release metadata proxy is disabled on this relay"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/releases/tags/v1.0.0", "release metadata proxy is disabled on this relay"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/releases/12345", "release metadata proxy is disabled on this relay"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/tags?per_page=10&page=2", "release metadata proxy is disabled on this relay"},
		{http.MethodGet, "/api.github.com/repos/o/r/releases/latest", "release metadata proxy is disabled on this relay"},
	}
	for _, tt := range disabledCases {
		t.Run("disabled_"+tt.method+"_"+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			_, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, false, false, false, false)
			if !errors.Is(err, errFeatureDisabled) {
				t.Fatalf("err=%v, want errors.Is(err, errFeatureDisabled)", err)
			}
			if err.Error() != tt.wantMsg {
				t.Fatalf("err=%q, want %q", err.Error(), tt.wantMsg)
			}
		})
	}

	malformedCases := []struct {
		method, path string
	}{
		{http.MethodGet, "/https://github.com/o/r/releases/download/v1/a.zip?token=1"},
		{http.MethodGet, "/https://github.com/o/r/releases/latest/download/a.zip?token=1"},
		{http.MethodGet, "/https://github.com/o/r.git/releases/download/v1/a.zip"},
		{http.MethodGet, "/https://github.com/o/r/releases/download/../a.zip"},
		{http.MethodGet, "/https://github.com/o/r/releases/download/v1%2f../a.zip"},
		{http.MethodGet, "/https://github.com/o/r/releases/download/v1%252fv2/a.zip"},
		{http.MethodGet, "/https://github.com/o/r/releases/download/v1/sub%2Fa.zip"},
		{http.MethodGet, "/https://github.com/o/r/releases/tag/v1"},
		{http.MethodPost, "/https://github.com/o/r/releases/download/v1/a.zip"},
		{http.MethodGet, "/https://github.com/o/r/archive/refs/heads/main.tar.gz?token=1"},
		{http.MethodGet, "/https://github.com/o/r.git/archive/refs/heads/main.tar.gz"},
		{http.MethodGet, "/https://github.com/o/r/archive/refs/../main.tar.gz"},
		{http.MethodGet, "/https://github.com/o/r/archive/refs/heads/main.tgz"},
		{http.MethodPost, "/https://github.com/o/r/archive/refs/heads/main.tar.gz"},
		{http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-receive-pack&extra=1"},
		{http.MethodPost, "/https://github.com/o/r.git/git-receive-pack?extra=1"},
		{http.MethodGet, "/https://github.com/o/r/tree/main"},
		{http.MethodGet, "/https://raw.githubusercontent.com/o/r/main/a.txt?token=1"},
		{http.MethodGet, "/https://raw.githubusercontent.com/o/r.git/main/a.txt"},
		{http.MethodGet, "/https://raw.githubusercontent.com/o/r/main"},
		{http.MethodPost, "/https://raw.githubusercontent.com/o/r/main/a.txt"},
		{http.MethodGet, "/https://github.com/o/r/raw/main/a.txt?token=1"},
		{http.MethodGet, "/https://github.com/o/r.git/raw/main/a.txt"},
		{http.MethodGet, "/https://github.com/o/r/raw/main"},
		{http.MethodGet, "/https://github.com/o/r/raw/main/../a.txt"},
		{http.MethodPost, "/https://github.com/o/r/raw/main/a.txt"},
		{http.MethodGet, "/https://github.com/o/r/blob/main/a.txt?plain=1"},
		{http.MethodGet, "/https://github.com/o/r.git/blob/main/a.txt"},
		{http.MethodGet, "/https://github.com/o/r/blob/main"},
		{http.MethodGet, "/https://github.com/o/r/blob/main/../a.txt"},
		{http.MethodPost, "/https://github.com/o/r/blob/main/a.txt"},
		{http.MethodGet, "/https://github.com/o/r.git/info/lfs/objects/batch"},
		{http.MethodPost, "/https://github.com/o/r.git/info/lfs/objects/batch?extra=1"},
		{http.MethodGet, "/https://objects.githubusercontent.com/github-production-lfs-object-1/abc"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/issues"},
		{http.MethodGet, "/https://api.github.com/users/o"},
		{http.MethodGet, "/https://api.github.com/repos/o/r.git/releases/latest"},
		{http.MethodGet, "/https://api.github.com/repos/o/r/releases/latest?page=1"},
		{http.MethodPost, "/https://api.github.com/repos/o/r/releases"},
	}
	for _, tt := range malformedCases {
		t.Run("malformed_"+tt.method+"_"+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			_, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, false, false, false, false)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if errors.Is(err, errFeatureDisabled) {
				t.Fatalf("malformed path returned errFeatureDisabled: %v", err)
			}
		})
	}
}

func TestParseArchiveTargetBoundaries(t *testing.T) {
	tooManySegs := "/https://github.com/o/r/archive" + strings.Repeat("/a", maxArchivePathSegments) + ".tar.gz"
	tooLongPath := "/https://github.com/o/r/archive/" + strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 150) + ".tar.gz"
	tests := []struct {
		method, path string
		ok           bool
		wantURL      string
		allowArchive bool
	}{
		{"GET", "/https://github.com/o/r/archive/refs/heads/main.tar.gz", false, "", false},
		{"GET", "/https://github.com/o/r/archive/refs/heads/main.tar.gz", true, "https://github.com/o/r/archive/refs/heads/main.tar.gz", true},
		{"HEAD", "/https:/github.com/o/r/archive/refs/tags/v1.0.0.zip", true, "https://github.com/o/r/archive/refs/tags/v1.0.0.zip", true},
		{"GET", "/https://github.com/o/r/archive/refs/heads/feat/sub-branch.tar.gz", true, "https://github.com/o/r/archive/refs/heads/feat/sub-branch.tar.gz", true},
		{"GET", "/https://github.com/o/r/archive/a52073a.tar.gz", true, "https://github.com/o/r/archive/a52073a.tar.gz", true},
		{"GET", "/https://github.com/o/r/archive/a52073a.zip", true, "https://github.com/o/r/archive/a52073a.zip", true},
		{"GET", "/https://github.com/o/r/archive/refs/tags/v1%2Bbuild.tar.gz", true, "https://github.com/o/r/archive/refs/tags/v1+build.tar.gz", true},
		{"POST", "/https://github.com/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/refs/heads/main.tar.gz?token=1", false, "", true},
		{"GET", "/https://github.com/o/r.git/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/refs/heads/main.tgz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/.tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/..tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/...zip", false, "", true},
		{"GET", "/https://github.com/o/r/archive/refs/../main.tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/refs/%2e%2e/main.tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/refs/v1%2f../main.tar.gz", false, "", true},
		{"GET", "/https://github.com/o/r/archive/%252e%252e/main.tar.gz", false, "", true},
		{"GET", tooManySegs, false, "", true},
		{"GET", tooLongPath, false, "", true},
		{"GET", "/https://codeload.github.com/o/r/tar.gz/refs/heads/main", false, "", true},
		{"GET", "/HTTPS://GitHub.com/o/r/archive/refs/heads/main.tar.gz", true, "https://github.com/o/r/archive/refs/heads/main.tar.gz", true},
		{"HEAD", "/Https:/GITHUB.COM/o/r/archive/refs/tags/v1.0.0.zip", true, "https://github.com/o/r/archive/refs/tags/v1.0.0.zip", true},
		{"GET", "/HTTPS://GitHub.com:443/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/HTTPS://GitHub.com:8443/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/HTTPS://GitHub.com.evil.test/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/HTTP://GitHub.com/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/HTTPS://GitHub.com/o/r/ARCHIVE/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/github.com/o/r/archive/refs/heads/main.tar.gz", false, "", false},
		{"GET", "/github.com/o/r/archive/refs/heads/main.tar.gz", true, "https://github.com/o/r/archive/refs/heads/main.tar.gz", true},
		{"HEAD", "/github.com/o/r/archive/refs/tags/v1.0.0.zip", true, "https://github.com/o/r/archive/refs/tags/v1.0.0.zip", true},
		{"GET", "/github.com.evil.test/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/GitHub.com.evil.test/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/github.com:443/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/github.com@evil.test/o/r/archive/refs/heads/main.tar.gz", false, "", true},
		{"GET", "/GitHub.com/o/r/archive/refs/heads/main.tar.gz", true, "https://github.com/o/r/archive/refs/heads/main.tar.gz", true},
		{"HEAD", "/GITHUB.COM/o/r/archive/refs/tags/v1.0.0.zip", true, "https://github.com/o/r/archive/refs/tags/v1.0.0.zip", true},
		{"GET", "/GitHub.com/o/r/ARCHIVE/refs/heads/main.tar.gz", false, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.method+"_"+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, tt.allowArchive, false, false, false)
			if (err == nil) != tt.ok {
				t.Fatalf("allowArchive=%v got=%+v err=%v", tt.allowArchive, got, err)
			}
			if tt.ok && (got.Action != actionArchiveDownload || got.UpstreamURL.String() != tt.wantURL) {
				t.Fatalf("got=%+v url=%q want=%q", got, got.UpstreamURL.String(), tt.wantURL)
			}
		})
	}
}

func TestParseRawTargetBoundaries(t *testing.T) {
	exactRawHostSegs := "/https://raw.githubusercontent.com/o/r/main" + strings.Repeat("/a", maxRawPathSegments-3)
	tooManyRawHostSegs := exactRawHostSegs + "/b"
	exactGitHubRawSegs := "/https://github.com/o/r/raw/main" + strings.Repeat("/a", maxRawPathSegments-4)
	tooManyGitHubRawSegs := exactGitHubRawSegs + "/b"
	exactGitHubBlobSegs := "/https://github.com/o/r/blob/main" + strings.Repeat("/a", maxRawPathSegments-4)
	tooManyGitHubBlobSegs := exactGitHubBlobSegs + "/b"
	tooLongRawHostPath := "/https://raw.githubusercontent.com/o/r/main/" +
		strings.Repeat("a", 250) + "/" + strings.Repeat("b", 250) + "/" +
		strings.Repeat("c", 250) + "/" + strings.Repeat("d", 250) + "/" + strings.Repeat("e", 50)
	tooLongGitHubRawPath := "/https://github.com/o/r/raw/main/" +
		strings.Repeat("a", 250) + "/" + strings.Repeat("b", 250) + "/" +
		strings.Repeat("c", 250) + "/" + strings.Repeat("d", 250) + "/" + strings.Repeat("e", 50)
	tooLongGitHubBlobPath := "/https://github.com/o/r/blob/main/" +
		strings.Repeat("a", 250) + "/" + strings.Repeat("b", 250) + "/" +
		strings.Repeat("c", 250) + "/" + strings.Repeat("d", 250) + "/" + strings.Repeat("e", 50)

	tests := []struct {
		method, path string
		allowRaw     bool
		ok           bool
		wantDisabled bool
		wantURL      string
	}{
		// Disabled rejects valid raw paths with errRawDisabled (403) and malformed paths with 400.
		{"GET", "/https://raw.githubusercontent.com/o/r/main/README.md", false, false, true, ""},
		{"HEAD", "/https://raw.githubusercontent.com/o/r/main/README.md", false, false, true, ""},
		{"GET", "/raw.githubusercontent.com/o/r/main/README.md", false, false, true, ""},
		{"GET", "/https://github.com/o/r/raw/main/README.md", false, false, true, ""},
		{"HEAD", "/https://github.com/o/r/raw/main/README.md", false, false, true, ""},
		{"GET", "/https://github.com/o/r/blob/main/README.md", false, false, true, ""},
		{"HEAD", "/https://github.com/o/r/blob/main/README.md", false, false, true, ""},
		{"GET", "/github.com/o/r/blob/main/README.md", false, false, true, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/README.md?token=1", false, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r.git/main/README.md", false, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main", false, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/README.md?token=1", false, false, false, ""},
		{"GET", "/https://github.com/o/r.git/raw/main/README.md", false, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main", false, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/README.md?plain=1", false, false, false, ""},
		{"GET", "/https://github.com/o/r.git/blob/main/README.md", false, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main", false, false, false, ""},

		// Valid raw.githubusercontent.com forms.
		{"GET", "/https://raw.githubusercontent.com/o/r/main/README.md", true, true, false, "https://raw.githubusercontent.com/o/r/main/README.md"},
		{"HEAD", "/https:/raw.githubusercontent.com/o/r/refs/heads/main/scripts/install.sh", true, true, false, "https://raw.githubusercontent.com/o/r/refs/heads/main/scripts/install.sh"},
		{"GET", "/raw.githubusercontent.com/o/r/v1.0.0/dir/file.txt", true, true, false, "https://raw.githubusercontent.com/o/r/v1.0.0/dir/file.txt"},
		{"GET", "/HTTPS://RAW.GITHUBUSERCONTENT.COM/o/r/main/dir/my%20file.txt", true, true, false, "https://raw.githubusercontent.com/o/r/main/dir/my%20file.txt"},
		{"GET", exactRawHostSegs, true, true, false, "https://raw.githubusercontent.com/o/r/main" + strings.Repeat("/a", maxRawPathSegments-3)},

		// Valid github.com/<owner>/<repo>/raw/... forms.
		{"GET", "/https://github.com/o/r/raw/main/README.md", true, true, false, "https://github.com/o/r/raw/main/README.md"},
		{"HEAD", "/https:/github.com/o/r/raw/refs/tags/v1.0.0/scripts/install.sh", true, true, false, "https://github.com/o/r/raw/refs/tags/v1.0.0/scripts/install.sh"},
		{"GET", "/github.com/o/r/raw/main/dir/file%2B1.txt", true, true, false, "https://github.com/o/r/raw/main/dir/file+1.txt"},
		{"GET", "/HTTPS://GitHub.com/o/r/raw/main/README.md", true, true, false, "https://github.com/o/r/raw/main/README.md"},
		{"GET", exactGitHubRawSegs, true, true, false, "https://github.com/o/r/raw/main" + strings.Repeat("/a", maxRawPathSegments-4)},

		// Valid github.com/<owner>/<repo>/blob/... forms rewritten directly to raw.githubusercontent.com.
		{"GET", "/https://github.com/o/r/blob/main/README.md", true, true, false, "https://raw.githubusercontent.com/o/r/main/README.md"},
		{"HEAD", "/https:/github.com/o/r/blob/refs/tags/v1.0.0/scripts/install.sh", true, true, false, "https://raw.githubusercontent.com/o/r/refs/tags/v1.0.0/scripts/install.sh"},
		{"GET", "/github.com/o/r/blob/main/dir/file%2B1.txt", true, true, false, "https://raw.githubusercontent.com/o/r/main/dir/file+1.txt"},
		{"GET", "/HTTPS://GitHub.com/o/r/blob/main/dir/my%20file.txt", true, true, false, "https://raw.githubusercontent.com/o/r/main/dir/my%20file.txt"},
		{"GET", exactGitHubBlobSegs, true, true, false, "https://raw.githubusercontent.com/o/r/main" + strings.Repeat("/a", maxRawPathSegments-4)},

		// Invalid methods, queries, ports, userinfo, schemes, and unsupported web paths.
		{"POST", "/https://raw.githubusercontent.com/o/r/main/README.md", true, false, false, ""},
		{"POST", "/https://github.com/o/r/raw/main/README.md", true, false, false, ""},
		{"POST", "/https://github.com/o/r/blob/main/README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/README.md?token=1", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/README.md?token=1", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/README.md?plain=1", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com:443/o/r/main/README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com:8443/o/r/main/README.md", true, false, false, ""},
		{"GET", "/https://u:p@raw.githubusercontent.com/o/r/main/README.md", true, false, false, ""},
		{"GET", "/http://raw.githubusercontent.com/o/r/main/README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com.evil.test/o/r/main/README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/tree/main", true, false, false, ""},
		{"GET", "/https://github.com/o/r/RAW/main/README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/BLOB/main/README.md", true, false, false, ""},

		// Invalid segment counts, .git suffix, traversal, encoded slashes/backslashes, control chars, length limits.
		{"GET", "/https://raw.githubusercontent.com/o/r/main", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r.git/main/README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r.git/raw/main/README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main//README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main//README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/./README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/../README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/%2e%2e/README.md", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/dir%2Ffile.txt", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/dir%252Ffile.txt", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/dir%5Cfile.txt", true, false, false, ""},
		{"GET", "/https://raw.githubusercontent.com/o/r/main/bad%00file.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/../README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/%2e%2e/README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/dir%2Ffile.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/dir%252Ffile.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/dir%5Cfile.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/raw/main/bad%1Ffile.txt", true, false, false, ""},
		{"GET", tooManyRawHostSegs, true, false, false, ""},
		{"GET", tooManyGitHubRawSegs, true, false, false, ""},
		{"GET", tooManyGitHubBlobSegs, true, false, false, ""},
		{"GET", tooLongRawHostPath, true, false, false, ""},
		{"GET", tooLongGitHubRawPath, true, false, false, ""},
		{"GET", tooLongGitHubBlobPath, true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/", true, false, false, ""},
		{"GET", "/https://github.com/o/r.git/blob/main/README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main//README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/../README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/%2e%2e/README.md", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/dir%2Ffile.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/dir%252Ffile.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/dir%5Cfile.txt", true, false, false, ""},
		{"GET", "/https://github.com/o/r/blob/main/bad%1Ffile.txt", true, false, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.method+"_"+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, false, tt.allowRaw, false, false)
			if (err == nil) != tt.ok {
				t.Fatalf("allowRaw=%v got=%+v err=%v", tt.allowRaw, got, err)
			}
			if tt.wantDisabled && !errors.Is(err, errRawDisabled) {
				t.Fatalf("err=%v, want errRawDisabled", err)
			}
			if !tt.ok && !tt.wantDisabled && errors.Is(err, errFeatureDisabled) {
				t.Fatalf("invalid raw path returned errFeatureDisabled: %v", err)
			}
			if tt.ok && (got.Action != actionRawDownload || got.Owner != "o" || got.Repo != "r" || got.UpstreamURL.String() != tt.wantURL) {
				t.Fatalf("got=%+v url=%q want owner=o repo=r action=%d url=%q", got, got.UpstreamURL.String(), actionRawDownload, tt.wantURL)
			}
		})
	}
}

func mustTarget(t *testing.T, allowPush bool, method, path string) target {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, allowPush, false, false, false, false, false)
	if err != nil {
		t.Fatalf("parse %s %s: %v", method, path, err)
	}
	return got
}

func TestParseRedirectTargetBoundaries(t *testing.T) {
	const (
		info     = "/https://github.com/o/r.git/info/refs?service=git-upload-pack"
		infoBare = "/https://github.com/o/r/info/refs?service=git-upload-pack"
		upload   = "/https://github.com/o/r.git/git-upload-pack"
		want     = "https://github.com/new/repo.git/info/refs?service=git-upload-pack"
		bareLoc  = "https://github.com/new/repo/info/refs?service=git-upload-pack"
		relLoc   = "/new/repo/info/refs?service=git-upload-pack"
	)
	current := mustTarget(t, false, http.MethodGet, info)
	bare := mustTarget(t, false, http.MethodGet, infoBare)
	post := mustTarget(t, false, http.MethodPost, upload)
	receiveRefs := mustTarget(t, true, http.MethodGet, "/https://github.com/o/r.git/info/refs?service=git-receive-pack")
	receivePost := mustTarget(t, true, http.MethodPost, "/https://github.com/o/r.git/git-receive-pack")
	for _, tt := range []struct {
		name string
		code int
		loc  string
	}{
		{"301_absolute_git", 301, want},
		{"301_absolute_bare", 301, bareLoc},
		{"301_relative", 301, relLoc},
		{"302_absolute_git", 302, want},
		{"307_absolute_bare", 307, bareLoc},
		{"308_relative", 308, relLoc},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRedirectTarget(current, tt.code, []string{tt.loc}, repoPolicy{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Action != actionUploadPackRefs || got.Owner != "new" || got.Repo != "repo" ||
				got.UpstreamURL.String() != want || got.RelayPath() != "/"+want {
				t.Fatalf("loc=%q got owner=%s repo=%s url=%s path=%s", tt.loc, got.Owner, got.Repo, got.UpstreamURL, got.RelayPath())
			}
		})
	}

	rejects := []struct {
		name string
		cur  target
		code int
		locs []string
		loop bool
	}{
		{"status_300", current, 300, []string{want}, false},
		{"status_303", current, 303, []string{want}, false},
		{"status_304", current, 304, []string{want}, false},
		{"post_301", post, 301, []string{want}, false},
		{"post_307", post, 307, []string{want}, false},
		{"missing", current, 301, nil, false},
		{"empty", current, 302, []string{""}, false},
		{"whitespace_leading", current, 301, []string{" " + want}, false},
		{"whitespace_trailing", current, 301, []string{want + " "}, false},
		{"duplicate", current, 302, []string{want, "https://github.com/other/repo.git/info/refs?service=git-upload-pack"}, false},
		{"scheme_relative", current, 302, []string{"//evil.test/new/repo.git/info/refs?service=git-upload-pack"}, false},
		{"http", current, 301, []string{"http://github.com/new/repo.git/info/refs?service=git-upload-pack"}, false},
		{"dotdot_relative", current, 302, []string{"/../new/repo.git/info/refs?service=git-upload-pack"}, false},
		{"loop_bare_to_git", bare, 301, []string{"https://github.com/o/r.git/info/refs?service=git-upload-pack"}, true},
		{"loop_git_to_git", current, 301, []string{"https://github.com/o/r.git/info/refs?service=git-upload-pack"}, true},
		{"cross_host", current, 301, []string{"https://evil.test/new/repo.git/info/refs?service=git-upload-pack"}, false},
		{"extra_query", current, 301, []string{"https://github.com/new/repo.git/info/refs?service=git-upload-pack&sig=SECRET"}, false},
		{"receive_pack_query", current, 302, []string{"https://github.com/new/repo.git/info/refs?service=git-receive-pack"}, false},
		{"disabled_release_target", current, 302, []string{"https://github.com/new/repo/releases/download/v1/a.zip"}, false},
		{"disabled_archive_target", current, 302, []string{"https://github.com/new/repo/archive/refs/heads/main.tar.gz"}, false},
		{"disabled_raw_target", current, 302, []string{"https://github.com/new/repo/raw/main/a.txt"}, false},
		{"receive_refs_301", receiveRefs, 301, []string{want}, false},
		{"receive_post_301", receivePost, 301, []string{want}, false},
		{"receive_post_307", receivePost, 307, []string{"https://github.com/new/repo.git/git-receive-pack"}, false},
		{"upload_pack", current, 307, []string{"https://github.com/new/repo.git/git-upload-pack"}, false},
		{"cr_or_lf_control", current, 301, []string{want + "\r"}, false},
		{"empty_fragment_absolute", current, 301, []string{want + "#"}, false},
		{"empty_fragment_relative", current, 301, []string{relLoc + "#"}, false},
		{"invalid_percent", current, 301, []string{"https://github.com/%zz"}, false},
	}
	for _, tt := range rejects {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRedirectTarget(tt.cur, tt.code, tt.locs, repoPolicy{})
			if tt.loop {
				if !errors.Is(err, errRedirectLoop) {
					t.Fatalf("got=%+v err=%v", got, err)
				}
				return
			}
			if !errors.Is(err, errUnsupportedRedirect) || errors.Is(err, errFeatureDisabled) {
				t.Fatalf("got=%+v err=%v, want errUnsupportedRedirect", got, err)
			}
		})
	}
}

func TestParseReleaseRedirectTargetBoundaries(t *testing.T) {
	current, _ := url.Parse("https://github.com/o/r/releases/latest/download/a.tar.xz")
	assetURL := "https://release-assets.githubusercontent.com/github-production-release-asset/1/uuid?sig=abc&se=123"
	objectsURL := "https://objects.githubusercontent.com/github-production-release-asset-2e65be/1/uuid?sig=xyz"
	tagURL := "https://github.com/o/r/releases/download/v1.0.0/a.tar.xz"
	slashedTagURL := "https://github.com/o/r/releases/download/pkg/v1.0.0/a.tar.xz"

	for _, tt := range []struct {
		name string
		code int
		loc  string
		want string
	}{
		{"302_release_assets", 302, assetURL, assetURL},
		{"302_objects", 302, objectsURL, objectsURL},
		{"301_github_tag", 301, tagURL, tagURL},
		{"307_relative_github", 307, "/o/r/releases/download/v1.0.0/a.tar.xz", tagURL},
		{"302_github_slashed_tag", 302, slashedTagURL, slashedTagURL},
		{"302_relative_github_slashed_tag", 302, "/o/r/releases/download/pkg/v1.0.0/a.tar.xz", slashedTagURL},
		{"302_github_encoded_slashed_tag", 302, "https://github.com/o/r/releases/download/pkg%2Fv1.0.0/a.tar.xz", slashedTagURL},
		{"308_release_assets", 308, assetURL, assetURL},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDownloadRedirectTarget(actionReleaseDownload, current, tt.code, []string{tt.loc}, repoPolicy{})
			if err != nil || got.String() != tt.want {
				t.Fatalf("loc=%q got=%v err=%v", tt.loc, got, err)
			}
		})
	}

	for _, tt := range []struct {
		name string
		code int
		locs []string
		loop bool
	}{
		{"status_303", 303, []string{assetURL}, false},
		{"missing", 302, nil, false},
		{"duplicate", 302, []string{assetURL, objectsURL}, false},
		{"empty", 302, []string{""}, false},
		{"whitespace", 302, []string{" " + assetURL}, false},
		{"control_char", 302, []string{assetURL + "\r"}, false},
		{"fragment", 302, []string{assetURL + "#frag"}, false},
		{"http", 302, []string{"http://release-assets.githubusercontent.com/a/b"}, false},
		{"scheme_relative", 302, []string{"//release-assets.githubusercontent.com/a/b"}, false},
		{"userinfo", 302, []string{"https://u:p@release-assets.githubusercontent.com/a/b"}, false},
		{"explicit_port", 302, []string{"https://release-assets.githubusercontent.com:443/a/b"}, false},
		{"invalid_percent", 302, []string{"https://release-assets.githubusercontent.com/%zz"}, false},
		{"cross_host", 302, []string{"https://evil.test/a/b"}, false},
		{"codeload_rejected_for_release", 302, []string{"https://codeload.github.com/o/r/tar.gz/refs/heads/main"}, false},
		{"github_non_release", 302, []string{"https://github.com/o/r/archive/refs/tags/v1.tar.gz"}, false},
		{"github_info_refs", 302, []string{"https://github.com/o/r.git/info/refs?service=git-upload-pack"}, false},
		{"github_slashed_tag_traversal", 302, []string{"https://github.com/o/r/releases/download/pkg%2f../a.tar.xz"}, false},
		{"github_slashed_tag_double_encoded", 302, []string{"https://github.com/o/r/releases/download/pkg%252fv1/a.tar.xz"}, false},
		{"github_slashed_tag_too_many_segments", 302, []string{"https://github.com/o/r/releases/download" + strings.Repeat("/t", maxReleasePathSegments-4) + "/a.tar.xz"}, false},
		{"asset_empty_path", 302, []string{"https://release-assets.githubusercontent.com"}, false},
		{"asset_root_path", 302, []string{"https://release-assets.githubusercontent.com/"}, false},
		{"asset_dotdot", 302, []string{"https://release-assets.githubusercontent.com/a/../b"}, false},
		{"asset_encoded_dotdot", 302, []string{"https://release-assets.githubusercontent.com/a/%2e%2e/b"}, false},
		{"asset_double_encoded_dotdot", 302, []string{"https://release-assets.githubusercontent.com/a/%252e%252e/b"}, false},
		{"asset_double_encoded_slash", 302, []string{"https://release-assets.githubusercontent.com/a/%252fb"}, false},
		{"asset_double_encoded_invalid_escape", 302, []string{"https://release-assets.githubusercontent.com/a/%25zz/b"}, false},
		{"self_loop", 302, []string{current.String()}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDownloadRedirectTarget(actionReleaseDownload, current, tt.code, tt.locs, repoPolicy{})
			if tt.loop {
				if !errors.Is(err, errRedirectLoop) {
					t.Fatalf("got=%v err=%v", got, err)
				}
				return
			}
			if !errors.Is(err, errUnsupportedRedirect) {
				t.Fatalf("got=%v err=%v", got, err)
			}
		})
	}

	t.Run("302_relative_release_assets_host", func(t *testing.T) {
		assetCur, _ := url.Parse(assetURL)
		got, err := parseDownloadRedirectTarget(actionReleaseDownload, assetCur, http.StatusFound, []string{"/github-production-release-asset/2/uuid?sig=def"}, repoPolicy{})
		want := "https://release-assets.githubusercontent.com/github-production-release-asset/2/uuid?sig=def"
		if err != nil || got.String() != want {
			t.Fatalf("got=%v err=%v, want %q", got, err, want)
		}
	})

	archiveCur, _ := url.Parse("https://github.com/o/r/archive/refs/heads/main.tar.gz")
	codeloadURL := "https://codeload.github.com/o/r/tar.gz/refs/heads/main"
	renamedArchiveURL := "https://github.com/new/r/archive/refs/heads/main.tar.gz"
	for _, tt := range []struct {
		name string
		loc  string
		want string
	}{
		{"archive_codeload", codeloadURL, codeloadURL},
		{"archive_github_rename", renamedArchiveURL, renamedArchiveURL},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDownloadRedirectTarget(actionArchiveDownload, archiveCur, http.StatusFound, []string{tt.loc}, repoPolicy{})
			if err != nil || got.String() != tt.want {
				t.Fatalf("loc=%q got=%v err=%v", tt.loc, got, err)
			}
		})
	}
	for _, loc := range []string{
		assetURL,
		codeloadURL + "?extra=1",
		"https://codeload.github.com/o/r/%252e%252e/main",
		"https://github.com/o/r/releases/download/v1/a.bin",
		"https://raw.githubusercontent.com/o/r/main/a.txt",
	} {
		if got, err := parseDownloadRedirectTarget(actionArchiveDownload, archiveCur, http.StatusFound, []string{loc}, repoPolicy{}); !errors.Is(err, errUnsupportedRedirect) {
			t.Fatalf("archive loc=%q got=%v err=%v", loc, got, err)
		}
	}

	rawGitHubCur, _ := url.Parse("https://github.com/o/r/raw/main/scripts/install.sh")
	rawHostCur, _ := url.Parse("https://raw.githubusercontent.com/o/r/main/scripts/install.sh")
	rawHostURL := "https://raw.githubusercontent.com/o/r/refs/heads/main/scripts/install.sh"
	renamedRawURL := "https://github.com/new/r/raw/main/scripts/install.sh"
	exactRawRedirectURL := "https://raw.githubusercontent.com/o/r/main" + strings.Repeat("/a", maxRawPathSegments-3)
	tooManyRawRedirectURL := exactRawRedirectURL + "/b"
	tooLongRawRedirectURL := "https://raw.githubusercontent.com/o/r/main/" +
		strings.Repeat("a", 250) + "/" + strings.Repeat("b", 250) + "/" +
		strings.Repeat("c", 250) + "/" + strings.Repeat("d", 250) + "/" + strings.Repeat("e", 50)
	for _, tt := range []struct {
		name string
		cur  *url.URL
		loc  string
		want string
	}{
		{"raw_to_raw_host", rawGitHubCur, rawHostURL, rawHostURL},
		{"raw_github_rename", rawGitHubCur, renamedRawURL, renamedRawURL},
		{"raw_host_relative", rawHostCur, "/o/r/refs/heads/main/scripts/install.sh", rawHostURL},
		{"raw_host_canonicalized", rawGitHubCur, "https://raw.githubusercontent.com/o/r/main/dir/file%2B1.txt", "https://raw.githubusercontent.com/o/r/main/dir/file+1.txt"},
		{"raw_host_exact_max_segments", rawGitHubCur, exactRawRedirectURL, exactRawRedirectURL},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDownloadRedirectTarget(actionRawDownload, tt.cur, http.StatusFound, []string{tt.loc}, repoPolicy{})
			if err != nil || got.String() != tt.want {
				t.Fatalf("loc=%q got=%v err=%v, want %q", tt.loc, got, err, tt.want)
			}
		})
	}
	if _, err := parseDownloadRedirectTarget(actionRawDownload, rawHostCur, http.StatusFound, []string{rawHostCur.String()}, repoPolicy{}); !errors.Is(err, errRedirectLoop) {
		t.Fatalf("raw self-loop err=%v, want errRedirectLoop", err)
	}
	for _, loc := range []string{
		assetURL,
		codeloadURL,
		"https://evil.example/o/r/main/install.sh",
		rawHostURL + "?token=secret",
		"https://raw.githubusercontent.com:443/o/r/main/install.sh",
		"https://u:p@raw.githubusercontent.com/o/r/main/install.sh",
		"http://raw.githubusercontent.com/o/r/main/install.sh",
		"https://raw.githubusercontent.com/o/r/%252e%252e/install.sh",
		"https://raw.githubusercontent.com/o/r/main",
		"https://raw.githubusercontent.com/o/r/main/",
		"https://raw.githubusercontent.com/-bad/r/main/install.sh",
		"https://raw.githubusercontent.com/o/bad@repo/main/install.sh",
		"https://raw.githubusercontent.com/o/r.git/main/install.sh",
		tooManyRawRedirectURL,
		tooLongRawRedirectURL,
		"https://github.com/o/r/blob/main/install.sh",
		"https://github.com/o/r/releases/download/v1/a.bin",
		"https://github.com/o/r/archive/refs/heads/main.tar.gz",
	} {
		if got, err := parseDownloadRedirectTarget(actionRawDownload, rawGitHubCur, http.StatusFound, []string{loc}, repoPolicy{}); !errors.Is(err, errUnsupportedRedirect) {
			t.Fatalf("raw loc=%q got=%v err=%v", loc, got, err)
		}
	}
	if got, err := parseDownloadRedirectTarget(actionReleaseDownload, current, http.StatusFound, []string{rawHostURL}, repoPolicy{}); !errors.Is(err, errUnsupportedRedirect) {
		t.Fatalf("release redirect to raw host got=%v err=%v", got, err)
	}

	t.Run("repo_policy_enforced_on_github_redirects", func(t *testing.T) {
		allowedOwners, allowedRepos, err := parseRepoRules("ALLOWED_REPOS", "my-org/*,golang/go")
		if err != nil {
			t.Fatal(err)
		}
		blockedOwners, blockedRepos, err := parseRepoRules("BLOCKED_REPOS", "my-org/blocked")
		if err != nil {
			t.Fatal(err)
		}
		policy := repoPolicy{
			allowedOwners: allowedOwners,
			allowedRepos:  allowedRepos,
			blockedOwners: blockedOwners,
			blockedRepos:  blockedRepos,
		}

		gitCur := smartTarget("my-org", "old", "/my-org/old.git/info/refs", "service=git-upload-pack", actionUploadPackRefs)
		if _, err := parseRedirectTarget(gitCur, http.StatusMovedPermanently, []string{"https://github.com/my-org/new.git/info/refs?service=git-upload-pack"}, policy); err != nil {
			t.Fatalf("allowed git redirect rejected: %v", err)
		}
		for _, loc := range []string{
			"https://github.com/my-org/blocked.git/info/refs?service=git-upload-pack",
			"https://github.com/other-org/repo.git/info/refs?service=git-upload-pack",
		} {
			if _, err := parseRedirectTarget(gitCur, http.StatusMovedPermanently, []string{loc}, policy); !errors.Is(err, errUnsupportedRedirect) {
				t.Fatalf("disallowed git redirect %q err=%v, want errUnsupportedRedirect", loc, err)
			}
		}

		relCur, _ := url.Parse("https://github.com/my-org/old/releases/latest/download/a.tar.gz")
		if _, err := parseDownloadRedirectTarget(actionReleaseDownload, relCur, http.StatusFound, []string{assetURL}, policy); err != nil {
			t.Fatalf("release asset host redirect rejected: %v", err)
		}
		if _, err := parseDownloadRedirectTarget(actionReleaseDownload, relCur, http.StatusFound, []string{"https://github.com/my-org/new/releases/download/v1/a.tar.gz"}, policy); err != nil {
			t.Fatalf("allowed release github redirect rejected: %v", err)
		}
		for _, loc := range []string{
			"https://github.com/my-org/blocked/releases/download/v1/a.tar.gz",
			"https://github.com/other-org/repo/releases/download/v1/a.tar.gz",
		} {
			if _, err := parseDownloadRedirectTarget(actionReleaseDownload, relCur, http.StatusFound, []string{loc}, policy); !errors.Is(err, errUnsupportedRedirect) {
				t.Fatalf("disallowed release redirect %q err=%v, want errUnsupportedRedirect", loc, err)
			}
		}

		archCur, _ := url.Parse("https://github.com/my-org/old/archive/refs/heads/main.tar.gz")
		if _, err := parseDownloadRedirectTarget(actionArchiveDownload, archCur, http.StatusFound, []string{codeloadURL}, policy); err != nil {
			t.Fatalf("archive codeload redirect rejected: %v", err)
		}
		if _, err := parseDownloadRedirectTarget(actionArchiveDownload, archCur, http.StatusFound, []string{"https://github.com/golang/go/archive/refs/heads/main.tar.gz"}, policy); err != nil {
			t.Fatalf("allowed archive github redirect rejected: %v", err)
		}
		for _, loc := range []string{
			"https://github.com/my-org/blocked/archive/refs/heads/main.tar.gz",
			"https://github.com/other-org/repo/archive/refs/heads/main.tar.gz",
		} {
			if _, err := parseDownloadRedirectTarget(actionArchiveDownload, archCur, http.StatusFound, []string{loc}, policy); !errors.Is(err, errUnsupportedRedirect) {
				t.Fatalf("disallowed archive redirect %q err=%v, want errUnsupportedRedirect", loc, err)
			}
		}

		rawCur, _ := url.Parse("https://github.com/my-org/old/raw/main/install.sh")
		if _, err := parseDownloadRedirectTarget(actionRawDownload, rawCur, http.StatusFound, []string{"https://raw.githubusercontent.com/my-org/old/main/install.sh"}, policy); err != nil {
			t.Fatalf("allowed raw host redirect rejected: %v", err)
		}
		if _, err := parseDownloadRedirectTarget(actionRawDownload, rawCur, http.StatusFound, []string{"https://github.com/golang/go/raw/main/install.sh"}, policy); err != nil {
			t.Fatalf("allowed raw github redirect rejected: %v", err)
		}
		for _, loc := range []string{
			"https://github.com/my-org/blocked/raw/main/install.sh",
			"https://github.com/other-org/repo/raw/main/install.sh",
			"https://raw.githubusercontent.com/my-org/blocked/main/install.sh",
			"https://raw.githubusercontent.com/other-org/repo/main/install.sh",
		} {
			if _, err := parseDownloadRedirectTarget(actionRawDownload, rawCur, http.StatusFound, []string{loc}, policy); !errors.Is(err, errUnsupportedRedirect) {
				t.Fatalf("disallowed raw redirect %q err=%v, want errUnsupportedRedirect", loc, err)
			}
		}
	})
}

var benchTargetSink target

func TestIsValidOwnerAndRepo(t *testing.T) {
	ownerTests := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"single_lower", "a", true},
		{"single_upper", "Z", true},
		{"single_digit", "0", true},
		{"alnum_and_hyphen", "Octo-Cat-99", true},
		{"trailing_hyphen", "octo-", true},
		{"max_len_39", strings.Repeat("a", 39), true},
		{"max_len_39_with_hyphens", "a" + strings.Repeat("-", 38), true},
		{"over_max_len_40", strings.Repeat("a", 40), false},
		{"leading_hyphen", "-octo", false},
		{"only_hyphen", "-", false},
		{"dot_disallowed", "octo.cat", false},
		{"underscore_disallowed", "octo_cat", false},
		{"slash_disallowed", "octo/cat", false},
		{"space_disallowed", "octo cat", false},
		{"at_disallowed", "octo@cat", false},
		{"colon_disallowed", "octo:cat", false},
		{"bracket_disallowed", "octo[cat", false},
		{"backtick_disallowed", "octo`cat", false},
		{"brace_disallowed", "octo{cat", false},
		{"control_char", "octo\x00", false},
		{"del_char", "octo\x7f", false},
		{"non_ascii_first", "öcto", false},
		{"non_ascii_utf8", "octo中文", false},
		{"high_byte", "octo\x80", false},
	}
	for _, tt := range ownerTests {
		t.Run("owner_"+tt.name, func(t *testing.T) {
			if got := isValidOwner(tt.in); got != tt.want {
				t.Fatalf("isValidOwner(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}

	repoTests := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"single_lower", "r", true},
		{"single_upper", "R", true},
		{"single_digit", "9", true},
		{"leading_hyphen", "-repo", true},
		{"dot_and_underscore", "my.repo_name-1", true},
		{"dots_only", "..", true},
		{"max_len_100", strings.Repeat("r", 100), true},
		{"max_len_100_mixed", strings.Repeat("a.-_", 25), true},
		{"over_max_len_101", strings.Repeat("r", 101), false},
		{"slash_disallowed", "a/b", false},
		{"space_disallowed", "a b", false},
		{"plus_disallowed", "a+b", false},
		{"at_disallowed", "a@b", false},
		{"percent_disallowed", "a%20b", false},
		{"colon_disallowed", "a:b", false},
		{"bracket_disallowed", "a[b", false},
		{"backtick_disallowed", "a`b", false},
		{"brace_disallowed", "a{b", false},
		{"control_char", "repo\n", false},
		{"del_char", "repo\x7f", false},
		{"non_ascii_first", "中文", false},
		{"non_ascii_utf8", "repo-é", false},
		{"high_byte", "repo\x80", false},
	}
	for _, tt := range repoTests {
		t.Run("repo_"+tt.name, func(t *testing.T) {
			if got := isValidRepo(tt.in); got != tt.want {
				t.Fatalf("isValidRepo(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsSafeHTTPSURL(t *testing.T) {
	tests := []struct {
		name string
		u    *url.URL
		want bool
	}{
		{
			name: "nil_url",
			u:    nil,
			want: false,
		},
		{
			name: "valid_lowercase_https",
			u: &url.URL{
				Scheme:   "https",
				Host:     "github.com",
				Path:     "/o/r.git/info/refs",
				RawQuery: "service=git-upload-pack",
			},
			want: true,
		},
		{
			name: "valid_uppercase_https",
			u: &url.URL{
				Scheme: "HTTPS",
				Host:   "github.com",
				Path:   "/o/r.git/info/refs",
			},
			want: true,
		},
		{
			name: "valid_mixed_case_https",
			u: &url.URL{
				Scheme: "HtTpS",
				Host:   "github.com",
				Path:   "/o/r.git/info/refs",
			},
			want: true,
		},
		{
			name: "http_scheme",
			u: &url.URL{
				Scheme: "http",
				Host:   "github.com",
				Path:   "/o/r.git/info/refs",
			},
			want: false,
		},
		{
			name: "empty_scheme",
			u: &url.URL{
				Host: "github.com",
				Path: "/o/r.git/info/refs",
			},
			want: false,
		},
		{
			name: "opaque_url",
			u: &url.URL{
				Scheme: "https",
				Opaque: "github.com/o/r.git/info/refs",
			},
			want: false,
		},
		{
			name: "userinfo_present",
			u: &url.URL{
				Scheme: "https",
				User:   url.User("alice"),
				Host:   "github.com",
				Path:   "/o/r.git/info/refs",
			},
			want: false,
		},
		{
			name: "fragment_present",
			u: &url.URL{
				Scheme:   "https",
				Host:     "github.com",
				Path:     "/o/r.git/info/refs",
				Fragment: "section",
			},
			want: false,
		},
		{
			name: "path_backslash",
			u: &url.URL{
				Scheme: "https",
				Host:   "github.com",
				Path:   "/o/r\\info/refs",
			},
			want: false,
		},
		{
			name: "path_nul",
			u: &url.URL{
				Scheme: "https",
				Host:   "github.com",
				Path:   "/o/r\x00/info/refs",
			},
			want: false,
		},
		{
			name: "path_cr",
			u: &url.URL{
				Scheme: "https",
				Host:   "github.com",
				Path:   "/o/r\r/info/refs",
			},
			want: false,
		},
		{
			name: "path_lf",
			u: &url.URL{
				Scheme: "https",
				Host:   "github.com",
				Path:   "/o/r\n/info/refs",
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isSafeHTTPSURL(tt.u); got != tt.want {
				t.Fatalf("isSafeHTTPSURL(%#v) = %v, want %v", tt.u, got, tt.want)
			}
		})
	}
}

func TestParseReleaseMetadataTargetBoundaries(t *testing.T) {
	tests := []struct {
		method, path         string
		allowReleaseMetadata bool
		ok                   bool
		wantDisabled         bool
		owner, repo          string
		wantURL              string
	}{
		{"GET", "/https://api.github.com/repos/o/r/releases", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases"},
		{"HEAD", "/https://api.github.com/repos/o/r/releases", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases"},
		{"GET", "/https://api.github.com/repos/o/r/releases?per_page=10&page=2", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases?per_page=10&page=2"},
		{"GET", "/https://api.github.com/repos/o/r/releases?page=3&per_page=25", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases?per_page=25&page=3"},
		{"GET", "/https://api.github.com/repos/o/r/releases/latest", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/latest"},
		{"HEAD", "/https:/api.github.com/repos/o/r/releases/latest", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/latest"},
		{"GET", "/api.github.com/repos/o/my.repo/releases/latest", true, true, false, "o", "my.repo", "https://api.github.com/repos/o/my.repo/releases/latest"},
		{"GET", "/API.GITHUB.COM/repos/o/r/releases/tags/v1.2.3", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags/v1.2.3"},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1.0%2Bbuild.1", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags/v1.0+build.1"},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%23beta", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags/v1%23beta"},
		{"GET", "/https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0", true, true, false, "kubernetes-sigs", "kustomize", "https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0"},
		{"HEAD", "/https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0", true, true, false, "kubernetes-sigs", "kustomize", "https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0"},
		{"GET", "/https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize%2Fv5.6.0", true, true, false, "kubernetes-sigs", "kustomize", "https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0"},
		{"HEAD", "/https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize%2Fv5.6.0", true, true, false, "kubernetes-sigs", "kustomize", "https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0"},
		{"GET", "/api.github.com/repos/o/r/releases/tags/pkg%2fsub/v1%23beta", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags/pkg/sub/v1%23beta"},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags" + strings.Repeat("/t", maxReleasePathSegments-5), true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags" + strings.Repeat("/t", maxReleasePathSegments-5)},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/" + strings.TrimPrefix(strings.Repeat("%2Ft", maxReleasePathSegments-5), "%2F"), true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags" + strings.Repeat("/t", maxReleasePathSegments-5)},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/" + strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 85), true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/tags/" + strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 85)},
		{"GET", "/https://api.github.com/repos/o/r/releases/123456789", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/123456789"},
		{"HEAD", "/https://api.github.com/repos/o/r/releases/42", true, true, false, "o", "r", "https://api.github.com/repos/o/r/releases/42"},
		{"GET", "/https://api.github.com/repos/o/r/tags", true, true, false, "o", "r", "https://api.github.com/repos/o/r/tags"},
		{"GET", "/api.github.com/repos/o/r/tags?per_page=50&page=1", true, true, false, "o", "r", "https://api.github.com/repos/o/r/tags?per_page=50&page=1"},
		{"GET", "/https://api.github.com/repos/o/r/releases/latest", false, false, true, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/tags", false, false, true, "", "", ""},
		{"GET", "/https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize/v5.6.0", false, false, true, "", "", ""},
		{"GET", "/https://api.github.com/repos/kubernetes-sigs/kustomize/releases/tags/kustomize%2Fv5.6.0", false, false, true, "", "", ""},
		// Disallowed methods, paths, suffixes, traversal, control chars, and queries
		{"POST", "/https://api.github.com/repos/o/r/releases", true, false, false, "", "", ""},
		{"POST", "/https://api.github.com/repos/o/r/releases/latest", true, false, false, "", "", ""},
		{"DELETE", "/https://api.github.com/repos/o/r/releases/123", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r.git/releases/latest", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r.git/tags", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o%2Fb/r/releases/tags/v1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r%2Fb/releases/tags/v1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/../releases/latest", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/./releases/latest", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/..", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/.", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%2f..", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%2f%2e%2e", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/..%2Fv1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1/../v2", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1/./v2", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/%2Fv1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%2F", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%2F%2Fv2", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1/", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1//v2", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%252Fv2", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%5c", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/%252e%252e", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1%7f", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags" + strings.Repeat("/t", maxReleasePathSegments-4), true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/" + strings.TrimPrefix(strings.Repeat("%2Ft", maxReleasePathSegments-4), "%2F"), true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/" + strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 86), true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/kustomize/v5.6.0?page=1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/0", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/0123", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/-1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/abc", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/issues", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/users/o", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/graphql", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com:443/repos/o/r/releases/latest", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com.evil.test/repos/o/r/releases/latest", true, false, false, "", "", ""},
		{"GET", "/http://api.github.com/repos/o/r/releases/latest", true, false, false, "", "", ""},
		{"GET", "/https://u:p@api.github.com/repos/o/r/releases/latest", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?foo=1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?per_page=abc", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?per_page=0", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?per_page=-5", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?page=1&page=2", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?per_page=10&", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases?per_page=10;page=1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/latest?per_page=1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/tags/v1?page=1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/releases/123?page=1", true, false, false, "", "", ""},
		{"GET", "/https://api.github.com/repos/o/r/tags?unknown=1", true, false, false, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.method+"_"+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			got, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, false, false, false, false, false, tt.allowReleaseMetadata)
			if (err == nil) != tt.ok {
				t.Fatalf("allowReleaseMetadata=%v got=%+v err=%v", tt.allowReleaseMetadata, got, err)
			}
			if tt.wantDisabled && !errors.Is(err, errReleaseMetadataDisabled) {
				t.Fatalf("err=%v, want errReleaseMetadataDisabled", err)
			}
			if !tt.ok && !tt.wantDisabled && errors.Is(err, errFeatureDisabled) {
				t.Fatalf("invalid API path returned errFeatureDisabled: %v", err)
			}
			if tt.ok && (got.Action != actionReleaseMetadata || got.Owner != tt.owner || got.Repo != tt.repo || got.UpstreamURL.String() != tt.wantURL) {
				t.Fatalf("got=%+v url=%q want owner=%q repo=%q url=%q", got, got.UpstreamURL.String(), tt.owner, tt.repo, tt.wantURL)
			}
		})
	}
}

func BenchmarkParseTargetInfoRefs(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		got, err := parseTarget(http.MethodGet, "/https://github.com/octocat/hello-world.git/info/refs", "service=git-upload-pack", false, false, false, false, false, false)
		if err != nil {
			b.Fatal(err)
		}
		benchTargetSink = got
	}
}

func BenchmarkParseTargetUploadPack(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		got, err := parseTarget(http.MethodPost, "/https://github.com/octocat/hello-world.git/git-upload-pack", "", false, false, false, false, false, false)
		if err != nil {
			b.Fatal(err)
		}
		benchTargetSink = got
	}
}

func BenchmarkParseTargetArchiveDisabled(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		got, err := parseTarget(http.MethodGet, "/https://github.com/octocat/hello-world/archive/refs/heads/main.tar.gz", "", false, false, false, false, false, false)
		if err == nil {
			b.Fatalf("expected error, got %+v", got)
		}
		benchTargetSink = got
	}
}
