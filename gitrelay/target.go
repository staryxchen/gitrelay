package main

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	allowedUpstreamHost       = "github.com"
	releaseAssetsUpstreamHost = "release-assets.githubusercontent.com"
	objectsUpstreamHost       = "objects.githubusercontent.com"
	codeloadUpstreamHost      = "codeload.github.com"
	maxDownloadRedirects      = 2
	maxArchivePathSegments    = 16
	maxArchivePathBytes       = 512
)

var (
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

	errUnsupportedRedirect = errors.New("unsupported upstream redirect")
	errRedirectLoop        = errors.New("upstream redirect loop")
	errRedirectLimit       = errors.New("upstream redirect limit exceeded")
)

type gitAction uint8

const (
	actionUploadPackRefs gitAction = iota + 1
	actionUploadPack
	actionReceivePackRefs
	actionReceivePack
	actionReleaseDownload
	actionArchiveDownload
)

func (a gitAction) hasRequestBody() bool {
	return a == actionUploadPack || a == actionReceivePack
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
	return a == actionReleaseDownload || a == actionArchiveDownload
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

func parseTarget(method, escapedPath, rawQuery string, allowPush, allowRelease, allowArchive bool) (target, error) {
	raw := strings.TrimPrefix(escapedPath, "/")
	if strings.HasPrefix(raw, "https:/") && !strings.HasPrefix(raw, "https://") {
		raw = "https://" + strings.TrimPrefix(raw, "https:/")
	}
	if rawQuery != "" {
		raw += "?" + rawQuery
	}
	u, err := url.Parse(raw)
	if err != nil {
		return target{}, errors.New("invalid upstream URL")
	}
	return parseUpstreamURL(method, u, allowPush, allowRelease, allowArchive)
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

func parseReleasePath(owner, repo, rawRepo string, escapedParts []string) (string, bool) {
	if len(escapedParts) != 6 || strings.HasSuffix(rawRepo, ".git") || escapedParts[2] != "releases" {
		return "", false
	}
	switch {
	case escapedParts[3] == "download":
		tag, okTag := decodePathSegment(escapedParts[4])
		asset, okAsset := decodePathSegment(escapedParts[5])
		if okTag && okAsset {
			return "/" + owner + "/" + repo + "/releases/download/" + tag + "/" + asset, true
		}
	case escapedParts[3] == "latest" && escapedParts[4] == "download":
		if asset, ok := decodePathSegment(escapedParts[5]); ok {
			return "/" + owner + "/" + repo + "/releases/latest/download/" + asset, true
		}
	}
	return "", false
}

func parseArchivePath(owner, repo, rawRepo string, escapedParts []string) (string, bool) {
	if len(escapedParts) < 4 || len(escapedParts) > maxArchivePathSegments ||
		strings.HasSuffix(rawRepo, ".git") || escapedParts[2] != "archive" {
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

func parseUpstreamURL(method string, u *url.URL, allowPush, allowRelease, allowArchive bool) (target, error) {
	if u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.Fragment != "" || u.Host != allowedUpstreamHost ||
		strings.ContainsAny(u.Path, "\\\x00\r\n") {
		return target{}, errors.New("invalid upstream URL")
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 3 || !ownerPattern.MatchString(parts[0]) || !repoPattern.MatchString(parts[1]) {
		return target{}, errors.New("invalid owner or repository")
	}
	for _, part := range parts {
		if part == "" {
			return target{}, errors.New("empty upstream path component")
		}
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" || repo == "." || repo == ".." || strings.HasSuffix(repo, ".git") {
		return target{}, errors.New("invalid owner or repository")
	}
	owner := parts[0]
	canonicalRepo := "/" + owner + "/" + repo + ".git"
	refs := len(parts) == 4 && parts[2] == "info" && parts[3] == "refs" && method == http.MethodGet
	pack := len(parts) == 3 && method == http.MethodPost && u.RawQuery == ""
	downloadMethod := method == http.MethodGet || method == http.MethodHead
	escapedParts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	releasePath, okRelease := parseReleasePath(owner, repo, parts[1], escapedParts)
	archivePath, okArchive := parseArchivePath(owner, repo, parts[1], escapedParts)
	switch {
	case refs && u.RawQuery == "service=git-upload-pack":
		return smartTarget(owner, repo, canonicalRepo+"/info/refs", "service=git-upload-pack", actionUploadPackRefs), nil
	case pack && parts[2] == "git-upload-pack":
		return smartTarget(owner, repo, canonicalRepo+"/git-upload-pack", "", actionUploadPack), nil
	case allowPush && refs && u.RawQuery == "service=git-receive-pack":
		return smartTarget(owner, repo, canonicalRepo+"/info/refs", "service=git-receive-pack", actionReceivePackRefs), nil
	case allowPush && pack && parts[2] == "git-receive-pack":
		return smartTarget(owner, repo, canonicalRepo+"/git-receive-pack", "", actionReceivePack), nil
	case allowRelease && downloadMethod && u.RawQuery == "" && okRelease:
		return smartTarget(owner, repo, releasePath, "", actionReleaseDownload), nil
	case allowArchive && downloadMethod && u.RawQuery == "" && okArchive:
		return smartTarget(owner, repo, archivePath, "", actionArchiveDownload), nil
	default:
		return target{}, errors.New("unsupported GitHub path or HTTP method")
	}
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

func parseRedirectTarget(current target, statusCode int, locations []string) (target, error) {
	switch statusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return target{}, errors.New("unsupported upstream redirect")
	}
	if current.Action != actionUploadPackRefs || len(locations) != 1 {
		return target{}, errors.New("unsupported upstream redirect")
	}
	raw := locations[0]
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "#\\\x00\r\n") {
		return target{}, errors.New("unsupported upstream redirect")
	}
	absolute := raw
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		absolute = "https://" + allowedUpstreamHost + raw
	} else if !strings.HasPrefix(raw, "https://") {
		return target{}, errors.New("unsupported upstream redirect")
	}
	u, err := url.Parse(absolute)
	if err != nil {
		return target{}, errors.New("unsupported upstream redirect")
	}
	next, err := parseUpstreamURL(http.MethodGet, u, false, false, false)
	if err != nil {
		return target{}, err
	}
	if next.UpstreamURL.String() == current.UpstreamURL.String() {
		return target{}, errRedirectLoop
	}
	return next, nil
}

func isReleaseAssetHost(host string) bool {
	return host == releaseAssetsUpstreamHost || host == objectsUpstreamHost
}

func hasSafeAssetPath(u *url.URL) bool {
	if !strings.HasPrefix(u.Path, "/") {
		return false
	}
	for _, seg := range strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/") {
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

func parseDownloadRedirectTarget(action gitAction, current *url.URL, statusCode int, locations []string) (*url.URL, error) {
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
		absolute = "https://" + current.Host + raw
	} else if !strings.HasPrefix(raw, "https://") {
		return nil, errUnsupportedRedirect
	}
	u, err := url.Parse(absolute)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.Fragment != "" || strings.ContainsAny(u.Path, "\\\x00\r\n") {
		return nil, errUnsupportedRedirect
	}
	var nextURL *url.URL
	switch {
	case u.Host == allowedUpstreamHost:
		next, err := parseUpstreamURL(http.MethodGet, u, false, action == actionReleaseDownload, action == actionArchiveDownload)
		if err != nil || next.Action != action {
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
	default:
		return nil, errUnsupportedRedirect
	}
	if nextURL.String() == current.String() {
		return nil, errRedirectLoop
	}
	return nextURL, nil
}
