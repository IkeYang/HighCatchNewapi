package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type poolView struct {
	Settings pools.Settings
	Configs  map[string]pools.Config
	Tokens   map[int]string // a revoked dedicated token always remains present
	Catalog  map[int]pools.CatalogEntry
	Markers  map[int]string
	// Equality proofs are instance-private and never serialized into a plan or API.
	equivalent map[int]string
}

type poolRuntime struct {
	replays                   qualityCache
	planningTraffic           planTrafficCache
	reports                   summaryCache
	moveQuality, shortQuality map[string]bool

	operational   bool
	inputs        atomic.Pointer[automaticInputs]
	billing       atomic.Pointer[gatewayBilling]
	billingWake   chan struct{}
	directKeys    bool
	requireActive bool
	sources       sourceFeed
	subCache      subCacheRuntime
	db            *gorm.DB
	now           func() time.Time
	holder        string
	secret        []byte
	peers         []netip.Prefix
	view          atomic.Pointer[poolView]
	turnMu        sync.Mutex
	settling      map[string]*poolTurn
	publication   sync.Mutex
	refresh       sync.Mutex
	mutation      sync.Mutex
	epoch         atomic.Int64
	until         atomic.Int64
	storageFault  atomic.Bool
	wake          chan struct{}
	cancel        context.CancelFunc
	done          chan struct{}
	ledger        *poolJournal
	book          *pools.Book
	plans         atomic.Pointer[poolPlanSet]
	workers       map[string]poolMachine
}

var schedulerPools atomic.Pointer[poolRuntime]

