package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	copyBufSize               = 32 << 10
	gitFlushInterval          = 50 * time.Millisecond
	lfsBatchReadTimeout       = 10 * time.Second
	gitBodyReadTimeout        = 10 * time.Second
	gitUploadPackMaxDuration  = 5 * time.Minute
	gitReceivePackMaxDuration = 15 * time.Minute
	gitBodyMinBytesPerSec     = 1024
	maxLFSBatchReadSlots      = 16
)

var copyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, copyBufSize)
		return &buf
	},
}

type handlerOptions struct {
	Client                    *http.Client
	Logger                    *slog.Logger
	Now                       func() time.Time
	LFSBatchReadTimeout       time.Duration
	GitBodyReadTimeout        time.Duration
	GitUploadPackMaxDuration  time.Duration
	GitReceivePackMaxDuration time.Duration
	GitBodyMinBytesPerSec     int64
}

type counters struct {
	requests            atomic.Int64
	infoRefs            atomic.Int64
	uploadPack          atomic.Int64
	receivePack         atomic.Int64
	releaseDownloads    atomic.Int64
	archiveDownloads    atomic.Int64
	rawDownloads        atomic.Int64
	lfsBatch            atomic.Int64
	lfsDownloads        atomic.Int64
	releaseMetadata     atomic.Int64
	reqBytes            atomic.Int64
	respBytes           atomic.Int64
	upstreamErrors      atomic.Int64
	clientAborts        atomic.Int64
	rejectedRateLimit   atomic.Int64
	rejectedConcurrency atomic.Int64
	rejectedMethod      atomic.Int64
	rejectedRepoPolicy  atomic.Int64
}

type handler struct {
	cfg                       config
	client                    *http.Client
	log                       *slog.Logger
	now                       func() time.Time
	lfsBatchReadTimeout       time.Duration
	gitBodyReadTimeout        time.Duration
	gitUploadPackMaxDuration  time.Duration
	gitReceivePackMaxDuration time.Duration
	gitBodyMinBytesPerSec     int64
	landingBody               string
	started                   time.Time
	slots                     chan struct{}
	lfsReadSlots              chan struct{}
	stats                     counters
	mu                        sync.Mutex
	tokens                    float64
	last                      time.Time
}

func newHandler(cfg config, opts handlerOptions) *handler {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	readTimeout := opts.LFSBatchReadTimeout
	if readTimeout <= 0 {
		readTimeout = lfsBatchReadTimeout
	}
	gitReadTimeout := opts.GitBodyReadTimeout
	if gitReadTimeout <= 0 {
		gitReadTimeout = gitBodyReadTimeout
	}
	uploadPackMaxDuration := opts.GitUploadPackMaxDuration
	if uploadPackMaxDuration <= 0 {
		uploadPackMaxDuration = gitUploadPackMaxDuration
	}
	receivePackMaxDuration := opts.GitReceivePackMaxDuration
	if receivePackMaxDuration <= 0 {
		receivePackMaxDuration = gitReceivePackMaxDuration
	}
	minBytesPerSec := opts.GitBodyMinBytesPerSec
	if minBytesPerSec <= 0 {
		minBytesPerSec = gitBodyMinBytesPerSec
	}
	started := nowFn()
	return &handler{
		cfg:                       cfg,
		client:                    opts.Client,
		log:                       log,
		now:                       nowFn,
		lfsBatchReadTimeout:       readTimeout,
		gitBodyReadTimeout:        gitReadTimeout,
		gitUploadPackMaxDuration:  uploadPackMaxDuration,
		gitReceivePackMaxDuration: receivePackMaxDuration,
		gitBodyMinBytesPerSec:     minBytesPerSec,
		landingBody:               renderLandingPage(cfg),
		started:                   started,
		slots:                     make(chan struct{}, cfg.Concurrency),
		lfsReadSlots:              make(chan struct{}, min(cfg.Concurrency, maxLFSBatchReadSlots)),
		tokens:                    float64(cfg.Burst),
		last:                      started,
	}
}

func (h *handler) gitBodyMaxDuration(action gitAction) time.Duration {
	if action == actionReceivePack {
		return h.gitReceivePackMaxDuration
	}
	return h.gitUploadPackMaxDuration
}

func (h *handler) allow() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	h.tokens += now.Sub(h.last).Seconds() * float64(h.cfg.RequestsPerSec)
	h.tokens = min(h.tokens, float64(h.cfg.Burst))
	h.last = now
	if h.tokens < 1 {
		return false
	}
	h.tokens--
	return true
}

