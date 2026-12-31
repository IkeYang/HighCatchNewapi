package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const poolContextKey = "verified_sub_v7"

// VerifiedSubTenant contains no raw outer user or API key. Billing continues
// to use the original local token and user set by SetupContextForToken.
type VerifiedSubTenant struct {
	pool, namespace, customer, group string
	token                            int
	generation                       int64
}
type poolRequest struct {
	move                  *qualityMove
	localToken, localUser int
	tenant                VerifiedSubTenant
	runtime               *poolRuntime
	id, model             string
	began                 time.Time
	owner                 int
	ownerIdentity         string
	initial               bool
	text                  bool
	count                 int
	reservation           *pools.Reservation
	last                  *poolEvent
	attempt               *poolEvent
	cacheReading          poolCacheReading
	shadow                *pools.Reservation
	selection             string
	source                string
	configVersion         int64
	inFlight              bool
}

// A client can receive a Responses ID just before deferred accounting binds
// its owner. Wait only for this exact tenant's in-flight turn, never for a
// different account's state and never by querying an unscoped key.
type poolTurn struct {
	count   int
	changed chan struct{}
}

func (p *poolRequest) trackTurn() {
	if p.inFlight {
		return
	}
	r, key := p.runtime, p.tenant.namespace
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	if r.settling == nil {
		r.settling = map[string]*poolTurn{}
	}
	turn := r.settling[key]
	if turn == nil {
		turn = &poolTurn{changed: make(chan struct{})}
		r.settling[key] = turn
	}
	turn.count++
	p.inFlight = true
}
func (p *poolRequest) finishTurn() {
	if !p.inFlight {
		return
	}
	r, key := p.runtime, p.tenant.namespace
	r.turnMu.Lock()
	defer r.turnMu.Unlock()
	if turn := r.settling[key]; turn != nil {
		close(turn.changed)
		turn.count--
		if turn.count == 0 {
			delete(r.settling, key)
		} else {
			turn.changed = make(chan struct{})
		}
	}
	p.inFlight = false
}
func (p *poolRequest) resolveOwner(c *gin.Context, name string) (int, string, bool) {
	r := p.runtime
	deadline := time.NewTimer(500 * time.Millisecond)
	defer deadline.Stop()
	for {
		r.turnMu.Lock()
		var done <-chan struct{}
		if turn := r.settling[p.tenant.namespace]; turn != nil {
			done = turn.changed
		}
		r.turnMu.Unlock()
		id, identity, ok := poolPrivateOwner(c, name, p.tenant.group)
		if ok || done == nil {
			return id, identity, ok
		}
		select {
		case <-c.Request.Context().Done():
			return 0, "", false
		case <-deadline.C:
			return 0, "", false
		case <-done:
		}
	}
}

func poolRequestFor(c *gin.Context) *poolRequest {
	if c == nil {
		return nil
	}
	value, _ := c.Get(poolContextKey)
	p, _ := value.(*poolRequest)
	return p
}
func IsSubHeader(k string) bool {
	return strings.HasPrefix(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "_", "-")), "x-sub-")
}
func StripSubHeaders(header http.Header) {
	for k := range header {
		if IsSubHeader(k) {
			delete(header, k)
		}
	}
}
func poolPeerAllowed(addr string, peers []netip.Prefix) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(peers, func(p netip.Prefix) bool { return p.Contains(ip.Unmap()) })
}

func singleSubID(h http.Header, name string) (int64, bool) {
	values := h.Values(name)
	if len(values) != 1 {
		return 0, false
	}
	v := values[0]
	if len(v) == 0 || len(v) > 19 || v[0] == '0' {
		return 0, false
	}
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(v, 10, 64)
	return id, err == nil && id > 0
}

// TakeSubHeaders removes reserved fields before auth errors, tracing, rules
// and request-header overrides can copy them. Only numeric identity claims
// survive authentication. Supplied request IDs are never idempotency keys.
func TakeSubHeaders(h http.Header) http.Header {
	var claims http.Header
	for k, values := range h {
		if !IsSubHeader(k) {
			continue
		}
		delete(h, k)
		if claims == nil {
			claims = make(http.Header)
		}
		name := http.CanonicalHeaderKey(strings.ReplaceAll(k, "_", "-"))
		if strings.Contains(k, "_") {
			claims["Invalid"] = []string{"invalid"}
			continue
		}
		switch name {
		case "X-Sub-Group-Id", "X-Sub-User-Id", "X-Sub-Api-Key-Id":
			claims[name] = append(claims[name], values...)
		case "X-Sub-Request-Id":
			if len(values) != 1 || len(values[0]) > 128 || strings.ContainsAny(values[0], "\r\n,") {
				claims["Invalid"] = []string{"invalid"}
			}
		}
	}
	return claims
}

func IsPoolToken(id int) bool {
	if r := schedulerPools.Load(); r != nil {
		_, ok := r.view.Load().Tokens[id]
		return ok
	}
	return false
}

var ErrFixedPlanUnavailable = errors.New("v7_plan_unavailable")

var errPoolIdentity = errors.New("invalid_relay_identity")

