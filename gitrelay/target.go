package main

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	allowedUpstreamHost             = "github.com"
	releaseAssetsUpstreamHost       = "release-assets.githubusercontent.com"
	objectsUpstreamHost             = "objects.githubusercontent.com"
	lfsCloudUpstreamHost            = "github-cloud.githubusercontent.com"
	lfsS3UpstreamHost               = "github-cloud.s3.amazonaws.com"
	lfsMediaUpstreamHost            = "media.githubusercontent.com"
	codeloadUpstreamHost            = "codeload.github.com"
	rawUpstreamHost                 = "raw.githubusercontent.com"
	apiUpstreamHost                 = "api.github.com"
	releaseMetadataMaxResponseBytes = 4 << 20
	maxDownloadRedirects            = 2
	maxReleasePathSegments          = 16
	maxReleasePathBytes             = 512
	maxArchivePathSegments          = 16
	maxArchivePathBytes             = 512
	maxRawPathSegments              = 32
	maxRawPathBytes                 = 1024
)

type featureDisabledError string

func (e featureDisabledError) Error() string { return string(e) }

func (e featureDisabledError) Is(target error) bool { return target == errFeatureDisabled }

type methodNotAllowedError struct {
	allow   string
	message string
}

func (e methodNotAllowedError) Error() string { return e.message }

func getOrHeadAllow(enabled bool) string {
	if enabled {
		return "GET, HEAD"
	}
	return http.MethodGet
}

func methodNotAllowed(allow, label string) methodNotAllowedError {
	return methodNotAllowedError{
		allow:   allow,
		message: "unsupported HTTP method for " + label + "; allowed: " + allow,
	}
}

func bareRepoURLError(allowRelease, allowArchive, allowRaw, allowLFS bool) error {
	hasDownload := allowRelease || allowArchive || allowRaw
	switch {
	case hasDownload && allowLFS:
		return errors.New("missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP, enabled download, or Git LFS endpoint after <owner>/<repo>")
	case hasDownload:
		return errors.New("missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or enabled download endpoint after <owner>/<repo>")
	case allowLFS:
		return errors.New("missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP or Git LFS endpoint after <owner>/<repo>")
	default:
		return errors.New("missing GitHub path suffix: GitHub web pages are not proxied; use a Git Smart HTTP endpoint after <owner>/<repo> (for example, /info/refs?service=git-upload-pack)")
	}
}

func unsupportedGitHubPathError(allowRelease, allowArchive, allowRaw, allowLFS bool) error {
	hasDownload := allowRelease || allowArchive || allowRaw
	switch {
	case hasDownload && allowLFS:
		return errors.New("unsupported GitHub path: only Git Smart HTTP, enabled download, and Git LFS endpoints are supported")
	case hasDownload:
		return errors.New("unsupported GitHub path: only Git Smart HTTP and enabled download endpoints are supported")
	case allowLFS:
		return errors.New("unsupported GitHub path: only Git Smart HTTP and Git LFS endpoints are supported")
	default:
		return errors.New("unsupported GitHub path: only Git Smart HTTP endpoints are supported")
	}
}

func infoRefsQueryError(allowPush bool) error {
	if allowPush {
		return errors.New("missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack or ?service=git-receive-pack")
	}
	return errors.New("missing or unsupported Git Smart HTTP service query: expected ?service=git-upload-pack")
}

func unsupportedGitHubAPIPathError(allowReleaseMetadata bool) error {
	if allowReleaseMetadata {
		return errors.New("unsupported GitHub API path: expected /repos/<owner>/<repo>/releases, /releases/latest, /releases/tags/<tag>, /releases/<id>, or /tags")
	}
	return errors.New("unsupported GitHub API path: " + errReleaseMetadataDisabled.Error())
}

var (
	errUnsupportedRedirect     = errors.New("unsupported upstream redirect")
	errRedirectLoop            = errors.New("upstream redirect loop")
	errRedirectLimit           = errors.New("upstream redirect limit exceeded")
	errFeatureDisabled         = errors.New("feature disabled")
	errAuthPassthroughDisabled = featureDisabledError("authentication passthrough is disabled on this relay")
	errPushDisabled            = featureDisabledError("git push is disabled on this relay")
	errReleaseDisabled         = featureDisabledError("release downloads are disabled on this relay")
	errArchiveDisabled         = featureDisabledError("archive downloads are disabled on this relay")
	errRawDisabled             = featureDisabledError("raw downloads are disabled on this relay")
	errLFSDisabled             = featureDisabledError("git lfs is disabled on this relay")
	errReleaseMetadataDisabled = featureDisabledError("release metadata proxy is disabled on this relay")
)

