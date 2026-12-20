package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// This is a discovery cache, never a routing model list or a probe allow-list.
// Credentials only live in private targets while requesting the upstream.
type probeModelSource struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Models       []string `json:"models"`
	Status       string   `json:"status"`
	CheckedAt    int64    `json:"checked_at"`
	LastSyncedAt int64    `json:"last_synced_at"`
	Error        string   `json:"error,omitempty"`
}

type probeModelTarget struct {
	Source         probeModelSource
	Channel        *model.Channel
	QuarantineID   int
	SourceRevision uint64
	Fingerprint    string
}

type probeModelCacheEntry struct {
	Source         probeModelSource `json:"source"`
	Fingerprint    string           `json:"fingerprint"`
	SourceRevision uint64           `json:"source_revision,omitempty"`
	Revision       uint64           `json:"-"`
	Bytes          int              `json:"-"`
}

type probeModelCatalog struct {
	Models          []string           `json:"models"`
	Sources         []probeModelSource `json:"sources"`
	SyncedAt        int64              `json:"synced_at"`
	SyncInProgress  bool               `json:"sync_in_progress"`
	ReasoningEffort string             `json:"reasoning_effort"`
}

var probeModels = struct {
	sync.Mutex
	load         sync.Once
	entries      map[string]probeModelCacheEntry
	running      bool
	bytes        int
	nextRevision uint64
}{entries: make(map[string]probeModelCacheEntry)}

func probeModelCatalogPath() string {
	state := os.Getenv("CHANNEL_SCHEDULER_STATE_PATH")
	if state == "" {
		state = "/var/lib/new-api/channel-scheduler.json"
	}
	return state + ".probe-models.json"
}

func loadProbeModelCatalog() {
	probeModels.load.Do(func() {
		file, err := os.Open(probeModelCatalogPath())
		if err != nil {
			return
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, (8<<20)+1))
		if err != nil || len(data) > 8<<20 {
			return
		}
		entries := make(map[string]probeModelCacheEntry)
		if common.Unmarshal(data, &entries) != nil || len(entries) > 512 {
			return
		}
		bytes := 0
		for id, entry := range entries {
			encoded, _ := common.Marshal(entry)
			entry.Bytes = len(encoded) + len(id) + 8
			entries[id] = entry
			bytes += entry.Bytes
		}
		probeModels.Lock()
		probeModels.entries = entries
		probeModels.bytes = bytes
		probeModels.Unlock()
	})
}

