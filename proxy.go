package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	maxRedirects = 10
	// idleTimeout aborts a download when neither the upstream body nor the
	// client makes progress for this long.
	idleTimeout = 60 * time.Second
)

type proxy struct {
	transport http.RoundTripper
	idle      time.Duration
}

// newProxy uses transport for upstream requests, or a production transport when
// it is nil. RoundTrip leaves Location parsing and redirects to the proxy.
func newProxy(transport http.RoundTripper) *proxy {
	if transport == nil {
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			DisableCompression:    true,
			ForceAttemptHTTP2:     true,
		}
	}
	return &proxy{transport: transport, idle: idleTimeout}
}

func parseTarget(requestURL *url.URL) (*url.URL, error) {
	target := strings.TrimPrefix(requestURL.EscapedPath(), "/")
	lower := strings.ToLower(target)
	switch {
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"):
	case strings.HasPrefix(lower, "https:/"):
		target = "https://" + target[len("https:/"):]
	case strings.HasPrefix(lower, "http:/"):
		target = "https://" + target[len("http:/"):]
	default:
		target = "https://" + target
	}
	if requestURL.RawQuery != "" || requestURL.ForceQuery {
		target += "?" + requestURL.RawQuery
	}
	return url.Parse(target)
}

// allowed validates both the initial target and every redirect without mutating
// the input. Only the scheme, host case and a github.com blob path can change.
func allowed(u *url.URL) (*url.URL, bool) {
	if u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Opaque != "" {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && port != "443" {
		return nil, false
	}
	target := *u
	target.Scheme, target.Host = "https", host

	switch host {
	case "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return &target, true
	case "github.com", "raw.githubusercontent.com", "codeload.github.com":
	default:
		return nil, false
	}

	rawParts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	parts := make([]string, len(rawParts))
	for i, raw := range rawParts {
		part, err := url.PathUnescape(raw)
		if err != nil || part == "" || strings.Contains(part, "\\") {
			return nil, false
		}
		// Check decoded subsegments too, since an encoded slash can occur in a ref.
		for _, segment := range strings.Split(part, "/") {
			if segment == "" || segment == "." || segment == ".." {
				return nil, false
			}
		}
		parts[i] = part
	}
	if len(parts) < 4 {
		return nil, false
	}
	for _, part := range parts[:2] {
		if strings.Contains(part, "..") || strings.Contains(part, "/") {
			return nil, false
		}
	}

	switch host {
	case "raw.githubusercontent.com":
		return &target, true
	case "codeload.github.com":
		switch parts[2] {
		case "zip", "tar.gz", "legacy.zip", "legacy.tar.gz":
			return &target, true
		}
	case "github.com":
		switch parts[2] {
		case "raw":
			return &target, true
		case "blob":
			if len(parts) >= 5 {
				rawParts[2], parts[2] = "raw", "raw"
				target.RawPath = "/" + strings.Join(rawParts, "/")
				target.Path = "/" + strings.Join(parts, "/")
				return &target, true
			}
		case "releases":
			if len(parts) == 6 && (parts[3] == "download" ||
				(parts[3] == "latest" && parts[4] == "download")) && !strings.Contains(parts[5], "/") {
				return &target, true
			}
		case "archive":
			last := parts[len(parts)-1]
			if strings.HasSuffix(last, ".zip") || strings.HasSuffix(last, ".tar.gz") {
				return &target, true
			}
		}
	}
	return nil, false
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	target, err := parseTarget(r.URL)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	target, ok := allowed(target)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	for hops := 0; ; hops++ {
		req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), nil)
		if err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		copyRequestHeaders(req.Header, r.Header)
		resp, err := p.transport.RoundTrip(req)
		if err != nil {
			if r.Context().Err() == nil {
				logUpstreamError(target.Host, err)
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		}

		location := resp.Header.Get("Location")
		if !isRedirect(resp.StatusCode) || location == "" {
			p.writeResponse(w, r, target.Host, resp, cancel)
			return
		}
		resp.Body.Close()
		next, err := target.Parse(location)
		target, ok = allowed(next)
		if err != nil || !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if hops == maxRedirects {
			log.Printf("upstream %s exceeded %d redirects", target.Host, maxRedirects)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
	}
}

func isRedirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

func copyRequestHeaders(dst, src http.Header) {
	for _, name := range [...]string{
		"Range", "If-Range", "If-None-Match", "If-Modified-Since",
		"Accept", "Accept-Encoding", "User-Agent",
	} {
		for _, value := range src.Values(name) {
			dst.Add(name, value)
		}
	}
	if dst.Get("User-Agent") == "" {
		dst.Set("User-Agent", "github-mirror")
	}
}

// writeResponse relays the final upstream response. Location and Refresh are
// always dropped, and every body is served as a sandboxed attachment, so a
// browser never renders upstream content as a page of the mirror's origin.
func (p *proxy) writeResponse(w http.ResponseWriter, r *http.Request, host string, resp *http.Response, cancel context.CancelFunc) {
	defer resp.Body.Close()
	connection := make(http.Header)
	for _, value := range resp.Header.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			connection.Set(strings.TrimSpace(name), "1")
		}
	}
	h := w.Header()
	for name, values := range resp.Header {
		if connection.Get(name) != "" || strings.HasPrefix(strings.ToLower(name), "proxy-") {
			continue
		}
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
			"Set-Cookie", "Strict-Transport-Security", "Content-Security-Policy",
			"Location", "Refresh":
			continue
		}
		for _, value := range values {
			h.Add(name, value)
		}
	}
	// Keep an upstream attachment filename; turn anything else into a download.
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Get("Content-Disposition"))), "attachment") {
		h.Set("Content-Disposition", "attachment")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if r.Method == http.MethodHead {
		w.WriteHeader(resp.StatusCode)
		return
	}

	// Stream chunk by chunk and flush each one. An idle timer cancels the
	// upstream request when its body stalls; write deadlines cover slow clients.
	// The status is committed only once the first read succeeds, so a body
	// that fails before its first byte still gets a 502.
	rc := http.NewResponseController(w)
	stalled := time.AfterFunc(p.idle, cancel)
	defer stalled.Stop()
	buf := make([]byte, 32*1024)
	var written int64
	committed := false
	for {
		n, readErr := resp.Body.Read(buf)
		if !committed && (n > 0 || readErr == io.EOF) {
			w.WriteHeader(resp.StatusCode)
			committed = true
		}
		if n > 0 {
			stalled.Reset(p.idle)
			_ = rc.SetWriteDeadline(time.Now().Add(p.idle))
			if _, err := w.Write(buf[:n]); err != nil {
				panic(http.ErrAbortHandler) // the client went away
			}
			if err := rc.Flush(); err != nil {
				panic(http.ErrAbortHandler)
			}
			stalled.Reset(p.idle) // a slow write must not eat into the upstream budget
			written += int64(n)
		}
		if readErr == io.EOF {
			return
		}
		if readErr != nil {
			if r.Context().Err() != nil {
				panic(http.ErrAbortHandler) // the client went away
			}
			log.Printf("upstream %s response interrupted after %d bytes (%T)", host, written, readErr)
			if !committed {
				clear(h)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			panic(http.ErrAbortHandler)
		}
	}
}

func logUpstreamError(host string, err error) {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	var certErr *tls.CertificateVerificationError
	switch {
	case errors.As(err, &certErr):
		log.Printf("upstream %s TLS certificate verification failed; install the system ca-certificates package (apt-get/dnf/zypper/pacman, or apk add ca-certificates on Alpine)", host)
	case errors.Is(err, context.DeadlineExceeded):
		log.Printf("upstream %s connection timed out", host)
	default:
		// Error text can include a redirect Location or a signed query.
		log.Printf("upstream %s request failed (%T)", host, err)
	}
}