func poolHash(values ...any) string {
	data, _ := common.Marshal(values)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (r *poolRuntime) pseudonym(values ...any) string {
	mac := hmac.New(sha256.New, r.secret)
	data, _ := common.Marshal(values)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func poolPeers(raw string) []netip.Prefix {
	var peers []netip.Prefix
	for item := range strings.SplitSeq(raw, ",") {
		item = strings.TrimSpace(item)
		if ip, err := netip.ParseAddr(item); err == nil {
			peers = append(peers, netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()))
			continue
		}
		if block, err := netip.ParsePrefix(item); err == nil && block.Bits() > 0 {
			peers = append(peers, block)
		}
	}
	return peers
}

func newPoolRuntime(db *gorm.DB) *poolRuntime {
	secret := os.Getenv("HC_V7_TENANT_SECRET")
	if secret == "" {
		secret = os.Getenv("SESSION_SECRET")
	}
	r := &poolRuntime{requireActive: FixedGateway(), moveQuality: qualitySwitches("HC_V7_QUALITY_MIGRATION_POOLS"), shortQuality: qualitySwitches("HC_V7_SHORT_QUALITY_POOLS"), operational: os.Getenv("HC_V7_OPERATIONS") == "true", directKeys: os.Getenv("HC_V7_DIRECT_GROUP_KEYS") == "true", sources: sourceFeed{read: newSourceReader()}, db: db, holder: uuid.NewString(), secret: []byte(secret), peers: poolPeers(os.Getenv("HC_V7_TRUSTED_PEERS")), now: time.Now, wake: make(chan struct{}, 1), billingWake: make(chan struct{}, 1), done: make(chan struct{}), book: pools.NewBook()}
	r.subCache.wake = make(chan struct{}, 1)
	if os.Getenv("HC_V7_SUB_CACHE_SOCKET") == subCachePath {
		r.subCache.read = requestSubCache
	}
	return r
}

func (r *poolRuntime) leader() bool {
	return r.until.Load() > r.now().Unix()+2 && !r.storageFault.Load()
}

func (r *poolRuntime) transaction(fn func(tx *gorm.DB) error) error {
	return model.PoolTransaction(r.db, func(tx *gorm.DB, l *model.PoolLease) error {
		if l.Holder != r.holder || l.Epoch != r.epoch.Load() || l.Until <= r.now().Unix()+2 {
			return model.ErrPoolStandby
		}
		return fn(tx)
	})
}

func (r *poolRuntime) renew() error {
	now := r.now().Unix()
	lease, err := model.RenewPoolLease(r.db, r.holder, now, 24)
	if err != nil {
		r.until.Store(0)
		return err
	}
	// Notify only an attached journal worker. The first renewal precedes
	// opening the journal and uses its startup recovery instead.
	changed := r.ledger != nil && r.ledger.done != nil && lease.Epoch != r.epoch.Load()
	if changed {
		r.ledger.beginRecovery(lease.Epoch)
	}
	r.epoch.Store(lease.Epoch)
	r.until.Store(lease.Until)
	if changed {
		r.ledger.notify()
	}
	return nil
}

func readPoolControls(tx *gorm.DB) (*poolView, error) {
	view := &poolView{Settings: pools.DefaultSettings(), Configs: map[string]pools.Config{}, Tokens: map[int]string{}, Catalog: map[int]pools.CatalogEntry{}, Markers: map[int]string{}}
	for _, id := range pools.IDs {
		view.Configs[id] = pools.Empty(id)
	}
	var controls []model.PoolControl
	if err := tx.Find(&controls).Error; err != nil {
		return nil, err
	}
	for _, row := range controls {
		if row.Scope == "settings" {
			if common.UnmarshalJsonStr(row.Document, &view.Settings) != nil || view.Settings.Validate() != nil || view.Settings.Version != row.Version {
				return nil, errors.New("invalid_stored_settings")
			}
			continue
		}
		cfg := pools.Empty(row.Scope)
		if !pools.ValidPool(row.Scope) || common.UnmarshalJsonStr(row.Document, &cfg) != nil || cfg.ID != row.Scope || cfg.Version != row.Version || cfg.Drains == nil || cfg.Models == nil || cfg.Defaults.Validate(cfg.ID) != nil {
			return nil, errors.New("invalid_stored_control")
		}
		if cfg.Short != nil && !cfg.Short.Valid() {
			return nil, errors.New("invalid_short_policy")
		}
		for _, draft := range cfg.ShortDrafts {
			if !draft.Valid() {
				return nil, errors.New("invalid_short_policy")
			}
		}
		if _, ok := pools.ProfileWeights(cfg.Profile); !ok {
			return nil, pools.ErrInvalidProfile
		}
		for name, mc := range cfg.Models {
			if mc.Short != nil && !mc.Short.Valid() {
				return nil, errors.New("invalid_short_policy")
			}
			if _, ok := pools.ProfileWeights(mc.Profile); !ok {
				return nil, pools.ErrInvalidProfile
			}
			if mc.Current != nil && (mc.Current.Model != name || mc.Current.Validate(cfg.ID) != nil) {
				return nil, errors.New("invalid_stored_policy")
			}
		}
		view.Configs[cfg.ID] = cfg
	}
	var tokens []model.PoolToken
	if err := tx.Find(&tokens).Error; err != nil {
		return nil, err
	}
	for _, t := range tokens {
		view.Tokens[t.TokenID] = ""
		if !t.Revoked {
			cfg := view.Configs[t.PoolID]
			if cfg.Binding == nil || cfg.Binding.TokenID != t.TokenID {
				return nil, errors.New("invalid_stored_binding")
			}
			view.Tokens[t.TokenID] = t.PoolID
		}
	}
	for id, cfg := range view.Configs {
		if cfg.Binding != nil && view.Tokens[cfg.Binding.TokenID] != id {
			return nil, errors.New("missing_binding_guard")
		}
	}
	return view, nil
}

func (r *poolRuntime) reload() error {
	r.refresh.Lock()
	defer r.refresh.Unlock()
	var view *poolView
	// A read-only snapshot should not reserve SQLite's only writer.
	options := &sql.TxOptions{ReadOnly: r.db.Dialector.Name() == "sqlite"}
	err := r.db.Transaction(func(tx *gorm.DB) error {
		var err error
		view, err = readPoolControls(tx)
		return err
	}, options)
	if err != nil {
		r.storageFault.Store(true)
		return err
	}
	var creds []model.PoolCredential
	if err := r.db.Find(&creds).Error; err != nil {
		return err
	}
	byID := map[int]model.PoolCredential{}
	for _, c := range creds {
		byID[c.ChannelID] = c
	}
	var channels []*model.Channel
	if err := r.db.Select("id", "name", "key", "base_url", "status", "type", "models", "group", "model_mapping", "channel_info").Find(&channels).Error; err != nil {
		return err
	}
	view.equivalent = map[int]string{}
	for _, ch := range channels {
		c := byID[ch.Id]
		marker := r.pseudonym("credential", ch.Id, schedulerCredentialFingerprint(ch))
		if c.Marker != marker {
			if len(r.secret) < 32 || r.until.Load() <= r.now().Unix()+2 {
				continue
			}
			c = model.PoolCredential{ChannelID: ch.Id, Marker: marker, Revision: uuid.NewString()}
			if err := r.transaction(func(tx *gorm.DB) error { return tx.Save(&c).Error }); err != nil {
				return err
			}
		}
		mapping := map[string]string{}
		if raw := ch.GetModelMapping(); raw != "" {
			_ = common.UnmarshalJsonStr(raw, &mapping)
		}
		view.Catalog[ch.Id] = pools.CatalogEntry{ID: ch.Id, Name: ch.Name, Groups: strings.Split(ch.Group, ","), Models: ch.GetModels(), Mapping: mapping, Revision: c.Revision, Multi: ch.ChannelInfo.IsMultiKey, Enabled: ch.Status == common.ChannelStatusEnabled && !model.IsChannelQuarantined(ch.Id), Supported: ch.Type == constant.ChannelTypeOpenAI || ch.Type == constant.ChannelTypeNewAPI || ch.Type == constant.ChannelTypeSub2API}
		view.Markers[ch.Id] = marker
		if len(r.secret) >= 32 && ch.Key != "" && ch.BaseURL != nil && strings.HasPrefix(*ch.BaseURL, "https://") && !ch.ChannelInfo.IsMultiKey {
			view.equivalent[ch.Id] = r.pseudonym("equal-source-v1", ch.Type, schedulerCredentialFingerprint(ch))
		}
	}
	old := r.view.Swap(view)
	r.storageFault.Store(false)
	if old == nil || poolHash(old.Configs, old.Settings, old.Catalog) != poolHash(view.Configs, view.Settings, view.Catalog) {
		r.signal()
	}
	return nil
}

func (r *poolRuntime) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func InitSchedulerPools() error {
	r := newPoolRuntime(model.DB)
	if err := r.renew(); err != nil && !errors.Is(err, model.ErrPoolStandby) {
		return err
	}
	if err := r.reload(); err != nil {
		return err
	}
	if common.QualityLab {
		for _, ch := range r.view.Load().Catalog {
			if ch.Enabled {
				return errors.New("quality_lab_requires_disabled_channels")
			}
		}
		for _, cfg := range r.view.Load().Configs {
			for _, mc := range cfg.Models {
				if mc.Mode.Mode != pools.Off {
					return errors.New("quality_lab_requires_off_mode")
				}
			}
		}
	}
	if err := r.loadMachines(); err != nil {
		return err
	}
	var err error
	r.ledger, err = openPoolJournal(r)
	if err != nil {
		return err
	}
	// Reuse a still-valid reference before issuing the first post-restart plan.
	// A missing or unavailable source must never block gateway startup.
	if r.hasSubCache() {
		if s, err := readSubCacheState(r.db); err == nil {
			r.publishSubCache(s)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	schedulerPools.Store(r)
	go r.run(ctx)
	return nil
}
func CloseSchedulerPools() {
	r := schedulerPools.Swap(nil)
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
	r.ledger.close()
	_ = model.PoolTransaction(r.db, func(tx *gorm.DB, row *model.PoolLease) error {
		if row.Holder == r.holder {
			row.Holder = ""
			row.Until = 0
			return tx.Save(row).Error
		}
		return nil
	})
}

func (r *poolRuntime) run(ctx context.Context) {
	defer close(r.done)
	ticker := time.NewTicker(5 * time.Second)
	minute := time.NewTicker(time.Minute)
	defer ticker.Stop()
	defer minute.Stop()
	var jobs sync.WaitGroup
	defer jobs.Wait()
	if !common.QualityLab {
		jobs.Go(func() { r.planningLoop(ctx, minute.C) })
	}
	if r.operational && !common.QualityLab {
		if r.requireActive {
			if r.hasSubCache() {
				jobs.Go(func() { r.runSubCache(ctx) })
			}
			jobs.Go(func() { r.watchGatewayFeed(ctx) })
			if os.Getenv("HC_V7_BILLING_FAILOVER") == "true" {
				jobs.Go(func() { r.watchGatewayBilling(ctx) })
			}
			jobs.Go(func() { r.watchRoster(ctx) })
		} else {
			jobs.Go(func() { r.automaticLoop(ctx) })
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Lease renewal must never wait for journal I/O or a history scan.
			_ = r.renew()
			if err := r.reload(); err != nil {
				r.storageFault.Store(true)
				common.SysError("Scheduler pool controls unavailable")
			}
		}
	}
}

func poolTokenEligible(token *model.Token, user *model.User, group string, now int64) bool {
	if token == nil || user == nil || token.UserId != user.Id || user.Role != common.RoleCommonUser || user.Status != common.UserStatusEnabled || token.Status != common.TokenStatusEnabled {
		return false
	}
	if token.Group == "" || group == "auto" || token.Group != group || token.AutoGroups != "" || token.CrossGroupRetry || token.ExpiredTime != -1 && token.ExpiredTime <= now || !token.UnlimitedQuota && token.RemainQuota <= 0 {
		return false
	}
	_, ok := GetUserUsableGroups(user.Group)[group]
	return ok && ratio_setting.ContainsGroupRatio(group) && (!token.ModelLimitsEnabled || strings.TrimSpace(token.ModelLimits) != "")
}

func poolBindingToken(tx *gorm.DB, b pools.Binding, now int64) (*model.Token, error) {
	var tok model.Token
	var user model.User
	if err := tx.Omit("key").Where("id = ?", b.TokenID).Take(&tok).Error; err != nil {
		return nil, errors.New("token_unavailable")
	}
	if err := tx.Select("id", "status", "role", "group").Where("id = ?", tok.UserId).Take(&user).Error; err != nil {
		return nil, errors.New("token_unavailable")
	}
	if !poolTokenEligible(&tok, &user, b.Group, now) {
		return nil, errors.New("fixed_token_required")
	}
	return &tok, nil
}

func (r *poolRuntime) bind(tx *gorm.DB, v *poolView, cfg *pools.Config, b pools.Binding) error {
	if r.requireActive {
		return errors.New("fixed_gateway_binding")
	}
	if !pools.ValidID(b.Station) || b.GroupID <= 0 || b.GroupID > pools.MaxMoney || b.TokenID <= 0 || len(r.peers) == 0 || len(r.secret) < 32 {
		return errors.New("trusted_ingress_required")
	}
	tok, err := poolBindingToken(tx, b, r.now().Unix())
	if err != nil {
		return err
	}
	if existing, ok := v.Tokens[b.TokenID]; ok && existing != cfg.ID {
		return errors.New("binding_conflict")
	}
	for id, p := range v.Configs {
		if id != cfg.ID && p.Binding != nil && (p.Binding.Group == b.Group || (p.Binding.Station == b.Station && p.Binding.GroupID == b.GroupID)) {
			return errors.New("binding_conflict")
		}
	}
	for name, mc := range cfg.Models {
		if mc.Current == nil {
			continue
		}
		if !poolModelAllowed(tok, name) {
			return errors.New("model_not_authorized")
		}
		for _, m := range mc.Current.Members {
			if !slices.Contains(v.Catalog[m.ID].Groups, b.Group) {
				return errors.New("channel_not_authorized")
			}
		}
	}
	if old := cfg.Binding; old != nil && old.TokenID != b.TokenID {
		if err := tx.Model(&model.PoolToken{}).Where("token_id = ?", old.TokenID).Update("revoked", true).Error; err != nil {
			return err
		}
	}
	b.Generation = cfg.Version + 1
	cfg.Binding = &b
	for name, mc := range cfg.Models {
		mc.Mode = pools.Mode{Mode: pools.Off}
		cfg.Models[name] = mc
	}
	return tx.Save(&model.PoolToken{TokenID: b.TokenID, PoolID: cfg.ID}).Error
}

func poolModelAllowed(tok *model.Token, name string) bool {
	if !tok.ModelLimitsEnabled {
		return true
	}
	names := tok.GetModelLimitsMap()
	return names[name] || names[ratio_setting.FormatMatchingModelName(name)] || names[ratio_setting.RoutingMatchModelName(name)]
}

// GatewayReadiness is a point-in-time, non-identifying read of the private
// scheduler. A loaded UI, a running leader and a usable plan are distinct.
type GatewayReadiness struct {
	Leader    bool `json:"leader"`
	Ledger    bool `json:"ledger"`
	Published bool `json:"published"`
	Armed     int  `json:"armed"`
	Routable  int  `json:"routable"`
	Protected int  `json:"protected"`
}

func FixedGatewayReadiness() *GatewayReadiness {
	if !FixedGateway() || common.QualityLab {
		return nil
	}
	health := &GatewayReadiness{}
	r := schedulerPools.Load()
	if r == nil || !r.requireActive {
		return health
	}
	v, set := r.view.Load(), r.plans.Load()
	health.Leader = r.leader()
	health.Ledger = r.ledger != nil && r.ledger.ready()
	if v == nil {
		return health
	}
	now := r.now()
	running := health.Leader && health.Ledger && r.operational && r.directKeys && !v.Settings.Stop && ChannelSchedulerEnabled()
	for _, cfg := range v.Configs {
		for name, mc := range cfg.Models {
			if mc.Current == nil || mc.Current.Strategy == "native" || mc.Mode.Mode == pools.Off {
				continue
			}
			active := mc.Mode.Mode == pools.Active && mc.RolloutBP > 0
			if active {
				health.Armed++
			}
			if set == nil || cfg.Binding == nil || v.Tokens[cfg.Binding.TokenID] != cfg.ID {
				continue
			}
			p := set.Plans[poolKey{cfg.ID, name}]
			if p == nil || p.ID == "" || p.Version != cfg.RoutingVersion || p.SettingsVersion != v.Settings.Version ||
				p.Generation != cfg.Binding.Generation || p.ValidUntil <= now.Unix() {
				continue
			}
			health.Published = true
			if !active || !running || !autoPlanReady(v, cfg, name, p, now) {
				continue
			}
			health.Routable++
			if p.ShortApplied {
				health.Protected++
			}
		}
	}
	return health
}
