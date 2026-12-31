// Package main serves only the fixed-group OpenAI endpoints. Authentication,
// routing, quota reservation and dispatch remain in New API over loopback.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/time/rate"
)

const bodyLimit = 16 << 20

func reject(w http.ResponseWriter, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, `{"error":{"message":"`+http.StatusText(code)+`","type":"gateway_error"}}`)
}

func endpoint(r *http.Request) bool {
	if r.RequestURI != r.URL.Path || r.URL.RawQuery != "" || r.URL.RawPath != "" || r.URL.IsAbs() {
		return false
	}
	switch r.URL.Path {
	case "/v1/models":
		return r.Method == http.MethodGet
	case "/v1/chat/completions", "/v1/responses":
		return r.Method == http.MethodPost
	}
	return false
}

func publicAPI(upstream *url.URL, concurrency int) http.Handler {
	slots := make(chan struct{}, concurrency)
	limiter := rate.NewLimiter(30, 60)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(upstream)
			p.Out.Host = upstream.Host
			headers := make(http.Header)
			// Keep the Responses affinity rule and its non-portable turn guard
			// intact. None of these fields grants identity, a group or a channel.
			for _, key := range []string{
				"Authorization", "Content-Type", "Accept", "User-Agent", "OpenAI-Beta", "X-Client-Request-Id",
				"Session-Id", "Session_id", "X-Session-Id", "X-Codex-Session-Id", "Thread_id", "Thread-Id",
				"Conversation-Id", "X-Conversation-Id", "X-Codex-Turn-Metadata", "X-Codex-Turn-State",
			} {
				if v := p.In.Header.Get(key); v != "" {
					headers.Set(key, v)
				}
			}
			p.Out.Header = headers
			p.SetXForwarded()
		},
		Transport:     &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext, MaxIdleConnsPerHost: concurrency, MaxConnsPerHost: concurrency, IdleConnTimeout: 75 * time.Second, ResponseHeaderTimeout: 180 * time.Second, DisableCompression: true},
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) {
			var size *http.MaxBytesError
			if errors.As(e, &size) {
				reject(w, http.StatusRequestEntityTooLarge)
				return
			}
			reject(w, http.StatusBadGateway)
		},
		ModifyResponse: func(res *http.Response) error {
			if res.StatusCode >= 300 && res.StatusCode < 400 {
				return errors.New("redirect not supported")
			}
			for name := range res.Header {
				switch strings.ToLower(name) {
				case "content-type", "content-encoding", "content-length", "cache-control", "x-request-id", "x-oneapi-request-id", "x-new-api-request-id", "retry-after", "openai-processing-ms":
				default:
					res.Header.Del(name)
				}
			}
			res.Header.Set("Cache-Control", "no-store")
			res.Trailer = nil
			if res.StatusCode >= 400 {
				// Upstream diagnostics can include vendor-specific account
				// details. Keep the status, retry and request correlation headers.
				_ = res.Body.Close()
				message := http.StatusText(res.StatusCode)
				if message == "" {
					message = "Upstream error"
				}
				body := `{"error":{"message":"` + message + `","type":"gateway_error"}}`
				res.Body = io.NopCloser(strings.NewReader(body))
				res.ContentLength = int64(len(body))
				res.TransferEncoding = nil
				res.Header.Set("Content-Type", "application/json")
				res.Header.Set("Content-Length", strconv.Itoa(len(body)))
				res.Header.Del("Content-Encoding")
			}
			return nil
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !endpoint(r) {
			reject(w, http.StatusNotFound)
			return
		}
		if !limiter.Allow() {
			reject(w, http.StatusTooManyRequests)
			return
		}
		auth := r.Header.Get("Authorization")
		if len(r.Header.Values("Authorization")) != 1 || len(auth) < 8 || !strings.EqualFold(auth[:7], "Bearer ") {
			reject(w, http.StatusUnauthorized)
			return
		}
		for key := range r.Header {
			k := strings.ToLower(strings.ReplaceAll(key, "_", "-"))
			if strings.HasPrefix(k, "x-sub") || k == "x-api-key" || k == "x-goog-api-key" || k == "upgrade" || k == "x-group" || k == "x-channel-id" || k == "x-new-api-group" || k == "x-oneapi-channel-id" || k == "content-encoding" {
				reject(w, http.StatusForbidden)
				return
			}
		}
		if len(r.Trailer) != 0 || r.Method == http.MethodGet && r.ContentLength != 0 {
			reject(w, http.StatusBadRequest)
			return
		}
		if r.ContentLength > bodyLimit {
			reject(w, http.StatusRequestEntityTooLarge)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			reject(w, http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
		proxy.ServeHTTP(w, r)
	})
}

func main() {
	backend, _ := url.Parse("http://127.0.0.1:19207")
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		log.Fatal("TLS credentials missing")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	srv := &http.Server{Addr: ":13389", Handler: publicAPI(backend, 24), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second, WriteTimeout: 15 * time.Minute, MaxHeaderBytes: 32 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		grace, stop := context.WithTimeout(context.Background(), 120*time.Second)
		defer stop()
		_ = srv.Shutdown(grace)
		close(done)
	}()
	err := srv.ListenAndServeTLS(filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"))
	if !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("failed to start V7 HTTPS listener")
	}
	<-done
}
