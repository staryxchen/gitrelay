package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type gitTestHarness struct {
	git     string
	backend string
	env     []string
}

func newGitTestHarness(t *testing.T, extraEnv ...string) *gitTestHarness {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git executable not installed; protocol boundary tests still run")
	}
	env := append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	env = append(env, extraEnv...)
	h := &gitTestHarness{git: git, env: env}
	execDir := strings.TrimSpace(h.run(t, true, "--exec-path"))
	backend := filepath.Join(execDir, "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not installed")
	}
	h.backend = backend
	return h
}

func (h *gitTestHarness) run(t *testing.T, wantOK bool, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.git, args...)
	cmd.Env = h.env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("git %v timed out: %v\n%s", args, ctx.Err(), out)
	}
	if wantOK != (err == nil) {
		t.Fatalf("git %v ok=%v: %v\n%s", args, wantOK, err, out)
	}
	return string(out)
}

func (h *gitTestHarness) commitFile(t *testing.T, dir, name, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	h.run(t, true, "-C", dir, "add", name)
	h.run(t, true, "-C", dir, "-c", "user.name=Gitrelay Test", "-c", "user.email=test@example.invalid",
		"-c", "core.hooksPath="+os.DevNull, "commit", "--no-gpg-sign", "-m", msg)
}

func (h *gitTestHarness) serveGitCGI(w http.ResponseWriter, r *http.Request, root string, extraEnv ...string) {
	env := make([]string, 0, 3+len(extraEnv))
	env = append(env,
		"GIT_PROJECT_ROOT="+root,
		"GIT_HTTP_EXPORT_ALL=1",
		"GIT_PROTOCOL="+r.Header.Get("Git-Protocol"),
	)
	env = append(env, extraEnv...)
	(&cgi.Handler{Path: h.backend, Root: "/", Dir: root, Env: env}).ServeHTTP(w, r)
}

func gitCredentialHelper(user, envKey string) string {
	return fmt.Sprintf(`!f() { if [ "$1" = get ]; then printf "username=%s\npassword=%%s\n" "$%s"; fi; }; f`, user, envKey)
}

func assertNoCredentials(t *testing.T, text, user string, pats ...string) {
	t.Helper()
	for _, pat := range pats {
		for _, secret := range []string{
			pat,
			base64.StdEncoding.EncodeToString([]byte(pat)),
			base64.StdEncoding.EncodeToString([]byte(user + ":" + pat)),
		} {
			if strings.Contains(text, secret) {
				t.Fatal("credential appeared in logs or output")
			}
		}
	}
}

