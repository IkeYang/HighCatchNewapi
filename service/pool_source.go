package service

import (
	"context"
	"crypto/hmac"
	"errors"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
)

// The source adapter receives a pool, never a browser-supplied URL, query or
// group name. Only a confirmed, eligible account can request secret material.
type poolAccountReader func(context.Context, string, []int) (*sourceSnapshot, error)

type sourceFeed struct {
	preview sync.Mutex
	apply   sync.Mutex
	mu      sync.Mutex
	read    poolAccountReader
	last    map[string]*sourceSnapshot
}

type sourceSnapshot struct {
	GroupRate *float64        `json:"group_rate"`
	GroupID   int64           `json:"group_id"`
	AsOf      int64           `json:"as_of"`
	Accounts  []sourceAccount `json:"accounts"`
}

type sourceAccount struct {
	ID           int                 `json:"id"`
	Name         string              `json:"name"`
	Priority     *int                `json:"priority"`
	Concurrency  int                 `json:"concurrency"`
	Base         string              `json:"base"`
	Mapping      map[string]string   `json:"mapping"`
	Restricted   bool                `json:"restricted"`
	CacheSamples []sourceCacheSample `json:"cache_samples_1h"`
	Fingerprint  string              `json:"fingerprint"`
	Secret       string              `json:"secret"`
	Samples      []sourceSample      `json:"samples"`
}

type sourceSample struct {
	Model          string  `json:"model"`
	Actual         string  `json:"actual"`
	Delivered      int     `json:"delivered"`
	Failures       int     `json:"failures"`
	Tokens         int64   `json:"tokens"`
	Cached         int64   `json:"cached"`
	Reference      float64 `json:"reference"`
	List           float64 `json:"list"`
	Billed         float64 `json:"billed"`
	MultiplierOnly bool    `json:"multiplier_only"`
}
type sourceCacheSample struct {
	Model  string `json:"model"`
	Actual string `json:"actual"`
	Tokens int64  `json:"tokens"`
	Cached int64  `json:"cached"`
}

type sourceRequest struct {
	Model  string `json:"model"`
	Digest string `json:"digest"`
	Base   *int64 `json:"base_version"`
	Reason string `json:"reason"`
	IDs    []int  `json:"account_ids"`
}

// The public response is an explicit projection. Never marshal a source row,
// fingerprint, relay key, host, external response or tenant into an API response.
type poolSourceRow struct {
	Account          int    `json:"account_id"`
	Channel          int    `json:"channel_id"`
	Name             string `json:"name"`
	Priority         int    `json:"priority"`
	PriorityAtImport *int   `json:"priority_at_import,omitempty"`
	Concurrency      int    `json:"concurrency"`
	Models           int    `json:"model_count"`
	Authorized       int    `json:"authorized_models"`
	State            string `json:"state"`
}
type poolSourcePreview struct {
	ID      string          `json:"pool_id"`
	Version int64           `json:"version"`
	AsOf    int64           `json:"as_of"`
	Digest  string          `json:"digest"`
	Rows    []poolSourceRow `json:"accounts"`
	Absent  []int           `json:"local_only"`
	Models  []string        `json:"models"`
	Replay  *sourceReplay   `json:"replay,omitempty"`
}

var sourceBinding = map[string]struct {
	gid   int64
	group string
}{
	pools.Rapid: {42, "rapid"}, pools.Flagship: {58, "flagship"}, pools.Official: {92, "official_k"},
}

func checkSourceScope(cfg pools.Config) error {
	fixed, ok := sourceBinding[cfg.ID]
	if !ok || cfg.Binding == nil || cfg.Binding.Station != "sub-main" || cfg.Binding.GroupID != fixed.gid || cfg.Binding.Group != fixed.group {
		return errors.New("source_binding_mismatch")
	}
	return nil
}

var sourceModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._: /-]{0,127}$`)
var sourceLabelSecret = regexp.MustCompile(`(?i)(sk-|bearer |-----begin|[A-Za-z0-9_]{22,}|@|[\x00-\x1f\x7f])`)
var sourceDNS = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*\.[a-z]{2,24}$`)

func (a sourceAccount) sourceID() string {
	u, err := url.Parse(a.Base)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || u.ForceQuery || len(a.Base) > 256 {
		return ""
	}
	// Existing local and cleartext gateways can be inspected but never newly imported.
	if a.ID == 1041 && a.Base == "http://127.0.0.1:8006" {
		return "legacy-high-cache"
	}
	if a.ID == 972 && a.Base == "http://176.122.140.136:3000" {
		return "legacy-gateway"
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" || u.Host != u.Hostname() || len(host) > 120 || !sourceDNS.MatchString(host) || net.ParseIP(host) != nil {
		return ""
	}
	for _, end := range []string{".localhost", ".local", ".internal", ".lan", ".home", ".localdomain"} {
		if strings.HasSuffix(host, end) {
			return ""
		}
	}
	if id := map[string]string{"flow-node.com": "flow", "flownode.eu.cc": "flow", "api.vvvcode.com": "vvvcode", "api.weilaiapi.xyz": "weilai", "www.guocaiyuanzi.com": "guocaiyuanzi", "api.xiaojue.cloud": "xiaojue", "kedaya.ai": "kedaya", "mosmart.top": "mosmart", "molifangapi.com": "molifang", "api.smallice.xyz": "smallice"}[host]; id != "" {
		return id
	}
	return host
}