type responseLog struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *responseLog) WriteHeader(code int) {
	if w.status == 0 {
		w.Header().Set("Cache-Control", "private, no-store")
		w.status = code
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *responseLog) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *responseLog) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type idleTimeoutReader struct {
	r              io.Reader
	rc             *http.ResponseController
	timeout        time.Duration
	maxDuration    time.Duration
	minBytesPerSec int64
	now            func() time.Time
	started        time.Time
	hardDeadline   time.Time
	windowStart    time.Time
	windowBytes    int64
	deadlineSet    atomic.Bool
	timedOut       atomic.Bool
	unsupported    atomic.Bool
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	now := r.now()
	if r.started.IsZero() {
		r.started = now
		r.windowStart = now
		if r.maxDuration > 0 {
			r.hardDeadline = now.Add(r.maxDuration)
		}
	}
	if !r.hardDeadline.IsZero() && !now.Before(r.hardDeadline) {
		r.timedOut.Store(true)
		return 0, os.ErrDeadlineExceeded
	}
	var deadline time.Time
	if r.timeout > 0 {
		deadline = now.Add(r.timeout)
	}
	if !r.hardDeadline.IsZero() && (deadline.IsZero() || r.hardDeadline.Before(deadline)) {
		deadline = r.hardDeadline
	}
	if !deadline.IsZero() && !r.unsupported.Load() {
		if err := r.rc.SetReadDeadline(deadline); err == nil {
			r.deadlineSet.Store(true)
		} else if errors.Is(err, http.ErrNotSupported) {
			r.unsupported.Store(true)
		}
	}
	n, err := r.r.Read(p)
	if err != nil {
		if errors.Is(err, io.EOF) {
			r.clear()
		} else if isReadTimeoutError(err) {
			r.timedOut.Store(true)
		}
		return n, err
	}
	now = r.now()
	if !r.hardDeadline.IsZero() && !now.Before(r.hardDeadline) {
		r.timedOut.Store(true)
		return 0, os.ErrDeadlineExceeded
	}
	if r.minBytesPerSec > 0 && r.timeout > 0 {
		r.windowBytes += int64(n)
		if now.Sub(r.started) >= 2*r.timeout {
			windowElapsed := now.Sub(r.windowStart)
			if windowElapsed >= r.timeout {
				if float64(r.windowBytes) < float64(r.minBytesPerSec)*windowElapsed.Seconds() {
					r.timedOut.Store(true)
					return 0, os.ErrDeadlineExceeded
				}
				r.windowStart = now
				r.windowBytes = 0
			}
		}
	}
	return n, nil
}

func (r *idleTimeoutReader) clear() {
	if !r.timedOut.Load() && r.deadlineSet.Swap(false) {
		_ = r.rc.SetReadDeadline(time.Time{})
	}
}

func mustUpstreamRequest(ctx context.Context, method, rawURL string, body io.Reader) *http.Request {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		panic(err)
	}
	return req
}

func formatByteLimit(limit int64) string {
	const mib = 1 << 20
	if limit%mib == 0 {
		return fmt.Sprintf("%d MiB, %d bytes", limit/mib, limit)
	}
	return fmt.Sprintf("%.2f MiB, %d bytes", float64(limit)/float64(mib), limit)
}

func isTLSError(err error) bool {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return true
	}
	if _, ok := errors.AsType[tls.AlertError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*tls.ECHRejectionError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.SystemRootsError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.ConstraintViolationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.InsecureAlgorithmError](err); ok {
		return true
	}
	return false
}

func classifyUpstreamError(err error) string {
	if err == nil {
		return "unknown"
	}
	unwrapped := err
	for {
		urlErr, ok := errors.AsType[*url.Error](unwrapped)
		if !ok || urlErr.Err == nil {
			break
		}
		unwrapped = urlErr.Err
	}
	switch {
	case errors.Is(unwrapped, errNonPublicIP):
		return "non_public_ip"
	case errors.Is(unwrapped, errInvalidDialAddr):
		return "invalid_dial_addr"
	case errors.Is(unwrapped, errDNSNoAddrs):
		return "dns_no_addrs"
	case errors.Is(unwrapped, context.DeadlineExceeded):
		return "timeout"
	}
	if netErr, ok := errors.AsType[net.Error](unwrapped); ok && netErr.Timeout() {
		return "timeout"
	}
	if _, ok := errors.AsType[*net.DNSError](unwrapped); ok {
		return "dns"
	}
	if isTLSError(unwrapped) {
		return "tls"
	}
	if opErr, ok := errors.AsType[*net.OpError](unwrapped); ok {
		if opErr.Op == "dial" {
			return "dial"
		}
		return "network"
	}
	if errors.Is(unwrapped, io.EOF) || errors.Is(unwrapped, io.ErrUnexpectedEOF) {
		return "eof"
	}
	return fmt.Sprintf("%T", unwrapped)
}

func redirectErrorDetails(err error) (errorKind, message string, ok bool) {
	switch {
	case errors.Is(err, errRedirectLoop):
		return "upstream_redirect_loop", errRedirectLoop.Error(), true
	case errors.Is(err, errRedirectLimit):
		return "upstream_redirect_limit", errRedirectLimit.Error(), true
	case errors.Is(err, errUnsupportedRedirect):
		return "upstream_redirect", errUnsupportedRedirect.Error(), true
	default:
		return "", "", false
	}
}