func isASCIIAlphaNum(b byte) bool {
	return ('A' <= b && b <= 'Z') || ('a' <= b && b <= 'z') || ('0' <= b && b <= '9')
}

func isValidOwner(s string) bool {
	if len(s) == 0 || len(s) > 39 || !isASCIIAlphaNum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isASCIIAlphaNum(s[i]) && s[i] != '-' {
			return false
		}
	}
	return true
}

func isValidRepo(s string) bool {
	if len(s) == 0 || len(s) > 100 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !isASCIIAlphaNum(b) && b != '.' && b != '_' && b != '-' {
			return false
		}
	}
	return true
}

type gitAction uint8

const (
	actionUploadPackRefs gitAction = iota + 1
	actionUploadPack
	actionReceivePackRefs
	actionReceivePack
	actionReleaseDownload
	actionArchiveDownload
	actionRawDownload
	actionLFSBatch
	actionLFSObjectDownload
	actionReleaseMetadata
)

func (a gitAction) hasRequestBody() bool {
	return a == actionUploadPack || a == actionReceivePack || a == actionLFSBatch
}

func (a gitAction) requestContentType() string {
	if a == actionReceivePack {
		return "application/x-git-receive-pack-request"
	}
	return "application/x-git-upload-pack-request"
}

func (a gitAction) expectedRequestLabel() string {
	if a == actionReceivePack {
		return "git-receive-pack"
	}
	return "git-upload-pack"
}

func (a gitAction) maxRequestBytes(cfg config) int64 {
	if a == actionReceivePack {
		return cfg.GitPushBytes
	}
	return cfg.GitRequestBytes
}

func (a gitAction) isPublicDownload() bool {
	return a == actionReleaseDownload || a == actionArchiveDownload || a == actionRawDownload
}

func (a gitAction) isObjectDownload() bool {
	return a.isPublicDownload() || a == actionLFSObjectDownload
}

func (a gitAction) logName() string {
	switch a {
	case actionUploadPack:
		return "upload_pack"
	case actionReceivePack:
		return "receive_pack"
	case actionReleaseDownload:
		return "release_download"
	case actionArchiveDownload:
		return "archive_download"
	case actionRawDownload:
		return "raw_download"
	case actionLFSBatch:
		return "lfs_batch"
	case actionLFSObjectDownload:
		return "lfs_download"
	case actionReleaseMetadata:
		return "release_metadata"
	default:
		return "info_refs"
	}
}

type target struct {
	Owner       string
	Repo        string
	Action      gitAction
	UpstreamURL *url.URL
}

func (t target) RelayPath() string {
	return "/" + t.UpstreamURL.String()
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

func normalizeUpstreamPrefix(escapedPath string) string {
	raw := strings.TrimPrefix(escapedPath, "/")
	if rest, ok := cutPrefixFold(raw, "https:/"); ok && !strings.HasPrefix(rest, "/") {
		return "https://" + rest
	}
	if _, ok := cutPrefixFold(raw, allowedUpstreamHost+"/"); ok {
		return "https://" + raw
	}
	if _, ok := cutPrefixFold(raw, apiUpstreamHost+"/"); ok {
		return "https://" + raw
	}
	if _, ok := cutPrefixFold(raw, rawUpstreamHost+"/"); ok {
		return "https://" + raw
	}
	return raw
}

func supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata bool) string {
	hosts := make([]string, 0, 4)
	hosts = append(hosts, "https://"+allowedUpstreamHost)
	if allowRaw {
		hosts = append(hosts, "https://"+rawUpstreamHost)
	}
	if allowReleaseMetadata {
		hosts = append(hosts, "https://"+apiUpstreamHost)
	}
	if allowLFS {
		hosts = append(hosts, "allowed Git LFS storage hosts")
	}
	var list string
	switch len(hosts) {
	case 1:
		list = hosts[0]
	case 2:
		list = hosts[0] + " and " + hosts[1]
	default:
		list = strings.Join(hosts[:len(hosts)-1], ", ") + ", and " + hosts[len(hosts)-1]
	}
	if !allowLFS {
		list += " URLs"
	}
	return list
}

