package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseTarget(t *testing.T) {
	tests := []struct {
		name, request, want string
	}{
		{"https", "/https://github.com/a/b/raw/main/hello%20world%23.txt?x=a%2Bb&y=1", "https://github.com/a/b/raw/main/hello%20world%23.txt?x=a%2Bb&y=1"},
		{"http", "/http://GITHUB.COM:443/a/b/raw/main/file", "https://github.com/a/b/raw/main/file"},
		{"nginx", "/https:/github.com/a/b/raw/main/file", "https://github.com/a/b/raw/main/file"},
		{"no scheme", "/raw.githubusercontent.com/a/b/main/file?", "https://raw.githubusercontent.com/a/b/main/file?"},
		{"blob encoding", "/https://github.com/a/b/blob/feat%2fname/a%3Fb?x=%2f", "https://github.com/a/b/raw/feat%2fname/a%3Fb?x=%2f"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tt.request, nil)
			target, err := parseTarget(r.URL)
			if err != nil {
				t.Fatal(err)
			}
			before := target.String()
			got, ok := allowed(target)
			if !ok || got.String() != tt.want {
				t.Fatalf("allowed(%s) = %v, %v; want %s", before, got, ok, tt.want)
			}
			if target.String() != before {
				t.Fatal("allowed mutated the input")
			}
		})
	}
}

func TestAllowed(t *testing.T) {
	tests := []struct {
		target string
		ok     bool
	}{
		{"github.com/a/b/raw/main/file", true},
		{"github.com/a/b/blob/main/file", true},
		{"github.com/a/b/releases/download/v1/file.zip", true},
		{"github.com/a/b/releases/download/rel%2Fv1/file.zip", true},
		{"github.com/a/b/releases/latest/download/file.zip", true},
		{"github.com/a/b/archive/refs/heads/main.zip", true},
		{"github.com/a/b/archive/refs/tags/v1.tar.gz", true},
		{"github.com/a/b", false},
		{"github.com/a/b/issues/1", false},
		{"github.com/a/b/releases/tag/v1", false},
		{"github.com/a/b/releases/download/v1", false},
		{"github.com/a/b/releases/latest/download", false},
		{"github.com/a/b/blob/main", false},
		{"github.com/a/b/archive/index.html", false},
		{"github.com/a/b/raw/main/../../issues", false},
		{"github.com/a/b/raw/main/%2e%2e%2fissues", false},
		{"github.com/a/b/raw/main/a%5Cb", false},
		{"github.com/a%2Fb/c/raw/main/file", false},
		{"github.com/a../b/raw/main/file", false},
		{"github.com//b/raw/main/file", false},
		{"raw.githubusercontent.com/a/b/main/d/file", true},
		{"raw.githubusercontent.com/a/b/main", false},
		{"raw.githubusercontent.com/a/../main/file", false},
		{"codeload.github.com/a/b/zip/refs/heads/main", true},
		{"codeload.github.com/a/b/tar.gz/main", true},
		{"codeload.github.com/a/b/legacy.zip/main", true},
		{"codeload.github.com/a/b/legacy.tar.gz/main", true},
		{"codeload.github.com/a/b/tar/main", false},
		{"codeload.github.com/a/b/zip", false},
		{"release-assets.githubusercontent.com/path?sig=a%2Bb", true},
		{"release-assets.githubusercontent.com", true},
		{"release-assets.githubusercontent.com:444/path", false},
		{"objects.githubusercontent.com/path", true},
		{"objects.githubusercontent.com:443/path", true},
		{"objects.githubusercontent.com.evil.example/path", false},
		{"github.com:80/a/b/raw/main/file", false},
		{"github.com:/a/b/raw/main/file", true},
		{"GitHub.COM/a/b/raw/main/file", true},
		{"github.com@evil.example/a/b/raw/main/file", false},
		{"evil.example/github.com/a/b/raw/main/file", false},
		{"127.0.0.1/a/b/raw/main/file", false},
		{"[::1]/a/b/raw/main/file", false},
		{"xn--gthub-n4a.com/a/b/raw/main/file", false},
		{"user:pass@github.com/a/b/raw/main/file", false},
		{"api.github.com/repos/a/b", false},
		{"gist.github.com/a/b", false},
		{"gist.githubusercontent.com/a/b/raw/file", false},
		{"github.com./a/b/raw/main/file", false},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			u, err := url.Parse("https://" + tt.target)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := allowed(u); ok != tt.ok {
				t.Fatalf("allowed = %v; want %v", ok, tt.ok)
			}
		})
	}
	u, err := url.Parse("ftp://github.com/a/b/raw/main/file")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := allowed(u); ok {
		t.Fatal("allowed FTP")
	}
}

func TestRejectRequest(t *testing.T) {
	tests := []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/https://github.com/a/b/raw/main/file", 405},
		{http.MethodGet, "/", 404},
		{http.MethodGet, "/https://api.github.com/", 403},
	}
	p := newProxy(nil)
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, nil))
			if w.Code != tt.want || w.Body.Len() != 0 {
				t.Fatalf("got %d with body %q; want %d with an empty body", w.Code, w.Body, tt.want)
			}
		})
	}
}