func isReadTimeoutError(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

func (h *handler) readLFSBatchBody(w http.ResponseWriter, r *http.Request) ([]byte, *countingReader, string, bool) {
	select {
	case h.lfsReadSlots <- struct{}{}:
		defer func() { <-h.lfsReadSlots }()
	default:
		h.stats.rejectedConcurrency.Add(1)
		w.Header().Set("Retry-After", "1")
		writeLFSBatchError(w, "concurrent request limit exceeded", http.StatusTooManyRequests)
		return nil, nil, "concurrency_limited", false
	}
	reqCounter := &countingReader{r: http.MaxBytesReader(w, r.Body, lfsBatchMaxRequestBytes)}
	rc := http.NewResponseController(w)
	deadlineSet := rc.SetReadDeadline(h.now().Add(h.lfsBatchReadTimeout)) == nil
	reqBody, readErr := io.ReadAll(reqCounter)
	if readErr == nil && deadlineSet {
		_ = rc.SetReadDeadline(time.Time{})
	}
	if readErr != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](readErr); ok {
			writeLFSBatchError(w, fmt.Sprintf("git lfs batch request body too large (limit: %s)", formatByteLimit(lfsBatchMaxRequestBytes)), http.StatusRequestEntityTooLarge)
			return nil, reqCounter, "body_too_large", false
		}
		if isReadTimeoutError(readErr) {
			w.Header().Set("Connection", "close")
			writeLFSBatchError(w, "git lfs batch request body read timed out", http.StatusRequestTimeout)
			return nil, reqCounter, "request_timeout", false
		}
		if r.Context().Err() != nil {
			h.stats.clientAborts.Add(1)
			return nil, reqCounter, "client_abort", false
		}
		writeLFSBatchError(w, "failed to read git lfs batch request", http.StatusBadRequest)
		return nil, reqCounter, "invalid_lfs_request", false
	}
	canonicalBody, reqErr := parseLFSBatchRequest(reqBody)
	if reqErr != nil {
		if errors.Is(reqErr, errLFSUploadDisabled) {
			writeLFSBatchError(w, errLFSUploadDisabled.Error(), http.StatusForbidden)
			return nil, reqCounter, "feature_disabled", false
		}
		writeLFSBatchError(w, reqErr.Error(), http.StatusBadRequest)
		return nil, reqCounter, "invalid_lfs_request", false
	}
	return canonicalBody, reqCounter, "", true
}

func writeTargetError(w http.ResponseWriter, action gitAction, msg string, status int) {
	if action == actionLFSBatch {
		writeLFSBatchError(w, msg, status)
		return
	}
	http.Error(w, msg, status)
}

func writeRateLimitError(w http.ResponseWriter, r *http.Request, msg string) {
	w.Header().Set("Retry-After", "1")
	if isLFSBatchRoute(r) {
		writeLFSBatchError(w, msg, http.StatusTooManyRequests)
		return
	}
	http.Error(w, msg, http.StatusTooManyRequests)
}

