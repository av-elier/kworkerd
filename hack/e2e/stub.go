//go:build ignore

// Minimal stdlib-only e2e test stub compiled into a static FROM scratch image
// (USER 65532:65532). Supports four pinned, non-proxying modes:
//   - tls-proxy: TLS termination forwarding solely to a cluster/loopback S3 URL
//     while preserving the incoming Host header for AWS SigV4.
//   - otlp: HTTP OTLP collector recording POST count and constant-time header
//     match bool (never logging raw header values or exposing reusable hashes).
//   - tarpit: accepts TCP connections silently for bounded-timeout tests and
//     exposes accepted count on a separate status port.
//   - bad-digest-registry: minimal OCI registry returning a valid manifest with
//     a lying Docker-Content-Digest header (matching internal/stager/oci_test.go).
package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxConns      = 64
	maxBodyBytes  = 4 << 20
	maxProxyBytes = 16 << 20
)

type limitListener struct {
	net.Listener
	sem chan struct{}
}

func newLimitListener(ln net.Listener, n int) net.Listener {
	return &limitListener{Listener: ln, sem: make(chan struct{}, n)}
}

func (l *limitListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	select {
	case l.sem <- struct{}{}:
		return &releaseConn{Conn: conn, sem: l.sem}, nil
	default:
		_ = conn.Close()
		return &rejectedConn{}, nil
	}
}

type releaseConn struct {
	net.Conn
	sem  chan struct{}
	done atomic.Bool
}

func (c *releaseConn) Close() error {
	if c.done.CompareAndSwap(false, true) {
		<-c.sem
	}
	return c.Conn.Close()
}

type rejectedConn struct {
	net.Conn
}

func (c *rejectedConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *rejectedConn) Write([]byte) (int, error)        { return 0, io.EOF }
func (c *rejectedConn) Close() error                     { return nil }
func (c *rejectedConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *rejectedConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *rejectedConn) SetDeadline(time.Time) error      { return nil }
func (c *rejectedConn) SetReadDeadline(time.Time) error  { return nil }
func (c *rejectedConn) SetWriteDeadline(time.Time) error { return nil }

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func listenLimited(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return newLimitListener(ln, maxConns), nil
}

func isAllowedUpstreamHost(host string) bool {
	h := host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		h = parsed
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return strings.HasSuffix(h, ".svc.cluster.local")
}

func runTLSProxy(listen, certFile, keyFile, upstream string) error {
	if certFile == "" || keyFile == "" {
		return fmt.Errorf("--cert and --key are required for tls-proxy")
	}
	up, err := url.Parse(upstream)
	if err != nil || up.Scheme != "http" || up.Host == "" || up.User != nil {
		return fmt.Errorf("invalid --upstream %q", upstream)
	}
	if !isAllowedUpstreamHost(up.Host) {
		return fmt.Errorf("upstream host %q must be loopback or *.svc.cluster.local", up.Host)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("loading TLS keypair: %w", err)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(up)
			// Preserve incoming Host header so AWS SigV4 matches the client signature.
			pr.Out.Host = pr.In.Host
		},
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 15 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 10 * time.Second,
			IdleConnTimeout:       30 * time.Second,
			MaxIdleConns:          16,
		},
	}
	ln, err := listenLimited(listen)
	if err != nil {
		return err
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	})
	srv := newHTTPServer(listen, http.MaxBytesHandler(proxy, maxProxyBytes))
	log.Printf("tls-proxy listening on %s -> %s", listen, up.Host)
	return srv.Serve(tlsLn)
}