func invalidUpstreamURLError(allowRaw, allowLFS, allowReleaseMetadata bool) error {
	if !allowRaw && !allowLFS && !allowReleaseMetadata {
		return errors.New("invalid upstream URL: expected an https://github.com URL")
	}
	return errors.New("invalid upstream URL: only " + supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata) + " are supported")
}

func parseTarget(method, escapedPath, rawQuery string, allowPush, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata bool) (target, error) {
	raw := normalizeUpstreamPrefix(escapedPath)
	if rawQuery != "" {
		raw += "?" + rawQuery
	}
	u, err := url.Parse(raw)
	if err != nil {
		return target{}, invalidUpstreamURLError(allowRaw, allowLFS, allowReleaseMetadata)
	}
	return parseUpstreamURL(method, u, allowPush, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata)
}

func decodePathSegment(escaped string) (string, bool) {
	decoded, err := url.PathUnescape(escaped)
	if err != nil || decoded == "" || len(decoded) > 255 ||
		decoded == "." || decoded == ".." || !utf8.ValidString(decoded) {
		return "", false
	}
	for _, r := range decoded {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '%' {
			return "", false
		}
	}
	return decoded, true
}

func appendDecodedReleaseTagSegments(dst []string, raw string, maxTotal int) ([]string, bool) {
	start := 0
	for i := 0; i+2 < len(raw); i++ {
		if raw[i] == '%' && raw[i+1] == '2' && (raw[i+2] == 'F' || raw[i+2] == 'f') {
			if len(dst) >= maxTotal {
				return nil, false
			}
			seg, ok := decodePathSegment(raw[start:i])
			if !ok {
				return nil, false
			}
			dst = append(dst, seg)
			i += 2
			start = i + 1
		}
	}
	if len(dst) >= maxTotal {
		return nil, false
	}
	seg, ok := decodePathSegment(raw[start:])
	if !ok {
		return nil, false
	}
	return append(dst, seg), true
}

func parseReleasePath(owner, repo string, escapedParts []string) (string, bool) {
	if len(escapedParts) < 6 || len(escapedParts) > maxReleasePathSegments || escapedParts[2] != "releases" {
		return "", false
	}
	switch {
	case escapedParts[3] == "download":
		const maxTagSegments = maxReleasePathSegments - 5
		tagSegs := make([]string, 0, len(escapedParts)-5)
		for _, raw := range escapedParts[4 : len(escapedParts)-1] {
			var ok bool
			tagSegs, ok = appendDecodedReleaseTagSegments(tagSegs, raw, maxTagSegments)
			if !ok {
				return "", false
			}
		}
		asset, ok := decodePathSegment(escapedParts[len(escapedParts)-1])
		if !ok {
			return "", false
		}
		path := "/" + owner + "/" + repo + "/releases/download/" + strings.Join(tagSegs, "/") + "/" + asset
		if len(path) > maxReleasePathBytes {
			return "", false
		}
		return path, true
	case len(escapedParts) == 6 && escapedParts[3] == "latest" && escapedParts[4] == "download":
		if asset, ok := decodePathSegment(escapedParts[5]); ok {
			return "/" + owner + "/" + repo + "/releases/latest/download/" + asset, true
		}
	}
	return "", false
}

func parseArchivePath(owner, repo string, escapedParts []string) (string, bool) {
	if len(escapedParts) < 4 || len(escapedParts) > maxArchivePathSegments || escapedParts[2] != "archive" {
		return "", false
	}
	segs := make([]string, 0, len(escapedParts)-3)
	for _, raw := range escapedParts[3:] {
		seg, ok := decodePathSegment(raw)
		if !ok {
			return "", false
		}
		segs = append(segs, seg)
	}
	last := segs[len(segs)-1]
	var stem string
	switch {
	case strings.HasSuffix(last, ".tar.gz"):
		stem = strings.TrimSuffix(last, ".tar.gz")
	case strings.HasSuffix(last, ".zip"):
		stem = strings.TrimSuffix(last, ".zip")
	default:
		return "", false
	}
	if stem == "" || stem == "." || stem == ".." {
		return "", false
	}
	path := "/" + owner + "/" + repo + "/archive/" + strings.Join(segs, "/")
	if len(path) > maxArchivePathBytes {
		return "", false
	}
	return path, true
}

