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

type lfsJSONScanner struct {
	data       []byte
	pos        int
	out        []byte
	lastCopied int
}

func (s *lfsJSONScanner) skipWS() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func (s *lfsJSONScanner) scanString() (start, end int, hasEscape bool, ok bool) {
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return 0, 0, false, false
	}
	start = s.pos
	s.pos++
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		if c == '"' {
			s.pos++
			return start, s.pos, hasEscape, true
		}
		if c == '\\' {
			hasEscape = true
			s.pos += 2
			if s.pos > len(s.data) {
				return 0, 0, false, false
			}
			continue
		}
		s.pos++
	}
	return 0, 0, false, false
}

func (s *lfsJSONScanner) keyEquals(start, end int, hasEscape bool, target string) (bool, bool) {
	if !hasEscape {
		return string(s.data[start+1:end-1]) == target, true
	}
	var decoded string
	if err := json.Unmarshal(s.data[start:end], &decoded); err != nil {
		return false, false
	}
	return decoded == target, true
}

func (s *lfsJSONScanner) consumeNull() bool {
	if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "null" {
		s.pos += 4
		return true
	}
	return false
}

func (s *lfsJSONScanner) skipValue() bool {
	s.skipWS()
	if s.pos >= len(s.data) {
		return false
	}
	switch s.data[s.pos] {
	case '"':
		_, _, _, ok := s.scanString()
		return ok
	case '{', '[':
		depth := 0
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case '"':
				if _, _, _, ok := s.scanString(); !ok {
					return false
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					s.pos++
					return true
				}
			}
			s.pos++
		}
		return false
	default:
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case ' ', '\t', '\r', '\n', ',', ']', '}':
				return true
			default:
				s.pos++
			}
		}
		return true
	}
}

func (s *lfsJSONScanner) spliceString(requestHost string, vStart, vEnd int, rewritten string) {
	if s.out == nil {
		capHint := len(s.data) + len(s.data)/8 + len(requestHost) + 64
		s.out = make([]byte, 0, capHint)
	}
	s.out = append(s.out, s.data[s.lastCopied:vStart]...)
	s.out = appendJSONString(s.out, rewritten)
	s.lastCopied = vEnd
}

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			const hex = "0123456789abcdef"
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	dst = append(dst, '"')
	return dst
}

func (s *lfsJSONScanner) scanObjectFields(onField func(kStart, kEnd int, kEsc bool) error) error {
	if s.pos >= len(s.data) || s.data[s.pos] != '{' {
		return errInvalidLFSResponse
	}
	s.pos++
	for {
		s.skipWS()
		if s.pos >= len(s.data) {
			return errInvalidLFSResponse
		}
		if s.data[s.pos] == '}' {
			s.pos++
			return nil
		}
		kStart, kEnd, kEsc, ok := s.scanString()
		if !ok {
			return errInvalidLFSResponse
		}
		s.skipWS()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return errInvalidLFSResponse
		}
		s.pos++
		s.skipWS()
		if err := onField(kStart, kEnd, kEsc); err != nil {
			return err
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return errInvalidLFSResponse
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case '}':
			s.pos++
			return nil
		default:
			return errInvalidLFSResponse
		}
	}
}

func (s *lfsJSONScanner) scanDownload(requestScheme, requestHost string) error {
	seenHref := false
	err := s.scanObjectFields(func(kStart, kEnd int, kEsc bool) error {
		isHref, ok := s.keyEquals(kStart, kEnd, kEsc, "href")
		if !ok {
			return errInvalidLFSResponse
		}
		if !isHref {
			if !s.skipValue() {
				return errInvalidLFSResponse
			}
			return nil
		}
		if seenHref {
			return errInvalidLFSHref
		}
		seenHref = true
		if s.pos >= len(s.data) || s.data[s.pos] != '"' {
			return errInvalidLFSHref
		}
		vStart, vEnd, vEsc, ok := s.scanString()
		if !ok {
			return errInvalidLFSHref
		}
		var href string
		if !vEsc {
			href = string(s.data[vStart+1 : vEnd-1])
		} else if err := json.Unmarshal(s.data[vStart:vEnd], &href); err != nil {
			return errInvalidLFSHref
		}
		rewritten, err := rewriteLFSDownloadHref(requestScheme, requestHost, href)
		if err != nil {
			return err
		}
		s.spliceString(requestHost, vStart, vEnd, rewritten)
		return nil
	})
	if err != nil {
		return err
	}
	if !seenHref {
		return errInvalidLFSHref
	}
	return nil
}

func (s *lfsJSONScanner) scanActions(requestScheme, requestHost string) error {
	seenDownload := false
	return s.scanObjectFields(func(kStart, kEnd int, kEsc bool) error {
		isDownload, ok := s.keyEquals(kStart, kEnd, kEsc, "download")
		if !ok || !isDownload || seenDownload {
			return errInvalidLFSResponse
		}
		seenDownload = true
		if s.consumeNull() {
			return nil
		}
		return s.scanDownload(requestScheme, requestHost)
	})
}

func (s *lfsJSONScanner) scanObject(requestScheme, requestHost string) error {
	seenActions := false
	return s.scanObjectFields(func(kStart, kEnd int, kEsc bool) error {
		isActions, ok := s.keyEquals(kStart, kEnd, kEsc, "actions")
		if !ok {
			return errInvalidLFSResponse
		}
		if !isActions {
			if !s.skipValue() {
				return errInvalidLFSResponse
			}
			return nil
		}
		if seenActions {
			return errInvalidLFSResponse
		}
		seenActions = true
		if s.consumeNull() {
			return nil
		}
		return s.scanActions(requestScheme, requestHost)
	})
}

func (s *lfsJSONScanner) scanObjectsArray(requestScheme, requestHost string) error {
	if s.pos >= len(s.data) || s.data[s.pos] != '[' {
		return errInvalidLFSResponse
	}
	s.pos++
	for {
		s.skipWS()
		if s.pos >= len(s.data) {
			return errInvalidLFSResponse
		}
		if s.data[s.pos] == ']' {
			s.pos++
			return nil
		}
		if err := s.scanObject(requestScheme, requestHost); err != nil {
			return err
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return errInvalidLFSResponse
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			return nil
		default:
			return errInvalidLFSResponse
		}
	}
}

func rewriteLFSBatchResponse(requestScheme, requestHost string, body []byte) ([]byte, error) {
	if requestScheme != "http" && requestScheme != "https" {
		return nil, errInvalidLFSHref
	}
	if !json.Valid(body) {
		return nil, errInvalidLFSResponse
	}
	s := lfsJSONScanner{data: body}
	s.skipWS()
	seenObjects := false
	err := s.scanObjectFields(func(kStart, kEnd int, kEsc bool) error {
		isObjects, ok := s.keyEquals(kStart, kEnd, kEsc, "objects")
		if !ok {
			return errInvalidLFSResponse
		}
		if !isObjects {
			if !s.skipValue() {
				return errInvalidLFSResponse
			}
			return nil
		}
		if seenObjects {
			return errInvalidLFSResponse
		}
		seenObjects = true
		if s.consumeNull() {
			return nil
		}
		return s.scanObjectsArray(requestScheme, requestHost)
	})
	if err != nil {
		return nil, err
	}
	if s.out == nil {
		return bytes.Clone(body), nil
	}
	s.out = append(s.out, s.data[s.lastCopied:]...)
	return s.out, nil
}
