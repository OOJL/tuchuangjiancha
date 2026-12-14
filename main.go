package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui/index.html
var assets embed.FS

type Result struct {
	URL      string `json:"url"`
	FinalURL string `json:"final_url,omitempty"`
	State    string `json:"state"`
	Code     int    `json:"code,omitempty"`
	Type     string `json:"type,omitempty"`
	Size     int64  `json:"size"`
	Method   string `json:"method,omitempty"`
	Millis   int64  `json:"ms"`
	Detail   string `json:"detail"`
}

func validateURL(s string) (*url.URL, error) {
	if len(s) > 4096 {
		return nil, errors.New("URL too long")
	}
	u, e := url.Parse(s)
	if e != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("only public HTTP(S) URLs without credentials are supported")
	}
	if p := u.Port(); p != "" && !((u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443")) {
		return nil, errors.New("only standard HTTP(S) ports are supported")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || !strings.Contains(host, ".") {
		if a, e := netip.ParseAddr(host); e != nil || !publicIP(a) {
			return nil, errors.New("local addresses are not supported")
		}
	}
	if a, e := netip.ParseAddr(host); e == nil && !publicIP(a) {
		return nil, errors.New("non-public address")
	}
	u.Fragment = ""
	return u, nil
}

var blocked = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("2002::/16"),
}

func publicIP(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
func publicDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil {
		return nil, e
	}
	addrs, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if e != nil {
		return nil, e
	}
	// Resolve once and use only public IPs, including on redirects.
	for _, a := range addrs {
		if !publicIP(a) {
			return nil, errors.New("host resolves to a non-public address")
		}
	}
	var last error = errors.New("no public address")
	d := net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	for _, a := range addrs {
		c, e := d.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
		if e == nil {
			return c, nil
		}
		last = e
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

func newClient() *http.Client {
	t := &http.Transport{DialContext: publicDial, ForceAttemptHTTP2: true, MaxIdleConns: 16, MaxIdleConnsPerHost: 5, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: 15 * time.Second, DisableCompression: true}
	return &http.Client{Transport: t, Timeout: 20 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		_, e := validateURL(req.URL.String())
		return e
	}}
}

// The global gate limits concurrency, and the spacing prevents request bursts.
type Gate struct {
	slots    chan struct{}
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

func newGate() *Gate { return &Gate{slots: make(chan struct{}, 5), interval: 250 * time.Millisecond} }
func (g *Gate) enter(ctx context.Context) error {
	select {
	case g.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (g *Gate) leave() { <-g.slots }
func (g *Gate) pace(ctx context.Context) error {
	g.mu.Lock()
	wait := time.Until(g.next)
	if wait < 0 {
		wait = 0
	}
	g.next = time.Now().Add(wait + g.interval)
	g.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func check(ctx context.Context, client *http.Client, gate *Gate, raw string) (r Result) {
	start := time.Now()
	r = Result{URL: raw, State: "unknown", Size: -1}
	defer func() { r.Millis = time.Since(start).Milliseconds() }()
	u, e := validateURL(raw)
	if e != nil {
		r.Detail = e.Error()
		return
	}
	if e = gate.enter(ctx); e != nil {
		r.Detail = e.Error()
		return
	}
	defer gate.leave()
	if e = gate.pace(ctx); e != nil {
		r.Detail = e.Error()
		return
	}
	// HEAD only. Do not retrieve image data or render previews.
	req, e := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if e != nil {
		r.Detail = e.Error()
		return
	}
	req.Header.Set("User-Agent", "ImageLinkChecker/1.0 (HEAD availability check)")
	req.Header.Set("Accept", "image/*,*/*;q=0.5")
	r.Method = "HEAD"
	resp, e := client.Do(req)
	if e != nil {
		r.Detail = e.Error()
		return
	}
	defer resp.Body.Close()
	r.Code = resp.StatusCode
	r.Type = resp.Header.Get("Content-Type")
	r.Size = resp.ContentLength
	if resp.Request != nil {
		r.FinalURL = resp.Request.URL.String()
	}
	ct, _, _ := mime.ParseMediaType(r.Type)
	switch {
	case r.Code == 404 || r.Code == 410:
		r.State = "missing"
		r.Detail = "HTTP " + strconv.Itoa(r.Code)
	case r.Code >= 200 && r.Code < 300 && strings.HasPrefix(strings.ToLower(ct), "image/") && r.Size != 0:
		r.State = "ok"
		r.Detail = "HTTP image response"
	case r.Code == 429:
		r.Detail = "Rate limited"
		if x := resp.Header.Get("Retry-After"); x != "" {
			r.Detail += "; Retry-After: " + x
		}
	case r.Code == 403 || r.Code == 401:
		r.Detail = "Access denied"
	case r.Code == 405 || r.Code == 501:
		r.Detail = "Server does not support HEAD"
	case r.Code >= 200 && r.Code < 300:
		r.Detail = "Non-image or empty response; verify manually"
	default:
		r.Detail = "HTTP " + strconv.Itoa(r.Code)
	}
	return
}

func launchBrowser(s string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", s)
	case "darwin":
		c = exec.Command("open", s)
	default:
		c = exec.Command("xdg-open", s)
	}
	_ = c.Start()
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("Image Link Checker 1.0.0")
		return
	}
	listener, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		log.Fatal(e)
	}
	secret := make([]byte, 24)
	if _, e = rand.Read(secret); e != nil {
		log.Fatal(e)
	}
	token := hex.EncodeToString(secret)
	origin := "http://" + listener.Addr().String()
	client := newClient()
	gate := newGate()
	mux := http.NewServeMux()
	var srv *http.Server
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || r.Method != "GET" || r.URL.Query().Get("token") != token {
			http.NotFound(w, r)
			return
		}
		b, _ := assets.ReadFile("ui/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "POST" || r.Header.Get("X-Checker-Token") != token || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin {
			http.Error(w, "Forbidden", 403)
			return false
		}
		return true
	}
	mux.HandleFunc("/api/check", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var in struct {
			URL string `json:"url"`
		}
		d := json.NewDecoder(r.Body)
		if d.Decode(&in) != nil {
			http.Error(w, "Invalid request", 400)
			return
		}
		if e := d.Decode(new(any)); e != io.EOF {
			http.Error(w, "Invalid request", 400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		out := check(ctx, client, gate, in.URL)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte("OK"))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}()
	})
	srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != listener.Addr().String() {
			http.Error(w, "Invalid host", 403)
			return
		}
		mux.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 60 * time.Second}
	address := origin + "/?token=" + token
	fmt.Println("Image Link Checker 1.0.0")
	fmt.Println(address)
	fmt.Println("Close this window or click Exit in the browser to stop.")
	launchBrowser(address)
	if e = srv.Serve(listener); e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
