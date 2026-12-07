package httpserver

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/omni-store/omnistore/internal/audit"
	"github.com/omni-store/omnistore/internal/auth"
	"github.com/omni-store/omnistore/internal/models"
	"github.com/omni-store/omnistore/internal/oidc"
	"github.com/omni-store/omnistore/internal/sso"
	"github.com/omni-store/omnistore/internal/users"
	"golang.org/x/oauth2"
)

// 登录页 / 个人资料页 sso_error 参数：错误明细不入 URL，前端按码展示中文提示。
const (
	oidcErrDisabled            = "oidc_disabled"
	oidcErrNotConfigured       = "oidc_not_configured"
	oidcErrStateMismatch       = "oidc_state_mismatch"
	oidcErrProviderDenied      = "oidc_provider_denied"
	oidcErrExchangeFailed      = "oidc_exchange_failed"
	oidcErrIdentityUnbound     = "oidc_identity_unbound"
	oidcErrIdentityTaken       = "oidc_identity_taken"
	oidcErrUsernameInvalid     = "oidc_username_invalid"
	oidcErrUsernameMissing     = "oidc_username_missing"
	oidcErrUsernameConflict    = "oidc_username_conflict"
	oidcErrAccountDisabled     = "oidc_account_disabled"
	oidcErrBindRequiresLogin   = "oidc_bind_requires_login"
	oidcErrRateLimited         = "oidc_rate_limited"
	oidcErrInternal            = "oidc_internal"
	ssoErrIdentifierDenied     = "sso_identifier_denied"
	ssoErrProviderAlreadyBound = "sso_provider_already_bound"
)

// flow cookie 只随各自回调前缀回传，10 分钟内一次性有效。
const (
	oidcFlowCookie = "omnistore_oidc_flow"
	ssoFlowCookie  = "omnistore_sso_flow"
	oidcFlowTTL    = 10 * time.Minute
)

type oidcFlow struct {
	ProviderID   string `json:"p,omitempty"`
	State        string `json:"s"`
	Nonce        string `json:"n"`
	CodeVerifier string `json:"v"`
	Mode         string `json:"m"` // login | bind
	ExpiresAt    int64  `json:"e"`
}

func randomKey32() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
}

type cachedSSOClient struct {
	fingerprint string
	client      *sso.Client
}

// oidcEnabled 返回是否存在任意已启用的 SSO 提供商（供系统状态与认证状态接口使用）。
func (s *Server) oidcEnabled() bool {
	if s.ssoStore == nil {
		return false
	}
	ok, err := s.ssoStore.HasAnyEnabled()
	return err == nil && ok
}

// publicSSOProviders 返回所有已启用提供商的公开展示列表（永远非 nil）。
func (s *Server) publicSSOProviders() []sso.PublicProvider {
	if s.ssoStore == nil {
		return []sso.PublicProvider{}
	}
	list, err := s.ssoStore.ListPublicEnabled()
	if err != nil || list == nil {
		return []sso.PublicProvider{}
	}
	return list
}

func (s *Server) ssoClientOptions() sso.ClientOptions {
	return sso.ClientOptions{
		AllowPrivateNetworks: s.cfg != nil && s.cfg.SSO.AllowPrivateNetworks,
	}
}

// ssoClientFor 按提供商 ID 与配置指纹缓存协议客户端，避免每次登录重复 discovery。
func (s *Server) ssoClientFor(p *sso.Provider) (*sso.Client, error) {
	opts := s.ssoClientOptions()
	fingerprint := sso.ClientFingerprint(p)
	if opts.AllowPrivateNetworks {
		fingerprint += "|private=1"
	}
	s.ssoMu.Lock()
	if cached, ok := s.ssoClients[p.ID]; ok && cached.client != nil && cached.fingerprint == fingerprint {
		s.ssoMu.Unlock()
		return cached.client, nil
	}
	s.ssoMu.Unlock()

	client, err := sso.NewClientWithOptions(context.Background(), p, opts)
	if err != nil {
		return nil, err
	}
	s.ssoMu.Lock()
	if s.ssoClients == nil {
		s.ssoClients = make(map[string]cachedSSOClient)
	}
	s.ssoClients[p.ID] = cachedSSOClient{fingerprint: fingerprint, client: client}
	s.ssoMu.Unlock()
	return client, nil
}

func (s *Server) invalidateOIDCClient() {
	s.ssoMu.Lock()
	defer s.ssoMu.Unlock()
	s.ssoClients = make(map[string]cachedSSOClient)
}

func (s *Server) invalidateSSOClient(providerID string) {
	s.ssoMu.Lock()
	defer s.ssoMu.Unlock()
	delete(s.ssoClients, providerID)
}

// --- 多提供商发起与回调（2.2.0：/api/v1/auth/sso/{id}/login & callback） ---

