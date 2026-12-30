package controller

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

var monitorProbe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// This transport has no TCP fallback. The independently authorized Python
// process owns the DMIT credential. Never forward browser headers or queries.
var monitorReader = &http.Client{
	Timeout:       14 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		DisableKeepAlives:  true,
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", os.Getenv("QUALITY_MONITOR_SOCKET"))
		},
	},
}

func QualityMonitor(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		fail := func(status int, code string) {
			poolResponse(c, nil, &service.PoolAPIError{Status: status, Code: code})
		}
		path := "/" + action
		switch action {
		case "summary", "costs":
		case "probes", "images":
			id := c.Param("probe")
			if !monitorProbe.MatchString(id) {
				fail(http.StatusBadRequest, "invalid_probe")
				return
			}
			path += "/" + id
		default:
			fail(http.StatusNotFound, "monitor_not_found")
			return
		}
		if c.Request.Method != http.MethodGet || c.Request.URL.RawQuery != "" {
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		socket := os.Getenv("QUALITY_MONITOR_SOCKET")
		if !filepath.IsAbs(socket) {
			fail(http.StatusServiceUnavailable, "monitor_unconfigured")
			return
		}
		info, err := os.Lstat(socket)
		if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
			fail(http.StatusBadGateway, "monitor_unavailable")
			return
		}
		req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, "http://monitor"+path, nil)
		if err != nil {
			fail(http.StatusBadRequest, "invalid_request")
			return
		}
		resp, err := monitorReader.Do(req)
		if err != nil {
			fail(http.StatusBadGateway, "monitor_unavailable")
			return
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusForbidden:
			fail(http.StatusBadGateway, "monitor_denied")
			return
		case http.StatusConflict:
			fail(http.StatusConflict, "monitor_revision")
			return
		case http.StatusNotFound:
			fail(http.StatusNotFound, "monitor_not_found")
			return
		default:
			fail(http.StatusBadGateway, "monitor_unavailable")
			return
		}
		limit := int64(16 << 20)
		if action == "images" {
			limit = 8 << 20
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || int64(len(body)) > limit {
			fail(http.StatusBadGateway, "monitor_unavailable")
			return
		}
		if action == "images" {
			if resp.Header.Get("Content-Type") != "image/png" || !bytes.HasPrefix(body, []byte("\x89PNG\r\n\x1a\n")) {
				fail(http.StatusBadGateway, "monitor_unavailable")
				return
			}
			c.Header("Content-Security-Policy", "default-src 'none'")
			c.Data(http.StatusOK, "image/png", body)
			return
		}
		var data map[string]any
		if resp.Header.Get("Content-Type") != "application/json" || common.Unmarshal(body, &data) != nil || data == nil {
			fail(http.StatusBadGateway, "monitor_unavailable")
			return
		}
		poolResponse(c, data, nil)
	}
}
