package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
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
	lfsBatchErrorFallback = []byte(`{"message":"git lfs batch error"}`)
)

type lfsBatchErrorBody struct {
	Message string `json:"message"`
}

func writeLFSBatchError(w http.ResponseWriter, msg string, status int) {
	payload, err := marshalJSONNoEscape(lfsBatchErrorBody{Message: msg}, len(msg)+16)
	if err != nil {
		payload = lfsBatchErrorFallback
	}
	w.Header().Set("Content-Type", lfsBatchMediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func isValidLFSBatchRequestMedia(contentType, contentEncoding string) bool {
	if contentEncoding != "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && mediaType == lfsBatchMediaType
}

func parseLFSBatchRequest(body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))

	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("invalid git lfs batch request")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, errors.New("invalid git lfs batch request")
	}

	root := make(map[string]json.RawMessage)
	var (
		hasExactOp bool
		exactOp    string
		sawUpload  bool
		badKey     bool
	)

	for dec.More() {
		keyStart := dec.InputOffset()
		keyTok, err := dec.Token()
		if err != nil {
			return nil, errors.New("invalid git lfs batch request")
		}
		keyEnd := dec.InputOffset()
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("invalid git lfs batch request")
		}

		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, errors.New("invalid git lfs batch request")
		}

		if _, exists := root[key]; exists {
			badKey = true
		}

		if strings.EqualFold(key, "operation") {
			var (
				opStr      string
				isOpString bool
			)
			trimmed := bytes.TrimSpace(val)
			if len(trimmed) > 0 && trimmed[0] == '"' {
				if err := json.Unmarshal(trimmed, &opStr); err == nil {
					isOpString = true
				}
			}
			if isOpString && opStr == "upload" {
				sawUpload = true
			}
			keyEscaped := keyStart >= 0 && keyEnd <= int64(len(body)) && keyStart < keyEnd &&
				bytes.IndexByte(body[keyStart:keyEnd], '\\') >= 0
			if key != "operation" || keyEscaped || hasExactOp {
				badKey = true
			} else {
				hasExactOp = true
				if isOpString {
					exactOp = opStr
				} else {
					badKey = true
				}
			}
		}

		root[key] = val
	}

	endTok, err := dec.Token()
	if err != nil {
		return nil, errors.New("invalid git lfs batch request")
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return nil, errors.New("invalid git lfs batch request")
	}

	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid git lfs batch request")
	}

	if sawUpload {
		return nil, errLFSUploadDisabled
	}
	if badKey {
		return nil, errors.New("invalid git lfs batch request")
	}
	if !hasExactOp || exactOp != "download" {
		return nil, errors.New("unsupported git lfs batch operation")
	}

	canonical, err := marshalJSONNoEscape(root, len(body)+1)
	if err != nil {
		return nil, errors.New("invalid git lfs batch request")
	}
	return canonical, nil
}

func rewriteLFSDownloadHref(requestScheme, requestHost, rawHref string) (string, error) {
	if requestScheme != "http" && requestScheme != "https" {
		return "", errInvalidLFSHref
	}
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
	host := strings.ToLower(u.Host)
	if !isSafeHTTPSURL(u) || !isLFSStorageHost(host) || !hasSafeAssetPath(u) {
		return "", errInvalidLFSHref
	}
	u.Scheme = "https"
	u.Host = host
	return requestScheme + "://" + requestHost + "/" + u.String(), nil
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

func rewriteLFSBatchResponse(requestScheme, requestHost string, body []byte) ([]byte, error) {
	if requestScheme != "http" && requestScheme != "https" {
		return nil, errInvalidLFSHref
	}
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
		rawActions, ok := obj["actions"]
		if !ok || rawActions == nil {
			continue
		}
		actions, ok := rawActions.(map[string]any)
		if !ok {
			return nil, errInvalidLFSResponse
		}
		for actionName := range actions {
			if actionName != "download" {
				return nil, errInvalidLFSResponse
			}
		}
		rawDownload, ok := actions["download"]
		if !ok || rawDownload == nil {
			continue
		}
		download, ok := rawDownload.(map[string]any)
		if !ok {
			return nil, errInvalidLFSResponse
		}
		rawHref, ok := download["href"]
		if !ok {
			return nil, errInvalidLFSHref
		}
		href, ok := rawHref.(string)
		if !ok {
			return nil, errInvalidLFSHref
		}
		rewritten, err := rewriteLFSDownloadHref(requestScheme, requestHost, href)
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
