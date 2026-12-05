package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/website"
)

func writePackageError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if strings.HasSuffix(err.Error(), " not found") {
		status = http.StatusNotFound
		w.Header().Set("Cache-Control", ccTenMinutes)
	}
	writeStatus(w, status, err.Error())
}

// writeStatus replies to the request with the given status code and a plain-text message.
func writeStatus(w http.ResponseWriter, code int, message string) {
	website.WriteStatus(w, code, message)
}

// setRawFileContentType sets the content type of an untrusted package file.
// [warning] package files are served on the CDN origin, never let them be sniffed or run as documents
func setRawFileContentType(h http.Header, contentType string) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(contentType, "text/html") || strings.Contains(contentType, "xml") {
		h.Set("Content-Security-Policy", "sandbox")
	}
}

// writeBody replies to the request with the given data using the headers already
// set by the caller.
func writeBody(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

// writeReader replies to the request with the content of the given reader,
// then closes it.
func writeReader(w http.ResponseWriter, r io.ReadCloser) {
	defer r.Close()
	io.Copy(w, r)
}

// writeJSON replies to the request with the given value encoded as JSON.
func writeJSON(w http.ResponseWriter, code int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeStatus(w, 500, "failed to encode json")
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctJSON)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(code)
	w.Write(data)
}

// writeJSONError replies to the request with the error message encoded as
// `{"code": code, "message": message}`.
func writeJSONError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]any{"code": code, "message": message})
}
