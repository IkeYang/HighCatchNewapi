package service

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

// A collector can remain current while its price source is unavailable.
// Prefetch before expiry only during a feed delay. A missing price may be
// verified independently without waiting for a healthy feed to go stale.
const gatewayFeedDelay = 2 * time.Minute

type gatewayQuote struct {
	micros, received, expires int64
}

type gatewayRate struct {
	gatewayQuote
	previous   gatewayQuote
	retryAfter int64
	refused    bool
}

// A plan fixes its cutoff before projecting the monitoring feed. If a
// refresh completes during projection, only the preceding quote was known
// at that cutoff. Never fall back after the replacement itself expires.
func (r gatewayRate) quoteAt(cutoff time.Time) (gatewayQuote, bool) {
	q := r.gatewayQuote
	if q.received > cutoff.UnixMilli() {
		q = r.previous
	}
	return q, q.micros > 0 && q.received <= cutoff.UnixMilli() && q.expires > cutoff.Unix()
}

type gatewayRateKey struct {
	qualityBinding
	remote       int
	revision     string
	primaryUntil int64
}

// A supplier price belongs to one pair of credentials, one binding and one
// primary price window. Consecutive empty batches share the same deadline
// and retry budget. A change of window cannot revive an older quote.
func (s remoteStatus) billingKey(b qualityBinding) gatewayRateKey {
	k := gatewayRateKey{qualityBinding: b, remote: s.Channel, revision: s.remoteRevision}
	if s.RateUntil != nil {
		k.primaryUntil = s.RateUntil.UnixMilli()
	}
	return k
}

func (s remoteStatus) acceptsSupplierRate() bool {
	return !s.Alert && s.Mode == "normal" && (s.Status == "ok" || s.Status == "stale")
}

type gatewayBilling struct {
	synced    int64
	byBinding map[gatewayRateKey]gatewayRate
}

// Pin the connection to the verified resolution. Never use environment proxies,
// cross-host redirects, model paths, operator-specified headers or insecure TLS.
func directBillingClient() *http.Client {
	return &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16384,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil || port != "443" {
					return nil, errors.New("invalid_billing_address")
				}
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil || len(ips) == 0 {
					return nil, errors.New("billing_address_unavailable")
				}
				var filter common.SSRFProtection
				var selected net.IP
				for _, a := range ips {
					if !a.IP.IsGlobalUnicast() || a.Zone != "" || !filter.IsIPAccessAllowed(a.IP) {
						return nil, errors.New("private_billing_address")
					}
					if selected == nil || a.IP.To4() != nil {
						selected = a.IP
					}
				}
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, net.JoinHostPort(selected.String(), port))
			},
		},
	}
}

func (r *poolRuntime) keyBilling(ctx context.Context, client *http.Client, ch *model.Channel) gatewayRate {
	now := r.now()
	bad := gatewayRate{retryAfter: now.Add(90 * time.Second).Unix()}
	if ch.Type != constant.ChannelTypeOpenAI || ch.BaseURL == nil || len(*ch.BaseURL) > 2048 ||
		ch.Key == "" || len(ch.Key) > 4096 || strings.ContainsAny(ch.Key, " \r\n\t") {
		return bad
	}
	u, err := url.Parse(strings.TrimRight(*ch.BaseURL, "/"))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawPath != "" || u.Port() != "" && u.Port() != "443" || u.Path != "" && u.Path != "/v1" {
		return bad
	}
	u.Path = "/v1/sub2api/billing"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return bad
	}
	req.Header.Set("Authorization", "Bearer "+ch.Key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "NewAPI-upstream-billing-sync/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return bad
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		bad.refused = resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
		return bad
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	var q struct {
		Object    string     `json:"object"`
		Effective float64    `json:"effective_rate_multiplier"`
		Observed  time.Time  `json:"observed_at"`
		Until     *time.Time `json:"valid_until"`
	}
	if err != nil || len(body) > 65536 || common.Unmarshal(body, &q) != nil ||
		q.Object != "sub2api.key_billing" || !validPercent(&q.Effective, true) ||
		q.Observed.Before(now.Add(-time.Minute)) || q.Observed.After(r.now().Add(30*time.Second)) {
		return bad
	}
	end := min(now.Unix(), q.Observed.Unix()) + 600
	if q.Until != nil {
		end = min(end, q.Until.Unix())
	}
	if end <= r.now().Unix() {
		return bad
	}
	return gatewayRate{
		gatewayQuote: gatewayQuote{micros: int64(math.Ceil(q.Effective*1e6 - 1e-8)), received: r.now().UnixMilli(), expires: end},
		retryAfter:   max(now.Unix()+60, min(end-60, now.Unix()+300)),
	}
}

