package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"
)

type redirectTransport struct{ dest string }

func (t redirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(t.dest)
	clone := r.Clone(r.Context())
	u.Path = r.URL.Path
	clone.URL = u
	clone.Host = u.Host
	return http.DefaultTransport.RoundTrip(clone)
}
func TestCheck(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "HEAD" {
			t.Error("unexpected method", r.Method)
		}
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "24")
		case "/missing":
			w.WriteHeader(404)
		case "/rate":
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(429)
		case "/blocked":
			w.WriteHeader(403)
		case "/unsupported":
			w.WriteHeader(405)
		case "/html":
			w.Header().Set("Content-Type", "text/html")
		case "/empty":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "0")
		case "/gone":
			w.WriteHeader(410)
		}
	}))
	defer s.Close()
	c := &http.Client{Transport: redirectTransport{s.URL}}
	g := newGate()
	g.interval = 0
	for _, v := range []struct {
		p, state string
		code     int
	}{{"ok", "ok", 200}, {"missing", "missing", 404}, {"gone", "missing", 410}, {"rate", "unknown", 429}, {"blocked", "unknown", 403}, {"unsupported", "unknown", 405}, {"html", "unknown", 200}, {"empty", "unknown", 200}} {
		r := check(context.Background(), c, g, "https://example.org/"+v.p)
		if r.State != v.state || r.Code != v.code {
			t.Errorf("%s: %+v", v.p, r)
		}
	}
}
func TestURL(t *testing.T) {
	for _, s := range []string{"file:///etc/passwd", "http://127.0.0.1/a", "http://10.1.2.3/a", "http://169.254.169.254/", "http://[::1]/", "http://localhost/a", "http://a.local/a", "http://example.com:8080/", "http://user:pass@example.com/"} {
		if _, e := validateURL(s); e == nil {
			t.Error("accepted", s)
		}
	}
	if _, e := validateURL("https://files.catbox.moe/abc123.png"); e != nil {
		t.Fatal(e)
	}
	if publicIP(netip.MustParseAddr("100.64.1.1")) {
		t.Fatal("CGNAT accepted")
	}
}
func TestCancel(t *testing.T) {
	ctx, c := context.WithCancel(context.Background())
	c()
	g := newGate()
	g.next = time.Now().Add(time.Second)
	r := check(ctx, newClient(), g, "https://example.org/a")
	if r.State != "unknown" {
		t.Fatal(r)
	}
}
