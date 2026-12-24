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

func rewriteLFSBatchResponse(requestHost string, body []byte) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return nil, errInvalidLFSResponse
	}
	rawObjects, ok := root["objects"]
	if !ok || bytes.Equal(bytes.TrimSpace(rawObjects), []byte("null")) {
		return marshalJSONNoEscape(root)
	}
	var objects []json.RawMessage
	if err := json.Unmarshal(rawObjects, &objects); err != nil {
		return nil, errInvalidLFSResponse
	}
	for i, rawObj := range objects {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(rawObj, &obj); err != nil || obj == nil {
			return nil, errInvalidLFSResponse
		}
		rawActions, ok := obj["actions"]
		if !ok || bytes.Equal(bytes.TrimSpace(rawActions), []byte("null")) {
			continue
		}
		var actions map[string]json.RawMessage
		if err := json.Unmarshal(rawActions, &actions); err != nil || actions == nil {
			return nil, errInvalidLFSResponse
		}
		rawDownload, ok := actions["download"]
		if !ok || bytes.Equal(bytes.TrimSpace(rawDownload), []byte("null")) {
			continue
		}
		var download map[string]json.RawMessage
		if err := json.Unmarshal(rawDownload, &download); err != nil || download == nil {
			return nil, errInvalidLFSResponse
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
		encodedHref, err := marshalJSONNoEscape(rewritten)
		if err != nil {
			return nil, errInvalidLFSResponse
		}
		download["href"] = encodedHref
		encodedDownload, err := marshalJSONNoEscape(download)
		if err != nil {
			return nil, errInvalidLFSResponse
		}
		actions["download"] = encodedDownload
		encodedActions, err := marshalJSONNoEscape(actions)
		if err != nil {
			return nil, errInvalidLFSResponse
		}
		obj["actions"] = encodedActions
		encodedObj, err := marshalJSONNoEscape(obj)
		if err != nil {
			return nil, errInvalidLFSResponse
		}
		objects[i] = encodedObj
	}
	encodedObjects, err := marshalJSONNoEscape(objects)
	if err != nil {
		return nil, errInvalidLFSResponse
	}
	root["objects"] = encodedObjects
	return marshalJSONNoEscape(root)
}
