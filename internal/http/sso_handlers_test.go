package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/omni-store/omnistore/internal/models"
	"github.com/omni-store/omnistore/internal/sso"
)

type fakeOAuth2Provider struct {
	srv      *httptest.Server
	mu       sync.Mutex
	userInfo map[string]any
}

func newFakeOAuth2Provider(t *testing.T) *fakeOAuth2Provider {
	t.Helper()
	f := &fakeOAuth2Provider{
		userInfo: map[string]any{
			"id":         10001,
			"login":      "octocat",
			"name":       "Octo Cat",
			"email":      "octo@github.test",
			"avatar_url": "https://avatars.example.test/u/10001.png",
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "oauth2-code" || r.Form.Get("code_verifier") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "oauth2-access-token",
			"token_type":   "Bearer",
		})
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer oauth2-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		payload := f.userInfo
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuth2Provider) setUserInfo(info map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userInfo = info
}

func startSSOFlow(t *testing.T, handler http.Handler, providerID, mode string, session *http.Cookie) (*url.URL, *http.Cookie) {
	t.Helper()
	target := "/api/v1/auth/sso/" + providerID + "/login"
	if mode != "" {
		target += "?mode=" + url.QueryEscape(mode)
	}
	rec := serveTestRequestWithCookies(t, handler, http.MethodGet, target, "", session)
	if rec.Code != http.StatusFound {
		t.Fatalf("sso login %s status=%d body=%s", providerID, rec.Code, rec.Body.String())
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	var flowCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == ssoFlowCookie {
			flowCookie = c
		}
	}
	if flowCookie == nil {
		t.Fatalf("missing sso flow cookie")
	}
	return location, flowCookie
}