func TestRealGitCloneFetchAndCompatibility(t *testing.T) {
	h := newGitTestHarness(t)
	root, seed := t.TempDir(), t.TempDir()
	bare := filepath.Join(root, "o", "r.git")
	h.run(t, true, "init", "--bare", "--template=", bare)
	h.run(t, true, "init", "--template=", seed)
	h.run(t, true, "-C", seed, "checkout", "-b", "main")
	for i := range 60 {
		h.commitFile(t, seed, "file.txt", fmt.Sprintf("v-%d", i), fmt.Sprintf("commit-%d", i))
		h.run(t, true, "-C", seed, "branch", fmt.Sprintf("branch-with-long-negotiation-name-%03d", i))
	}
	h.run(t, true, "-C", seed, "push", "--all", bare)
	h.run(t, true, "--git-dir="+bare, "symbolic-ref", "HEAD", "refs/heads/main")

	var sawGzipUploadPack atomic.Bool
	var sawPushAttempt atomic.Bool
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("client authorization reached git backend")
		}
		if !strings.HasPrefix(r.URL.Path, "/o/r.git/") {
			t.Errorf("upstream path not canonicalized with .git: %s", r.URL.Path)
		}
		if strings.Contains(r.URL.Path, "git-receive-pack") || strings.Contains(r.URL.RawQuery, "git-receive-pack") {
			sawPushAttempt.Store(true)
		}
		if r.Method == http.MethodPost && r.Header.Get("Content-Encoding") == "gzip" {
			sawGzipUploadPack.Store(true)
		}
		h.serveGitCGI(w, r, root)
	})
	cfg := testConfig()
	cfg.GitRequestBytes = 1 << 20
	proxy := httptest.NewServer(newHandler(cfg, handlerOptions{Client: client}))
	defer proxy.Close()

	for _, tc := range []struct {
		name string
		url  string
		args []string
	}{
		{"with_git_suffix_and_auth_strip", proxy.URL + "/https://github.com/o/r.git", []string{"-c", "http.extraHeader=Authorization: Bearer should-not-leak"}},
		{"without_git_suffix", proxy.URL + "/https://github.com/o/r", nil},
		{"collapsed_single_slash", proxy.URL + "/https:/github.com/o/r", nil},
		{"protocol_v0", proxy.URL + "/https://github.com/o/r", []string{"-c", "protocol.version=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "clone")
			args := append(append([]string(nil), tc.args...), "clone", "--quiet", tc.url, dst)
			h.run(t, true, args...)
			data, err := os.ReadFile(filepath.Join(dst, "file.txt"))
			if err != nil || string(data) != "v-59" {
				t.Fatalf("clone content = %q, err = %v", string(data), err)
			}
		})
	}
	if !sawGzipUploadPack.Load() {
		t.Fatal("expected multi-branch git clone to exercise gzipped POST git-upload-pack")
	}

	fetchClone := filepath.Join(t.TempDir(), "fetch")
	h.run(t, true, "clone", "--quiet", proxy.URL+"/https://github.com/o/r", fetchClone)
	h.commitFile(t, seed, "file.txt", "updated", "commit-update")
	h.run(t, true, "-C", seed, "push", bare, "main")
	h.run(t, true, "-C", fetchClone, "fetch", "origin")
	if content := strings.TrimSpace(h.run(t, true, "-C", fetchClone, "show", "origin/main:file.txt")); content != "updated" {
		t.Fatalf("fetch content = %q, want updated", content)
	}

	h.commitFile(t, fetchClone, "file.txt", "push-attempt", "try-push")
	pushOut := h.run(t, false, "-C", fetchClone, "push", "origin", "HEAD:main")
	if !strings.Contains(pushOut, "git push is disabled on this relay") {
		t.Fatalf("expected disabled push message in git output: %s", pushOut)
	}
	if sawPushAttempt.Load() {
		t.Fatal("git-receive-pack reached upstream backend")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRealGitAuthPassthrough(t *testing.T) {
	const authUser, authPAT, wrongPAT = "x-access-token", "ghp_integration_secret", "ghp_wrong_secret"
	validAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(authUser+":"+authPAT))
	h := newGitTestHarness(t, "TEST_PAT="+authPAT, "TEST_WRONG_PAT="+wrongPAT)
	root, seed := t.TempDir(), t.TempDir()
	bare := filepath.Join(root, "o", "priv.git")
	h.run(t, true, "init", "--bare", "--template=", bare)
	h.run(t, true, "init", "--template=", seed)
	h.run(t, true, "-C", seed, "checkout", "-b", "main")
	h.commitFile(t, seed, "file.txt", "private-v1", "init")
	h.run(t, true, "-C", seed, "push", bare, "HEAD:main")
	h.run(t, true, "--git-dir="+bare, "symbolic-ref", "HEAD", "refs/heads/main")

	var challenges, authedRefs, authedPack, leakedAuth, receivePack atomic.Int64
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "git-receive-pack") || strings.Contains(r.URL.RawQuery, "git-receive-pack") {
			receivePack.Add(1)
			http.Error(w, "no push", http.StatusForbidden)
			return
		}
		auth := r.Header.Get("Authorization")
		if auth != "" {
			leakedAuth.Add(1)
		}
		if auth == validAuth {
			if r.Method == http.MethodGet && r.URL.Path == "/o/priv.git/info/refs" {
				authedRefs.Add(1)
			}
			if r.Method == http.MethodPost && r.URL.Path == "/o/priv.git/git-upload-pack" {
				authedPack.Add(1)
			}
			h.serveGitCGI(w, r, root)
			return
		}
		challenges.Add(1)
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	})
	var proxy *httptest.Server
	t.Cleanup(func() {
		if proxy != nil {
			proxy.Close()
		}
	})
	serve := func(pass bool) *syncBuffer {
		t.Helper()
		if proxy != nil {
			proxy.Close()
		}
		for _, n := range []*atomic.Int64{&challenges, &authedRefs, &authedPack, &leakedAuth, &receivePack} {
			n.Store(0)
		}
		logs := &syncBuffer{}
		cfg := testConfig()
		cfg.AuthPassthrough, cfg.GitRequestBytes = pass, 1<<20
		proxy = httptest.NewServer(newHandler(cfg, handlerOptions{
			Client: client, Logger: slog.New(slog.NewJSONHandler(logs, nil)),
		}))
		return logs
	}
	finish := func(logs *syncBuffer) string {
		t.Helper()
		proxy.Close()
		return logs.String()
	}
	assertRequestLog := func(logs string) {
		t.Helper()
		if !strings.Contains(logs, `"msg":"request"`) {
			t.Fatalf("missing request log: %s", logs)
		}
	}

	logs := serve(true)
	dst := filepath.Join(t.TempDir(), "clone")
	repo := "/https://github.com/o/priv"
	h.run(t, true, "-c", "credential.helper="+gitCredentialHelper(authUser, "TEST_PAT"), "clone", "--quiet", proxy.URL+repo, dst)
	if data, err := os.ReadFile(filepath.Join(dst, "file.txt")); err != nil || string(data) != "private-v1" {
		t.Fatalf("clone content = %q, err = %v", data, err)
	}
	h.commitFile(t, seed, "file.txt", "private-v2", "update")
	h.run(t, true, "-C", seed, "push", bare, "HEAD:main")
	h.run(t, true, "-C", dst, "-c", "credential.helper="+gitCredentialHelper(authUser, "TEST_PAT"), "fetch", "origin")
	if content := strings.TrimSpace(h.run(t, true, "-C", dst, "show", "origin/main:file.txt")); content != "private-v2" {
		t.Fatalf("fetch content = %q, want private-v2", content)
	}
	text := finish(logs)
	if challenges.Load() == 0 || authedRefs.Load() == 0 || authedPack.Load() == 0 {
		t.Fatalf("challenges=%d authedRefs=%d authedPack=%d", challenges.Load(), authedRefs.Load(), authedPack.Load())
	}
	assertNoCredentials(t, text, authUser, authPAT)
	assertRequestLog(text)

	logs = serve(true)
	h.run(t, false, "-c", "credential.helper="+gitCredentialHelper(authUser, "TEST_WRONG_PAT"), "clone", "--quiet", proxy.URL+repo, filepath.Join(t.TempDir(), "wrong"))
	text = finish(logs)
	if leakedAuth.Load() == 0 || authedRefs.Load() != 0 || authedPack.Load() != 0 {
		t.Fatalf("wrong credential leakedAuth=%d authedRefs=%d authedPack=%d", leakedAuth.Load(), authedRefs.Load(), authedPack.Load())
	}
	assertNoCredentials(t, text, authUser, wrongPAT)
	assertRequestLog(text)

	logs = serve(false)
	h.run(t, false, "-c", "credential.helper="+gitCredentialHelper(authUser, "TEST_PAT"), "clone", "--quiet", proxy.URL+repo, filepath.Join(t.TempDir(), "disabled-helper"))
	h.run(t, false, "-c", "http.extraHeader=Authorization: "+validAuth, "clone", "--quiet", proxy.URL+repo, filepath.Join(t.TempDir(), "disabled-header"))
	text = finish(logs)
	if leakedAuth.Load() != 0 || challenges.Load() == 0 {
		t.Fatalf("disabled leakedAuth=%d challenges=%d", leakedAuth.Load(), challenges.Load())
	}
	assertNoCredentials(t, text, authUser, authPAT)
	assertRequestLog(text)

	logs = serve(true)
	h.run(t, true, "-C", dst, "remote", "set-url", "origin", proxy.URL+repo)
	h.commitFile(t, dst, "file.txt", "push-attempt", "try-push")
	pushOut := h.run(t, false, "-C", dst, "-c", "credential.helper="+gitCredentialHelper(authUser, "TEST_PAT"), "push", "origin", "HEAD:main")
	text = finish(logs)
	if receivePack.Load() != 0 || leakedAuth.Load() != 0 ||
		!strings.Contains(pushOut, "git push is disabled on this relay") ||
		!strings.Contains(text, `"status":403`) ||
		!strings.Contains(text, `"error_kind":"feature_disabled"`) {
		t.Fatalf("push receivePack=%d leakedAuth=%d out=%s logs=%s", receivePack.Load(), leakedAuth.Load(), pushOut, text)
	}
	assertNoCredentials(t, text+pushOut, authUser, authPAT)
	assertRequestLog(text)
}