func testProxy(t *testing.T, upstream http.HandlerFunc) *proxy {
	t.Helper()
	server := httptest.NewTLSServer(upstream)
	t.Cleanup(server.Close)
	transport := &http.Transport{
		DisableCompression: true,
		TLSClientConfig:    &tls.Config{InsecureSkipVerify: true}, // local test server only
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return newProxy(transport)
}

func TestProxyDownload(t *testing.T) {
	p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		for name, want := range map[string]string{
			"Range": "bytes=1-3", "If-Range": "\"v1\"", "If-None-Match": "\"old\"",
			"If-Modified-Since": "Mon, 01 Dec 2025 00:00:00 GMT", "Accept": "application/octet-stream",
			"Accept-Encoding": "gzip", "User-Agent": "github-mirror", "Cookie": "",
			"Authorization": "", "X-Forwarded-For": "",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("upstream received %s = %q; want %q", name, got, want)
			}
		}
		switch r.Host + r.URL.EscapedPath() {
		case "github.com/a/b/releases/latest/download/file":
			w.Header().Set("Location", "../../download/v1/file")
			w.WriteHeader(http.StatusFound)
		case "github.com/a/b/releases/download/v1/file":
			w.Header().Set("Location", "//release-assets.githubusercontent.com/a%2fb?sig=a%2Bb")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "release-assets.githubusercontent.com/a%2fb":
			w.Header().Set("X-Upstream-Method", r.Method)
			if r.URL.RawQuery != "sig=a%2Bb" {
				t.Errorf("upstream received altered query %q", r.URL.RawQuery)
			}
			for name, value := range map[string]string{
				"Content-Range": "bytes 1-3/5", "Content-Length": "3", "Content-Type": "application/octet-stream",
				"Content-Disposition": "attachment; filename=file", "Content-Encoding": "gzip",
				"Accept-Ranges": "bytes", "Etag": "\"v1\"", "Cache-Control": "private",
				"Connection": "X-Internal", "X-Internal": "true", "Proxy-Custom": "true", "Set-Cookie": "a=b",
				"Strict-Transport-Security": "max-age=3600", "Content-Security-Policy": "default-src 'none'",
			} {
				w.Header().Set(name, value)
			}
			w.WriteHeader(http.StatusPartialContent)
			if r.Method == http.MethodGet {
				fmt.Fprint(w, "123")
			}
		default:
			t.Errorf("unexpected upstream route %s%s", r.Host, r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			r := httptest.NewRequest(method, "/https://github.com/a/b/releases/latest/download/file", nil)
			r.Header.Set("Range", "bytes=1-3")
			r.Header.Set("If-Range", "\"v1\"")
			r.Header.Set("If-None-Match", "\"old\"")
			r.Header.Set("If-Modified-Since", "Mon, 01 Dec 2025 00:00:00 GMT")
			r.Header.Set("Accept", "application/octet-stream")
			r.Header.Set("Accept-Encoding", "gzip")
			r.Header.Set("Cookie", "session=secret")
			r.Header.Set("Authorization", "Bearer secret")
			r.Header.Set("X-Forwarded-For", "192.0.2.25")
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			response := w.Result()
			defer response.Body.Close()
			if response.StatusCode != http.StatusPartialContent {
				t.Fatalf("status = %d; want 206", response.StatusCode)
			}
			for name, want := range map[string]string{
				"Content-Range": "bytes 1-3/5", "Content-Length": "3", "Content-Encoding": "gzip",
				"Content-Type": "application/octet-stream", "Content-Disposition": "attachment; filename=file",
				"Etag": "\"v1\"", "Cache-Control": "private",
				"Accept-Ranges": "bytes", "X-Upstream-Method": method, "Connection": "", "X-Internal": "", "Proxy-Custom": "",
				"Set-Cookie": "", "Strict-Transport-Security": "",
				"Content-Security-Policy": "default-src 'none'; sandbox", "X-Content-Type-Options": "nosniff",
			} {
				if got := response.Header.Get(name); got != want {
					t.Errorf("response %s = %q; want %q", name, got, want)
				}
			}
			wantBody := "123"
			if method == http.MethodHead {
				wantBody = ""
			}
			body, err := io.ReadAll(response.Body)
			if err != nil || string(body) != wantBody {
				t.Fatalf("body = %q, %v; want %q", body, err, wantBody)
			}
		})
	}
}