func runOTLP(listen, expectHeaderName string) error {
	expected := os.Getenv("E2E_OTLP_EXPECT_HEADER_VALUE")
	var posts atomic.Int64
	var mismatches atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := posts.Load()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"posts":       p,
			"headerMatch": p > 0 && mismatches.Load() == 0,
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxBodyBytes))
		if expectHeaderName != "" && expected != "" {
			got := strings.TrimSpace(r.Header.Get(expectHeaderName))
			if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
				mismatches.Add(1)
			}
		} else {
			mismatches.Add(1)
		}
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	})
	ln, err := listenLimited(listen)
	if err != nil {
		return err
	}
	srv := newHTTPServer(listen, http.MaxBytesHandler(mux, maxBodyBytes))
	log.Printf("otlp stub listening on %s", listen)
	return srv.Serve(ln)
}

func runTarpit(listen, statusListen string) error {
	var accepted atomic.Int64
	statusMux := http.NewServeMux()
	statusMux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"accepted": accepted.Load(),
		})
	})
	statusLn, err := listenLimited(statusListen)
	if err != nil {
		return err
	}
	statusSrv := newHTTPServer(statusListen, statusMux)
	go func() {
		log.Printf("tarpit status listening on %s", statusListen)
		if err := statusSrv.Serve(statusLn); err != nil {
			log.Printf("tarpit status exited: %v", err)
		}
	}()

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	sem := make(chan struct{}, maxConns)
	log.Printf("tarpit listening on %s", listen)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		select {
		case sem <- struct{}{}:
			accepted.Add(1)
			go func(c net.Conn) {
				defer func() {
					<-sem
					_ = c.Close()
				}()
				_ = c.SetDeadline(time.Now().Add(30 * time.Second))
				_, _ = io.Copy(io.Discard, io.LimitReader(c, 1024))
			}(conn)
		default:
			_ = conn.Close()
		}
	}
}

func isDigestRef(ref string) bool {
	if !strings.HasPrefix(ref, "sha256:") || len(ref) != 7+64 {
		return false
	}
	_, err := hex.DecodeString(ref[7:])
	return err == nil
}

func runBadDigestRegistry(listen string) error {
	manifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	realSum := sha256.Sum256(manifest)
	realDigest := "sha256:" + hex.EncodeToString(realSum[:])

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/v2/" {
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte("{}"))
			}
			return
		}
		rest := strings.TrimPrefix(path, "/v2/")
		parts := strings.Split(rest, "/manifests/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ref := parts[1]
		if !isDigestRef(ref) || ref == realDigest {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", ref)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifest)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(manifest)
		}
	})
	ln, err := listenLimited(listen)
	if err != nil {
		return err
	}
	srv := newHTTPServer(listen, mux)
	log.Printf("bad-digest-registry listening on %s (real=%s)", listen, realDigest)
	return srv.Serve(ln)
}

func main() {
	mode := flag.String("mode", "", "tls-proxy | otlp | tarpit | bad-digest-registry")
	listen := flag.String("listen", "", "listen address")
	statusListen := flag.String("status-listen", ":9001", "status listen address (tarpit)")
	certFile := flag.String("cert", "", "TLS certificate path (tls-proxy)")
	keyFile := flag.String("key", "", "TLS private key path (tls-proxy)")
	upstream := flag.String("upstream", "http://rustfs.e2e-s3.svc.cluster.local:9000", "upstream URL (tls-proxy)")
	expectHeader := flag.String("expect-header-name", "x-e2e-token", "expected header name (otlp)")
	flag.Parse()

	var err error
	switch *mode {
	case "tls-proxy":
		addr := *listen
		if addr == "" {
			addr = ":9443"
		}
		err = runTLSProxy(addr, *certFile, *keyFile, *upstream)
	case "otlp":
		addr := *listen
		if addr == "" {
			addr = ":4318"
		}
		err = runOTLP(addr, *expectHeader)
	case "tarpit":
		addr := *listen
		if addr == "" {
			addr = ":9000"
		}
		err = runTarpit(addr, *statusListen)
	case "bad-digest-registry":
		addr := *listen
		if addr == "" {
			addr = ":5000"
		}
		err = runBadDigestRegistry(addr)
	default:
		err = fmt.Errorf("unknown --mode %q", *mode)
	}
	if err != nil {
		log.Fatalf("stub failed: %v", err)
	}
}