func parseRawHostPath(u *url.URL) (owner, repo, rawPath string, ok bool) {
	escapedParts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(escapedParts) != len(parts) || len(escapedParts) < 4 || len(escapedParts) > maxRawPathSegments {
		return "", "", "", false
	}
	owner, okOwner := decodePathSegment(escapedParts[0])
	repo, okRepo := decodePathSegment(escapedParts[1])
	if !okOwner || !okRepo || !isValidOwner(owner) || !isValidRepo(repo) || strings.HasSuffix(repo, ".git") {
		return "", "", "", false
	}
	segs := make([]string, 0, len(escapedParts)-2)
	for _, raw := range escapedParts[2:] {
		seg, ok := decodePathSegment(raw)
		if !ok {
			return "", "", "", false
		}
		segs = append(segs, seg)
	}
	path := "/" + owner + "/" + repo + "/" + strings.Join(segs, "/")
	if len(path) > maxRawPathBytes {
		return "", "", "", false
	}
	return owner, repo, path, true
}

func trimGitSuffixFold(s string) string {
	if len(s) >= 4 && strings.EqualFold(s[len(s)-4:], ".git") {
		return s[:len(s)-4]
	}
	return s
}

func parseLFSMediaHostPath(u *url.URL) (owner, repo string, ok bool) {
	if !hasSafeAssetPath(u) {
		return "", "", false
	}
	escapedParts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(escapedParts) != len(parts) || len(escapedParts) < 5 || escapedParts[0] != "media" {
		return "", "", false
	}
	owner, okOwner := decodePathSegment(escapedParts[1])
	rawRepo, okRepo := decodePathSegment(escapedParts[2])
	if !okOwner || !okRepo || !isValidOwner(owner) || !isValidRepo(rawRepo) {
		return "", "", false
	}
	repo = trimGitSuffixFold(rawRepo)
	if repo == "" || repo == "." || repo == ".." || trimGitSuffixFold(repo) != repo {
		return "", "", false
	}
	return owner, repo, true
}

func parseGitHubFilePath(routeSegment, outputPrefix string) func(owner, repo string, escapedParts []string) (string, bool) {
	return func(owner, repo string, escapedParts []string) (string, bool) {
		if len(escapedParts) < 5 || len(escapedParts) > maxRawPathSegments ||
			escapedParts[0] != owner || escapedParts[1] != repo || escapedParts[2] != routeSegment {
			return "", false
		}
		segs := make([]string, 0, len(escapedParts)-3)
		for _, raw := range escapedParts[3:] {
			seg, ok := decodePathSegment(raw)
			if !ok {
				return "", false
			}
			segs = append(segs, seg)
		}
		path := "/" + owner + "/" + repo + outputPrefix + strings.Join(segs, "/")
		if len(path) > maxRawPathBytes {
			return "", false
		}
		return path, true
	}
}