func (r *poolRuntime) watchGatewayBilling(ctx context.Context) {
	client := directBillingClient()
	defer client.CloseIdleConnections()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-r.billingWake:
		}
		r.refreshGatewayBilling(ctx, client)
	}
}

func (r *poolRuntime) refreshGatewayBilling(ctx context.Context, client *http.Client) {
	if !r.requireActive || !r.operational || !r.leader() || common.QualityLab {
		return
	}
	f, v, now := r.plans.Load().quality(), r.view.Load(), r.now()
	if f == nil || !f.strictTime || v == nil || v.Settings.Stop || f.Synced > now.UnixMilli() {
		r.billing.Store(nil)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	next := &gatewayBilling{synced: f.Synced, byBinding: map[gatewayRateKey]gatewayRate{}}
	var previous map[gatewayRateKey]gatewayRate
	if prev := r.billing.Load(); prev != nil && prev.synced <= f.Synced {
		previous = prev.byBinding
	}
	delayed := f.Synced <= now.Add(-gatewayFeedDelay).UnixMilli()
	// One bounded pass per leader. Equal credentials across pools and models
	// have a single lookup; neither the memo nor the key is persisted.
	fetched := map[string]gatewayRate{}
	lookups := 0
	for b, s := range f.latest {
		if !r.leader() {
			return
		}
		if !b.contains(now.UnixMilli()) || !s.acceptsSupplierRate() {
			continue
		}
		if s.RateUntil != nil && s.RateUntil.After(now) &&
			(s.Rate == nil || !delayed || s.RateUntil.After(now.Add(3*time.Minute))) {
			continue
		}
		key := s.billingKey(b)
		old := previous[key]
		if old.expires > now.Unix() || old.retryAfter > now.Unix() {
			next.byBinding[key] = old
		}
		if old.retryAfter > now.Unix() || ctx.Err() != nil || lookups >= 96 {
			continue
		}
		cfg := v.Configs[b.Pool]
		mc := cfg.Models[b.Model]
		if cfg.Binding == nil || strconv.FormatInt(cfg.Binding.Generation, 10) != b.Generation ||
			mc.Current == nil || mc.Mode.Mode != pools.Active || mc.RolloutBP <= 0 || mc.Current.Strategy != "auto" ||
			!cfg.Allowed(b.Model, b.Channel, false) || v.Catalog[b.Channel].Revision != b.Revision ||
			!slices.ContainsFunc(cfg.QualityMappings, func(link pools.QualityMapping) bool {
				return link.Channel == b.Channel && link.Model == b.Model && link.Actual == b.Actual && link.Revision == b.Revision &&
					link.Generation == cfg.Binding.Generation && link.From <= b.From && link.Until == 0 &&
					link.Remote == s.Channel && link.MonitorRevision() == s.remoteRevision && s.remoteRevision != ""
			}) {
			continue
		}
		// Stop reading prices when the last admissible quality window closes.
		if !slices.ContainsFunc(f.streams[b], func(e qualityProbe) bool {
			return e.ID == s.Probe && e.scored() && e.at < e.UntilMS && e.windowDeadline() > now.UnixMilli()
		}) {
			continue
		}
		lookups++
		ch := r.verifiedStoredChannel(r.db.WithContext(ctx), v, b.Channel, cfg.Binding.Group, b.Model, b.Actual)
		if ch == nil {
			continue
		}
		fingerprint := schedulerCredentialFingerprint(ch)
		q, ok := fetched[fingerprint]
		if !ok {
			if len(fetched) >= 24 {
				continue
			}
			q = r.keyBilling(ctx, client, ch)
			fetched[fingerprint] = q
		}
		if q.micros == 0 && !q.refused && old.expires > now.Unix() {
			old.retryAfter = q.retryAfter
			q = old
		} else if q.micros > 0 && old.expires > now.Unix() && old.received < q.received {
			// Attach history only to this binding, never to the shared lookup.
			q.previous = old.gatewayQuote
		}
		next.byBinding[key] = q
	}
	// Drop obsolete rates even when every primary price has recovered.
	// Never attach a lookup to a different publication while it is in flight.
	if !r.leader() {
		return
	}
	if current := r.plans.Load().quality(); current == nil || current.Synced != f.Synced {
		return
	}
	r.billing.Store(next)
	if len(fetched) > 0 {
		r.signal()
	}
}