func saveProbeModelCatalogLocked() error {
	data, err := common.Marshal(probeModels.entries)
	if err != nil {
		return err
	}
	if len(data) > 8<<20 {
		return errors.New("probe_model_catalog_too_large")
	}
	path := probeModelCatalogPath()
	file, err := os.CreateTemp(filepath.Dir(path), ".probe-models-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

func probeModelTargets() ([]probeModelTarget, error) {
	var channels []*model.Channel
	if err := model.DB.Where("status <> ?", common.ChannelStatusQuarantined).Order("id ASC").Limit(513).Find(&channels).Error; err != nil {
		return nil, err
	}
	targets := make([]probeModelTarget, 0, len(channels))
	for _, ch := range channels {
		if model.IsChannelQuarantined(ch.Id) {
			continue
		}
		targets = append(targets, newProbeModelTarget("channel", ch.Id, ch.Name, ch))
	}
	isolated, err := service.QuarantineProbeModelTargets()
	if err != nil {
		return nil, err
	}
	for _, entry := range isolated {
		target := newProbeModelTarget("quarantine", entry.ID, entry.Name, entry.Channel)
		target.QuarantineID = entry.ID
		target.SourceRevision = entry.SourceRevision
		targets = append(targets, target)
	}
	if len(targets) > 512 {
		return nil, errors.New("probe_model_source_limit")
	}
	return targets, nil
}

func newProbeModelTarget(kind string, id int, name string, channel *model.Channel) probeModelTarget {
	// A changed credential, base URL, proxy or header invalidates the old catalog.
	data, _ := common.Marshal([]any{channel.Type, channel.GetBaseURL(), channel.Key, channel.Setting, channel.HeaderOverride})
	hash := sha256.Sum256(data)
	return probeModelTarget{Source: probeModelSource{ID: kind + ":" + strconv.Itoa(id), Name: name, Kind: kind, Models: []string{}, Status: "unsynced"}, Channel: channel, Fingerprint: hex.EncodeToString(hash[:])}
}

func probeModelCatalogSnapshot(targets []probeModelTarget) probeModelCatalog {
	loadProbeModelCatalog()
	probeModels.Lock()
	defer probeModels.Unlock()
	result := probeModelCatalog{Models: []string{}, Sources: []probeModelSource{}, SyncInProgress: probeModels.running, ReasoningEffort: "low"}
	seen := make(map[string]bool)
	for _, target := range targets {
		source := target.Source
		if entry, ok := probeModels.entries[source.ID]; ok && entry.Fingerprint == target.Fingerprint && (target.QuarantineID == 0 || entry.SourceRevision == target.SourceRevision) {
			source = entry.Source
			source.Name = target.Source.Name
			source.Models = slices.Clone(source.Models)
			if source.Status == "ok" && time.Now().Unix()-source.LastSyncedAt > 24*60*60 {
				source.Status = "stale"
			}
		}
		for _, name := range source.Models {
			if !seen[name] {
				seen[name] = true
				result.Models = append(result.Models, name)
			}
		}
		result.SyncedAt = max(result.SyncedAt, source.LastSyncedAt)
		result.Sources = append(result.Sources, source)
	}
	slices.Sort(result.Models)
	return result
}

func GetSchedulerProbeModels(c *gin.Context) {
	targets, err := probeModelTargets()
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Operation failed"), gin.H{"code": "probe_model_catalog_unavailable"})
		return
	}
	common.ApiSuccess(c, probeModelCatalogSnapshot(targets))
}

func SyncSchedulerProbeModels(c *gin.Context) {
	targets, err := probeModelTargets()
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Operation failed"), gin.H{"code": "probe_model_catalog_unavailable"})
		return
	}
	loadProbeModelCatalog()
	probeModels.Lock()
	if probeModels.running {
		probeModels.Unlock()
		common.ApiSuccess(c, probeModelCatalogSnapshot(targets))
		return
	}
	probeModels.running = true
	initialRevisions := make(map[string]uint64, len(probeModels.entries))
	for id, entry := range probeModels.entries {
		initialRevisions[id] = entry.Revision
	}
	probeModels.Unlock()
	defer func() { probeModels.Lock(); probeModels.running = false; probeModels.Unlock() }()
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	jobs := make(chan probeModelTarget)
	var workers sync.WaitGroup
	var publicationFailed atomic.Bool
	for range 4 {
		workers.Go(func() {
			for target := range jobs {
				if err := syncProbeModelTarget(ctx, target); err != nil && err.Error() == "probe_model_catalog_too_large" {
					publicationFailed.Store(true)
				}
			}
		})
	}
	for _, target := range targets {
		jobs <- target
	}
	close(jobs)
	workers.Wait()
	// Accounts may be added, removed or moved between pools during discovery.
	// Re-read membership before pruning, so a concurrent new entry is retained.
	targets, err = probeModelTargets()
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Operation failed"), gin.H{"code": "probe_model_catalog_unavailable"})
		return
	}
	probeModels.Lock()
	current := make(map[string]bool, len(targets))
	for _, target := range targets {
		current[target.Source.ID] = true
	}
	for id, entry := range probeModels.entries {
		// Only prune entries unchanged since this run started. A concurrent
		// single-source sync must never lose its newly added/refreshed entry.
		if revision, existed := initialRevisions[id]; existed && !current[id] && entry.Revision == revision {
			probeModels.bytes -= entry.Bytes
			delete(probeModels.entries, id)
		}
	}
	err = saveProbeModelCatalogLocked()
	probeModels.Unlock()
	if err != nil || publicationFailed.Load() {
		common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Failed to save configuration"), gin.H{"code": "probe_model_catalog_save_failed"})
		return
	}
	result := probeModelCatalogSnapshot(targets)
	result.SyncInProgress = false
	common.ApiSuccess(c, result)
}

// Admission into quarantine fetches names only, never performs a paid request.
// Failure leaves a new upstream pending until a later explicit synchronization.
func SyncOneQuarantineProbeModels(ctx context.Context, id int) error {
	targets, err := probeModelTargets()
	if err != nil {
		return err
	}
	loadProbeModelCatalog()
	for _, target := range targets {
		if target.QuarantineID != id {
			continue
		}
		err := syncProbeModelTarget(ctx, target)
		probeModels.Lock()
		saveErr := saveProbeModelCatalogLocked()
		probeModels.Unlock()
		if err != nil {
			return err
		}
		return saveErr
	}
	return errors.New("probe_model_source_missing")
}