func (s *Server) handleSSOLogin(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("id"))
	mode := "login"
	if r.URL.Query().Get("mode") == "bind" {
		mode = "bind"
	}

	p, err := s.ssoStore.Get(providerID)
	if err != nil {
		if errors.Is(err, sso.ErrNotFound) {
			s.ssoRedirectError(w, r, mode, false, oidcErrDisabled)
			return
		}
		s.ssoRedirectError(w, r, mode, false, oidcErrInternal)
		return
	}
	if !p.Enabled {
		s.ssoRedirectError(w, r, mode, false, oidcErrDisabled)
		return
	}
	if mode == "bind" {
		cookie, err := r.Cookie(auth.SessionCookieName)
		if err != nil {
			s.oidcRedirectError(w, r, oidcErrBindRequiresLogin)
			return
		}
		if _, _, err := s.sessions.Validate(cookie.Value); err != nil {
			s.oidcRedirectError(w, r, oidcErrBindRequiresLogin)
			return
		}
	}

	client, err := s.ssoClientFor(p)
	if err != nil {
		s.ssoRedirectError(w, r, mode, false, oidcErrNotConfigured)
		return
	}

	state := auth.NewRandomToken("", 16)
	nonce := auth.NewRandomToken("", 16)
	codeVerifier := oauth2.GenerateVerifier()
	s.setSSOFlowCookie(w, oidcFlow{
		ProviderID:   p.ID,
		State:        state,
		Nonce:        nonce,
		CodeVerifier: codeVerifier,
		Mode:         mode,
		ExpiresAt:    time.Now().UTC().Add(oidcFlowTTL).Unix(),
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, client.AuthURL(sso.RedirectURI(s.cfg.Server.PublicURL, p.ID), state, nonce, codeVerifier), http.StatusFound)
}

func (s *Server) handleSSOCallback(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("id"))
	flow, ok := s.ssoFlowFrom(r)
	if !ok {
		s.oidcRedirectError(w, r, oidcErrStateMismatch)
		return
	}
	s.clearSSOFlowCookie(w)

	if flow.ProviderID != providerID || subtle.ConstantTimeCompare([]byte(flow.State), []byte(r.URL.Query().Get("state"))) != 1 {
		s.ssoRedirectError(w, r, flow.Mode, false, oidcErrStateMismatch)
		return
	}
	if r.URL.Query().Get("error") != "" {
		s.ssoRedirectError(w, r, flow.Mode, false, oidcErrProviderDenied)
		return
	}

	p, err := s.ssoStore.Get(providerID)
	if err != nil || !p.Enabled {
		s.ssoRedirectError(w, r, flow.Mode, false, oidcErrDisabled)
		return
	}
	s.completeSSOCallback(w, r, p, sso.RedirectURI(s.cfg.Server.PublicURL, p.ID), flow.Nonce, flow.CodeVerifier, flow.Mode, false)
}