func isPositiveASCIIInt(s string) bool {
	if len(s) == 0 || len(s) > 20 || s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

func parseReleaseMetadataQuery(rawQuery string) (string, bool) {
	if rawQuery == "" {
		return "", true
	}
	for i := range len(rawQuery) {
		b := rawQuery[i]
		if b < 0x20 || b == 0x7f || b == ';' {
			return "", false
		}
	}
	var perPage, page string
	for pair := range strings.SplitSeq(rawQuery, "&") {
		key, val, ok := strings.Cut(pair, "=")
		if !ok || !isPositiveASCIIInt(val) {
			return "", false
		}
		switch key {
		case "per_page":
			if perPage != "" {
				return "", false
			}
			perPage = val
		case "page":
			if page != "" {
				return "", false
			}
			page = val
		default:
			return "", false
		}
	}
	var out []string
	if perPage != "" {
		out = append(out, "per_page="+perPage)
	}
	if page != "" {
		out = append(out, "page="+page)
	}
	return strings.Join(out, "&"), true
}

func parseReleaseMetadataTarget(method string, u *url.URL, allowReleaseMetadata bool) (target, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return target{}, methodNotAllowed(getOrHeadAllow(allowReleaseMetadata), "GitHub API metadata")
	}
	escapedParts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(escapedParts) < 4 || escapedParts[0] != "repos" || slices.Contains(escapedParts, "") {
		return target{}, unsupportedGitHubAPIPathError(allowReleaseMetadata)
	}
	owner, okOwner := decodePathSegment(escapedParts[1])
	repo, okRepo := decodePathSegment(escapedParts[2])
	if !okOwner || !okRepo || !isValidOwner(owner) || !isValidRepo(repo) ||
		repo == "." || repo == ".." || strings.HasSuffix(repo, ".git") {
		return target{}, errors.New("invalid owner or repository")
	}
	var (
		apiPath     string
		allowPaging bool
	)
	switch {
	case len(escapedParts) == 4 && escapedParts[3] == "releases":
		apiPath = "/repos/" + owner + "/" + repo + "/releases"
		allowPaging = true
	case len(escapedParts) == 5 && escapedParts[3] == "releases" && escapedParts[4] == "latest":
		apiPath = "/repos/" + owner + "/" + repo + "/releases/latest"
	case len(escapedParts) >= 6 && len(escapedParts) <= maxReleasePathSegments && escapedParts[3] == "releases" && escapedParts[4] == "tags":
		const maxTagSegments = maxReleasePathSegments - 5
		tagSegs := make([]string, 0, len(escapedParts)-5)
		for _, raw := range escapedParts[5:] {
			var ok bool
			tagSegs, ok = appendDecodedReleaseTagSegments(tagSegs, raw, maxTagSegments)
			if !ok {
				return target{}, errors.New("invalid GitHub API release tag")
			}
		}
		apiPath = "/repos/" + owner + "/" + repo + "/releases/tags/" + strings.Join(tagSegs, "/")
		if len(apiPath) > maxReleasePathBytes {
			return target{}, errors.New("invalid GitHub API release tag")
		}
	case len(escapedParts) == 5 && escapedParts[3] == "releases" && isPositiveASCIIInt(escapedParts[4]):
		apiPath = "/repos/" + owner + "/" + repo + "/releases/" + escapedParts[4]
	case len(escapedParts) == 4 && escapedParts[3] == "tags":
		apiPath = "/repos/" + owner + "/" + repo + "/tags"
		allowPaging = true
	default:
		return target{}, unsupportedGitHubAPIPathError(allowReleaseMetadata)
	}
	var canonicalQuery string
	if allowPaging {
		var ok bool
		canonicalQuery, ok = parseReleaseMetadataQuery(u.RawQuery)
		if !ok {
			return target{}, errors.New("unsupported GitHub API query parameters")
		}
	} else if u.RawQuery != "" {
		return target{}, errors.New("query parameters are not supported for this GitHub API path")
	}
	if !allowReleaseMetadata {
		return target{}, errReleaseMetadataDisabled
	}
	return target{
		Owner:  owner,
		Repo:   repo,
		Action: actionReleaseMetadata,
		UpstreamURL: &url.URL{
			Scheme:   "https",
			Host:     apiUpstreamHost,
			Path:     apiPath,
			RawQuery: canonicalQuery,
		},
	}, nil
}