func syncProbeModelTarget(parent context.Context, target probeModelTarget) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	names, err := fetchProbeModelIDs(ctx, target.Channel)
	source := target.Source
	source.CheckedAt = time.Now().Unix()
	probeModels.Lock()
	previous, hadPrevious := probeModels.entries[source.ID]
	probeModels.Unlock()
	if err != nil {
		source.Status = "error"
		source.Error = err.Error() // fetchProbeModelIDs returns fixed, credential-free codes only.
		if source.Error == "probe_model_protocol_unsupported" {
			source.Status = "unsupported"
		}
		if hadPrevious && previous.Fingerprint == target.Fingerprint && (target.QuarantineID == 0 || previous.SourceRevision == target.SourceRevision) && previous.Source.LastSyncedAt > 0 {
			source.Models = slices.Clone(previous.Source.Models)
			source.LastSyncedAt = previous.Source.LastSyncedAt
			source.Status = "stale"
		}
	} else {
		source.Status = "ok"
		source.Models = names
		source.LastSyncedAt = source.CheckedAt
	}
	probeModels.Lock()
	entry := probeModelCacheEntry{Source: source, Fingerprint: target.Fingerprint, SourceRevision: target.SourceRevision}
	encoded, _ := common.Marshal(entry)
	entry.Bytes = len(encoded) + len(source.ID) + 8
	old := probeModels.entries[source.ID]
	if probeModels.bytes-old.Bytes+entry.Bytes > 8<<20 || len(probeModels.entries) >= 512 && old.Bytes == 0 {
		probeModels.Unlock()
		return errors.New("probe_model_catalog_too_large")
	}
	// Reserve capacity before changing quarantine eligibility. Store setters
	// never enter the catalog lock, so this lock order has no inverse.
	if target.QuarantineID > 0 {
		var updateErr error
		if err == nil {
			updateErr = service.UpdateQuarantineAvailableModels(target.QuarantineID, target.SourceRevision, names)
		} else {
			updateErr = service.CheckQuarantineCatalogRevision(target.QuarantineID, target.SourceRevision)
		}
		if updateErr != nil {
			// Never replace a newer catalog entry with an older success/error.
			probeModels.Unlock()
			return errors.New("probe_model_source_changed")
		}
	}
	probeModels.nextRevision++
	entry.Revision = probeModels.nextRevision
	probeModels.bytes += entry.Bytes - old.Bytes
	probeModels.entries[source.ID] = entry
	probeModels.Unlock()
	return err
}

func fetchProbeModelIDs(ctx context.Context, ch *model.Channel) ([]string, error) {
	if ch.Type != constant.ChannelTypeOpenAI && ch.Type != constant.ChannelTypeNewAPI && ch.Type != constant.ChannelTypeCodex {
		return nil, errors.New("probe_model_protocol_unsupported")
	}
	if ch.ChannelInfo.IsMultiKey {
		return nil, errors.New("probe_model_multikey_requires_split")
	}
	base := strings.TrimRight(ch.GetBaseURL(), "/")
	if base == "" {
		base = constant.GetChannelBaseURL(ch.Type)
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("probe_model_url_invalid")
	}
	if ch.Type == constant.ChannelTypeCodex {
		setting := ch.GetSetting()
		shared, err := service.GetHttpClientWithProxySettings(setting.Proxy, setting)
		if err != nil {
			return nil, errors.New("probe_model_transport_unavailable")
		}
		client := *shared
		client.Timeout = 10 * time.Second
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		// Release metadata has no account credentials and always verifies TLS.
		releaseShared, err := service.GetHttpClientWithProxy(setting.Proxy)
		if err != nil {
			return nil, errors.New("probe_model_transport_unavailable")
		}
		releaseClient := *releaseShared
		releaseClient.Timeout = 10 * time.Second
		releaseClient.CheckRedirect = client.CheckRedirect
		version, err := service.GetLatestCodexClientVersion(ctx, &releaseClient)
		if err != nil {
			return nil, errors.New("probe_model_fetch_failed")
		}
		var key service.CodexOAuthKey
		if common.UnmarshalJsonStr(ch.Key, &key) != nil {
			return nil, errors.New("probe_model_headers_invalid")
		}
		status, names, err := service.FetchCodexModels(ctx, &client, base, &key, version)
		if err != nil {
			return nil, errors.New("probe_model_fetch_failed")
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("probe_model_http_%d", status)
		}
		clean := []string{}
		for _, name := range names {
			if name != "" && len(name) <= 256 && strings.TrimSpace(name) == name && !strings.ContainsFunc(name, unicode.IsControl) {
				clean = append(clean, name)
			}
		}
		slices.Sort(clean)
		return slices.Compact(clean), nil
	}
	endpoint := base + "/v1/models"
	if strings.HasSuffix(base, "/v1") {
		endpoint = base + "/models"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("probe_model_url_invalid")
	}
	headers, err := buildFetchModelsHeaders(ch, strings.TrimSpace(ch.Key))
	if err != nil {
		return nil, errors.New("probe_model_headers_invalid")
	}
	req.Header = headers
	if host := headers.Get("Host"); host != "" {
		req.Host = host
	}
	setting := ch.GetSetting()
	shared, err := service.GetHttpClientWithProxySettings(setting.Proxy, setting)
	if err != nil {
		return nil, errors.New("probe_model_transport_unavailable")
	}
	client := *shared
	client.Timeout = 10 * time.Second
	// No redirects: never forward a credential to a discovery response's target.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(req)
	if err != nil {
		return nil, errors.New("probe_model_fetch_failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("probe_model_http_%d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return nil, errors.New("probe_model_response_too_large")
	}
	var payload struct {
		Data *[]struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if common.Unmarshal(body, &payload) != nil || payload.Data == nil || len(*payload.Data) > 4096 {
		return nil, errors.New("probe_model_response_invalid")
	}
	seen := make(map[string]bool)
	names := []string{}
	for _, item := range *payload.Data {
		name := item.ID
		if name == "" || len(name) > 256 || strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl) {
			continue
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}
