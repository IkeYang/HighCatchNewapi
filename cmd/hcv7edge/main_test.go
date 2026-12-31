package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func edgeTestHandler(t *testing.T, slots int, f http.HandlerFunc) http.Handler {
	t.Helper()
	backend := httptest.NewServer(f)
	t.Cleanup(backend.Close)
	address, err := url.Parse(backend.URL)
	require.NoError(t, err)
	return publicAPI(address, slots)
}

// Test the issuance script with the same standard library as a Go relay.
// OpenSSL verification alone cannot catch malformed DNS constraints in Go.
func TestPrivateIssuerWithGoRelay(t *testing.T) {
	for _, tool := range []string{"bash", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("requires the Linux certificate tools")
		}
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "bash", "../../deploy/gateway/cert.sh", dir, "127.0.0.1")
	require.NoError(t, cmd.Run())
	root, err := os.ReadFile(filepath.Join(dir, "highcatch-v7-ca.pem"))
	require.NoError(t, err)
	trust := x509.NewCertPool()
	require.True(t, trust.AppendCertsFromPEM(root))
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"))
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: trust, MinVersion: tls.VersionTLS12},
	}}
	defer client.CloseIdleConnections()
	resp, err := client.Get(server.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.NotEmpty(t, resp.TLS.VerifiedChains)
	require.Error(t, resp.TLS.PeerCertificates[0].VerifyHostname("127.0.0.2"))
}

func TestPublicContract(t *testing.T) {
	var calls atomic.Int32
	h := edgeTestHandler(t, 1, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, "Bearer example", r.Header.Get("Authorization"))
		assert.Equal(t, "test-session", r.Header.Get("Session-Id"))
		for _, key := range []string{"X-Codex-Session-Id", "Thread_id", "Thread-Id", "X-Codex-Turn-State"} {
			assert.Equal(t, "opaque-"+key, r.Header.Get(key))
		}
		assert.Empty(t, r.Header.Get("Cookie"))
		assert.NotEqual(t, "spoofed", r.Header.Get("X-Forwarded-For"))
		w.Header().Set("X-Request-Id", "correlation")
		w.Header().Set("Set-Cookie", "server-only")
		w.Header().Set("X-Private-Header", "server-only")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "ok")
	})
	for _, tc := range []struct {
		method, path, header string
		code                 int
	}{
		{"GET", "/v1/models", "", 200}, {"POST", "/v1/chat/completions", "", 200}, {"POST", "/v1/responses", "", 200},
		{"GET", "/", "", 404}, {"GET", "/api/status", "", 404}, {"POST", "/v1/models", "", 404},
		{"GET", "/v1/models?group=R", "", 404}, {"GET", "/v1/models/", "", 404}, {"POST", "/v1/embeddings", "", 404},
		{"POST", "/v1/responses", "Upgrade", 403}, {"GET", "/v1/models", "X-Sub-Group-Id", 403},
		{"GET", "/v1/models", "X-Api-Key", 403}, {"GET", "/v1/models", "X-Group", 403},
		{"GET", "/v1/models", "X-Channel-Id", 403}, {"GET", "/v1/models", "Authorization", 401},
		{"GET", "/v1/models", "missing", 401}, {"POST", "/v1/responses", "oversize", 413},
		{"POST", "/v1/responses", "trailers", 400},
	} {
		t.Run(fmt.Sprintf("%s %s %s", tc.method, tc.path, tc.header), func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Session-Id", "test-session")
			for _, key := range []string{"X-Codex-Session-Id", "Thread_id", "Thread-Id", "X-Codex-Turn-State"} {
				r.Header.Set(key, "opaque-"+key)
			}
			r.Header.Set("X-Forwarded-For", "spoofed")
			r.Header.Set("Cookie", "not-forwarded")
			r.Header.Set("Authorization", "Bearer example")
			switch tc.header {
			case "":
			case "missing":
				r.Header.Del("Authorization")
			case "oversize":
				r.ContentLength = bodyLimit + 1
			case "trailers":
				r.Trailer = http.Header{"Group": []string{"R"}}
			default:
				r.Header.Add(tc.header, "disallowed")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			require.Equal(t, tc.code, w.Code)
			assert.Empty(t, w.Header().Get("Set-Cookie"))
			assert.Empty(t, w.Header().Get("X-Private-Header"))
			if tc.code == 200 {
				assert.Equal(t, "correlation", w.Header().Get("X-Request-Id"))
				assert.Equal(t, "ok", w.Body.String())
			}
		})
	}
	assert.Equal(t, int32(3), calls.Load())
}

func TestEdgeErrorPrivacy(t *testing.T) {
	for _, code := range []int{302, 400, 403, 429, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			h := edgeTestHandler(t, 1, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-Id", "ref")
				w.Header().Set("Location", "internal")
				w.Header().Set("Retry-After", "4")
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "internal diagnostics")
			})
			r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			r.Header.Set("Authorization", "Bearer example")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if code == 302 {
				assert.Equal(t, 502, w.Code)
			} else {
				assert.Equal(t, code, w.Code)
				assert.Equal(t, "4", w.Header().Get("Retry-After"))
				assert.Equal(t, "ref", w.Header().Get("X-Request-Id"))
			}
			assert.Empty(t, w.Header().Get("Location"))
			assert.NotContains(t, w.Body.String(), "internal")
			assert.Contains(t, w.Body.String(), "gateway_error")
		})
	}
}

func TestEdgeProgressiveStreamAndCapacity(t *testing.T) {
	release := make(chan struct{})
	var complete sync.Once
	finish := func() { complete.Do(func() { close(release) }) }
	h := edgeTestHandler(t, 1, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: last\n\n")
	})
	edge := httptest.NewTLSServer(h)
	defer edge.Close()
	defer finish()
	client := edge.Client()
	client.Timeout = 3 * time.Second
	open := func() *http.Response {
		req, err := http.NewRequest(http.MethodPost, edge.URL+"/v1/responses", strings.NewReader("{}"))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer example")
		res, err := client.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	stream := open()
	require.Equal(t, 200, stream.StatusCode)
	reader := bufio.NewReader(stream.Body)
	first, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: first\n", first)
	require.Equal(t, 429, open().StatusCode)
	finish()
	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Contains(t, string(rest), "data: last")
	require.Equal(t, 200, open().StatusCode)
}

// TestOfflineListener is a process fixture for deploy/gateway/offline_relay.py.
// Neither socket may leave loopback. Only the disposable TLS certificate is
// shared with the isolated client. Closing stdin also stops the fixture.
func TestOfflineListener(t *testing.T) {
	s := os.Getenv("HC_OFFLINE_PORT")
	if s == "" {
		t.Skip("isolated integration fixture")
	}
	port, err := strconv.Atoi(s)
	require.NoError(t, err)
	require.True(t, port > 1024 && port < 65536)
	u, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	require.NoError(t, err)
	edge := httptest.NewTLSServer(publicAPI(u, 24))
	defer edge.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: edge.Certificate().Raw})
	require.NoError(t, os.WriteFile("loopback.pem", cert, 0600))
	fmt.Println(edge.URL)
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Minute):
		t.Fatal("isolated integration timeout")
	}
}