func (a sourceAccount) displayName() string {
	if a.Name == "" || strings.TrimSpace(a.Name) != a.Name || utf8.RuneCountInString(a.Name) > 120 || sourceLabelSecret.MatchString(a.Name) {
		return "SUB #" + strconv.Itoa(a.ID)
	}
	return a.Name
}

func (a sourceAccount) safe() bool {
	if a.Restricted || a.sourceID() == "" || a.Concurrency < 1 || a.Concurrency > 100000 || !hexCustomer.MatchString(a.Fingerprint) || len(a.Mapping) == 0 || len(a.Mapping) > 128 {
		return false
	}
	for k, v := range a.Mapping {
		if !sourceModel.MatchString(k) || !sourceModel.MatchString(v) || strings.TrimSpace(k) != k || strings.TrimSpace(v) != v || strings.Contains(strings.ToLower(k+v), "sk-") {
			return false
		}
	}
	return true
}

func sourceTextModel(s string) bool {
	for _, prefix := range []string{"gpt-image", "dall-e", "sora", "tts", "whisper", "o1-audio"} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			return false
		}
	}
	return true
}

func (s *sourceSnapshot) valid(pool string, ids []int, now time.Time) bool {
	if s == nil || s.GroupID != sourceBinding[pool].gid || s.Accounts == nil || len(s.Accounts) > 64 || s.AsOf > now.Unix()+5 || s.AsOf < now.Unix()-90 {
		return false
	}
	prev := 0
	for _, a := range s.Accounts {
		if a.ID <= prev || a.ID > 999999999999999 || a.Priority == nil || *a.Priority < 0 || *a.Priority > 5 || len(a.Samples) > 160 || len(a.CacheSamples) > 160 {
			return false
		}
		prev = a.ID
		if a.Secret != "" {
			if !slices.Contains(ids, a.ID) || !a.safe() || len(a.Secret) < 6 || len(a.Secret) > 4096 || strings.ContainsAny(a.Secret, "\x00 \t\r\n\x7f") {
				return false
			}
			fp := schedulerCredentialFingerprint(&model.Channel{BaseURL: &a.Base, Key: a.Secret})
			if !hmac.Equal([]byte(a.Fingerprint), []byte(fp)) {
				return false
			}
		}
	}
	return true
}

// The planner reuses the same bounded source. UI refreshes share snapshots for 15 seconds.
func (r *poolRuntime) sourceRows(ctx context.Context, cfg pools.Config, ids []int) (*sourceSnapshot, error) {
	f := &r.sources
	if r.requireActive || f.read == nil {
		return nil, errors.New("source_unconfigured")
	}
	if !f.mu.TryLock() {
		return nil, errors.New("source_busy")
	}
	defer f.mu.Unlock()
	if len(ids) == 0 {
		if prev := f.last[cfg.ID]; prev != nil && r.now().Unix()-prev.AsOf < 15 {
			return prev, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	data, err := f.read(ctx, cfg.ID, ids)
	if err != nil {
		return nil, err
	}
	if !data.valid(cfg.ID, ids, r.now()) {
		return nil, errors.New("source_invalid")
	}
	if len(ids) == 0 {
		if f.last == nil {
			f.last = map[string]*sourceSnapshot{}
		}
		f.last[cfg.ID] = data
	}
	return data, nil
}

func newSourceReader() poolAccountReader {
	dir := os.Getenv("HC_V7_SOURCE_DIR")
	if dir != "/run/new-api-v7-source" && dir != "/run/new-api-v7-source-trial" {
		return nil
	}
	return func(ctx context.Context, pool string, ids []int) (*sourceSnapshot, error) {
		nonce := strings.ReplaceAll(uuid.NewString(), "-", "")
		names := make([]string, len(ids))
		for i, v := range ids {
			names[i] = strconv.Itoa(v)
		}
		selected := "-"
		if len(names) > 0 {
			selected = strings.Join(names, ",")
		}
		packet, err := sourcePipe(ctx, dir, nonce+" "+pool+" "+selected+"\n")
		if err != nil || len(packet) < 34 || string(packet[:33]) != nonce+" " {
			return nil, errors.New("source_unavailable")
		}
		if string(packet[33:]) == "busy" {
			return nil, errors.New("source_busy")
		}
		var s sourceSnapshot
		if common.Unmarshal(packet[33:], &s) != nil {
			return nil, errors.New("source_unavailable")
		}
		return &s, nil
	}
}