func parseUpstreamURL(method string, u *url.URL, allowPush, allowRelease, allowArchive, allowRaw, allowLFS, allowReleaseMetadata bool) (target, error) {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" {
		return target{}, errors.New("invalid upstream URL scheme: prefix requests with /https://github.com/<owner>/<repo>/...; only " + supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata) + " are supported")
	}
	if u.User != nil {
		return target{}, errors.New("upstream URL must not include userinfo; only " + supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata) + " are supported")
	}
	if u.Fragment != "" {
		return target{}, errors.New("upstream URL must not include a fragment; only " + supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata) + " are supported")
	}
	if strings.ContainsAny(u.Path, "\\\x00\r\n") {
		return target{}, errors.New("upstream URL path contains disallowed characters; only " + supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata) + " are supported")
	}
	if !strings.EqualFold(u.Host, allowedUpstreamHost) {
		host := strings.ToLower(u.Host)
		if host == apiUpstreamHost {
			return parseReleaseMetadataTarget(method, u, allowReleaseMetadata)
		}
		if host == rawUpstreamHost {
			if method != http.MethodGet && method != http.MethodHead {
				return target{}, methodNotAllowed(getOrHeadAllow(allowRaw), "raw file download")
			}
			if u.RawQuery != "" {
				return target{}, errors.New("query parameters are not supported for raw file download")
			}
			owner, repo, rawPath, ok := parseRawHostPath(u)
			if !ok {
				if !allowRaw {
					return target{}, errors.New("invalid raw file download path: " + errRawDisabled.Error())
				}
				return target{}, errors.New("invalid raw file download path: expected /<owner>/<repo>/<ref>/<path>")
			}
			if !allowRaw {
				return target{}, errRawDisabled
			}
			return target{
				Owner:  owner,
				Repo:   repo,
				Action: actionRawDownload,
				UpstreamURL: &url.URL{
					Scheme: "https",
					Host:   rawUpstreamHost,
					Path:   rawPath,
				},
			}, nil
		}
		if allowLFS && isLFSStorageHost(host) {
			if method != http.MethodGet {
				return target{}, methodNotAllowed(http.MethodGet, "Git LFS object download")
			}
			if !hasSafeAssetPath(u) {
				return target{}, errors.New("invalid Git LFS object download path")
			}
			var owner, repo string
			if host == lfsMediaUpstreamHost {
				var ok bool
				owner, repo, ok = parseLFSMediaHostPath(u)
				if !ok {
					return target{}, errors.New("invalid Git LFS object download path")
				}
			}
			return target{
				Owner:  owner,
				Repo:   repo,
				Action: actionLFSObjectDownload,
				UpstreamURL: &url.URL{
					Scheme:   "https",
					Host:     host,
					Path:     u.Path,
					RawPath:  u.RawPath,
					RawQuery: u.RawQuery,
				},
			}, nil
		}
		return target{}, errors.New("disallowed upstream host: only " + supportedUpstreamHosts(allowRaw, allowLFS, allowReleaseMetadata) + " are supported")
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 || !isValidOwner(parts[0]) || !isValidRepo(parts[1]) {
		return target{}, errors.New("invalid owner or repository")
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" || repo == "." || repo == ".." || strings.HasSuffix(repo, ".git") {
		return target{}, errors.New("invalid owner or repository")
	}
	if len(parts) < 3 || (len(parts) == 3 && parts[2] == "") {
		return target{}, bareRepoURLError(allowRelease, allowArchive, allowRaw, allowLFS)
	}
	if slices.Contains(parts, "") {
		return target{}, errors.New("empty upstream path component")
	}
	owner := parts[0]
	switch {
	case len(parts) == 4 && parts[2] == "info" && parts[3] == "refs":
		if method != http.MethodGet {
			return target{}, methodNotAllowed(http.MethodGet, "Git Smart HTTP info/refs")
		}
		switch u.RawQuery {
		case "service=git-upload-pack":
			return smartTarget(owner, repo, "/"+owner+"/"+repo+".git/info/refs", "service=git-upload-pack", actionUploadPackRefs), nil
		case "service=git-receive-pack":
			if !allowPush {
				return target{}, errPushDisabled
			}
			return smartTarget(owner, repo, "/"+owner+"/"+repo+".git/info/refs", "service=git-receive-pack", actionReceivePackRefs), nil
		default:
			return target{}, infoRefsQueryError(allowPush)
		}
	case len(parts) == 3 && parts[2] == "git-upload-pack":
		if method != http.MethodPost {
			return target{}, methodNotAllowed(http.MethodPost, "git-upload-pack")
		}
		if u.RawQuery != "" {
			return target{}, errors.New("query parameters are not supported for git-upload-pack")
		}
		return smartTarget(owner, repo, "/"+owner+"/"+repo+".git/git-upload-pack", "", actionUploadPack), nil
	case len(parts) == 3 && parts[2] == "git-receive-pack":
		if method != http.MethodPost {
			return target{}, methodNotAllowed(http.MethodPost, "git-receive-pack")
		}
		if u.RawQuery != "" {
			return target{}, errors.New("query parameters are not supported for git-receive-pack")
		}
		if !allowPush {
			return target{}, errPushDisabled
		}
		return smartTarget(owner, repo, "/"+owner+"/"+repo+".git/git-receive-pack", "", actionReceivePack), nil
	case len(parts) == 6 && parts[2] == "info" && parts[3] == "lfs" && parts[4] == "objects" && parts[5] == "batch":
		if method != http.MethodPost {
			return target{}, methodNotAllowed(http.MethodPost, "Git LFS batch API")
		}
		if u.RawQuery != "" {
			return target{}, errors.New("query parameters are not supported for Git LFS batch API")
		}
		if !allowLFS {
			return target{}, errLFSDisabled
		}
		return smartTarget(owner, repo, "/"+owner+"/"+repo+".git/info/lfs/objects/batch", "", actionLFSBatch), nil
	}
	switch parts[2] {
	case "releases":
		return parseGitHubDownloadTarget(method, u, owner, repo, parts[1], "release download", "/<owner>/<repo>/releases/download/<tag>/<asset> or /<owner>/<repo>/releases/latest/download/<asset>", parseReleasePath, allowRelease, errReleaseDisabled, actionReleaseDownload)
	case "archive":
		return parseGitHubDownloadTarget(method, u, owner, repo, parts[1], "archive download", "/<owner>/<repo>/archive/<ref>.tar.gz or .zip", parseArchivePath, allowArchive, errArchiveDisabled, actionArchiveDownload)
	case "raw":
		return parseGitHubDownloadTarget(method, u, owner, repo, parts[1], "raw file download", "/<owner>/<repo>/raw/<ref>/<path>", parseGitHubFilePath("raw", "/raw/"), allowRaw, errRawDisabled, actionRawDownload)
	case "blob":
		t, err := parseGitHubDownloadTarget(method, u, owner, repo, parts[1], "raw file download", "/<owner>/<repo>/blob/<ref>/<path>", parseGitHubFilePath("blob", "/"), allowRaw, errRawDisabled, actionRawDownload)
		if err != nil {
			return target{}, err
		}
		t.UpstreamURL.Host = rawUpstreamHost
		return t, nil
	}
	return target{}, unsupportedGitHubPathError(allowRelease, allowArchive, allowRaw, allowLFS)
}