// --- 2.1.0 兼容发起与回调（/api/v1/auth/oidc/login & callback） ---

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	p, err := s.ssoStore.GetLegacyDefault()
	if err != nil {
		if errors.Is(err, sso.ErrNotFound) {
			s.oidcRedirectError(w, r, oidcErrDisabled)
			return
		}
		s.oidcRedirectError(w, r, oidcErrInternal)
		return
	}
	if !p.Enabled {
		s.oidcRedirectError(w, r, oidcErrDisabled)
		return
	}
	client, err := s.ssoClientFor(p)
	if err != nil {
		s.oidcRedirectError(w, r, oidcErrNotConfigured)
		return
	}

	mode := "login"
	if r.URL.Query().Get("mode") == "bind" {
		cookie, err := r.Cookie(auth.SessionCookieName)
		if err != nil {
			s.oidcRedirectError(w, r, oidcErrBindRequiresLogin)
			return
		}
		if _, _, err := s.sessions.Validate(cookie.Value); err != nil {
			s.oidcRedirectError(w, r, oidcErrBindRequiresLogin)
			return
		}
		mode = "bind"
	}

	state := auth.NewRandomToken("", 16)
	nonce := auth.NewRandomToken("", 16)
	codeVerifier := oauth2.GenerateVerifier()
	s.setOIDCFlowCookie(w, oidcFlow{
		ProviderID:   p.ID,
		State:        state,
		Nonce:        nonce,
		CodeVerifier: codeVerifier,
		Mode:         mode,
		ExpiresAt:    time.Now().UTC().Add(oidcFlowTTL).Unix(),
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, client.AuthURL(oidc.RedirectURI(s.cfg.Server.PublicURL), state, nonce, codeVerifier), http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	flow, ok := s.oidcFlowFrom(r)
	if !ok {
		s.oidcRedirectError(w, r, oidcErrStateMismatch)
		return
	}
	s.clearOIDCFlowCookie(w)

	if subtle.ConstantTimeCompare([]byte(flow.State), []byte(r.URL.Query().Get("state"))) != 1 {
		s.oidcRedirectError(w, r, oidcErrStateMismatch)
		return
	}
	if r.URL.Query().Get("error") != "" {
		s.oidcRedirectError(w, r, oidcErrProviderDenied)
		return
	}

	p, err := s.ssoStore.GetLegacyDefault()
	if err != nil || !p.Enabled {
		s.oidcRedirectError(w, r, oidcErrDisabled)
		return
	}
	s.completeSSOCallback(w, r, p, oidc.RedirectURI(s.cfg.Server.PublicURL), flow.Nonce, flow.CodeVerifier, flow.Mode, true)
}

// completeSSOCallback 是 OIDC 与 OAuth2 回调的统一核心管线：
// 限流 → 授权码交换（含 PKCE code_verifier） → 标识符正则过滤 → 绑定或登录解析 → 建立会话 / 跳转。
func (s *Server) completeSSOCallback(w http.ResponseWriter, r *http.Request, p *sso.Provider, redirectURI, expectedNonce, codeVerifier, mode string, legacyRedirect bool) {
	ip := s.proxy.ClientIP(r)
	ua := r.UserAgent()

	attempt, _, allowed := s.loginLimiter.Begin(ip, "")
	if !allowed {
		s.ssoRedirectError(w, r, mode, legacyRedirect, oidcErrRateLimited)
		return
	}
	finished := false
	defer func() {
		if !finished {
			s.loginLimiter.Cancel(attempt)
		}
	}()

	client, err := s.ssoClientFor(p)
	if err != nil {
		finished = true
		s.oidcAuditFailure(nil, "oidc_login_failed", ip, ua, oidcErrNotConfigured)
		s.ssoRedirectError(w, r, mode, legacyRedirect, oidcErrNotConfigured)
		return
	}

	claims, err := client.Exchange(r.Context(), r.URL.Query().Get("code"), redirectURI, expectedNonce, codeVerifier)
	if err != nil {
		finished = true
		s.oidcAuditFailure(nil, "oidc_login_failed", ip, ua, oidcErrExchangeFailed)
		s.ssoRedirectError(w, r, mode, legacyRedirect, oidcErrExchangeFailed)
		return
	}

	// 可选标识符正则过滤（对登录与绑定统一生效）。
	if ok, fErr := p.CheckIdentifierFilter(claims.Identifier); fErr != nil || !ok {
		finished = true
		action := "oidc_login_failed"
		if mode == "bind" {
			action = "oidc_bind_failed"
		}
		s.oidcAuditFailure(nil, action, ip, ua, ssoErrIdentifierDenied)
		s.ssoRedirectError(w, r, mode, legacyRedirect, ssoErrIdentifierDenied)
		return
	}

	identityInput := users.SSOIdentityInput{
		ProviderID:         p.ID,
		Issuer:             claims.Issuer,
		Subject:            claims.Subject,
		ExternalIdentifier: claims.Identifier,
		ExternalEmail:      claims.Email,
		AvatarURL:          claims.AvatarURL,
	}

	if mode == "bind" {
		finished = true
		s.finishSSOBind(w, r, p, identityInput, legacyRedirect)
		return
	}

	u, errCode := s.resolveSSOUser(p, claims, identityInput)
	if errCode != "" {
		finished = true
		s.oidcAuditFailure(nil, "oidc_login_failed", ip, ua, errCode)
		s.ssoRedirectError(w, r, mode, legacyRedirect, errCode)
		return
	}
	if u.IsDisabled {
		finished = true
		s.oidcAuditFailure(&u.ID, "oidc_login_failed", ip, ua, oidcErrAccountDisabled)
		s.ssoRedirectError(w, r, mode, legacyRedirect, oidcErrAccountDisabled)
		return
	}

	_ = s.users.SyncSSOProfile(u.ID, identityInput)

	sessionID, _, err := s.sessions.Create(u.ID, ua, ip)
	if err != nil {
		finished = true
		s.logger.Error("创建 SSO 登录会话失败", "provider", p.ID, "user_id", u.ID, "err", err)
		s.oidcAuditFailure(&u.ID, "oidc_login_failed", ip, ua, oidcErrInternal)
		s.ssoRedirectError(w, r, mode, legacyRedirect, oidcErrInternal)
		return
	}
	finished = true
	s.loginLimiter.Success(attempt)
	s.setSessionCookie(w, sessionID)
	s.audit.Log(audit.Entry{
		ActorType: audit.ActorUser, ActorUserID: &u.ID,
		EntryType: audit.EntryWeb, Action: "oidc_login_success",
		IPAddress: ip, UserAgent: ua, Status: audit.StatusSuccess,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/app", http.StatusFound)
}

// resolveSSOUser 按映射优先级解析外部身份对应的本地账号：
// 1. user_sso_identities 已绑定 -> 2. 存量 users.(oidc_iss, oidc_sub) 惰性迁移 ->
// 3. 按用户名自动绑定（仅普通账号且尚未绑定当前提供商） -> 4. JIT 自动建号 -> 5. 拒绝。
func (s *Server) resolveSSOUser(p *sso.Provider, claims *sso.Claims, identity users.SSOIdentityInput) (*models.User, string) {
	u, err := s.users.GetBySSOIdentity(p.ID, claims.Subject)
	if err == nil {
		return u, ""
	}
	if !errors.Is(err, users.ErrNotFound) {
		return nil, oidcErrInternal
	}

	// 兼容 2.1.0 存量绑定（若测试或历史库仅写了 users.oidc_iss / oidc_sub）。
	if p.Type == sso.TypeOIDC && p.Issuer != "" {
		if legacyUser, lErr := s.users.GetByOIDCIdentity(p.Issuer, claims.Subject); lErr == nil {
			_ = s.users.BindSSOIdentity(legacyUser.ID, identity)
			return legacyUser, ""
		} else if !errors.Is(lErr, users.ErrNotFound) {
			return nil, oidcErrInternal
		}
	}

	identifier := strings.TrimSpace(claims.Identifier)
	if p.AutoLinkUsername && identifier != "" {
		if lu, err := s.users.GetByUsername(identifier); err == nil {
			// 自动绑定仅限普通账号且尚未绑定当前提供商：严禁自动绑定 super_admin。
			hasBound, hErr := s.users.HasSSOIdentityForProvider(lu.ID, p.ID)
			if hErr == nil && lu.Role == models.RoleUser && !lu.IsDisabled && !hasBound {
				if err := s.users.BindSSOIdentity(lu.ID, identity); err == nil {
					return lu, ""
				}
			}
		} else if !errors.Is(err, users.ErrNotFound) {
			return nil, oidcErrInternal
		}
	}

	if p.AutoCreateUsers {
		if identifier == "" {
			return nil, oidcErrUsernameMissing
		}
		normalized, err := users.NormalizeOIDCUsername(identifier)
		if err != nil {
			return nil, oidcErrUsernameInvalid
		}
		created, err := s.users.CreateSSOUser(normalized, claims.DisplayName, claims.Email, claims.AvatarURL, identity)
		if err != nil {
			if errors.Is(err, users.ErrUsernameTaken) {
				return nil, oidcErrUsernameConflict
			}
			if errors.Is(err, users.ErrOIDCIdentityTaken) {
				return nil, oidcErrIdentityTaken
			}
			return nil, oidcErrInternal
		}
		return created, ""
	}
	return nil, oidcErrIdentityUnbound
}

func (s *Server) finishSSOBind(w http.ResponseWriter, r *http.Request, p *sso.Provider, identity users.SSOIdentityInput, legacyRedirect bool) {
	ip, ua := s.proxy.ClientIP(r), r.UserAgent()
	bindFail := func(code string) {
		s.oidcAuditFailure(nil, "oidc_bind_failed", ip, ua, code)
		s.ssoRedirectError(w, r, "bind", legacyRedirect, code)
	}

	cookie, err := r.Cookie(auth.SessionCookieName)
	if err != nil {
		s.oidcAuditFailure(nil, "oidc_bind_failed", ip, ua, oidcErrBindRequiresLogin)
		s.oidcRedirectError(w, r, oidcErrBindRequiresLogin)
		return
	}
	current, _, err := s.sessions.Validate(cookie.Value)
	if err != nil {
		s.oidcAuditFailure(nil, "oidc_bind_failed", ip, ua, oidcErrBindRequiresLogin)
		s.oidcRedirectError(w, r, oidcErrBindRequiresLogin)
		return
	}

	// 检查存量 users.(oidc_iss, oidc_sub) 是否已被其他账号占用（兼容 2.1.0 直接写列场景）。
	if p.Type == sso.TypeOIDC && p.Issuer != "" {
		if legacyOwner, lErr := s.users.GetByOIDCIdentity(p.Issuer, identity.Subject); lErr == nil && legacyOwner.ID != current.ID {
			bindFail(oidcErrIdentityTaken)
			return
		}
	}

	if err := s.users.BindSSOIdentity(current.ID, identity); err != nil {
		switch {
		case errors.Is(err, users.ErrOIDCIdentityTaken):
			bindFail(oidcErrIdentityTaken)
		case errors.Is(err, users.ErrSSOProviderBound):
			bindFail(ssoErrProviderAlreadyBound)
		default:
			bindFail(oidcErrInternal)
		}
		return
	}
	s.audit.Log(audit.Entry{
		ActorType: audit.ActorUser, ActorUserID: &current.ID,
		EntryType: audit.EntryWeb, Action: "oidc_bind_success",
		IPAddress: ip, UserAgent: ua, Status: audit.StatusSuccess,
	})
	w.Header().Set("Cache-Control", "no-store")
	target := "/app/settings?section=profile&sso_bound=1&provider=" + url.QueryEscape(p.ID)
	http.Redirect(w, r, target, http.StatusFound)
}

// --- 管理员：多提供商 SSO 管理（2.2.0） ---

type ssoProviderResponse struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Type             string    `json:"type"`
	Template         string    `json:"template"`
	Enabled          bool      `json:"enabled"`
	Issuer           string    `json:"issuer"`
	ClientID         string    `json:"client_id"`
	HasSecret        bool      `json:"has_secret"`
	AuthURL          string    `json:"auth_url"`
	TokenURL         string    `json:"token_url"`
	UserInfoURL      string    `json:"user_info_url"`
	Scopes           []string  `json:"scopes"`
	IdentifierField  string    `json:"identifier_field"`
	DisplayNameField string    `json:"display_name_field"`
	EmailField       string    `json:"email_field"`
	AvatarField      string    `json:"avatar_field"`
	IdentifierFilter string    `json:"identifier_filter"`
	AutoLinkUsername bool      `json:"auto_link_username"`
	AutoCreateUsers  bool      `json:"auto_create_users"`
	SortOrder        int       `json:"sort_order"`
	RedirectURI      string    `json:"redirect_uri"`
	BoundCount       int       `json:"bound_count"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

func (s *Server) toSSOProviderResponse(p *sso.Provider, boundCount int) ssoProviderResponse {
	scopes := p.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return ssoProviderResponse{
		ID:               p.ID,
		Name:             p.Name,
		Type:             p.Type,
		Template:         p.Template,
		Enabled:          p.Enabled,
		Issuer:           p.Issuer,
		ClientID:         p.ClientID,
		HasSecret:        p.ClientSecret != "",
		AuthURL:          p.AuthURL,
		TokenURL:         p.TokenURL,
		UserInfoURL:      p.UserInfoURL,
		Scopes:           scopes,
		IdentifierField:  p.IdentifierField,
		DisplayNameField: p.DisplayNameField,
		EmailField:       p.EmailField,
		AvatarField:      p.AvatarField,
		IdentifierFilter: p.IdentifierFilter,
		AutoLinkUsername: p.AutoLinkUsername,
		AutoCreateUsers:  p.AutoCreateUsers,
		SortOrder:        p.SortOrder,
		RedirectURI:      sso.RedirectURI(s.cfg.Server.PublicURL, p.ID),
		BoundCount:       boundCount,
		CreatedAt:        p.CreatedAt,
		UpdatedAt:        p.UpdatedAt,
	}
}

type ssoProviderInput struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Template         string   `json:"template"`
	Enabled          bool     `json:"enabled"`
	Issuer           string   `json:"issuer"`
	ClientID         string   `json:"client_id"`
	ClientSecret     string   `json:"client_secret"`
	AuthURL          string   `json:"auth_url"`
	TokenURL         string   `json:"token_url"`
	UserInfoURL      string   `json:"user_info_url"`
	Scopes           []string `json:"scopes"`
	IdentifierField  string   `json:"identifier_field"`
	DisplayNameField string   `json:"display_name_field"`
	EmailField       string   `json:"email_field"`
	AvatarField      string   `json:"avatar_field"`
	IdentifierFilter string   `json:"identifier_filter"`
	AutoLinkUsername bool     `json:"auto_link_username"`
	AutoCreateUsers  bool     `json:"auto_create_users"`
	SortOrder        int      `json:"sort_order"`
}

func (in *ssoProviderInput) toModel() *sso.Provider {
	return &sso.Provider{
		ID:               in.ID,
		Name:             in.Name,
		Type:             in.Type,
		Template:         in.Template,
		Enabled:          in.Enabled,
		Issuer:           in.Issuer,
		ClientID:         in.ClientID,
		ClientSecret:     in.ClientSecret,
		AuthURL:          in.AuthURL,
		TokenURL:         in.TokenURL,
		UserInfoURL:      in.UserInfoURL,
		Scopes:           in.Scopes,
		IdentifierField:  in.IdentifierField,
		DisplayNameField: in.DisplayNameField,
		EmailField:       in.EmailField,
		AvatarField:      in.AvatarField,
		IdentifierFilter: in.IdentifierFilter,
		AutoLinkUsername: in.AutoLinkUsername,
		AutoCreateUsers:  in.AutoCreateUsers,
		SortOrder:        in.SortOrder,
	}
}

func (s *Server) handleAdminListSSOProviders(w http.ResponseWriter, r *http.Request) {
	list, err := s.ssoStore.List()
	if err != nil {
		WriteError(w, r, CodeInternalError, "读取 SSO 提供商失败", nil)
		return
	}
	counts, err := s.ssoStore.BoundCounts()
	if err != nil {
		WriteError(w, r, CodeInternalError, "统计 SSO 绑定数失败", nil)
		return
	}
	items := make([]ssoProviderResponse, 0, len(list))
	for _, p := range list {
		items = append(items, s.toSSOProviderResponse(p, counts[p.ID]))
	}
	WriteData(w, r, map[string]any{
		"items":      items,
		"total":      len(items),
		"public_url": strings.TrimRight(s.cfg.Server.PublicURL, "/"),
	})
}

func (s *Server) handleAdminCreateSSOProvider(w http.ResponseWriter, r *http.Request) {
	var req ssoProviderInput
	if !decodeJSON(w, r, &req) {
		return
	}
	created, err := s.ssoStore.Create(req.toModel())
	if err != nil {
		if errors.Is(err, sso.ErrAlreadyExists) {
			WriteError(w, r, CodeConflict, err.Error(), nil)
			return
		}
		WriteError(w, r, CodeValidationError, err.Error(), nil)
		return
	}
	s.invalidateSSOClient(created.ID)
	s.adminAudit(r, "create_sso_provider", audit.StatusSuccess, "")
	WriteData(w, r, s.toSSOProviderResponse(created, 0))
}

func (s *Server) handleAdminUpdateSSOProvider(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var req ssoProviderInput
	if !decodeJSON(w, r, &req) {
		return
	}
	updated, err := s.ssoStore.Update(id, req.toModel())
	if err != nil {
		if errors.Is(err, sso.ErrNotFound) {
			WriteError(w, r, CodeFileNotFound, err.Error(), nil)
			return
		}
		WriteError(w, r, CodeValidationError, err.Error(), nil)
		return
	}
	s.invalidateSSOClient(updated.ID)
	counts, _ := s.ssoStore.BoundCounts()
	s.adminAudit(r, "update_sso_provider", audit.StatusSuccess, "")
	WriteData(w, r, s.toSSOProviderResponse(updated, counts[updated.ID]))
}

func (s *Server) handleAdminDeleteSSOProvider(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.ssoStore.Delete(id); err != nil {
		if errors.Is(err, sso.ErrNotFound) {
			WriteError(w, r, CodeFileNotFound, err.Error(), nil)
			return
		}
		WriteError(w, r, CodeInternalError, "删除 SSO 提供商失败", nil)
		return
	}
	s.invalidateSSOClient(id)
	s.adminAudit(r, "delete_sso_provider", audit.StatusSuccess, "")
	WriteData(w, r, map[string]any{"ok": true})
}

func (s *Server) handleAdminTestSSOProvider(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProviderID  string `json:"provider_id"`
		Type        string `json:"type"`
		Issuer      string `json:"issuer"`
		AuthURL     string `json:"auth_url"`
		TokenURL    string `json:"token_url"`
		UserInfoURL string `json:"user_info_url"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p := &sso.Provider{
		Type:        req.Type,
		Issuer:      req.Issuer,
		AuthURL:     req.AuthURL,
		TokenURL:    req.TokenURL,
		UserInfoURL: req.UserInfoURL,
	}
	if pid := strings.TrimSpace(req.ProviderID); pid != "" {
		if stored, err := s.ssoStore.Get(pid); err == nil {
			if p.Type == "" {
				p.Type = stored.Type
			}
			if p.Issuer == "" {
				p.Issuer = stored.Issuer
			}
			if p.AuthURL == "" {
				p.AuthURL = stored.AuthURL
			}
			if p.TokenURL == "" {
				p.TokenURL = stored.TokenURL
			}
			if p.UserInfoURL == "" {
				p.UserInfoURL = stored.UserInfoURL
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	WriteData(w, r, sso.ProbeWithOptions(ctx, p, s.ssoClientOptions()))
}

// --- 2.1.0 管理员单 OIDC 兼容接口 ---

type oidcConfigResponse struct {
	Enabled          bool     `json:"enabled"`
	Issuer           string   `json:"issuer"`
	ClientID         string   `json:"client_id"`
	Scopes           []string `json:"scopes"`
	AutoLinkUsername bool     `json:"auto_link_username"`
	AutoCreateUsers  bool     `json:"auto_create_users"`
	HasSecret        bool     `json:"has_secret"`
	RedirectURI      string   `json:"redirect_uri"`
}

func (s *Server) oidcConfigResponse(cfg *oidc.Config) oidcConfigResponse {
	return oidcConfigResponse{
		Enabled: cfg.Enabled, Issuer: cfg.Issuer, ClientID: cfg.ClientID,
		Scopes:           cfg.ScopesOrDefault(),
		AutoLinkUsername: cfg.AutoLinkUsername, AutoCreateUsers: cfg.AutoCreateUsers,
		HasSecret:   cfg.ClientSecret != "",
		RedirectURI: oidc.RedirectURI(s.cfg.Server.PublicURL),
	}
}

func (s *Server) handleAdminGetOIDC(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.oidcSettings.Load()
	if err != nil {
		WriteError(w, r, CodeInternalError, "读取 SSO 配置失败", nil)
		return
	}
	WriteData(w, r, s.oidcConfigResponse(cfg))
}

func (s *Server) handleAdminSetOIDC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled          bool     `json:"enabled"`
		Issuer           string   `json:"issuer"`
		ClientID         string   `json:"client_id"`
		ClientSecret     string   `json:"client_secret"`
		Scopes           []string `json:"scopes"`
		AutoLinkUsername bool     `json:"auto_link_username"`
		AutoCreateUsers  bool     `json:"auto_create_users"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	current, err := s.oidcSettings.Load()
	if err != nil {
		WriteError(w, r, CodeInternalError, "读取 SSO 配置失败", nil)
		return
	}
	cfg := &oidc.Config{
		Enabled: req.Enabled, Issuer: strings.TrimSpace(req.Issuer),
		ClientID: strings.TrimSpace(req.ClientID), Scopes: req.Scopes,
		AutoLinkUsername: req.AutoLinkUsername, AutoCreateUsers: req.AutoCreateUsers,
	}
	if secret := strings.TrimSpace(req.ClientSecret); secret != "" {
		cfg.ClientSecret = secret
	} else {
		cfg.ClientSecret = current.ClientSecret
	}
	if err := cfg.Validate(); err != nil {
		WriteError(w, r, CodeValidationError, err.Error(), nil)
		return
	}
	if cfg.Enabled && cfg.ClientSecret == "" {
		WriteError(w, r, CodeValidationError, "启用 SSO 时 Client Secret 不能为空", nil)
		return
	}
	if err := s.oidcSettings.Save(cfg); err != nil {
		WriteError(w, r, CodeInternalError, "保存 SSO 配置失败", nil)
		return
	}
	s.invalidateOIDCClient()
	s.adminAudit(r, "update_oidc_config", audit.StatusSuccess, "")
	WriteData(w, r, s.oidcConfigResponse(cfg))
}

func (s *Server) handleAdminTestOIDC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Issuer string `json:"issuer"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	issuer := strings.TrimSpace(req.Issuer)
	if issuer == "" {
		cfg, err := s.oidcSettings.Load()
		if err != nil {
			WriteError(w, r, CodeInternalError, "读取 SSO 配置失败", nil)
			return
		}
		issuer = cfg.Issuer
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	WriteData(w, r, sso.ProbeWithOptions(ctx, &sso.Provider{Type: sso.TypeOIDC, Issuer: issuer}, s.ssoClientOptions()))
}

// --- 用户自助与管理员多提供商绑定/解绑 ---

func (s *Server) handleListMySSOIdentities(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	identities, err := s.users.ListSSOIdentities(u.ID)
	if err != nil {
		WriteError(w, r, CodeInternalError, "查询 SSO 绑定失败", nil)
		return
	}
	hasPassword, err := s.users.HasPassword(u.ID)
	if err != nil {
		WriteError(w, r, CodeInternalError, "查询账号密码状态失败", nil)
		return
	}
	WriteData(w, r, map[string]any{
		"has_password": hasPassword,
		"providers":    s.publicSSOProviders(),
		"identities":   identities,
	})
}

// handleUnbindMySSOIdentity 解除当前用户的单个 SSO 提供商绑定。
// 若账号设置了本地密码，需校验密码；若无本地密码，只有在仍保留至少一个其他 SSO 身份时才允许解绑。
func (s *Server) handleUnbindMySSOIdentity(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("provider_id"))
	var req struct {
		Password string `json:"password"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	u := CurrentUser(r.Context())
	hash, err := s.users.PasswordHashByID(u.ID)
	if err != nil {
		s.writeUserError(w, r, err)
		return
	}
	if hash != "" {
		if !auth.VerifyPassword(hash, req.Password) {
			s.audit.Log(audit.Entry{
				ActorType: audit.ActorUser, ActorUserID: &u.ID,
				EntryType: audit.EntryWeb, Action: "oidc_unbind",
				IPAddress: s.proxy.ClientIP(r), UserAgent: r.UserAgent(),
				Status: audit.StatusFailed, ErrorCode: CodeUnauthorized,
			})
			WriteError(w, r, CodeForbidden, "密码错误", nil)
			return
		}
	} else {
		count, err := s.users.CountSSOIdentities(u.ID)
		if err != nil {
			WriteError(w, r, CodeInternalError, "查询 SSO 绑定数量失败", nil)
			return
		}
		if count <= 1 {
			WriteError(w, r, CodeValidationError, "当前账号未设置本地密码，不能解绑最后一个 SSO 身份；请先联系管理员设置密码或绑定其他 SSO", nil)
			return
		}
	}

	if err := s.users.UnbindSSOIdentity(u.ID, providerID); err != nil {
		if errors.Is(err, users.ErrSSOIdentityNotFound) {
			WriteError(w, r, CodeFileNotFound, err.Error(), nil)
			return
		}
		s.writeUserError(w, r, err)
		return
	}
	s.audit.Log(audit.Entry{
		ActorType: audit.ActorUser, ActorUserID: &u.ID,
		EntryType: audit.EntryWeb, Action: "oidc_unbind",
		IPAddress: s.proxy.ClientIP(r), UserAgent: r.UserAgent(), Status: audit.StatusSuccess,
	})
	WriteData(w, r, map[string]any{"ok": true})
}

func (s *Server) handleUnbindMyOIDC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	u := CurrentUser(r.Context())
	hash, err := s.users.PasswordHashByID(u.ID)
	if err != nil {
		s.writeUserError(w, r, err)
		return
	}
	if hash == "" {
		WriteError(w, r, CodeValidationError, "当前账号未设置本地密码，解除 SSO 绑定前请联系管理员设置密码", nil)
		return
	}
	if !auth.VerifyPassword(hash, req.Password) {
		s.audit.Log(audit.Entry{
			ActorType: audit.ActorUser, ActorUserID: &u.ID,
			EntryType: audit.EntryWeb, Action: "oidc_unbind",
			IPAddress: s.proxy.ClientIP(r), UserAgent: r.UserAgent(),
			Status: audit.StatusFailed, ErrorCode: CodeUnauthorized,
		})
		WriteError(w, r, CodeForbidden, "密码错误", nil)
		return
	}
	if err := s.users.UnbindOIDC(u.ID); err != nil {
		s.writeUserError(w, r, err)
		return
	}
	s.audit.Log(audit.Entry{
		ActorType: audit.ActorUser, ActorUserID: &u.ID,
		EntryType: audit.EntryWeb, Action: "oidc_unbind",
		IPAddress: s.proxy.ClientIP(r), UserAgent: r.UserAgent(), Status: audit.StatusSuccess,
	})
	WriteData(w, r, map[string]any{"ok": true})
}

func (s *Server) handleAdminUnbindOIDC(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		WriteError(w, r, CodeFileNotFound, "用户不存在", nil)
		return
	}
	if _, err := s.users.GetByID(id); err != nil {
		s.writeUserError(w, r, err)
		return
	}
	if err := s.users.UnbindOIDC(id); err != nil {
		s.writeUserError(w, r, err)
		return
	}
	s.adminAudit(r, "unbind_oidc", audit.StatusSuccess, "")
	WriteData(w, r, map[string]any{"ok": true})
}

func (s *Server) handleAdminUnbindSSOIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		WriteError(w, r, CodeFileNotFound, "用户不存在", nil)
		return
	}
	providerID := strings.TrimSpace(r.PathValue("provider_id"))
	if err := s.users.UnbindSSOIdentity(id, providerID); err != nil {
		if errors.Is(err, users.ErrSSOIdentityNotFound) {
			WriteError(w, r, CodeFileNotFound, err.Error(), nil)
			return
		}
		s.writeUserError(w, r, err)
		return
	}
	s.adminAudit(r, "unbind_oidc", audit.StatusSuccess, "")
	WriteData(w, r, map[string]any{"ok": true})
}

// --- 内部辅助 ---

func (s *Server) flowCookieKey() []byte {
	s.ssoMu.Lock()
	defer s.ssoMu.Unlock()
	if len(s.ssoFlowKey) != 32 {
		s.ssoFlowKey = randomKey32()
	}
	return s.ssoFlowKey
}

// sealFlowCookie 使用服务端派生密钥对 flow 载荷执行 AES-256-GCM 认证加密（以 cookie 名作为 AAD），
// 同时保护 PKCE code_verifier 机密性与 state/nonce/mode/provider_id/expires_at 完整性。
func (s *Server) sealFlowCookie(cookieName string, flow oidcFlow) (string, error) {
	block, err := aes.NewCipher(s.flowCookieKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(flow)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nil, nonce, payload, []byte("omnistore-flow:"+cookieName))
	return base64.RawURLEncoding.EncodeToString(nonce) + "." + base64.RawURLEncoding.EncodeToString(ct), nil
}

func (s *Server) openFlowCookie(cookieName, raw string) (oidcFlow, bool) {
	noncePart, ctPart, ok := strings.Cut(raw, ".")
	if !ok || noncePart == "" || ctPart == "" {
		return oidcFlow{}, false
	}
	nonce, err := base64.RawURLEncoding.DecodeString(noncePart)
	if err != nil {
		return oidcFlow{}, false
	}
	ct, err := base64.RawURLEncoding.DecodeString(ctPart)
	if err != nil {
		return oidcFlow{}, false
	}
	block, err := aes.NewCipher(s.flowCookieKey())
	if err != nil {
		return oidcFlow{}, false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(nonce) != gcm.NonceSize() {
		return oidcFlow{}, false
	}
	plain, err := gcm.Open(nil, nonce, ct, []byte("omnistore-flow:"+cookieName))
	if err != nil {
		return oidcFlow{}, false
	}
	var flow oidcFlow
	if err := json.Unmarshal(plain, &flow); err != nil {
		return oidcFlow{}, false
	}
	if flow.State == "" || flow.Nonce == "" || flow.CodeVerifier == "" {
		return oidcFlow{}, false
	}
	if flow.Mode != "login" && flow.Mode != "bind" {
		return oidcFlow{}, false
	}
	if flow.ExpiresAt <= 0 || time.Now().UTC().Unix() > flow.ExpiresAt {
		return oidcFlow{}, false
	}
	return flow, true
}

func (s *Server) setSSOFlowCookie(w http.ResponseWriter, flow oidcFlow) {
	sealed, err := s.sealFlowCookie(ssoFlowCookie, flow)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     ssoFlowCookie,
		Value:    sealed,
		Path:     "/api/v1/auth/sso",
		MaxAge:   int(oidcFlowTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.Security.CookieSecure,
	})
}

func (s *Server) ssoFlowFrom(r *http.Request) (oidcFlow, bool) {
	cookie, err := r.Cookie(ssoFlowCookie)
	if err != nil {
		return oidcFlow{}, false
	}
	flow, ok := s.openFlowCookie(ssoFlowCookie, cookie.Value)
	if !ok || flow.ProviderID == "" {
		return oidcFlow{}, false
	}
	return flow, true
}

func (s *Server) clearSSOFlowCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: ssoFlowCookie, Value: "", Path: "/api/v1/auth/sso",
		MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.cfg.Security.CookieSecure,
	})
}

func (s *Server) setOIDCFlowCookie(w http.ResponseWriter, flow oidcFlow) {
	sealed, err := s.sealFlowCookie(oidcFlowCookie, flow)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oidcFlowCookie,
		Value:    sealed,
		Path:     "/api/v1/auth/oidc",
		MaxAge:   int(oidcFlowTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.Security.CookieSecure,
	})
}

func (s *Server) oidcFlowFrom(r *http.Request) (oidcFlow, bool) {
	cookie, err := r.Cookie(oidcFlowCookie)
	if err != nil {
		return oidcFlow{}, false
	}
	return s.openFlowCookie(oidcFlowCookie, cookie.Value)
}

func (s *Server) clearOIDCFlowCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: oidcFlowCookie, Value: "", Path: "/api/v1/auth/oidc",
		MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.cfg.Security.CookieSecure,
	})
}

func (s *Server) oidcAuditFailure(userID *int64, action, ip, ua, errorCode string) {
	s.audit.Log(audit.Entry{
		ActorType: audit.ActorAnonymous, ActorUserID: userID,
		EntryType: audit.EntryWeb, Action: action,
		IPAddress: ip, UserAgent: ua,
		Status: audit.StatusFailed, ErrorCode: errorCode,
	})
}

// oidcRedirectError 统一失败出口：302 回登录页并携带 sso_error 码。
func (s *Server) oidcRedirectError(w http.ResponseWriter, r *http.Request, code string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/login?sso_error="+url.QueryEscape(code), http.StatusFound)
}

// ssoRedirectError 在新多提供商绑定流程且用户已登录时回跳个人资料页，其余场景回登录页。
func (s *Server) ssoRedirectError(w http.ResponseWriter, r *http.Request, mode string, legacyRedirect bool, code string) {
	w.Header().Set("Cache-Control", "no-store")
	if !legacyRedirect && mode == "bind" {
		if cookie, err := r.Cookie(auth.SessionCookieName); err == nil {
			if _, _, vErr := s.sessions.Validate(cookie.Value); vErr == nil {
				http.Redirect(w, r, "/app/settings?section=profile&sso_error="+url.QueryEscape(code), http.StatusFound)
				return
			}
		}
	}
	http.Redirect(w, r, "/login?sso_error="+url.QueryEscape(code), http.StatusFound)
}