func (h *handler) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	w := &responseLog{ResponseWriter: out}
	start := h.now()
	h.stats.requests.Add(1)
	var (
		action     string
		repo       string
		errorKind  string
		upstreamMS int64
		reqCounter *countingReader
	)
	defer func() {
		var reqBytes int64
		if reqCounter != nil {
			reqBytes = reqCounter.n
			h.stats.reqBytes.Add(reqBytes)
		}
		h.stats.respBytes.Add(w.bytes)
		attrs := []any{
			"method", r.Method,
			"status", w.status,
			"req_bytes", reqBytes,
			"resp_bytes", w.bytes,
			"duration_ms", h.now().Sub(start).Milliseconds(),
		}
		if action != "" {
			attrs = append(attrs, "action", action, "repo", repo, "upstream_ms", upstreamMS)
		}
		if errorKind != "" {
			attrs = append(attrs, "error_kind", errorKind)
		}
		h.log.Info("request", attrs...)
	}()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
		if r.Method != http.MethodGet {
			h.stats.rejectedMethod.Add(1)
			errorKind = "method_not_allowed"
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			io.WriteString(w, "ok\n")
			return
		}
		h.metrics(w)
		return
	}
	if allow, rejected := h.checkMethod(r); rejected {
		h.stats.rejectedMethod.Add(1)
		errorKind = "method_not_allowed"
		w.Header().Set("Allow", allow)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.allow() {
		h.stats.rejectedRateLimit.Add(1)
		errorKind = "rate_limited"
		writeRateLimitError(w, r, "request rate exceeded")
		return
	}
	if h.cfg.EnableLandingPage && r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.RawQuery == "" && !r.URL.ForceQuery {
		if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
			errorKind = "unexpected_body"
			http.Error(w, "request body is not supported", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, h.landingBody)
		return
	}
	target, err := parseTarget(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, h.cfg.EnablePush, h.cfg.EnableReleaseDownload, h.cfg.EnableArchiveDownload, h.cfg.EnableRawDownload, h.cfg.EnableLFS, h.cfg.EnableReleaseMetadata)
	if err != nil {
		var methodErr methodNotAllowedError
		if errors.As(err, &methodErr) {
			h.stats.rejectedMethod.Add(1)
			errorKind = "method_not_allowed"
			w.Header().Set("Allow", methodErr.allow)
			http.Error(w, methodErr.Error(), http.StatusMethodNotAllowed)
			return
		}
		if errors.Is(err, errFeatureDisabled) {
			errorKind = "feature_disabled"
			if errors.Is(err, errLFSDisabled) {
				writeLFSBatchError(w, err.Error(), http.StatusForbidden)
				return
			}
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		errorKind = "invalid_target"
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if target.Owner != "" && target.Repo != "" {
		repo = target.Owner + "/" + target.Repo
	}
	action = target.Action.logName()
	if target.Owner != "" && target.Repo != "" && !h.cfg.RepoPolicy.allow(target.Owner, target.Repo) {
		h.stats.rejectedRepoPolicy.Add(1)
		errorKind = "repo_not_allowed"
		writeTargetError(w, target.Action, "repository not allowed", http.StatusForbidden)
		return
	}
	switch target.Action {
	case actionUploadPackRefs, actionReceivePackRefs:
		h.stats.infoRefs.Add(1)
	case actionUploadPack:
		h.stats.uploadPack.Add(1)
	case actionReceivePack:
		h.stats.receivePack.Add(1)
	case actionReleaseDownload:
		h.stats.releaseDownloads.Add(1)
	case actionArchiveDownload:
		h.stats.archiveDownloads.Add(1)
	case actionRawDownload:
		h.stats.rawDownloads.Add(1)
	case actionLFSBatch:
		h.stats.lfsBatch.Add(1)
	case actionLFSObjectDownload:
		h.stats.lfsDownloads.Add(1)
	case actionReleaseMetadata:
		h.stats.releaseMetadata.Add(1)
	}
	if !target.Action.hasRequestBody() && (r.ContentLength > 0 || len(r.TransferEncoding) > 0) {
		errorKind = "unexpected_body"
		http.Error(w, "request body is not supported", http.StatusBadRequest)
		return
	}
	var (
		body         io.Reader
		bodyBytes    int64 = -1
		bodyDeadline *idleTimeoutReader
	)
	if target.Action == actionLFSBatch {
		if !isValidLFSBatchRequestMedia(r.Header.Get("Content-Type"), r.Header.Get("Content-Encoding")) {
			errorKind = "unsupported_media_type"
			writeLFSBatchError(w, "expected uncompressed git-lfs json request", http.StatusUnsupportedMediaType)
			return
		}
		if r.ContentLength > lfsBatchMaxRequestBytes {
			errorKind = "body_too_large"
			writeLFSBatchError(w, fmt.Sprintf("git lfs batch request body too large (limit: %s)", formatByteLimit(lfsBatchMaxRequestBytes)), http.StatusRequestEntityTooLarge)
			return
		}
		var canonicalBody []byte
		var ok bool
		canonicalBody, reqCounter, errorKind, ok = h.readLFSBatchBody(w, r)
		if !ok {
			return
		}
		body = bytes.NewReader(canonicalBody)
		bodyBytes = int64(len(canonicalBody))
	} else if target.Action.hasRequestBody() {
		ce := r.Header.Get("Content-Encoding")
		if r.Header.Get("Content-Type") != target.Action.requestContentType() ||
			(ce != "" && !strings.EqualFold(ce, "gzip")) {
			errorKind = "unsupported_media_type"
			http.Error(w, "expected "+target.Action.expectedRequestLabel()+" request (identity or gzip)", http.StatusUnsupportedMediaType)
			return
		}
		limit := target.Action.maxRequestBytes(h.cfg)
		if r.ContentLength > limit {
			errorKind = "body_too_large"
			http.Error(w, fmt.Sprintf("git request body too large (limit: %s)", formatByteLimit(limit)), http.StatusRequestEntityTooLarge)
			return
		}
		bodyDeadline = &idleTimeoutReader{
			r:              http.MaxBytesReader(w, r.Body, limit),
			rc:             http.NewResponseController(w),
			timeout:        h.gitBodyReadTimeout,
			maxDuration:    h.gitBodyMaxDuration(target.Action),
			minBytesPerSec: h.gitBodyMinBytesPerSec,
			now:            h.now,
		}
		defer bodyDeadline.clear()
		reqCounter = &countingReader{r: bodyDeadline}
		body = reqCounter
		bodyBytes = r.ContentLength
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		h.stats.rejectedConcurrency.Add(1)
		errorKind = "concurrency_limited"
		w.Header().Set("Retry-After", "1")
		writeTargetError(w, target.Action, "concurrent request limit exceeded", http.StatusTooManyRequests)
		return
	}
	var resp *http.Response
	if target.Action.isPublicDownload() {
		resp, err = h.doPublicDownloadRequest(r, target, &upstreamMS)
	} else {
		up := mustUpstreamRequest(r.Context(), r.Method, target.UpstreamURL.String(), body)
		up.Header = forwardHeaders(r.Header, target.Action, target.UpstreamURL, h.cfg.AuthPassthrough)
		if target.Action.hasRequestBody() {
			up.ContentLength = bodyBytes
		}
		upstreamStart := h.now()
		resp, err = h.client.Do(up)
		upstreamMS = h.now().Sub(upstreamStart).Milliseconds()
	}
	if err != nil {
		if kind, msg, ok := redirectErrorDetails(err); ok {
			h.stats.upstreamErrors.Add(1)
			errorKind = kind
			writeTargetError(w, target.Action, msg, http.StatusBadGateway)
			return
		}
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			errorKind = "body_too_large"
			limit := target.Action.maxRequestBytes(h.cfg)
			writeTargetError(w, target.Action, fmt.Sprintf("git request body too large (limit: %s)", formatByteLimit(limit)), http.StatusRequestEntityTooLarge)
			return
		}
		if bodyDeadline != nil && bodyDeadline.timedOut.Load() {
			errorKind = "request_timeout"
			w.Header().Set("Connection", "close")
			writeTargetError(w, target.Action, "git request body read timed out", http.StatusRequestTimeout)
			return
		}
		if r.Context().Err() != nil {
			h.stats.clientAborts.Add(1)
			errorKind = "client_abort"
			return
		}
		h.stats.upstreamErrors.Add(1)
		errorKind = "upstream_error"
		status := http.StatusBadGateway
		msg := "upstream request failed"
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
			errorKind = "upstream_timeout"
			status = http.StatusGatewayTimeout
			msg = "upstream request timed out"
		}
		h.log.Error("upstream request failed", "action", action, "repo", repo,
			"error_kind", errorKind, "error_type", classifyUpstreamError(err))
		writeTargetError(w, target.Action, msg, status)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		h.stats.upstreamErrors.Add(1)
		errorKind = "upstream_5xx"
		h.log.Warn("upstream error response", "action", action, "repo", repo, "status", resp.StatusCode)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 &&
		!((target.Action == actionReleaseMetadata || target.Action.isObjectDownload()) && resp.StatusCode == http.StatusNotModified && len(resp.Header.Values("Location")) == 0) {
		next, redirErr := parseRedirectTarget(target, resp.StatusCode, resp.Header.Values("Location"), h.cfg.RepoPolicy)
		if redirErr != nil {
			h.stats.upstreamErrors.Add(1)
			kind, msg, _ := redirectErrorDetails(redirErr)
			errorKind = kind
			writeTargetError(w, target.Action, msg, http.StatusBadGateway)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		w.Header().Set("Location", next.RelayPath())
		w.WriteHeader(resp.StatusCode)
		return
	}
	if !h.cfg.AuthPassthrough && !target.Action.isObjectDownload() && target.Action != actionReleaseMetadata && resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		errorKind = "feature_disabled"
		writeTargetError(w, target.Action, errAuthPassthroughDisabled.Error(), http.StatusForbidden)
		return
	}
	if target.Action == actionLFSBatch && resp.StatusCode == http.StatusOK {
		if ce := resp.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
			h.stats.upstreamErrors.Add(1)
			errorKind = "invalid_lfs_response"
			writeLFSBatchError(w, errInvalidLFSResponse.Error(), http.StatusBadGateway)
			return
		}
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, lfsBatchMaxResponseBytes+1))
		if readErr != nil {
			if r.Context().Err() != nil {
				h.stats.clientAborts.Add(1)
				errorKind = "client_abort"
				return
			}
			h.stats.upstreamErrors.Add(1)
			errorKind = "upstream_error"
			writeLFSBatchError(w, "upstream request failed", http.StatusBadGateway)
			return
		}
		if int64(len(respBody)) > lfsBatchMaxResponseBytes {
			h.stats.upstreamErrors.Add(1)
			errorKind = "lfs_response_too_large"
			writeLFSBatchError(w, "upstream lfs batch response too large", http.StatusBadGateway)
			return
		}
		if resp.ContentLength >= 0 && int64(len(respBody)) != resp.ContentLength {
			h.stats.upstreamErrors.Add(1)
			errorKind = "stream_interrupted"
			writeLFSBatchError(w, "upstream request failed", http.StatusBadGateway)
			return
		}
		rewritten, rewriteErr := rewriteLFSBatchResponse(lfsRewriteScheme(r), r.Host, target.Owner, target.Repo, h.cfg.RepoPolicy, respBody)
		if rewriteErr != nil {
			h.stats.upstreamErrors.Add(1)
			if errors.Is(rewriteErr, errInvalidLFSHref) {
				errorKind = "invalid_lfs_href"
			} else {
				errorKind = "invalid_lfs_response"
			}
			writeLFSBatchError(w, rewriteErr.Error(), http.StatusBadGateway)
			return
		}
		copyResponseHeaders(w.Header(), resp.Header, resp.StatusCode, target.Action, h.cfg.AuthPassthrough)
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", lfsBatchMediaType)
		}
		w.Header().Del("Content-Encoding")
		w.Header().Set("Content-Length", strconv.Itoa(len(rewritten)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rewritten)
		return
	}
	if target.Action == actionReleaseMetadata && resp.ContentLength > releaseMetadataMaxResponseBytes {
		h.stats.upstreamErrors.Add(1)
		errorKind = "release_metadata_too_large"
		http.Error(w, "upstream release metadata response too large", http.StatusBadGateway)
		return
	}
	copyResponseHeaders(w.Header(), resp.Header, resp.StatusCode, target.Action, h.cfg.AuthPassthrough)
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead || ((target.Action == actionReleaseMetadata || target.Action.isObjectDownload()) && resp.StatusCode == http.StatusNotModified) {
		return
	}
	bufp := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bufp)
	flushInterval := gitFlushInterval
	if target.Action.isObjectDownload() || target.Action == actionReleaseMetadata {
		flushInterval = 0
	}
	writer := &flushWriter{
		dst:       w,
		rc:        http.NewResponseController(w),
		threshold: copyBufSize,
		interval:  flushInterval,
		now:       h.now,
	}
	var src io.Reader = resp.Body
	if target.Action == actionReleaseMetadata {
		src = io.LimitReader(resp.Body, releaseMetadataMaxResponseBytes)
	}
	n, copyErr := io.CopyBuffer(writer, src, *bufp)
	releaseMetadataOverflow := false
	if copyErr == nil && target.Action == actionReleaseMetadata && n == releaseMetadataMaxResponseBytes {
		var extra [1]byte
		extraN, extraErr := resp.Body.Read(extra[:])
		if extraN > 0 {
			releaseMetadataOverflow = true
		} else if extraErr != nil && !errors.Is(extraErr, io.EOF) {
			copyErr = extraErr
		}
	}
	if copyErr == nil && !releaseMetadataOverflow {
		copyErr = writer.Flush()
	}
	complete := copyErr == nil && !releaseMetadataOverflow && r.Context().Err() == nil &&
		(resp.ContentLength < 0 || n == resp.ContentLength)
	if !complete {
		if r.Context().Err() != nil {
			h.stats.clientAborts.Add(1)
			errorKind = "client_abort"
		} else if releaseMetadataOverflow {
			h.stats.upstreamErrors.Add(1)
			errorKind = "release_metadata_too_large"
			h.log.Error("release metadata response exceeded limit", "action", action, "repo", repo, "bytes", n)
		} else {
			h.stats.upstreamErrors.Add(1)
			errorKind = "stream_interrupted"
			h.log.Error("stream interrupted", "action", action, "repo", repo, "bytes", n)
		}
		panic(http.ErrAbortHandler)
	}
}