func parseGitHubDownloadTarget(
	method string,
	u *url.URL,
	owner, repo, rawRepo string,
	label, formatHint string,
	parsePath func(owner, repo string, escapedParts []string) (string, bool),
	allowed bool,
	disabledErr error,
	action gitAction,
) (target, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return target{}, methodNotAllowed(getOrHeadAllow(allowed), label)
	}
	if u.RawQuery != "" {
		return target{}, errors.New("query parameters are not supported for " + label)
	}
	if strings.HasSuffix(rawRepo, ".git") {
		return target{}, errors.New("repository .git suffix is not supported for " + label)
	}
	escapedParts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	downloadPath, ok := parsePath(owner, repo, escapedParts)
	if !ok {
		if !allowed {
			return target{}, errors.New("invalid " + label + " path: " + disabledErr.Error())
		}
		return target{}, errors.New("invalid " + label + " path: expected " + formatHint)
	}
	if !allowed {
		return target{}, disabledErr
	}
	return smartTarget(owner, repo, downloadPath, "", action), nil
}

func smartTarget(owner, repo, path, rawQuery string, action gitAction) target {
	return target{
		Owner:  owner,
		Repo:   repo,
		Action: action,
		UpstreamURL: &url.URL{
			Scheme:   "https",
			Host:     allowedUpstreamHost,
			Path:     path,
			RawQuery: rawQuery,
		},
	}
}

func parseRedirectLocation(baseHost string, statusCode int, locations []string) (*url.URL, error) {
	switch statusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil, errUnsupportedRedirect
	}
	if len(locations) != 1 {
		return nil, errUnsupportedRedirect
	}
	raw := locations[0]
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "#\\\x00\r\n") {
		return nil, errUnsupportedRedirect
	}
	absolute := raw
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		absolute = "https://" + baseHost + raw
	} else if !strings.HasPrefix(raw, "https://") {
		return nil, errUnsupportedRedirect
	}
	u, err := url.Parse(absolute)
	if err != nil {
		return nil, errUnsupportedRedirect
	}
	return u, nil
}

