package server

import (
	"compress/gzip"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/ije/gox/log"
)

// the minimum content size to enable compression
const compressMinSize = 1024

var (
	brWriterPool   = sync.Pool{New: func() any { return brotli.NewWriterLevel(nil, brotli.BestSpeed) }}
	gzipWriterPool = sync.Pool{New: func() any { zw, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed); return zw }}
)

// withRecovery returns a middleware that sets the `Server` header and recovers
// from panics in the next handlers.
func withRecovery(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				logger.Errorf("[panic] %v\n%s", v, debug.Stack())
				w.Header().Del("Content-Type")
				writeStatus(w, 500, "Internal Server Error")
			}
		}()
		w.Header().Set("Server", "esm.sh")
		next.ServeHTTP(w, r)
	})
}

// withAccessLog returns a middleware that logs the request/response to the given logger.
func withAccessLog(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "OPTIONS" {
			next.ServeHTTP(w, r)
			return
		}
		wr := &loggedResponseWriter{ResponseWriter: w, code: 200}
		startTime := time.Now()
		next.ServeHTTP(wr, r)
		ref := r.Referer()
		if ref == "" {
			ref = "-"
		}
		logger.Printf(
			`%s %s %s %s %s %d %s "%s" %d %d %dms`,
			remoteIP(r),
			r.Host,
			r.Proto,
			r.Method,
			r.RequestURI,
			r.ContentLength,
			ref,
			strings.ReplaceAll(r.UserAgent(), `"`, `\"`),
			wr.code,
			wr.written,
			time.Since(startTime)/time.Millisecond,
		)
	})
}

// loggedResponseWriter records the status code and the number of bytes written
// for access logging.
type loggedResponseWriter struct {
	http.ResponseWriter
	code       int
	written    int
	headerSent bool
}

func (w *loggedResponseWriter) WriteHeader(code int) {
	if !w.headerSent {
		w.headerSent = true
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *loggedResponseWriter) Write(p []byte) (n int, err error) {
	w.headerSent = true
	n, err = w.ResponseWriter.Write(p)
	w.written += n
	return
}

func (w *loggedResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// withCompress returns a middleware that compresses text responses with brotli
// or gzip if the client accepts it.
func withCompress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		brQuality, gzipQuality, wildcardQuality, identityQuality := -1.0, -1.0, 0.0, 0.0
		for _, value := range r.Header.Values("Accept-Encoding") {
			for part := range strings.SplitSeq(value, ",") {
				coding, params, err := mime.ParseMediaType(part)
				if err != nil {
					continue
				}
				quality := 1.0
				if q, ok := params["q"]; ok {
					quality, err = strconv.ParseFloat(q, 64)
					if err != nil || quality < 0 || quality > 1 {
						quality = 0
					}
				}
				switch coding {
				case "br":
					brQuality = quality
				case "gzip":
					gzipQuality = quality
				case "*":
					wildcardQuality = quality
				case "identity":
					identityQuality = quality
				}
			}
		}
		if brQuality < 0 {
			brQuality = wildcardQuality
		}
		if gzipQuality < 0 {
			gzipQuality = wildcardQuality
		}
		var encoding string
		if brQuality > 0 && brQuality >= gzipQuality && brQuality >= identityQuality {
			encoding = "br"
		} else if gzipQuality > 0 && gzipQuality >= identityQuality {
			encoding = "gzip"
		}
		wr := &compressResponseWriter{ResponseWriter: w, encoding: encoding}
		defer wr.Close()
		next.ServeHTTP(wr, r)
	})
}

// compressResponseWriter compresses the response body with brotli or gzip. The
// compression is enabled on the first write if the content is text and either
// the size is unknown or at least `compressMinSize`.
type compressResponseWriter struct {
	http.ResponseWriter
	encoding   string
	zWriter    io.WriteCloser
	headerSent bool
}

func (w *compressResponseWriter) WriteHeader(code int) {
	if w.headerSent {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.headerSent = true
	h := w.Header()
	if code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified && h.Get("Content-Encoding") == "" && isCompressibleContentType(h.Get("Content-Type")) {
		size := -1
		if cl := h.Get("Content-Length"); cl != "" {
			size, _ = strconv.Atoi(cl)
		}
		if size < 0 || size >= compressMinSize {
			appendVaryHeader(h, "Accept-Encoding")
			if w.encoding != "" {
				h.Set("Content-Encoding", w.encoding)
				h.Del("Content-Length")
				if w.encoding == "br" {
					zw := brWriterPool.Get().(*brotli.Writer)
					zw.Reset(w.ResponseWriter)
					w.zWriter = zw
				} else {
					zw := gzipWriterPool.Get().(*gzip.Writer)
					zw.Reset(w.ResponseWriter)
					w.zWriter = zw
				}
			}
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *compressResponseWriter) Write(p []byte) (int, error) {
	if !w.headerSent {
		w.WriteHeader(200)
	}
	if w.zWriter != nil {
		return w.zWriter.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *compressResponseWriter) Close() error {
	if w.zWriter == nil {
		return nil
	}
	err := w.zWriter.Close()
	switch zw := w.zWriter.(type) {
	case *brotli.Writer:
		brWriterPool.Put(zw)
	case *gzip.Writer:
		gzipWriterPool.Put(zw)
	}
	w.zWriter = nil
	return err
}

func (w *compressResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func isCompressibleContentType(contentType string) bool {
	return contentType != "" && (strings.HasPrefix(contentType, "text/") ||
		strings.HasPrefix(contentType, "application/javascript") ||
		strings.HasPrefix(contentType, "application/typescript") ||
		strings.HasPrefix(contentType, "application/json") ||
		strings.HasPrefix(contentType, "application/xml") ||
		strings.HasPrefix(contentType, "application/wasm") ||
		strings.HasPrefix(contentType, "image/svg+xml"))
}

// [warning] a client usually owns a whole IPv6 /64, so rate limits must key on the prefix, not the address.
func rateClient(r *http.Request) string {
	ip := remoteIP(r)
	if addr, err := netip.ParseAddr(ip); err == nil && addr.Is6() {
		prefix, _ := addr.Prefix(64)
		return prefix.String()
	}
	return ip
}

// remoteIP follows forwarded addresses only through configured trusted proxies.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap()
	// a proxy may append its own `X-Forwarded-For` line instead of extending the client's one
	forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if forwarded == "" {
		forwarded = r.Header.Get("X-Real-IP")
	}
	addresses := strings.Split(forwarded, ",")
	for i := len(addresses) - 1; i >= 0; i-- {
		trusted := false
		for _, proxy := range config.TrustedProxies {
			if proxy.Contains(ip) {
				trusted = true
				break
			}
		}
		if !trusted {
			break
		}
		next, err := netip.ParseAddr(strings.TrimSpace(addresses[i]))
		if err != nil {
			break
		}
		ip = next.Unmap()
	}
	return ip.String()
}