func VerifyPoolToken(c *gin.Context, tok *model.Token, claims http.Header) error {
	r := schedulerPools.Load()
	if r == nil {
		return nil
	}
	v := r.view.Load()
	id, dedicated := v.Tokens[tok.Id]
	if !dedicated {
		return r.prepareLocalKey(c, tok, claims)
	}
	cfg := v.Configs[id]
	b := cfg.Binding
	req := c.Request
	if b == nil || r.storageFault.Load() || len(r.secret) < 32 || !poolPeerAllowed(req.RemoteAddr, r.peers) || req.Method != http.MethodPost || req.Header.Get("Upgrade") != "" || (req.URL.Path != "/v1/chat/completions" && req.URL.Path != "/v1/responses") {
		return errPoolIdentity
	}
	group, okGroup := singleSubID(claims, "X-Sub-Group-Id")
	user, okUser := singleSubID(claims, "X-Sub-User-Id")
	key, okKey := singleSubID(claims, "X-Sub-Api-Key-Id")
	if !okGroup || !okUser || !okKey || group != b.GroupID || claims.Get("Invalid") != "" || tok.Id != b.TokenID || tok.Group != b.Group || tok.AutoGroups != "" || tok.CrossGroupRetry || common.GetContextKeyString(c, constant.ContextKeyUsingGroup) != b.Group {
		return errPoolIdentity
	}
	// Redis may still hold the previous group or user role after a rotation.
	fresh, err := poolBindingToken(r.db, *b, r.now().Unix())
	if err != nil || fresh.UserId != tok.UserId || fresh.ModelLimitsEnabled != tok.ModelLimitsEnabled || fresh.ModelLimits != tok.ModelLimits {
		return errPoolIdentity
	}
	tenant := VerifiedSubTenant{pool: id, group: b.Group, token: tok.Id, generation: b.Generation,
		namespace: r.pseudonym("tenant-v7", b.Station, id, group, user, key, tok.UserId, tok.Id, b.Generation),
		customer:  r.pseudonym("exposure-v7", b.Station, id, user)}
	p := &poolRequest{tenant: tenant, runtime: r, id: uuid.NewString(), began: r.now()}
	c.Set(poolContextKey, p)
	return nil
}

func (p *poolRequest) current() (pools.Config, bool) {
	v := p.runtime.view.Load()
	cfg := v.Configs[p.tenant.pool]
	b := cfg.Binding
	return cfg, !p.runtime.storageFault.Load() && b != nil && b.TokenID == p.tenant.token && b.Generation == p.tenant.generation && b.Group == p.tenant.group
}

func poolScope(c *gin.Context, kind string, parts []any) []any {
	if p := poolRequestFor(c); p != nil {
		return []any{"hc/v7", kind, p.tenant.namespace, parts}
	}
	return parts
}

// Include a marker only when every private reference has a live producer
// in this exact namespace. An ordinary affinity hit is not ownership evidence.
func poolPrivateOwner(c *gin.Context, name, group string) (int, string, bool) {
	markers := responseInputStateMarkers(c)
	if len(markers) == 0 {
		return 0, "", false
	}
	store := currentResponseStateOwners()
	owner, identity := 0, ""
	for _, marker := range markers {
		id, cred, conflict := store.lookup([]string{responseStateScopedKey(c, name, group, marker)})
		if id <= 0 || conflict || cred == "" || owner > 0 && (owner != id || identity != cred) {
			return 0, "", false
		}
		owner, identity = id, cred
	}
	current, ok := store.channelIdentity(owner)
	return owner, identity, ok && identity == current
}

func poolPayload(c *gin.Context) (text, private, unproven bool) {
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return false, true, true
	}
	if storage.Size() > largeRequestThreshold && c.Request.URL.Path == "/v1/responses" {
		scan, err := inspectLargeRequest(c, storage)
		if err != nil {
			return false, true, true
		}
		return false, scan.Ownership != "" || len(scan.Markers) > 0, scan.Ownership != "" && len(scan.Markers) == 0
	}
	data, err := storage.Bytes()
	if err != nil || !gjson.ValidBytes(data) {
		return false, true, true
	}
	root := gjson.ParseBytes(data)
	if p := poolRequestFor(c); p != nil && p.strict() {
		if !qualityTurnFieldsUnique(root) {
			return false, true, true
		}
		// No request-level routing controls on ordinary fixed-group keys.
		// User-supplied tool schemas and metadata are not routing controls.
		override := false
		root.ForEach(func(key, _ gjson.Result) bool {
			switch strings.ToLower(key.String()) {
			case "group", "token_group", "channel", "channel_id", "pool", "pool_id", "auto_groups", "cross_group_retry":
				override = true
			}
			return !override
		})
		if override {
			return false, true, true
		}
	}
	text = true
	var walk func(gjson.Result, int)
	walk = func(node gjson.Result, depth int) {
		if depth > 128 {
			unproven = true
			return
		}
		node.ForEach(func(k, v gjson.Result) bool {
			switch k.String() {
			case "metadata", "parameters", "schema":
				return true
			case "tools", "tool_choice", "functions", "tool_calls", "image_url", "audio", "modalities", "background", "reasoning_effort_image", "input_audio":
				text = false
			case "previous_response_id":
				if v.Type != gjson.Null && v.String() != "" {
					private = true
					if depth != 0 || v.Type != gjson.String {
						unproven = true
					}
				}
			case "conversation", "file_id", "vector_store_ids", "container_id":
				if v.Type != gjson.Null && v.String() != "" {
					unproven = true
				}
			case "type":
				switch v.String() {
				case "item_reference":
					private = true
					if depth != 2 || node.Get("id").String() == "" {
						unproven = true
					}
				case "container_reference":
					unproven = true
				case "message", "input_text", "output_text", "text":
				default:
					text = false
				}
			}
			if v.IsArray() || v.IsObject() {
				walk(v, depth+1)
			}
			return !unproven
		})
	}
	walk(root, 0)
	private = private || len(responseInputStateMarkers(c)) > 0
	return
}