func parseRedirectTarget(current target, statusCode int, locations []string, policy repoPolicy) (target, error) {
	if current.Action != actionUploadPackRefs {
		return target{}, errUnsupportedRedirect
	}
	u, err := parseRedirectLocation(allowedUpstreamHost, statusCode, locations)
	if err != nil {
		return target{}, err
	}
	next, err := parseUpstreamURL(http.MethodGet, u, false, false, false, false, false, false)
	if err != nil {
		return target{}, errUnsupportedRedirect
	}
	if !policy.allow(next.Owner, next.Repo) {
		return target{}, errUnsupportedRedirect
	}
	if next.UpstreamURL.String() == current.UpstreamURL.String() {
		return target{}, errRedirectLoop
	}
	return next, nil
}

func isReleaseAssetHost(host string) bool {
	return host == releaseAssetsUpstreamHost || host == objectsUpstreamHost
}

func isLFSStorageHost(host string) bool {
	return host == objectsUpstreamHost || host == lfsCloudUpstreamHost || host == lfsS3UpstreamHost || host == lfsMediaUpstreamHost
}

func isSafeHTTPSURL(u *url.URL) bool {
	return u != nil &&
		strings.EqualFold(u.Scheme, "https") &&
		u.Opaque == "" &&
		u.User == nil &&
		u.Fragment == "" &&
		!strings.ContainsAny(u.Path, "\\\x00\r\n")
}

func hasSafeAssetPath(u *url.URL) bool {
	if !strings.HasPrefix(u.Path, "/") {
		return false
	}
	for seg := range strings.SplitSeq(strings.TrimPrefix(u.EscapedPath(), "/"), "/") {
		if seg == "" {
			return false
		}
		cur := seg
		for {
			if cur == "." || cur == ".." || strings.ContainsAny(cur, "/\\\x00\r\n") {
				return false
			}
			next, err := url.PathUnescape(cur)
			if err != nil {
				return false
			}
			if next == cur {
				break
			}
			cur = next
		}
	}
	return true
}

func parseDownloadRedirectTarget(action gitAction, current *url.URL, statusCode int, locations []string, policy repoPolicy) (*url.URL, error) {
	u, err := parseRedirectLocation(current.Host, statusCode, locations)
	if err != nil {
		return nil, err
	}
	if !isSafeHTTPSURL(u) {
		return nil, errUnsupportedRedirect
	}
	var nextURL *url.URL
	switch {
	case u.Host == allowedUpstreamHost:
		next, err := parseUpstreamURL(http.MethodGet, u, false, action == actionReleaseDownload, action == actionArchiveDownload, action == actionRawDownload, false, false)
		// Reject /blob/ redirects on github.com; only client requests rewrite /blob/ to raw.githubusercontent.com.
		if err != nil || next.Action != action || next.UpstreamURL.Host != allowedUpstreamHost || !policy.allow(next.Owner, next.Repo) {
			return nil, errUnsupportedRedirect
		}
		nextURL = next.UpstreamURL
	case action == actionReleaseDownload && isReleaseAssetHost(u.Host):
		if !hasSafeAssetPath(u) {
			return nil, errUnsupportedRedirect
		}
		nextURL = u
	case action == actionArchiveDownload && u.Host == codeloadUpstreamHost:
		if u.RawQuery != "" || !hasSafeAssetPath(u) {
			return nil, errUnsupportedRedirect
		}
		nextURL = u
	case action == actionRawDownload && u.Host == rawUpstreamHost:
		if u.RawQuery != "" {
			return nil, errUnsupportedRedirect
		}
		owner, repo, rawPath, ok := parseRawHostPath(u)
		if !ok || !policy.allow(owner, repo) {
			return nil, errUnsupportedRedirect
		}
		nextURL = &url.URL{
			Scheme: "https",
			Host:   rawUpstreamHost,
			Path:   rawPath,
		}
	default:
		return nil, errUnsupportedRedirect
	}
	if nextURL.String() == current.String() {
		return nil, errRedirectLoop
	}
	return nextURL, nil
}
