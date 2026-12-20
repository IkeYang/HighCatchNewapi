package service

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"io"
	"net/http"
)

type CacheDiagnostic struct {
	UsagePresent          bool   `json:"usage_present"`
	CachedTokensPresent   bool   `json:"cached_tokens_present"`
	UpstreamCachedTokens  int64  `json:"upstream_cached_tokens"`
	InputTokensPresent    bool   `json:"input_tokens_present"`
	RequestBytes          int64  `json:"request_bytes"`
	DiskBody              bool   `json:"disk_body"`
	PrefixFingerprint     string `json:"prefix_fingerprint,omitempty"`
	PrefixBytes           int    `json:"prefix_bytes"`
	SessionFingerprint    string `json:"session_fingerprint,omitempty"`
	SessionSource         string `json:"session_source,omitempty"`
	OutboundSessionHeader bool   `json:"outbound_session_header"`
	OutboundThreadHeader  bool   `json:"outbound_thread_header"`
}

func cacheDiagnostic(c *gin.Context) *CacheDiagnostic {
	if value, ok := c.Get("cache_diagnostic"); ok {
		return value.(*CacheDiagnostic)
	}
	d := &CacheDiagnostic{}
	if storage, err := common.GetBodyStorage(c); err == nil {
		d.RequestBytes, d.DiskBody = storage.Size(), storage.IsDisk()
		if reader, err := storage.NewReader(); err == nil {
			prefix, _ := io.ReadAll(io.LimitReader(reader, 4096))
			_ = reader.Close()
			digest := sha256.Sum256(prefix)
			d.PrefixFingerprint = hex.EncodeToString(digest[:])
			d.PrefixBytes = len(prefix)
		}
	}
	if meta, ok := getChannelAffinityMeta(c); ok {
		d.SessionFingerprint = meta.KeyFingerprint
		d.SessionSource = meta.KeySourceType + ":" + meta.KeySourceKey + meta.KeySourcePath
	}
	c.Set("cache_diagnostic", d)
	return d
}

func ObserveCacheUsage(c *gin.Context, raw []byte) {
	if c == nil {
		return
	}
	root := gjson.ParseBytes(raw)
	usage := root.Get("usage")
	if !usage.Exists() {
		usage = root.Get("response.usage")
	}
	d := cacheDiagnostic(c)
	if !usage.IsObject() {
		return
	}
	d.UsagePresent = true
	if v := usage.Get("input_tokens"); v.Type == gjson.Number {
		d.InputTokensPresent = true
	}
	if v := usage.Get("input_tokens_details.cached_tokens"); v.Type == gjson.Number {
		d.CachedTokensPresent = true
		d.UpstreamCachedTokens = max(0, v.Int())
	}
}

func ObserveCacheOutboundHeaders(c *gin.Context, headers http.Header) {
	if c == nil || c.Request == nil || c.Request.URL.Path != "/v1/responses" {
		return
	}
	delete(c.Keys, "cache_diagnostic")
	d := cacheDiagnostic(c)
	for _, key := range []string{"Session_id", "Session-Id", "X-Session-Id", "X-Codex-Session-Id"} {
		d.OutboundSessionHeader = d.OutboundSessionHeader || headers.Get(key) != ""
	}
	for _, key := range []string{"Thread_id", "Thread-Id"} {
		d.OutboundThreadHeader = d.OutboundThreadHeader || headers.Get(key) != ""
	}
}