func TestSSOMultiProviderCRUDAndTestEndpoint(t *testing.T) {
	idp := newFakeIDP(t)
	gh := newFakeOAuth2Provider(t)
	server, _ := newAuthIntegrationServerWithConfig(t, allowLocalSSO)

	setup := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/setup/admin",
		`{"username":"admin","display_name":"Admin","password":"admin-password","bootstrap_token":"integration-bootstrap-token"}`, nil, "")
	if setup.Code != http.StatusOK {
		t.Fatalf("setup status=%d", setup.Code)
	}
	login := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/auth/login",
		`{"username":"admin","password":"admin-password"}`, nil, "")
	adminCookie, adminCSRF := parseLoginResponse(t, login)

	// 创建 OIDC（Casdoor）与 OAuth2（GitHub）两个提供商。
	createCasdoor := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/admin/sso/providers", `{
		"id": "casdoor",
		"name": "Casdoor",
		"type": "oidc",
		"template": "casdoor",
		"enabled": true,
		"issuer": "`+idp.issuer+`",
		"client_id": "`+fakeOIDCClientID+`",
		"client_secret": "casdoor-secret",
		"scopes": ["openid", "profile", "email"],
		"auto_create_users": true
	}`, adminCookie, adminCSRF)
	if createCasdoor.Code != http.StatusOK || strings.Contains(createCasdoor.Body.String(), "casdoor-secret") {
		t.Fatalf("create casdoor status=%d body=%s", createCasdoor.Code, createCasdoor.Body.String())
	}
	if !strings.Contains(createCasdoor.Body.String(), `"redirect_uri":"http://example.test/api/v1/auth/sso/casdoor/callback"`) {
		t.Fatalf("missing provider callback url: %s", createCasdoor.Body.String())
	}

	createGitHub := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/admin/sso/providers", `{
		"id": "github",
		"name": "GitHub",
		"type": "oauth2",
		"template": "github",
		"enabled": true,
		"client_id": "gh-client",
		"client_secret": "gh-secret",
		"auth_url": "`+gh.srv.URL+`/authorize",
		"token_url": "`+gh.srv.URL+`/token",
		"user_info_url": "`+gh.srv.URL+`/user",
		"scopes": ["read:user", "user:email"],
		"identifier_field": "login",
		"display_name_field": "name",
		"email_field": "email",
		"avatar_field": "avatar_url",
		"auto_create_users": true
	}`, adminCookie, adminCSRF)
	if createGitHub.Code != http.StatusOK {
		t.Fatalf("create github status=%d body=%s", createGitHub.Code, createGitHub.Body.String())
	}

	// auth/status 应暴露两个已启用提供商。
	status := serveTestRequest(t, server.Handler, http.MethodGet, "/api/v1/auth/status", "", nil, "")
	var statusEnv struct {
		Data struct {
			OIDCEnabled  bool                 `json:"oidc_enabled"`
			SSOProviders []sso.PublicProvider `json:"sso_providers"`
		} `json:"data"`
	}
	decodeTestJSON(t, status, &statusEnv)
	if !statusEnv.Data.OIDCEnabled || len(statusEnv.Data.SSOProviders) != 2 {
		t.Fatalf("unexpected auth status: %+v", statusEnv.Data)
	}

	// 更新 GitHub 留空 secret 保留原密钥。
	updateGH := serveTestRequest(t, server.Handler, http.MethodPut, "/api/v1/admin/sso/providers/github", `{
		"name": "GitHub Corp",
		"type": "oauth2",
		"template": "github",
		"enabled": true,
		"client_id": "gh-client",
		"auth_url": "`+gh.srv.URL+`/authorize",
		"token_url": "`+gh.srv.URL+`/token",
		"user_info_url": "`+gh.srv.URL+`/user",
		"identifier_field": "login",
		"auto_create_users": true
	}`, adminCookie, adminCSRF)
	if updateGH.Code != http.StatusOK || !strings.Contains(updateGH.Body.String(), `"has_secret":true`) {
		t.Fatalf("update github status=%d body=%s", updateGH.Code, updateGH.Body.String())
	}

	// 测试连接端点同时支持 OIDC 和 OAuth2。
	probeOIDC := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/admin/sso/providers/test",
		`{"type":"oidc","issuer":"`+idp.issuer+`"}`, adminCookie, adminCSRF)
	if probeOIDC.Code != http.StatusOK || !strings.Contains(probeOIDC.Body.String(), `"ok":true`) {
		t.Fatalf("probe oidc failed: %d %s", probeOIDC.Code, probeOIDC.Body.String())
	}
	probeOAuth2 := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/admin/sso/providers/test",
		`{"type":"oauth2","auth_url":"`+gh.srv.URL+`/authorize","token_url":"`+gh.srv.URL+`/token","user_info_url":"`+gh.srv.URL+`/user"}`,
		adminCookie, adminCSRF)
	if probeOAuth2.Code != http.StatusOK || !strings.Contains(probeOAuth2.Body.String(), `"ok":true`) {
		t.Fatalf("probe oauth2 failed: %d %s", probeOAuth2.Code, probeOAuth2.Body.String())
	}

	// 删除一个提供商后列表中剩余 1 个。
	del := serveTestRequest(t, server.Handler, http.MethodDelete, "/api/v1/admin/sso/providers/casdoor", "", adminCookie, adminCSRF)
	if del.Code != http.StatusOK {
		t.Fatalf("delete casdoor status=%d body=%s", del.Code, del.Body.String())
	}
	list := serveTestRequest(t, server.Handler, http.MethodGet, "/api/v1/admin/sso/providers", "", adminCookie, adminCSRF)
	if !strings.Contains(list.Body.String(), `"total":1`) {
		t.Fatalf("expected 1 provider after delete, got %s", list.Body.String())
	}
}

func TestSSOOAuth2LoginMultiBindFilterAndLockoutProtection(t *testing.T) {
	idp := newFakeIDP(t)
	gh := newFakeOAuth2Provider(t)
	server, s := newAuthIntegrationServerWithConfig(t, allowLocalSSO)

	setup := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/setup/admin",
		`{"username":"admin","display_name":"Admin","password":"admin-password","bootstrap_token":"integration-bootstrap-token"}`, nil, "")
	if setup.Code != http.StatusOK {
		t.Fatalf("setup status=%d", setup.Code)
	}
	adminLogin := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/auth/login",
		`{"username":"admin","password":"admin-password"}`, nil, "")
	adminCookie, adminCSRF := parseLoginResponse(t, adminLogin)

	// 创建 GitHub（含标识符白名单正则）与 Casdoor 两个提供商。
	if _, err := s.ssoStore.Create(&sso.Provider{
		ID:               "github",
		Name:             "GitHub",
		Type:             sso.TypeOAuth2,
		Template:         "github",
		Enabled:          true,
		ClientID:         "gh-cid",
		ClientSecret:     "gh-sec",
		AuthURL:          gh.srv.URL + "/authorize",
		TokenURL:         gh.srv.URL + "/token",
		UserInfoURL:      gh.srv.URL + "/user",
		Scopes:           []string{"read:user", "user:email"},
		IdentifierField:  "login",
		DisplayNameField: "name",
		EmailField:       "email",
		AvatarField:      "avatar_url",
		IdentifierFilter: `^octo.*$`,
		AutoCreateUsers:  true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ssoStore.Create(&sso.Provider{
		ID:               "casdoor",
		Name:             "Casdoor",
		Type:             sso.TypeOIDC,
		Template:         "casdoor",
		Enabled:          true,
		Issuer:           idp.issuer,
		ClientID:         fakeOIDCClientID,
		ClientSecret:     "cd-sec",
		Scopes:           []string{"openid", "profile", "email"},
		IdentifierField:  "preferred_username",
		DisplayNameField: "name",
		EmailField:       "email",
		AvatarField:      "picture",
		AutoCreateUsers:  false,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 不满足 identifier_filter 的 GitHub 账号应被拒绝。
	gh.setUserInfo(map[string]any{"id": 20002, "login": "outsider", "name": "Outsider"})
	locDeny, flowDeny := startSSOFlow(t, server.Handler, "github", "", nil)
	recDeny := serveTestRequestWithCookies(t, server.Handler, http.MethodGet,
		"/api/v1/auth/sso/github/callback?code=oauth2-code&state="+url.QueryEscape(locDeny.Query().Get("state")),
		"", flowDeny)
	assertOIDCRedirectError(t, recDeny, ssoErrIdentifierDenied)

	// 2. 跨提供商伪造回调（使用 github 的 flow cookie 调 casdoor 回调）应被拒绝。
	locCross, flowCross := startSSOFlow(t, server.Handler, "github", "", nil)
	recCross := serveTestRequestWithCookies(t, server.Handler, http.MethodGet,
		"/api/v1/auth/sso/casdoor/callback?code=test-code&state="+url.QueryEscape(locCross.Query().Get("state")),
		"", flowCross)
	assertOIDCRedirectError(t, recCross, oidcErrStateMismatch)

	// 3. 合法 GitHub OAuth2 用户完成 JIT 建号登录，验证 avatar_url 落库且外部 subject 不泄露。
	gh.setUserInfo(map[string]any{
		"id":         10001,
		"login":      "octocat",
		"name":       "Octo Cat",
		"email":      "octo@github.test",
		"avatar_url": "https://avatars.example.test/u/10001.png",
	})
	locGH, flowGH := startSSOFlow(t, server.Handler, "github", "", nil)
	recGH := serveTestRequestWithCookies(t, server.Handler, http.MethodGet,
		"/api/v1/auth/sso/github/callback?code=oauth2-code&state="+url.QueryEscape(locGH.Query().Get("state")),
		"", flowGH)
	userCookie := assertOIDCLoginSuccess(t, recGH)

	me := serveTestRequest(t, server.Handler, http.MethodGet, "/api/v1/auth/me", "", userCookie, "")
	var meEnv struct {
		Data struct {
			User        models.User `json:"user"`
			CSRFToken   string      `json:"csrf_token"`
			HasPassword bool        `json:"has_password"`
		} `json:"data"`
	}
	decodeTestJSON(t, me, &meEnv)
	if meEnv.Data.User.Username != "octocat" ||
		meEnv.Data.User.AvatarURL != "https://avatars.example.test/u/10001.png" ||
		meEnv.Data.HasPassword ||
		len(meEnv.Data.User.SSOIdentities) != 1 ||
		meEnv.Data.User.SSOIdentities[0].ProviderID != "github" {
		t.Fatalf("unexpected oauth2 jit me: %+v", meEnv.Data)
	}
	userCSRF := meEnv.Data.CSRFToken

	// 4. 无密码用户仅有 1 个 SSO 绑定时禁止自助解绑（防止锁死）。
	lockout := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/me/sso-identities/github/unbind",
		`{}`, userCookie, userCSRF)
	assertErrorResponse(t, lockout, http.StatusBadRequest, CodeValidationError)

	// 5. 同一用户绑定第二个提供商 Casdoor。
	locBind, flowBind := startSSOFlow(t, server.Handler, "casdoor", "bind", userCookie)
	idp.setClaims(locBind.Query().Get("nonce"), "cd-sub-octo", "octocat", "Octo Cat", "octo@corp.test")
	recBind := serveTestRequestWithCookies(t, server.Handler, http.MethodGet,
		"/api/v1/auth/sso/casdoor/callback?code=test-code&state="+url.QueryEscape(locBind.Query().Get("state")),
		"", flowBind, userCookie)
	if recBind.Code != http.StatusFound || !strings.HasPrefix(recBind.Header().Get("Location"), "/app/settings?section=profile&sso_bound=1") {
		t.Fatalf("bind casdoor redirect=%d %q", recBind.Code, recBind.Header().Get("Location"))
	}

	myIDs := serveTestRequest(t, server.Handler, http.MethodGet, "/api/v1/me/sso-identities", "", userCookie, "")
	if myIDs.Code != http.StatusOK || !strings.Contains(myIDs.Body.String(), `"provider_id":"github"`) ||
		!strings.Contains(myIDs.Body.String(), `"provider_id":"casdoor"`) {
		t.Fatalf("expected 2 bound identities: %s", myIDs.Body.String())
	}

	// 6. 拥有 2 个 SSO 绑定后，无密码用户可解绑其中一个（仍保留另一个登录方式）。
	unbindGH := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/me/sso-identities/github/unbind",
		`{}`, userCookie, userCSRF)
	if unbindGH.Code != http.StatusOK {
		t.Fatalf("unbind github when 2 bound failed: %d %s", unbindGH.Code, unbindGH.Body.String())
	}
	// 此时仅剩 casdoor，再次自助解绑应被防锁死机制拒绝。
	unbindLast := serveTestRequest(t, server.Handler, http.MethodPost, "/api/v1/me/sso-identities/casdoor/unbind",
		`{}`, userCookie, userCSRF)
	assertErrorResponse(t, unbindLast, http.StatusBadRequest, CodeValidationError)

	// 7. 管理员可按提供商精细解绑该用户。
	adminUnbind := serveTestRequest(t, server.Handler, http.MethodDelete,
		"/api/v1/admin/users/"+itoaTest(meEnv.Data.User.ID)+"/sso-identities/casdoor",
		"", adminCookie, adminCSRF)
	if adminUnbind.Code != http.StatusOK {
		t.Fatalf("admin per-provider unbind status=%d body=%s", adminUnbind.Code, adminUnbind.Body.String())
	}
	reloaded, err := s.users.GetByID(meEnv.Data.User.ID)
	if err != nil || reloaded.SSOBound {
		t.Fatalf("expected user unbound after admin unbind: %+v %v", reloaded, err)
	}
}