func TestProxyRedirectRejection(t *testing.T) {
	tests := []struct {
		name, location string
		want           int
	}{
		{"external", "https://example.com/secret", 403},
		{"unsafe path", "/a/b/issues/7", 403},
		{"malformed", "/%u1234", 403},
		{"loop", "/a/b/raw/main/file", 502},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Host != "github.com" || !strings.HasPrefix(r.URL.Path, "/a/b/raw/") {
					t.Errorf("request reached disallowed target %s%s", r.Host, r.URL.Path)
				}
				w.Header().Set("Location", tt.location)
				w.WriteHeader(http.StatusMovedPermanently)
			})
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/https://github.com/a/b/raw/main/file", nil))
			if w.Code != tt.want || w.Header().Get("Location") != "" || w.Body.Len() > 0 {
				t.Fatalf("status = %d, Location = %q, body = %q; want %d, no Location and empty body", w.Code, w.Header().Get("Location"), w.Body, tt.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// captureLog redirects the standard logger for one test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func TestProxyDropsLocationAndRefresh(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusMultipleChoices, http.StatusCreated} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "https://evil.example/landing")
				w.Header().Set("Refresh", "0; url=https://evil.example/")
				w.WriteHeader(status)
			})
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/https://github.com/a/b/raw/main/file", nil))
			if w.Code != status || w.Header().Get("Location") != "" || w.Header().Get("Refresh") != "" {
				t.Fatalf("status = %d, Location = %q, Refresh = %q", w.Code, w.Header().Get("Location"), w.Header().Get("Refresh"))
			}
		})
	}
}

func TestProxyUpstreamFailure(t *testing.T) {
	tests := []struct {
		name, wantLog string
		err           error
	}{
		{"dial", "request failed", errors.New(`dial tcp: Get "https://release-assets.githubusercontent.com/x?sig=SECRET"`)},
		{"certificate", "ca-certificates", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}},
		{"timeout", "timed out", context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLog(t)
			p := newProxy(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, &url.Error{Op: "Get", URL: r.URL.String() + "?sig=SECRET", Err: tt.err}
			}))
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/https://github.com/a/b/releases/download/v1/f", nil))
			if w.Code != http.StatusBadGateway || w.Body.Len() != 0 {
				t.Fatalf("got %d with body %q; want 502 with an empty body", w.Code, w.Body)
			}
			if !strings.Contains(logs.String(), tt.wantLog) || strings.Contains(logs.String(), "SECRET") {
				t.Fatalf("log = %q; want %q and no signed query", logs, tt.wantLog)
			}
		})
	}
}

// serveProxy runs the proxy behind a real HTTP server, so streaming, flushing
// and client disconnects behave as in production.
func serveProxy(t *testing.T, p *proxy) string {
	t.Helper()
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)
	return server.URL
}

func TestProxyStreamsBeforeUpstreamFinishes(t *testing.T) {
	release := make(chan struct{})
	p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "first")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	base := serveProxy(t, p)
	defer close(release)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(base + "/https://github.com/a/b/raw/main/file")
	if err != nil {
		t.Fatalf("headers did not arrive while upstream was still sending: %v", err)
	}
	defer resp.Body.Close()
	chunk := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, chunk); err != nil || string(chunk) != "first" {
		t.Fatalf("first chunk = %q, %v", chunk, err)
	}
}

func TestProxyCancelsUpstream(t *testing.T) {
	for _, tt := range []struct {
		name       string
		idle       time.Duration
		disconnect bool
	}{
		{"stalled upstream", 100 * time.Millisecond, false},
		{"client disconnect", time.Minute, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			canceled := make(chan struct{})
			p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "x")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(canceled)
				case <-time.After(5 * time.Second):
				}
			})
			p.idle = tt.idle
			base := serveProxy(t, p)
			resp, err := http.Get(base + "/https://github.com/a/b/raw/main/file")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			if tt.disconnect {
				resp.Body.Close()
			} else {
				defer resp.Body.Close()
				if _, err := io.ReadAll(resp.Body); err == nil {
					t.Error("stalled download ended without an error; want a truncated response")
				}
			}
			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatal("upstream request was not canceled")
			}
		})
	}
}

func TestProxyServesAttachments(t *testing.T) {
	tests := []struct{ upstream, want string }{
		{"", "attachment"},
		{"inline; filename=page.html", "attachment"},
		{"Attachment; filename=app.zip", "Attachment; filename=app.zip"},
	}
	for _, tt := range tests {
		t.Run(tt.upstream, func(t *testing.T) {
			p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				if tt.upstream != "" {
					w.Header().Set("Content-Disposition", tt.upstream)
				}
				fmt.Fprint(w, `<meta http-equiv="refresh" content="0;url=https://evil.example/">`)
			})
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/https://github.com/a/b/raw/main/page.html", nil))
			h := w.Header()
			if w.Code != http.StatusOK || h.Get("Content-Disposition") != tt.want ||
				h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
				t.Fatalf("status = %d, headers = %v", w.Code, h)
			}
		})
	}
}

func TestProxyStatusWithoutBody(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotModified, http.StatusNotFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			p := testProxy(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/https://github.com/a/b/raw/main/file", nil))
			if w.Code != status || w.Body.Len() != 0 {
				t.Fatalf("got %d with body %q; want %d with an empty body", w.Code, w.Body, status)
			}
		})
	}
}

func TestProxyStallBeforeFirstByte(t *testing.T) {
	logs := captureLog(t)
	p := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	p.idle = 100 * time.Millisecond
	resp, err := http.Get(serveProxy(t, p) + "/https://github.com/a/b/raw/main/file")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Content-Type") != "" {
		t.Fatalf("status = %d, Content-Type = %q; want 502 without upstream headers", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(logs.String(), "after 0 bytes") {
		t.Fatalf("log = %q", logs)
	}
}
