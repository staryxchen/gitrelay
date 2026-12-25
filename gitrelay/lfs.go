package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
	if u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.Fragment != "" || strings.ContainsAny(u.Path, "\\\x00\r\n") ||
		!isLFSStorageHost(u.Host) || !hasSafeAssetPath(u) {
		return "", errInvalidLFSHref
	}
	return "https://" + requestHost + "/" + u.String(), nil
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func unmarshalJSONObject(data []byte) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return nil, errInvalidLFSResponse
	}
	return obj, nil
}

func lookupNonNullJSONField(obj map[string]json.RawMessage, key string) (json.RawMessage, bool) {
	raw, ok := obj[key]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false
	}
	return raw, true
}

func marshalLFSJSON(v any) (json.RawMessage, error) {
	encoded, err := marshalJSONNoEscape(v)
	if err != nil {
		return nil, errInvalidLFSResponse
	}
	return encoded, nil
}

func setJSONField(obj map[string]json.RawMessage, key string, v any) error {
	encoded, err := marshalLFSJSON(v)
	if err != nil {
		return err
	}
	obj[key] = encoded
	return nil
}

func rewriteLFSBatchResponse(requestHost string, body []byte) ([]byte, error) {
	root, err := unmarshalJSONObject(body)
	if err != nil {
		return nil, err
	}
	rawObjects, ok := lookupNonNullJSONField(root, "objects")
	if !ok {
		return marshalJSONNoEscape(root)
	}
	var objects []json.RawMessage
	if err := json.Unmarshal(rawObjects, &objects); err != nil {
		return nil, errInvalidLFSResponse
	}
	for i, rawObj := range objects {
		obj, err := unmarshalJSONObject(rawObj)
		if err != nil {
			return nil, err
		}
		rawActions, ok := lookupNonNullJSONField(obj, "actions")
		if !ok {
			continue
		}
		actions, err := unmarshalJSONObject(rawActions)
		if err != nil {
			return nil, err
		}
		rawDownload, ok := lookupNonNullJSONField(actions, "download")
		if !ok {
			continue
		}
		download, err := unmarshalJSONObject(rawDownload)
		if err != nil {
			return nil, err
		}
		rawHref, ok := download["href"]
		if !ok {
			return nil, errInvalidLFSHref
		}
		var href string
		if err := json.Unmarshal(rawHref, &href); err != nil {
			return nil, errInvalidLFSHref
		}
		rewritten, err := rewriteLFSDownloadHref(requestHost, href)
		if err != nil {
			return nil, err
		}
		if err := setJSONField(download, "href", rewritten); err != nil {
			return nil, err
		}
		if err := setJSONField(actions, "download", download); err != nil {
			return nil, err
		}
		if err := setJSONField(obj, "actions", actions); err != nil {
			return nil, err
		}
		encodedObj, err := marshalLFSJSON(obj)
		if err != nil {
			return nil, err
		}
		objects[i] = encodedObj
	}
	if err := setJSONField(root, "objects", objects); err != nil {
		return nil, err
	}
	return marshalJSONNoEscape(root)
}
