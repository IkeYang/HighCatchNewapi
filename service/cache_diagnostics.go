package service

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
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
	usage := usageFromFrame(root)
	if p := poolRequestFor(c); p != nil && p.strict() {
		p.readPoolCache(root, usage)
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

// The upstream DTO represents a missing count and an explicit zero with
// the same Go value. Keep the original pair only for the current attempt.
type poolCacheReading struct {
	attempt       *poolEvent
	input, cached int64
}

func usageFromFrame(root gjson.Result) gjson.Result {
	if usage := root.Get("usage"); usage.Exists() {
		return usage
	}
	return root.Get("response.usage")
}

func cacheCounter(usage gjson.Result, paths ...string) (int64, bool) {
	var n int64
	found := false
	for _, path := range paths {
		v := usage.Get(path)
		if !v.Exists() {
			continue
		}
		value, err := strconv.ParseInt(v.Raw, 10, 32)
		if v.Type != gjson.Number || err != nil || value < 0 || found && value != n {
			return 0, false
		}
		n, found = value, true
	}
	return n, found
}

func (p *poolRequest) readPoolCache(root, usage gjson.Result) {
	if p.attempt == nil {
		return
	}
	switch root.Get("type").String() {
	case "", "response", "response.completed", "response.done":
	default:
		return // intermediate updates are not final usage
	}
	p.cacheReading = poolCacheReading{}
	input, ok := cacheCounter(usage, "prompt_tokens", "input_tokens")
	if !ok || input == 0 {
		return
	}
	cached, ok := cacheCounter(usage, "prompt_tokens_details.cached_tokens", "input_tokens_details.cached_tokens", "prompt_cache_hit_tokens")
	if ok && cached <= input {
		p.cacheReading = poolCacheReading{attempt: p.attempt, input: input, cached: cached}
	}
}

// ObservePoolCacheUsage reads an original Chat or converted Responses frame
// before any re-encoding can introduce default counters. No body is retained.
func ObservePoolCacheUsage(c *gin.Context, raw []byte) {
	if p := poolRequestFor(c); p != nil && p.strict() {
		root := gjson.ParseBytes(raw)
		p.readPoolCache(root, usageFromFrame(root))
	}
}
