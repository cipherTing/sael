// Command sael-gateway runs the HTTP proxy and administration UI.
package main

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cipherTing/sael/gateway/internal/classifier"
	"github.com/cipherTing/sael/gateway/internal/config"
	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/store"
	"github.com/cipherTing/sael/gateway/internal/version"
)

const (
	defaultRetentionDays = 30
	uiCSP                = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("sael-gateway %s (%s)\n", version.Version, version.Revision)
		return
	}
	if err := run(); err != nil {
		slog.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}

func openClassifier(ctx context.Context, cfg config.Config) (gateway.Classifier, <-chan struct{}, func(), error) {
	if cfg.ClassifierMode == "cli" {
		process, err := classifier.NewCLI(ctx, cfg.CLIPath)
		if err != nil {
			return nil, nil, nil, err
		}
		return process, process.Done(), process.Close, nil
	}
	inproc := classifier.NewInProcess()
	return inproc, inproc.Done(), inproc.Close, nil
}

func effectiveRetentionDays(days *int) int {
	if days == nil || *days <= 0 {
		return defaultRetentionDays
	}
	return *days
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	db, err := store.Open(ctx, cfg.DatabaseURL, cfg.SpoolPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.InitCredentials(ctx, cfg.CredentialEncryptionKey); err != nil {
		return err
	}
	reviewCache, err := store.OpenReviewCache(ctx, db, cfg.ReviewCacheRedisURL, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer reviewCache.Close()
	if cfg.Upstream != nil {
		if err := db.SeedUpstream(ctx, cfg.Upstream.String()); err != nil {
			return err
		}
	}
	if err := db.SeedJevDefaults(ctx, cfg.JevMaxInputChars); err != nil {
		return err
	}
	runtimeStore, err := store.OpenRedis(ctx, db, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer runtimeStore.Close()
	clf, classifierDone, closeClassifier, err := openClassifier(ctx, cfg)
	if err != nil {
		return err
	}
	defer closeClassifier()
	api := gateway.New(runtimeStore, clf, cfg.AdminPassword)
	api.ClassifierMode = cfg.ClassifierMode
	api.ReviewCache = reviewCache
	defer api.Close()
	api.Timeout = cfg.Timeout
	api.MaxBodyBytes = cfg.MaxRequestBodySize
	api.AdminMaxBodyBytes = cfg.AdminMaxBodyBytes
	api.MaxInFlightBodyBytes = cfg.MaxInFlightBodyBytes
	api.AsyncReviewConcurrency = cfg.AsyncReviewConcurrency
	api.ReviewAPIMaxConcurrent = cfg.ReviewAPIMaxConcurrent
	api.SetUpstreamMaxIdleConnsPerHost(cfg.UpstreamMaxIdleConnsPerHost)
	api.TrustedProxies = cfg.TrustedProxies
	api.IngressAddress, api.PublicIngressURL = cfg.Listen, cfg.PublicIngressURL
	servers := []*http.Server{
		{Addr: cfg.AdminListen, Handler: webHandler(api.AdminHandler(), cfg.WebDir), ReadHeaderTimeout: cfg.ReadHeaderTimeout, MaxHeaderBytes: cfg.MaxHeaderBytes, IdleTimeout: cfg.IdleTimeout},
		{Addr: cfg.Listen, Handler: api, ReadHeaderTimeout: cfg.ReadHeaderTimeout, MaxHeaderBytes: cfg.MaxHeaderBytes, IdleTimeout: cfg.IdleTimeout},
	}
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		var lastPrune time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				work, cancel := context.WithTimeout(ctx, 10*time.Second)
				if err := db.Replay(work); err != nil {
					slog.Error("local spool replay failed", "error", err)
				}
				if p, err := runtimeStore.Policy(work); err == nil {
					if err := runtimeStore.PruneTrustedKeys(work, p.TrustedKeyIdle()); err != nil {
						slog.Warn("trusted credential cleanup failed", "error", err)
					}
				}
				if time.Since(lastPrune) >= 24*time.Hour {
					if p, err := db.Policy(work); err == nil {
						days := effectiveRetentionDays(p.RetentionDays)
						if err := db.Prune(work, days); err != nil {
							slog.Error("event pruning failed", "error", err)
						} else {
							if err := runtimeStore.PruneCredentials(work); err != nil {
								slog.Warn("credential cleanup failed", "error", err)
							}
							lastPrune = time.Now()
						}
					}
				}
				cancel()
			}
		}
	}()
	slog.Info("gateway listening", "version", version.Version, "revision", version.Revision, "classifier_mode", cfg.ClassifierMode, "admin", cfg.AdminListen, "ingress", cfg.Listen)
	return serve(ctx, servers, classifierDone)
}