type upstreamHit struct {
	method, path, host, auth string
}

func TestRealGitRedirectRenameAndSecurity(t *testing.T) {
	const authUser, authPAT = "x-access-token", "ghp_redirect_secret"
	validAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(authUser+":"+authPAT))
	h := newGitTestHarness(t, "TEST_PAT="+authPAT)
	root, seed := t.TempDir(), t.TempDir()
	newBare := filepath.Join(root, "neworg", "newrepo.git")
	privBare := filepath.Join(root, "neworg", "priv.git")
	h.run(t, true, "init", "--bare", "--template=", newBare)
	h.run(t, true, "init", "--bare", "--template=", privBare)
	h.run(t, true, "init", "--template=", seed)
	h.run(t, true, "-C", seed, "checkout", "-b", "main")
	h.commitFile(t, seed, "file.txt", "redirect-v1", "init")
	h.run(t, true, "-C", seed, "push", newBare, "HEAD:main")
	h.run(t, true, "-C", seed, "push", privBare, "HEAD:main")
	h.run(t, true, "--git-dir="+newBare, "symbolic-ref", "HEAD", "refs/heads/main")
	h.run(t, true, "--git-dir="+privBare, "symbolic-ref", "HEAD", "refs/heads/main")

	redirects := map[string]struct {
		status int
		loc    string
	}{
		"/oldorg/oldrepo.git/info/refs": {http.StatusMovedPermanently, "https://github.com/neworg/newrepo.git/info/refs?service=git-upload-pack"},
		"/hop1/r.git/info/refs":         {http.StatusMovedPermanently, "https://github.com/hop2/r.git/info/refs?service=git-upload-pack"},
		"/hop2/r.git/info/refs":         {http.StatusFound, "https://github.com/neworg/newrepo.git/info/refs?service=git-upload-pack"},
		"/self/r.git/info/refs":         {http.StatusMovedPermanently, "https://github.com/self/r.git/info/refs?service=git-upload-pack"},
		"/loopa/r.git/info/refs":        {http.StatusFound, "https://github.com/loopb/r.git/info/refs?service=git-upload-pack"},
		"/loopb/r.git/info/refs":        {http.StatusFound, "https://github.com/loopa/r.git/info/refs?service=git-upload-pack"},
		"/evil/r.git/info/refs":         {http.StatusFound, "https://evil.example/offhost/leak.git/info/refs?service=git-upload-pack"},
		"/oldorg/priv.git/info/refs":    {http.StatusMovedPermanently, "https://github.com/neworg/priv.git/info/refs?service=git-upload-pack"},
	}
	var hitMu sync.Mutex
	var hits []upstreamHit
	resetHits := func() {
		hitMu.Lock()
		hits = nil
		hitMu.Unlock()
	}
	snapshot := func() []upstreamHit {
		hitMu.Lock()
		defer hitMu.Unlock()
		out := make([]upstreamHit, len(hits))
		copy(out, hits)
		return out
	}
	client := localUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		hitMu.Lock()
		hits = append(hits, upstreamHit{r.Method, r.URL.Path, r.Host, r.Header.Get("Authorization")})
		hitMu.Unlock()
		if spec, ok := redirects[r.URL.Path]; ok && r.URL.RawQuery == "service=git-upload-pack" {
			w.Header().Set("Location", spec.loc)
			w.WriteHeader(spec.status)
			w.Write([]byte("redirect-body"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/neworg/priv.git/") && r.Header.Get("Authorization") != validAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/neworg/newrepo.git/") || strings.HasPrefix(r.URL.Path, "/neworg/priv.git/") {
			h.serveGitCGI(w, r, root)
			return
		}
		http.NotFound(w, r)
	})
	start := func(t *testing.T, mutate func(*config)) (*httptest.Server, *syncBuffer) {
		t.Helper()
		logs := &syncBuffer{}
		cfg := testConfig()
		cfg.GitRequestBytes = 1 << 20
		if mutate != nil {
			mutate(&cfg)
		}
		proxy := httptest.NewServer(newHandler(cfg, handlerOptions{
			Client: client, Logger: slog.New(slog.NewJSONHandler(logs, nil)),
		}))
		t.Cleanup(proxy.Close)
		return proxy, logs
	}
	assertPosts := func(t *testing.T, repo string) {
		t.Helper()
		got := snapshot()
		posts := 0
		for _, hit := range got {
			if hit.method != http.MethodPost {
				continue
			}
			posts++
			if hit.path != repo || strings.Contains(hit.host, "evil.example") {
				t.Fatalf("POST path=%s host=%s hits=%+v", hit.path, hit.host, got)
			}
		}
		if posts == 0 {
			t.Fatalf("no POST, hits=%+v", got)
		}
	}

	proxy, _ := start(t, nil)
	work := t.TempDir()
	reused := filepath.Join(work, "bare")
	for _, tc := range []struct {
		name, raw string
		gets      []string
	}{
		{"bare", "/https://github.com/oldorg/oldrepo", []string{"/oldorg/oldrepo.git/info/refs"}},
		{"collapsed", "/https:/github.com/oldorg/oldrepo", []string{"/oldorg/oldrepo.git/info/refs"}},
		{"two_hop", "/https://github.com/hop1/r", []string{"/hop1/r.git/info/refs", "/hop2/r.git/info/refs"}},
	} {
		t.Run("clone/"+tc.name, func(t *testing.T) {
			resetHits()
			dst := filepath.Join(work, tc.name)
			h.run(t, true, "clone", "--quiet", proxy.URL+tc.raw, dst)
			data, err := os.ReadFile(filepath.Join(dst, "file.txt"))
			if err != nil || string(data) != "redirect-v1" {
				t.Fatalf("content=%q err=%v", data, err)
			}
			got := snapshot()
			saw := make(map[string]bool, len(got))
			for _, hit := range got {
				if hit.method == http.MethodGet {
					saw[hit.path] = true
				}
			}
			for _, path := range tc.gets {
				if !saw[path] {
					t.Fatalf("missing GET %s hits=%+v", path, got)
				}
			}
			assertPosts(t, "/neworg/newrepo.git/git-upload-pack")
		})
	}

	t.Run("fetch", func(t *testing.T) {
		h.commitFile(t, seed, "file.txt", "redirect-v2", "update")
		h.run(t, true, "-C", seed, "push", newBare, "HEAD:main")
		resetHits()
		h.run(t, true, "-C", reused, "fetch", "origin")
		if content := strings.TrimSpace(h.run(t, true, "-C", reused, "show", "origin/main:file.txt")); content != "redirect-v2" {
			t.Fatalf("fetch content=%q", content)
		}
		assertPosts(t, "/neworg/newrepo.git/git-upload-pack")
	})

	t.Run("self_loop", func(t *testing.T) {
		resetHits()
		loopProxy, logs := start(t, nil)
		out := h.run(t, false, "clone", loopProxy.URL+"/https://github.com/self/r", filepath.Join(t.TempDir(), "self"))
		got := snapshot()
		if len(got) != 1 || got[0].method != http.MethodGet || got[0].path != "/self/r.git/info/refs" {
			t.Fatalf("hits=%+v out=%s", got, out)
		}
		if !strings.Contains(out, "502") || !strings.Contains(logs.String(), `"error_kind":"upstream_redirect_loop"`) {
			t.Fatalf("out=%s logs=%s", out, logs.String())
		}
	})

	t.Run("cycle", func(t *testing.T) {
		resetHits()
		out := h.run(t, false, "clone", proxy.URL+"/https://github.com/loopa/r", filepath.Join(t.TempDir(), "cycle"))
		if !strings.Contains(strings.ToLower(out), "redirect") {
			t.Fatalf("out=%s", out)
		}
		if n := len(snapshot()); n == 0 || n > 25 {
			t.Fatalf("upstream calls=%d out=%s", n, out)
		}
	})

	t.Run("cross_host", func(t *testing.T) {
		resetHits()
		crossProxy, logs := start(t, func(cfg *config) { cfg.AuthPassthrough = true })
		out := h.run(t, false, "-c", "http.extraHeader=Authorization: "+validAuth,
			"clone", crossProxy.URL+"/https://github.com/evil/r", filepath.Join(t.TempDir(), "evil"))
		got := snapshot()
		if len(got) != 1 || got[0].method != http.MethodGet || got[0].path != "/evil/r.git/info/refs" || got[0].auth != validAuth || strings.Contains(got[0].host, "evil.example") {
			t.Fatalf("hits=%+v out=%s", got, out)
		}
		blob := logs.String() + out
		assertNoCredentials(t, blob, authUser, authPAT)
		if strings.Contains(blob, "evil.example") || strings.Contains(blob, "offhost") {
			t.Fatalf("off-host redirect leaked out=%s logs=%s", out, logs.String())
		}
		if !strings.Contains(out, "502") || !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
			t.Fatalf("out=%s logs=%s", out, logs.String())
		}
	})

	t.Run("private_helper", func(t *testing.T) {
		resetHits()
		proxy, logs := start(t, func(cfg *config) { cfg.AuthPassthrough = true })
		dst := filepath.Join(t.TempDir(), "priv")
		h.run(t, true, "-c", "credential.helper="+gitCredentialHelper(authUser, "TEST_PAT"), "clone", "--quiet", proxy.URL+"/https://github.com/oldorg/priv", dst)
		data, err := os.ReadFile(filepath.Join(dst, "file.txt"))
		if err != nil || string(data) != "redirect-v1" {
			t.Fatalf("content=%q err=%v", data, err)
		}
		var sawOld, sawChallenge, sawAuthed bool
		for _, hit := range snapshot() {
			switch {
			case hit.path == "/oldorg/priv.git/info/refs":
				sawOld = true
			case strings.HasPrefix(hit.path, "/neworg/priv.git/") && hit.auth == "":
				sawChallenge = true
			case hit.method == http.MethodPost && hit.path == "/neworg/priv.git/git-upload-pack" && hit.auth == validAuth:
				sawAuthed = true
			}
		}
		if !sawOld || !sawChallenge || !sawAuthed {
			t.Fatalf("hits=%+v", snapshot())
		}
		assertNoCredentials(t, logs.String(), authUser, authPAT)
	})
}