type flushWriter struct {
	dst       io.Writer
	rc        *http.ResponseController
	threshold int
	interval  time.Duration
	now       func() time.Time
	pending   int
	flushed   bool
	lastFlush time.Time
}

func (w *flushWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if err != nil || n == 0 {
		return n, err
	}
	w.pending += n
	shouldFlush := !w.flushed || (w.threshold > 0 && w.pending >= w.threshold)
	var now time.Time
	if !shouldFlush && w.interval > 0 {
		now = w.now()
		shouldFlush = now.Sub(w.lastFlush) >= w.interval
	}
	if shouldFlush {
		if err := w.flush(now); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (w *flushWriter) Flush() error {
	if w.pending == 0 {
		return nil
	}
	return w.flush(time.Time{})
}

func (w *flushWriter) flush(now time.Time) error {
	if err := w.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	w.pending = 0
	w.flushed = true
	if w.interval > 0 {
		if now.IsZero() {
			now = w.now()
		}
		w.lastFlush = now
	}
	return nil
}

func firstForwardedProto(values []string) string {
	for _, v := range values {
		for token := range strings.SplitSeq(v, ",") {
			if proto := strings.TrimSpace(token); proto != "" {
				return proto
			}
		}
	}
	return ""
}

func lfsRewriteScheme(r *http.Request) string {
	if r.TLS != nil || !isLoopbackRequestHost(r.Host) {
		return "https"
	}
	if strings.EqualFold(firstForwardedProto(r.Header.Values("X-Forwarded-Proto")), "https") {
		return "https"
	}
	return "http"
}

func isPublicDownloadRoute(escapedPath, segment string) bool {
	raw := normalizeUpstreamPrefix(escapedPath)
	rest, ok := cutPrefixFold(raw, "https://"+allowedUpstreamHost+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) >= 3 && parts[2] == segment
}

func isLFSBatchRoute(r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.RawQuery != "" {
		return false
	}
	raw := normalizeUpstreamPrefix(r.URL.EscapedPath())
	rest, ok := cutPrefixFold(raw, "https://"+allowedUpstreamHost+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 6 &&
		parts[0] != "" &&
		parts[1] != "" &&
		parts[2] == "info" &&
		parts[3] == "lfs" &&
		parts[4] == "objects" &&
		parts[5] == "batch"
}

func isRawDownloadRoute(escapedPath string) bool {
	if isPublicDownloadRoute(escapedPath, "raw") || isPublicDownloadRoute(escapedPath, "blob") {
		return true
	}
	raw := normalizeUpstreamPrefix(escapedPath)
	_, ok := cutPrefixFold(raw, "https://"+rawUpstreamHost+"/")
	return ok
}

func isReleaseMetadataRoute(escapedPath string) bool {
	raw := normalizeUpstreamPrefix(escapedPath)
	rest, ok := cutPrefixFold(raw, "https://"+apiUpstreamHost+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) >= 4 && parts[0] == "repos" && (parts[3] == "releases" || parts[3] == "tags")
}

func (h *handler) checkMethod(r *http.Request) (string, bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodPost {
		return "", false
	}
	if !h.cfg.EnableReleaseDownload && !h.cfg.EnableArchiveDownload && !h.cfg.EnableRawDownload && !h.cfg.EnableReleaseMetadata {
		return "GET, POST", true
	}
	if r.Method != http.MethodHead {
		return "GET, HEAD, POST", true
	}
	if (h.cfg.EnableReleaseDownload && isPublicDownloadRoute(r.URL.EscapedPath(), "releases")) ||
		(h.cfg.EnableArchiveDownload && isPublicDownloadRoute(r.URL.EscapedPath(), "archive")) ||
		(h.cfg.EnableRawDownload && isRawDownloadRoute(r.URL.EscapedPath())) ||
		(h.cfg.EnableReleaseMetadata && isReleaseMetadataRoute(r.URL.EscapedPath())) {
		return "", false
	}
	return "GET, POST", true
}

func (h *handler) doPublicDownloadRequest(r *http.Request, t target, upstreamMS *int64) (*http.Response, error) {
	current := t.UpstreamURL
	for hops := 0; ; hops++ {
		up := mustUpstreamRequest(r.Context(), r.Method, current.String(), nil)
		up.Header = forwardHeaders(r.Header, t.Action, current, false)
		hopStart := h.now()
		resp, err := h.client.Do(up)
		*upstreamMS += h.now().Sub(hopStart).Milliseconds()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 ||
			(resp.StatusCode == http.StatusNotModified && len(resp.Header.Values("Location")) == 0) {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
		if hops >= maxDownloadRedirects {
			return nil, errRedirectLimit
		}
		next, redirErr := parseDownloadRedirectTarget(t.Action, current, resp.StatusCode, resp.Header.Values("Location"), h.cfg.RepoPolicy)
		if redirErr != nil {
			return nil, redirErr
		}
		current = next
	}
}

func forwardHeaders(src http.Header, action gitAction, upstream *url.URL, allowAuth bool) http.Header {
	h := make(http.Header)
	copyHeader := func(name string) {
		for _, v := range src.Values(name) {
			h.Add(name, v)
		}
	}
	switch {
	case action.isObjectDownload():
		for _, name := range [...]string{"Accept", "Accept-Encoding", "Cache-Control", "Pragma", "Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
			copyHeader(name)
		}
	case action == actionReleaseMetadata:
		for _, name := range [...]string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since", "X-GitHub-Api-Version"} {
			copyHeader(name)
		}
	default:
		for _, name := range [...]string{"Content-Type", "Git-Protocol", "Accept", "Accept-Encoding", "Cache-Control", "Pragma"} {
			copyHeader(name)
		}
		if action == actionLFSBatch {
			h.Set("Accept-Encoding", "identity")
		} else if action.hasRequestBody() {
			copyHeader("Content-Encoding")
		}
		if allowAuth && upstream != nil && upstream.Scheme == "https" && upstream.Host == allowedUpstreamHost {
			copyHeader("Authorization")
		}
	}
	stripHopHeaders(h, src)
	h.Set("User-Agent", "gitrelay/1")
	return h
}

func copyResponseHeaders(dst, src http.Header, statusCode int, action gitAction, allowAuth bool) {
	copyHeader := func(name string) {
		key := http.CanonicalHeaderKey(name)
		if values, ok := src[key]; ok {
			dst[key] = slices.Clone(values)
		}
	}
	for _, name := range [...]string{"Content-Type", "Content-Length", "Content-Encoding"} {
		copyHeader(name)
	}
	switch {
	case action.isObjectDownload():
		for _, name := range [...]string{"Accept-Ranges", "Content-Range", "Content-Disposition", "ETag", "Last-Modified"} {
			copyHeader(name)
		}
	case action == actionReleaseMetadata:
		for _, name := range [...]string{"ETag", "Last-Modified", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "Retry-After", "Link"} {
			copyHeader(name)
		}
	default:
		if allowAuth && statusCode == http.StatusUnauthorized {
			copyHeader("WWW-Authenticate")
		}
	}
	stripHopHeaders(dst, src)
}

func stripHopHeaders(dst, src http.Header) {
	for _, value := range src.Values("Connection") {
		for token := range strings.SplitSeq(value, ",") {
			dst.Del(strings.TrimSpace(token))
		}
	}
	for _, name := range []string{
		"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		dst.Del(name)
	}
}

func enabledState(v bool) string {
	if v {
		return "enabled"
	}
	return "disabled"
}

func joinEnglishList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	default:
		return strings.Join(items[:len(items)-1], ", ") + ", and " + items[len(items)-1]
	}
}

func renderLandingPage(cfg config) string {
	var b strings.Builder
	b.WriteString("service: gitrelay\n")
	b.WriteString("purpose: Stateless GitHub Git Smart HTTP relay (zero disk cache, zero server-side credentials)\n\n")
	b.WriteString("capabilities:\n")
	b.WriteString("  clone_fetch: enabled\n")
	fmt.Fprintf(&b, "  auth_passthrough: %s\n", enabledState(cfg.AuthPassthrough))
	fmt.Fprintf(&b, "  push: %s\n", enabledState(cfg.EnablePush))
	fmt.Fprintf(&b, "  release_download: %s\n", enabledState(cfg.EnableReleaseDownload))
	fmt.Fprintf(&b, "  archive_download: %s\n", enabledState(cfg.EnableArchiveDownload))
	fmt.Fprintf(&b, "  raw_download: %s\n", enabledState(cfg.EnableRawDownload))
	fmt.Fprintf(&b, "  lfs: %s\n", enabledState(cfg.EnableLFS))
	fmt.Fprintf(&b, "  release_metadata: %s\n", enabledState(cfg.EnableReleaseMetadata))
	fmt.Fprintf(&b, "  repo_allowlist: %s\n", enabledState(cfg.RepoPolicy.hasAllowlist()))
	fmt.Fprintf(&b, "  repo_blocklist: %s\n", enabledState(cfg.RepoPolicy.hasBlocklist()))
	b.WriteString("\nroutes:\n")
	b.WriteString("  git_smart_http: https://relay.example.com/https://github.com/<owner>/<repo>.git\n")
	if cfg.EnableReleaseDownload {
		b.WriteString("  release_download: https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>\n")
		b.WriteString("  release_latest: https://relay.example.com/https://github.com/<owner>/<repo>/releases/latest/download/<asset>\n")
	}
	if cfg.EnableArchiveDownload {
		b.WriteString("  archive_download: https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz (or .zip)\n")
	}
	if cfg.EnableRawDownload {
		b.WriteString("  raw_download: https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>\n")
		b.WriteString("  raw_github: https://relay.example.com/https://github.com/<owner>/<repo>/raw/<ref>/<path>\n")
		b.WriteString("  raw_blob: https://relay.example.com/https://github.com/<owner>/<repo>/blob/<ref>/<path> (rewritten to raw.githubusercontent.com)\n")
	}
	if cfg.EnableLFS {
		b.WriteString("  lfs_batch: POST https://relay.example.com/https://github.com/<owner>/<repo>.git/info/lfs/objects/batch (operation: download only)\n")
	}
	if cfg.EnableReleaseMetadata {
		b.WriteString("  release_metadata_list: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases[?per_page=<n>&page=<n>]\n")
		b.WriteString("  release_metadata_latest: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest\n")
		b.WriteString("  release_metadata_tag: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/tags/<tag>\n")
		b.WriteString("  release_metadata_id: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/<id>\n")
		b.WriteString("  release_metadata_tags: https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/tags[?per_page=<n>&page=<n>]\n")
	}
	b.WriteString("\nexamples (replace relay.example.com with your relay host):\n")
	b.WriteString("  git_clone: git clone https://relay.example.com/https://github.com/<owner>/<repo>.git\n")
	b.WriteString("  git_instead_of: git config --global url.\"https://relay.example.com/https://github.com/\".insteadOf \"https://github.com/\"\n")
	if !cfg.EnablePush {
		b.WriteString("  git_push_instead_of: git config --global url.\"https://github.com/\".pushInsteadOf \"https://github.com/\"\n")
	}
	if cfg.EnableReleaseDownload {
		b.WriteString("  release_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>\n")
	}
	if cfg.EnableArchiveDownload {
		b.WriteString("  archive_download: curl -fO https://relay.example.com/https://github.com/<owner>/<repo>/archive/<ref>.tar.gz\n")
	}
	if cfg.EnableRawDownload {
		b.WriteString("  raw_download: curl -fsS https://relay.example.com/https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>\n")
	}
	if cfg.EnableReleaseMetadata {
		b.WriteString("  release_metadata: curl -fsS https://relay.example.com/https://api.github.com/repos/<owner>/<repo>/releases/latest\n")
	}
	b.WriteString("\nunsupported:\n")
	b.WriteString("  - GitHub web pages (HTML)\n")
	if !cfg.AuthPassthrough {
		b.WriteString("  - Private repository authentication (Authorization passthrough disabled)\n")
	}
	if !cfg.EnablePush {
		b.WriteString("  - git push (git-receive-pack)\n")
	}
	if !cfg.EnableReleaseDownload {
		b.WriteString("  - Public release asset downloads\n")
	}
	if !cfg.EnableArchiveDownload {
		b.WriteString("  - Archive downloads\n")
	}
	if !cfg.EnableRawDownload {
		b.WriteString("  - raw.githubusercontent.com\n")
	}
	if cfg.EnableLFS {
		b.WriteString("  - Git LFS uploads and non-GitHub LFS servers\n")
	} else {
		b.WriteString("  - Git LFS downloads, uploads, and non-GitHub LFS servers\n")
	}
	if cfg.EnableReleaseMetadata {
		b.WriteString("  - api.github.com endpoints outside the five read-only release and tag routes\n")
	} else {
		b.WriteString("  - api.github.com\n")
	}
	var publicOnlyFeatures []string
	if cfg.EnableReleaseDownload {
		publicOnlyFeatures = append(publicOnlyFeatures, "release assets")
	}
	if cfg.EnableArchiveDownload {
		publicOnlyFeatures = append(publicOnlyFeatures, "archive downloads")
	}
	if cfg.EnableRawDownload {
		publicOnlyFeatures = append(publicOnlyFeatures, "raw downloads")
	}
	if cfg.EnableReleaseMetadata {
		publicOnlyFeatures = append(publicOnlyFeatures, "release/tag metadata")
	}
	if len(publicOnlyFeatures) > 0 {
		fmt.Fprintf(&b, "  - Private repository %s\n", joinEnglishList(publicOnlyFeatures))
	}
	if cfg.RepoPolicy.hasAllowlist() || cfg.RepoPolicy.hasBlocklist() {
		b.WriteString("  - Repositories disallowed by relay policy (returns 403 repository not allowed)\n")
	}
	b.WriteString("  - HTTP CONNECT tunnels and arbitrary non-GitHub hosts\n")
	return b.String()
}

func (h *handler) metrics(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	uptime := int64(h.now().Sub(h.started).Seconds())
	for _, m := range []struct {
		name string
		kind string
		n    int64
	}{
		{"requests_total", "counter", h.stats.requests.Load()},
		{"info_refs_total", "counter", h.stats.infoRefs.Load()},
		{"upload_pack_total", "counter", h.stats.uploadPack.Load()},
		{"receive_pack_total", "counter", h.stats.receivePack.Load()},
		{"release_downloads_total", "counter", h.stats.releaseDownloads.Load()},
		{"archive_downloads_total", "counter", h.stats.archiveDownloads.Load()},
		{"raw_downloads_total", "counter", h.stats.rawDownloads.Load()},
		{"lfs_batch_total", "counter", h.stats.lfsBatch.Load()},
		{"lfs_downloads_total", "counter", h.stats.lfsDownloads.Load()},
		{"release_metadata_requests_total", "counter", h.stats.releaseMetadata.Load()},
		{"active_requests", "gauge", int64(len(h.slots))},
		{"request_bytes_total", "counter", h.stats.reqBytes.Load()},
		{"response_bytes_total", "counter", h.stats.respBytes.Load()},
		{"upstream_errors_total", "counter", h.stats.upstreamErrors.Load()},
		{"client_aborts_total", "counter", h.stats.clientAborts.Load()},
		{"rejected_rate_limit_total", "counter", h.stats.rejectedRateLimit.Load()},
		{"rejected_concurrency_total", "counter", h.stats.rejectedConcurrency.Load()},
		{"rejected_method_total", "counter", h.stats.rejectedMethod.Load()},
		{"rejected_repo_policy_total", "counter", h.stats.rejectedRepoPolicy.Load()},
		{"uptime_seconds", "gauge", uptime},
	} {
		fmt.Fprintf(w, "# TYPE gitrelay_%s %s\ngitrelay_%s %d\n", m.name, m.kind, m.name, m.n)
	}
}