func shutdownServers(servers []*http.Server, timeout time.Duration) {
	if len(servers) == 0 {
		return
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		wg.Add(1)
		go func(s *http.Server) {
			defer wg.Done()
			if err := s.Shutdown(shutdownCtx); err != nil {
				_ = s.Close()
			}
		}(srv)
	}
	wg.Wait()
}

func serve(ctx context.Context, servers []*http.Server, classifierDone <-chan struct{}) error {
	listeners := make([]net.Listener, 0, len(servers))
	for _, server := range servers {
		listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", server.Addr)
		if err != nil {
			for _, open := range listeners {
				_ = open.Close()
			}
			return err
		}
		listeners = append(listeners, listener)
	}
	errorsCh := make(chan error, len(servers))
	for i, server := range servers {
		go func() { errorsCh <- server.Serve(listeners[i]) }()
	}
	var result error
	select {
	case <-ctx.Done():
	case <-classifierDone:
		result = errors.New("classifier CLI exited; stopping gateway")
	case result = <-errorsCh:
	}
	shutdownServers(servers, 10*time.Second)
	if errors.Is(result, http.ErrServerClosed) {
		return nil
	}
	return result
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	if status >= 200 && status < 300 && status != http.StatusNoContent && status != http.StatusPartialContent && g.Header().Get("Content-Encoding") == "" {
		g.Header().Del("Content-Length")
		g.Header().Set("Content-Encoding", "gzip")
		zw := gzipWriterPool.Get().(*gzip.Writer)
		zw.Reset(g.ResponseWriter)
		g.gz = zw
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.gz != nil {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Close() {
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}

func acceptsGzip(acceptEncoding string) bool {
	if acceptEncoding == "" {
		return false
	}
	for part := range strings.SplitSeq(acceptEncoding, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		encoding := item
		q := 1.0
		if semi := strings.IndexByte(item, ';'); semi >= 0 {
			encoding = strings.TrimSpace(item[:semi])
			for param := range strings.SplitSeq(item[semi+1:], ";") {
				kv := strings.TrimSpace(param)
				if len(kv) > 2 && (kv[0] == 'q' || kv[0] == 'Q') && kv[1] == '=' {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(kv[2:]), 64); err == nil {
						q = parsed
					}
				}
			}
		}
		if strings.EqualFold(encoding, "gzip") && q > 0 {
			return true
		}
	}
	return false
}

func isCompressibleExt(cleanPath string) bool {
	switch strings.ToLower(path.Ext(cleanPath)) {
	case ".js", ".mjs", ".css", ".svg", ".html", ".json":
		return true
	default:
		return false
	}
}

func setSecurityHeaders(h http.Header, includeCSP bool) {
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if includeCSP {
		h.Set("Content-Security-Policy", uiCSP)
	}
}

func webHandler(api http.Handler, dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/") || r.URL.Path == "/metrics" {
			setSecurityHeaders(w.Header(), false)
			api.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/v1beta/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("ok"))
			return
		}
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}

		setSecurityHeaders(w.Header(), true)
		cleanPath := path.Clean("/" + r.URL.Path)
		name := filepath.Join(dir, strings.TrimPrefix(cleanPath, "/"))
		if cleanPath != "/index.html" {
			if info, err := os.Stat(name); err == nil && !info.IsDir() {
				if strings.HasPrefix(cleanPath, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				out := w
				if isCompressibleExt(cleanPath) {
					w.Header().Add("Vary", "Accept-Encoding")
					if r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
						gzw := &gzipResponseWriter{ResponseWriter: w}
						defer gzw.Close()
						out = gzw
					}
				}
				files.ServeHTTP(out, r)
				return
			}
		}

		indexPath := filepath.Join(dir, "index.html")
		f, err := os.Open(indexPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Add("Vary", "Accept-Encoding")
		out := w
		if r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
			gzw := &gzipResponseWriter{ResponseWriter: w}
			defer gzw.Close()
			out = gzw
		}
		http.ServeContent(out, r, "index.html", info.ModTime(), f)
	})
}