// At an evidence boundary, use only the next committed batch. A new
// request may wait briefly for the planner's timer, but can never extend a
// TTL, start its own solve, or fall back to an unscoped channel.
func (p *poolRequest) awaitRollover(ctx context.Context) error {
	r := p.runtime
	set := r.plans.Load()
	if set == nil || set.replaced == nil {
		return nil
	}
	key := poolKey{p.tenant.pool, p.model}
	current := set.Plans[key]
	if current == nil || current.Plan == nil {
		return nil
	}
	until := time.Unix(current.ValidUntil, 0)
	left := until.Sub(r.now())
	if left > 100*time.Millisecond || left <= -2*time.Second {
		return nil
	}
	timer := time.NewTimer(left + 2*time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.done:
			return ErrFixedPlanUnavailable
		case <-timer.C:
			return ErrFixedPlanUnavailable
		case <-set.replaced:
			set = r.plans.Load()
			if set == nil || set.Plans[key] == nil || set.Plans[key].ValidUntil != current.ValidUntil {
				return nil
			}
		}
	}
}

// Called before plugins or ordinary selection can bypass the scheduler.
// Opaque references are never forwarded merely because a session key matched.
func PreparePoolRequest(c *gin.Context, name string) error {
	p := poolRequestFor(c)
	if p == nil {
		return nil
	}
	cfg, ok := p.current()
	if !ok || name == "" || len(name) > 128 || common.GetContextKeyString(c, constant.ContextKeyUsingGroup) != p.tenant.group {
		return errPoolIdentity
	}
	p.model = name
	p.configVersion = cfg.RoutingVersion
	if p.strict() {
		limits, _ := c.Get("token_model_limit")
		names, _ := limits.(map[string]bool)
		if !names[name] || cfg.Policy(name) == nil {
			return errPoolIdentity
		}
		if err := p.awaitRollover(c.Request.Context()); err != nil {
			return err
		}
		cfg, ok = p.current()
		if !ok || cfg.RoutingVersion != p.configVersion || p.mode(cfg) != pools.Active || !autoPlanReady(p.runtime.view.Load(), cfg, name, p.plan(), p.runtime.now()) {
			return ErrFixedPlanUnavailable
		}
	}
	text, private, unknown := poolPayload(c)
	p.text = text && !private
	if private || unknown {
		id, cred, valid := p.resolveOwner(c, name)
		if !valid || unknown {
			return errors.New("unsafe_continuation")
		}
		p.owner, p.ownerIdentity = id, cred
	}
	return nil
}

func poolSelectionFilters(c *gin.Context, name string, filters []dto.ChannelFilter) []dto.ChannelFilter {
	p := poolRequestFor(c)
	if p == nil {
		return filters
	}
	cfg, ok := p.current()
	allowed := map[int]bool{}
	if ok {
		for id, entry := range p.runtime.view.Load().Catalog {
			if entry.Enabled && entry.Supported && cfg.Allowed(name, id, false) && p.permittedLane(cfg, id, p.owner == id) && (p.owner == 0 || p.owner == id) {
				allowed[id] = true
			}
		}
	}
	return append(slices.Clone(filters), dto.ChannelFilter{Kind: dto.FilterPool, PoolChannels: allowed})
}

func poolChannelAllowed(c *gin.Context, name, group string, ch *model.Channel, owner bool) bool {
	p := poolRequestFor(c)
	if p == nil {
		return true
	}
	cfg, ok := p.current()
	if !ok || ch == nil || group != p.tenant.group || p.model != name {
		return false
	}
	view := p.runtime.view.Load()
	entry := view.Catalog[ch.Id]
	if !entry.Enabled || !entry.Supported || !cfg.Allowed(name, ch.Id, owner) || !p.permittedLane(cfg, ch.Id, owner) || !slices.Contains(entry.Groups, group) {
		return false
	}
	if p.owner > 0 && p.owner != ch.Id {
		recovery := conversationRecoveryRequestFor(c)
		if recovery == nil || !recovery.attempt.Reconstructed {
			return false
		}
	}
	return true
}
