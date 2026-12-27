package service

import (
	"crypto/subtle"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// KeyUsableGroups is shared by the key form, user model catalogue and TokenAuth.
// The opt-in is instance-local: no global group grant, no extra public choices
// and no change to auto routing or the station's dedicated credentials.
func KeyUsableGroups(group string, role int) map[string]string {
	groups := GetUserUsableGroups(group)
	r := schedulerPools.Load()
	if role < common.RoleAdminUser || r == nil || !r.directKeys {
		return groups
	}
	v := r.view.Load()
	if v == nil || r.storageFault.Load() || len(r.secret) < 32 {
		return groups
	}
	for _, pid := range pools.IDs {
		cfg := v.Configs[pid]
		if checkSourceScope(cfg) != nil || v.Tokens[cfg.Binding.TokenID] != pid || !ratio_setting.ContainsGroupRatio(cfg.Binding.Group) {
			continue
		}
		switch pid {
		case pools.Rapid:
			groups[cfg.Binding.Group] = "Rapid group"
		case pools.Flagship:
			groups[cfg.Binding.Group] = "Flagship group"
		case pools.Official:
			groups[cfg.Binding.Group] = "Official K group"
		}
	}
	return groups
}

// A personal key does not stand in for the linked station key. Keep every
// response, user and affinity scope separate even if numeric IDs coincide.
func (r *poolRuntime) prepareLocalKey(c *gin.Context, tok *model.Token, claims http.Header) error {
	if !r.directKeys || tok.Group == "" || tok.Group == "auto" || c.Request == nil {
		return nil
	}
	req := c.Request
	if req.Method != http.MethodPost || (req.URL.Path != "/v1/responses" && req.URL.Path != "/v1/chat/completions") {
		return nil
	}
	var pool string
	for id, scope := range sourceBinding {
		if scope.group == tok.Group {
			pool = id
			break
		}
	}
	if pool == "" {
		return nil
	}
	v := r.view.Load()
	cfg := v.Configs[pool]
	if checkSourceScope(cfg) != nil || r.storageFault.Load() || len(r.secret) < 32 || tok.Id <= 0 || tok.UserId <= 0 || tok.AutoGroups != "" || tok.CrossGroupRetry || len(claims) > 0 || req.Header.Get("Upgrade") != "" || common.GetContextKeyString(c, constant.ContextKeyUsingGroup) != tok.Group {
		return errPoolIdentity
	}
	b := cfg.Binding
	if v.Tokens[b.TokenID] != pool || b.TokenID == tok.Id || c.GetInt("id") != tok.UserId || c.GetInt("token_id") != tok.Id {
		return errPoolIdentity
	}
	tenant := VerifiedSubTenant{pool: pool, group: tok.Group, token: b.TokenID, generation: b.Generation,
		namespace: r.pseudonym("local-key-v7", pool, tok.UserId, tok.Id, b.Generation),
		customer:  r.pseudonym("local-user-v7", pool, tok.UserId)}
	p := &poolRequest{tenant: tenant, runtime: r, id: uuid.NewString(), began: r.now(), localToken: tok.Id, localUser: tok.UserId}
	c.Set(poolContextKey, p)
	return nil
}

// TokenAuth already checked balance, model permissions, IP rules and expiration.
// Recheck ownership and revocation at each dispatch, including a retry after a
// precharge. Do not test remaining quota twice after a successful precharge.
func (p *poolRequest) dispatchKeyValid(c *gin.Context, cfg pools.Config) bool {
	r := p.runtime
	now := r.now().Unix()
	if p.localToken == 0 {
		tok, err := poolBindingToken(r.db, *cfg.Binding, now)
		return err == nil && poolModelAllowed(tok, p.model)
	}
	if !r.directKeys || c.GetInt("token_id") != p.localToken || c.GetInt("id") != p.localUser {
		return false
	}
	if _, reserved := r.view.Load().Tokens[p.localToken]; reserved {
		return false
	}
	var tok model.Token
	if r.db.WithContext(c.Request.Context()).Where("id = ? AND user_id = ?", p.localToken, p.localUser).Take(&tok).Error != nil ||
		tok.Status != common.TokenStatusEnabled || tok.ExpiredTime != -1 && tok.ExpiredTime <= now ||
		tok.Group != p.tenant.group || tok.CrossGroupRetry || tok.AutoGroups != "" || !poolModelAllowed(&tok, p.model) ||
		subtle.ConstantTimeCompare([]byte(tok.Key), []byte(c.GetString("token_key"))) != 1 {
		return false
	}
	var u model.User
	if r.db.WithContext(c.Request.Context()).Select("id", "status", "role", "group").Where("id = ?", tok.UserId).Take(&u).Error != nil || u.Status != common.UserStatusEnabled {
		return false
	}
	_, allowed := KeyUsableGroups(u.Group, u.Role)[tok.Group]
	return allowed
}