func TestRealGitPush(t *testing.T) {
	const authUser, authPAT, wrongPAT = "x-access-token", "ghp_push_secret", "ghp_push_wrong"
	validAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(authUser+":"+authPAT))
	h := newGitTestHarness(t, "TEST_PAT="+authPAT, "TEST_WRONG_PAT="+wrongPAT)
	root, seed := t.TempDir(), t.TempDir()
	bare := filepath.Join(root, "o", "r.git")
	h.run(t, true, "init", "--bare", "--template=", bare)
	h.run(t, true, "init", "--template=", seed)
	h.run(t, true, "-C", seed, "checkout", "-b", "main")
	h.commitFile(t, seed, "file.txt", "push-v1", "init")
	h.run(t, true, "-C", seed, "push", bare, "HEAD:main")
	h.run(t, true, "--git-dir="+bare, "symbolic-ref", "HEAD", "refs/heads/main")
	rev := func() string {
		t.Helper()
		return strings.TrimSpace(h.run(t, true, "--git-dir="+bare, "rev-parse", "refs/heads/main"))
	}
	pattern := func(n int, step byte) string {
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte(i)*step + 1
		}
		return string(buf)
	}

	type pushHit struct {
		method, path, query, auth, proto string
		clen                             int64
	}
	var hitMu sync.Mutex
	var hits []pushHit
	resetHits := func() {
		hitMu.Lock()
		hits = nil
		hitMu.Unlock()
	}
	snapshot := func() []pushHit {
		hitMu.Lock()
		defer hitMu.Unlock()
		out := make([]pushHit, len(hits))
		copy(out, hits)
		return out
	}
	record := func(r *http.Request) {
		hitMu.Lock()
		hits = append(hits, pushHit{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Proto, r.ContentLength})
		hitMu.Unlock()
	}
	isReceive := func(r *http.Request) bool {
		return strings.Contains(r.URL.Path, "git-receive-pack") || r.URL.RawQuery == "service=git-receive-pack"
	}
	client := http2Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if !isReceive(r) {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != validAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		h.serveGitCGI(w, r, root, "REMOTE_USER=gitrelay")
	})
	redirectClient := http2Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if !isReceive(r) {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			http.Error(w, "unexpected push", http.StatusBadGateway)
			return
		}
		w.Header().Set("Location", "https://github.com/location-sentinel/r.git/info/refs?service=git-receive-pack")
		w.WriteHeader(http.StatusMovedPermanently)
	})

	work := filepath.Join(t.TempDir(), "work")
	h.run(t, true, "clone", "--quiet", bare, work)

	var proxy *httptest.Server
	t.Cleanup(func() {
		if proxy != nil {
			proxy.Close()
		}
	})
	start := func(up *http.Client, max int64) *syncBuffer {
		t.Helper()
		if proxy != nil {
			proxy.Close()
		}
		resetHits()
		logs := &syncBuffer{}
		cfg := testConfig()
		cfg.AuthPassthrough = true
		cfg.EnablePush = true
		cfg.GitRequestBytes = 1 << 20
		cfg.GitPushBytes = max
		proxy = httptest.NewServer(newHandler(cfg, handlerOptions{
			Client: up, Logger: slog.New(slog.NewJSONHandler(logs, nil)),
		}))
		h.run(t, true, "-C", work, "remote", "set-url", "origin", proxy.URL+"/https://github.com/o/r.git")
		return logs
	}
	push := func(ok bool, key string, extra ...string) string {
		t.Helper()
		args := append([]string{"-C", work}, extra...)
		args = append(args, "-c", "credential.helper="+gitCredentialHelper(authUser, key), "push", "origin", "HEAD:main")
		return h.run(t, ok, args...)
	}
	postCount := func() int {
		n := 0
		for _, hit := range snapshot() {
			if hit.method == http.MethodPost {
				n++
			}
		}
		return n
	}

	logs := start(client, 128<<20)
	before := rev()
	h.commitFile(t, work, "file.txt", "push-v2", "small")
	out := push(true, "TEST_PAT")
	if rev() == before {
		t.Fatal("small push did not update the ref")
	}
	var sawChallenge, sawAuthedGet, sawKnownPost, sawHTTP2 bool
	for _, hit := range snapshot() {
		if hit.proto == "HTTP/2.0" {
			sawHTTP2 = true
		}
		if hit.method == http.MethodGet && hit.query == "service=git-receive-pack" && hit.auth == "" {
			sawChallenge = true
		}
		if hit.method == http.MethodGet && hit.query == "service=git-receive-pack" && hit.auth == validAuth {
			sawAuthedGet = true
		}
		if hit.method == http.MethodPost && hit.path == "/o/r.git/git-receive-pack" && hit.clen >= 0 && hit.auth == validAuth {
			sawKnownPost = true
		}
	}
	if !sawChallenge || !sawAuthedGet || !sawKnownPost || !sawHTTP2 || !strings.Contains(logs.String(), `"action":"receive_pack"`) {
		t.Fatalf("hits=%+v logs=%s out=%s", snapshot(), logs.String(), out)
	}
	metricsResp, err := proxy.Client().Get(proxy.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metricsBody, err := io.ReadAll(metricsResp.Body)
	metricsResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if metrics := string(metricsBody); strings.Contains(metrics, "gitrelay_receive_pack_total 0\n") || strings.Contains(metrics, "gitrelay_request_bytes_total 0\n") {
		t.Fatalf("metrics=%s", metrics)
	}
	assertNoCredentials(t, logs.String()+out, authUser, authPAT, wrongPAT)

	before = rev()
	resetHits()
	h.commitFile(t, work, "big.bin", pattern(32<<10, 17), "chunked")
	out = push(true, "TEST_PAT", "-c", "http.postBuffer=4096")
	if rev() == before {
		t.Fatal("chunked push did not update the ref")
	}
	sawChunked := false
	for _, hit := range snapshot() {
		if hit.method == http.MethodPost && hit.clen < 0 && hit.proto == "HTTP/2.0" {
			sawChunked = true
		}
	}
	if !sawChunked {
		t.Fatalf("expected chunked HTTP/2 POST, hits=%+v out=%s", snapshot(), out)
	}
	assertNoCredentials(t, logs.String()+out, authUser, authPAT, wrongPAT)

	before = rev()
	resetHits()
	h.commitFile(t, work, "file.txt", "wrong-pat", "wrong")
	out = push(false, "TEST_WRONG_PAT")
	if rev() != before || !strings.Contains(logs.String(), `"status":401`) {
		t.Fatalf("rev changed=%v out=%s logs=%s", rev() != before, out, logs.String())
	}
	assertNoCredentials(t, logs.String()+out, authUser, authPAT, wrongPAT)

	logs = start(client, 256)
	before = rev()
	h.commitFile(t, work, "medium.bin", pattern(4096, 31), "known-too-big")
	out = push(false, "TEST_PAT", "-c", "http.postBuffer=1048576")
	if rev() != before || postCount() != 0 || !strings.Contains(logs.String(), `"status":413`) || !strings.Contains(logs.String(), `"error_kind":"body_too_large"`) {
		t.Fatalf("posts=%d out=%s logs=%s", postCount(), out, logs.String())
	}
	assertNoCredentials(t, logs.String()+out, authUser, authPAT, wrongPAT)

	before = rev()
	resetHits()
	h.commitFile(t, work, "chunked.bin", pattern(16<<10, 13), "chunked-too-big")
	out = push(false, "TEST_PAT", "-c", "http.postBuffer=2048")
	if rev() != before || !strings.Contains(logs.String(), `"error_kind":"body_too_large"`) {
		t.Fatalf("out=%s logs=%s", out, logs.String())
	}
	assertNoCredentials(t, logs.String()+out, authUser, authPAT, wrongPAT)

	logs = start(redirectClient, 128<<20)
	before = rev()
	out = push(false, "TEST_PAT")
	blob := logs.String() + out
	if rev() != before || postCount() != 0 || strings.Contains(blob, "location-sentinel") || !strings.Contains(logs.String(), `"status":502`) || !strings.Contains(logs.String(), `"error_kind":"upstream_redirect"`) {
		t.Fatalf("posts=%d out=%s logs=%s", postCount(), out, logs.String())
	}
	assertNoCredentials(t, blob, authUser, authPAT, wrongPAT)
}
