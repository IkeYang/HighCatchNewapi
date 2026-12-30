package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/router"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// Allow only the existing authenticated admin handlers needed by the desk.
// No relay, payment, source import, probe, plugin or general management API.
func qualityLabAllowed(method, route string, setup bool) bool {
	const root = "/api/channel/scheduler/v7"
	const pool = root + "/pools/:pool"
	switch method {
	case http.MethodGet:
		switch route {
		case "", "/api/status", "/api/setup", "/api/notice", "/api/about", "/api/user-agreement",
			"/api/privacy-policy", "/api/user/login/encryption-key", "/api/user/self", "/api/user/self/groups",
			root + "/pools", pool, pool + "/quality/config", pool + "/summary", pool + "/policy",
			root + "/quality/monitor/summary", root + "/quality/monitor/costs",
			root + "/quality/monitor/probes/:probe", root + "/quality/monitor/images/:probe":
			return true
		}
	case http.MethodPost:
		switch route {
		case "/api/setup":
			return setup
		case "/api/user/login", "/api/user/auth/refresh", "/api/user/auth/logout",
			pool + "/quality/history", pool + "/quality/replay", pool + "/quality/preview":
			return true
		}
	case http.MethodPut:
		return route == pool+"/quality/policy"
	}
	return false
}

func validateQualityLab(dir string, setup bool) error {
	bad := errors.New("unsafe quality lab configuration")
	for _, name := range []string{"SQL_DSN", "LOG_SQL_DSN", "REDIS_CONN_STRING", "QUALITY_READ_TOKEN",
		"QUALITY_HISTORY_PATH", "HC_V7_SHORT_QUALITY_POOLS", "HC_V7_QUALITY_MIGRATION_POOLS",
		"CHANNEL_UPDATE_FREQUENCY", "HC_V7_TRUSTED_PEERS", "FRONTEND_BASE_URL"} {
		if os.Getenv(name) != "" {
			return bad
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, ".env")); !errors.Is(err, os.ErrNotExist) {
		return bad
	}
	db := filepath.Join(dir, "quality-lab.sqlite")
	if strings.ContainsAny(dir, "?#") || os.Getenv("SQLITE_PATH") != db || os.Getenv("HC_V7_JOURNAL") != filepath.Join(dir, "journal") ||
		os.Getenv("BIND_ADDRESS") != "127.0.0.1" || os.Getenv("HC_V7_DISABLE_PROBES") != "true" ||
		os.Getenv("HC_V7_OPERATIONS") != "false" || os.Getenv("HC_V7_DIRECT_GROUP_KEYS") != "false" {
		return bad
	}
	for _, name := range []string{"SESSION_SECRET", "CRYPTO_SECRET", "HC_V7_TENANT_SECRET"} {
		if len(os.Getenv(name)) < 32 {
			return bad
		}
	}
	info, err := os.Lstat(db)
	if setup {
		if !errors.Is(err, os.ErrNotExist) {
			return bad
		}
	} else if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return bad
	}
	return nil
}

// Only the embedded pre-paint theme initializer needs inline script access.
// Derive its hash once from the compiled frontend, before serving any requests.
func qualityLabCSP(page []byte) string {
	scripts := "script-src 'self'"
	if _, rest, ok := bytes.Cut(page, []byte("<script>")); ok {
		if code, _, ok := bytes.Cut(rest, []byte("</script>")); ok && len(code) > 0 {
			digest := sha256.Sum256(bytes.ReplaceAll(code, []byte("\r\n"), []byte("\n")))
			scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
		}
	}
	return "default-src 'self'; " + scripts + "; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; frame-ancestors 'none'; object-src 'none'; base-uri 'self'; form-action 'self'"
}

func runQualityLab() error {
	setup := os.Getenv("HC_V7_LAB_INIT") == "true"
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := validateQualityLab(dir, setup); err != nil {
		return err
	}
	port, err := strconv.Atoi(os.Getenv("PORT"))
	if err != nil || port < 1024 || port > 65535 || port == 4186 {
		return errors.New("invalid lab port")
	}
	common.QualityLab = true
	gin.SetMode(gin.ReleaseMode)
	if err := InitResources(); err != nil {
		return err
	}
	defer model.CloseDB()
	if !setup {
		if !constant.Setup {
			return errors.New("uninitialized quality lab")
		}
		if err := service.InitSchedulerPools(); err != nil {
			return err
		}
		defer service.CloseSchedulerPools()
	}
	server := gin.New()
	if err := server.SetTrustedProxies(nil); err != nil {
		return err
	}
	origin := http.NewCrossOriginProtection()
	csp := qualityLabCSP(indexPage)
	server.Use(func(c *gin.Context) {
		host, _, err := net.SplitHostPort(c.Request.Host)
		if err != nil || (host != "localhost" && host != "127.0.0.1") ||
			!qualityLabAllowed(c.Request.Method, c.FullPath(), setup) || origin.Check(c.Request) != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		if c.FullPath() == "" && (strings.HasPrefix(c.Request.URL.Path, "/api/") || strings.HasPrefix(c.Request.URL.Path, "/v1/")) {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", csp)
		if !setup && c.Request.Method == http.MethodGet && (c.Request.URL.Path == "/" || c.Request.URL.Path == "/index.html") {
			c.Redirect(http.StatusFound, "/pools/F?tab=quality")
			c.Abort()
		}
	}, middleware.RequestId(), middleware.Version(), middleware.I18n())
	router.SetApiRouter(server)
	router.SetWebRouter(server, router.WebAssets{BuildFS: buildFS, IndexPage: indexPage}, func(c *gin.Context) { c.Next() })
	srv := &http.Server{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Handler: server,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 35 * time.Second,
		IdleTimeout: 65 * time.Second, MaxHeaderBytes: 64 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
