package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/url"
	"strings"
)

const (
	lfsBatchMediaType        = "application/vnd.git-lfs+json"
	lfsBatchMaxRequestBytes  = int64(1 << 20)
	lfsBatchMaxResponseBytes = int64(4 << 20)
)

var (
	errLFSUploadDisabled  = featureDisabledError("git lfs upload is disabled on this relay")
	errInvalidLFSHref     = errors.New("invalid upstream lfs download href")
	errInvalidLFSResponse = errors.New("invalid upstream lfs batch response")
)

type lfsBatchRequest struct {
	Operation string `json:"operation"`
}

func isValidLFSBatchRequestMedia(contentType, contentEncoding string) bool {
	if contentEncoding != "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && mediaType == lfsBatchMediaType
}

func parseLFSBatchOperation(body []byte) (string, error) {
	var req lfsBatchRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return "", errors.New("invalid git lfs batch request")
	}
	switch req.Operation {
	case "download", "upload":
		return req.Operation, nil
	default:
		return "", errors.New("unsupported git lfs batch operation")
	}
}

func rewriteLFSDownloadHref(requestHost, rawHref string) (string, error) {
	if requestHost == "" || strings.ContainsAny(requestHost, " \t\r\n/\\@#?") {
		return "", errInvalidLFSHref
	}
	if rawHref == "" || strings.TrimSpace(rawHref) != rawHref || strings.ContainsAny(rawHref, "\\\x00\r\n") {
		return "", errInvalidLFSHref
	}
	u, err := url.Parse(rawHref)
	if err != nil {
		return "", errInvalidLFSHref
	}
	if !isSafeHTTPSURL(u) || !isLFSStorageHost(u.Host) || !hasSafeAssetPath(u) {
		return "", errInvalidLFSHref
	}
	return "https://" + requestHost + "/" + u.String(), nil
}

func marshalJSONNoEscape(v any, capHint int) ([]byte, error) {
	var buf bytes.Buffer
	if capHint > 0 {
		buf.Grow(capHint)
	}
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func lookupOptionalJSONObject(obj map[string]any, key string) (map[string]any, bool, error) {
	raw, ok := obj[key]
	if !ok || raw == nil {
		return nil, false, nil
	}
	child, ok := raw.(map[string]any)
	if !ok {
		return nil, false, errInvalidLFSResponse
	}
	return child, true, nil
}

func rewriteLFSBatchResponse(requestHost string, body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil, errInvalidLFSResponse
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errInvalidLFSResponse
	}
	rawObjects, ok := root["objects"]
	if !ok || rawObjects == nil {
		return marshalJSONNoEscape(root, len(body)+1)
	}
	objects, ok := rawObjects.([]any)
	if !ok {
		return nil, errInvalidLFSResponse
	}
	extraBytes := 0
	for _, rawObj := range objects {
		obj, ok := rawObj.(map[string]any)
		if !ok || obj == nil {
			return nil, errInvalidLFSResponse
		}
		actions, ok, err := lookupOptionalJSONObject(obj, "actions")
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		download, ok, err := lookupOptionalJSONObject(actions, "download")
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		rawHref, ok := download["href"]
		if !ok {
			return nil, errInvalidLFSHref
		}
		href, ok := rawHref.(string)
		if !ok {
			return nil, errInvalidLFSHref
		}
		rewritten, err := rewriteLFSDownloadHref(requestHost, href)
		if err != nil {
			return nil, err
		}
		download["href"] = rewritten
		if delta := len(rewritten) - len(href); delta > 0 {
			extraBytes += delta
		}
	}
	return marshalJSONNoEscape(root, len(body)+extraBytes+1)
}
