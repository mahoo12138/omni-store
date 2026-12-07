package sso

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omni-store/omnistore/internal/db"
	"github.com/omni-store/omnistore/internal/security"
	"golang.org/x/oauth2"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "omnistore.db")
	conn, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewStore(conn), dbPath
}

func TestProviderValidationAndFilter(t *testing.T) {
	p := &Provider{
		ID:               "github",
		Name:             "GitHub",
		Type:             TypeOAuth2,
		Template:         "github",
		Enabled:          true,
		ClientID:         "cid",
		ClientSecret:     "sec",
		AuthURL:          "https://github.com/login/oauth/authorize",
		TokenURL:         "https://github.com/login/oauth/access_token",
		UserInfoURL:      "https://api.github.com/user",
		Scopes:           []string{"read:user", "user:email"},
		IdentifierField:  "login",
		IdentifierFilter: `^(alice|bob)$`,
	}
	if err := p.Validate(false); err != nil {
		t.Fatalf("valid oauth2 provider rejected: %v", err)
	}
	if ok, err := p.CheckIdentifierFilter("alice"); err != nil || !ok {
		t.Fatalf("expected alice allowed, got ok=%v err=%v", ok, err)
	}
	if ok, err := p.CheckIdentifierFilter("charlie"); err != nil || ok {
		t.Fatalf("expected charlie denied, got ok=%v err=%v", ok, err)
	}
	if ok, err := p.CheckIdentifierFilter(""); err != nil || ok {
		t.Fatalf("expected empty identifier denied when filter active, got ok=%v err=%v", ok, err)
	}

	// Bad slug & bad regex & bad avatar URL.
	badID := *p
	badID.ID = "Bad_Slug!"
	if err := badID.Validate(false); err == nil {
		t.Fatal("expected invalid ID error")
	}
	badRegex := *p
	badRegex.IdentifierFilter = "[invalid"
	if err := badRegex.Validate(false); err == nil {
		t.Fatal("expected invalid regex error")
	}
	if got := SanitizeAvatarURL("javascript:alert(1)"); got != "" {
		t.Fatalf("expected javascript avatar rejected, got %q", got)
	}
	if got := SanitizeAvatarURL("https://avatars.githubusercontent.com/u/1?v=4"); got == "" {
		t.Fatal("expected valid https avatar accepted")
	}
}

func TestExtractClaimStringFlatNestedAndNumeric(t *testing.T) {
	raw := map[string]any{
		"id":    json.Number("123456"),
		"login": "octocat",
		"profile": map[string]any{
			"avatar": "https://cdn.example.com/a.png",
		},
		"https://custom.ns/role": "member",
	}
	if got := extractClaimString(raw, "id"); got != "123456" {
		t.Fatalf("numeric id=%q want 123456", got)
	}
	if got := extractClaimString(raw, "profile.avatar"); got != "https://cdn.example.com/a.png" {
		t.Fatalf("nested avatar=%q", got)
	}
	if got := extractClaimString(raw, "https://custom.ns/role"); got != "member" {
		t.Fatalf("namespaced key=%q want member", got)
	}
}

func TestOAuth2ClientExchangeAndProbe(t *testing.T) {
	var seenUserAgent string
	var seenVerifier string
	var userPayload map[string]any = map[string]any{
		"id":         987654,
		"login":      "octocat",
		"name":       "The Octocat",
		"email":      "octo@github.com",
		"avatar_url": "https://avatars.githubusercontent.com/u/987654",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			w.WriteHeader(http.StatusOK)
		case "/token":
			_ = r.ParseForm()
			seenVerifier = r.Form.Get("code_verifier")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "gho_test_token",
				"token_type":   "Bearer",
			})
		case "/user":
			seenUserAgent = r.Header.Get("User-Agent")
			if r.Header.Get("Authorization") != "Bearer gho_test_token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(userPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := &Provider{
		ID:               "github",
		Name:             "GitHub",
		Type:             TypeOAuth2,
		Template:         "github",
		Enabled:          true,
		ClientID:         "gh-cid",
		ClientSecret:     "gh-sec",
		AuthURL:          srv.URL + "/authorize",
		TokenURL:         srv.URL + "/token",
		UserInfoURL:      srv.URL + "/user",
		Scopes:           []string{"read:user", "user:email"},
		IdentifierField:  "login",
		DisplayNameField: "name",
		EmailField:       "email",
		AvatarField:      "avatar_url",
	}

	// 默认安全策略必须拒绝环回地址（防 SSRF），且不向调用方回显底层拨号错误。
	blockedProbe := Probe(context.Background(), p)
	if blockedProbe.OK {
		t.Fatalf("expected default probe to block loopback SSRF, got %+v", blockedProbe)
	}
	defaultClient, err := NewClient(context.Background(), p)
	if err != nil {
		t.Fatalf("construct oauth2 client: %v", err)
	}
	if _, err := defaultClient.Exchange(context.Background(), "code-1", "http://example.test/api/v1/auth/sso/github/callback", "", "verifier-1"); err == nil {
		t.Fatal("expected default oauth2 Exchange to block loopback SSRF")
	}
	// 云元数据地址即使开启 AllowPrivateNetworks 也必须被拒绝。
	metadataProbe := ProbeWithOptions(context.Background(), &Provider{
		Type:   TypeOIDC,
		Issuer: "http://169.254.169.254/latest/meta-data",
	}, ClientOptions{AllowPrivateNetworks: true})
	if metadataProbe.OK {
		t.Fatalf("expected cloud metadata SSRF to stay blocked even with AllowPrivateNetworks, got %+v", metadataProbe)
	}
	// OIDC 发现不允许跟随 HTTP 重定向。
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/authorize", http.StatusFound)
	}))
	defer redirectSrv.Close()
	redirectProbe := ProbeWithOptions(context.Background(), &Provider{
		Type:   TypeOIDC,
		Issuer: redirectSrv.URL,
	}, ClientOptions{AllowPrivateNetworks: true})
	if redirectProbe.OK {
		t.Fatalf("expected OIDC discovery redirect to be rejected, got %+v", redirectProbe)
	}

	privateOpts := ClientOptions{AllowPrivateNetworks: true}
	probe := ProbeWithOptions(context.Background(), p, privateOpts)
	if !probe.OK {
		t.Fatalf("expected oauth2 probe ok, got %+v", probe)
	}

	client, err := NewClientWithOptions(context.Background(), p, privateOpts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	verifier := oauth2.GenerateVerifier()
	authURLStr := client.AuthURL("http://example.test/api/v1/auth/sso/github/callback", "st-1", "", verifier)
	parsedAuthURL, err := url.Parse(authURLStr)
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	sum := sha256.Sum256([]byte(verifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if parsedAuthURL.Query().Get("code_challenge_method") != "S256" || parsedAuthURL.Query().Get("code_challenge") != wantChallenge {
		t.Fatalf("missing or wrong PKCE S256 params: %s", authURLStr)
	}

	claims, err := client.Exchange(context.Background(), "code-1", "http://example.test/api/v1/auth/sso/github/callback", "", verifier)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if seenVerifier != verifier {
		t.Fatalf("token endpoint code_verifier=%q want %q", seenVerifier, verifier)
	}
	if seenUserAgent != httpUserAgentName {
		t.Fatalf("User-Agent=%q want %q", seenUserAgent, httpUserAgentName)
	}
	if claims.Subject != "987654" || claims.Identifier != "octocat" || claims.DisplayName != "The Octocat" ||
		claims.Email != "octo@github.com" || claims.AvatarURL != "https://avatars.githubusercontent.com/u/987654" {
		t.Fatalf("unexpected oauth2 claims: %+v", claims)
	}

	// OAuth2 用户信息缺少稳定 sub / id 时，严禁回退使用可变用户名/邮箱作为 subject。
	userPayload = map[string]any{
		"login": "mutable-user",
		"email": "mutable@example.com",
	}
	if _, err := client.Exchange(context.Background(), "code-1", "http://example.test/api/v1/auth/sso/github/callback", "", verifier); err == nil {
		t.Fatal("expected oauth2 Exchange to reject missing sub/id instead of falling back to mutable identifier")
	}
}

func TestStoreCRUDAndLegacyMigration(t *testing.T) {
	store, _ := openTestStore(t)

	// 写入模拟 2.1.0 存量 system_settings['oidc_config'] 与已绑定用户。
	if _, err := store.db.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES (?, ?, datetime('now'))`,
		legacyOIDCSettingKey,
		`{"enabled":true,"issuer":"https://casdoor.local","client_id":"cid-1","client_secret":"sec-1","scopes":["openid","profile"],"auto_link_username":true,"auto_create_users":true}`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO users
  (id, user_public_id, username, display_name, password_hash, role, is_disabled, email, oidc_iss, oidc_sub, created_at, updated_at)
  VALUES (1, 'pub-1', 'alice', 'Alice', '', 'user', 0, 'alice@example.com', 'https://casdoor.local', 'sub-alice', datetime('now'), datetime('now'))`); err != nil {
		t.Fatal(err)
	}

	if err := store.MigrateLegacyIfNeeded(); err != nil {
		t.Fatalf("MigrateLegacyIfNeeded: %v", err)
	}

	migrated, err := store.Get(LegacyDefaultProviderID)
	if err != nil {
		t.Fatalf("migrated provider missing: %v", err)
	}
	if !migrated.Enabled || migrated.Issuer != "https://casdoor.local" || migrated.ClientSecret != "sec-1" || !migrated.AutoCreateUsers {
		t.Fatalf("unexpected migrated provider: %+v", migrated)
	}

	counts, err := store.BoundCounts()
	if err != nil || counts[LegacyDefaultProviderID] != 1 {
		t.Fatalf("expected 1 migrated user binding, got counts=%v err=%v", counts, err)
	}

	// 再新增一个 OAuth2 提供商并更新（留空密钥应保留原值）。
	created, err := store.Create(&Provider{
		ID:              "github",
		Name:            "GitHub",
		Type:            TypeOAuth2,
		Template:        "github",
		Enabled:         true,
		ClientID:        "gh-id",
		ClientSecret:    "gh-secret",
		AuthURL:         "https://github.com/login/oauth/authorize",
		TokenURL:        "https://github.com/login/oauth/access_token",
		UserInfoURL:     "https://api.github.com/user",
		IdentifierField: "login",
	})
	if err != nil {
		t.Fatalf("Create github: %v", err)
	}
	updated, err := store.Update(created.ID, &Provider{
		Name:            "GitHub Enterprise",
		Type:            TypeOAuth2,
		Template:        "github",
		Enabled:         true,
		ClientID:        "gh-id",
		ClientSecret:    "", // keep existing
		AuthURL:         "https://github.com/login/oauth/authorize",
		TokenURL:        "https://github.com/login/oauth/access_token",
		UserInfoURL:     "https://api.github.com/user",
		IdentifierField: "login",
	})
	if err != nil || updated.ClientSecret != "gh-secret" || updated.Name != "GitHub Enterprise" {
		t.Fatalf("Update failed: %+v err=%v", updated, err)
	}

	// 删除 default-oidc 后，重复运行 MigrateLegacyIfNeeded 不得复活。
	if err := store.Delete(LegacyDefaultProviderID); err != nil {
		t.Fatalf("Delete legacy: %v", err)
	}
	if err := store.MigrateLegacyIfNeeded(); err != nil {
		t.Fatalf("second MigrateLegacyIfNeeded: %v", err)
	}
	if _, err := store.Get(LegacyDefaultProviderID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted legacy provider resurrected: err=%v", err)
	}
}

func TestStoreEncryptsClientSecretAtRestAndMigratesLegacyPlaintext(t *testing.T) {
	store, _ := openTestStore(t)
	masterKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, 32))
	store.SetSecretBox(security.NewSecretBox(t.TempDir(), masterKey))

	created, err := store.Create(&Provider{
		ID:              "github",
		Name:            "GitHub",
		Type:            TypeOAuth2,
		Template:        "github",
		Enabled:         true,
		ClientID:        "gh-cid",
		ClientSecret:    "gh-super-secret",
		AuthURL:         "https://github.com/login/oauth/authorize",
		TokenURL:        "https://github.com/login/oauth/access_token",
		UserInfoURL:     "https://api.github.com/user",
		IdentifierField: "login",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ClientSecret != "gh-super-secret" {
		t.Fatalf("decrypted secret=%q want gh-super-secret", created.ClientSecret)
	}

	var rawStored string
	if err := store.db.QueryRow(`SELECT client_secret FROM sso_providers WHERE id = 'github'`).Scan(&rawStored); err != nil {
		t.Fatal(err)
	}
	if !security.IsEncryptedSecret(rawStored) || strings.Contains(rawStored, "gh-super-secret") {
		t.Fatalf("expected encrypted secret in SQLite, got %q", rawStored)
	}

	// 写入一条历史明文记录并触发 MigrateLegacyIfNeeded，验证自动加密升级。
	if _, err := store.db.Exec(`INSERT INTO sso_providers
	  (id, name, type, template, enabled, issuer, client_id, client_secret, created_at, updated_at)
	  VALUES ('legacy-row', 'Legacy', 'oidc', 'custom', 1, 'https://idp.example.com', 'cid', 'legacy-plain-secret', datetime('now'), datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if err := store.MigrateLegacyIfNeeded(); err != nil {
		t.Fatalf("MigrateLegacyIfNeeded: %v", err)
	}
	var upgraded string
	if err := store.db.QueryRow(`SELECT client_secret FROM sso_providers WHERE id = 'legacy-row'`).Scan(&upgraded); err != nil {
		t.Fatal(err)
	}
	if !security.IsEncryptedSecret(upgraded) || strings.Contains(upgraded, "legacy-plain-secret") {
		t.Fatalf("expected legacy plaintext secret to be encrypted, got %q", upgraded)
	}
	gotLegacy, err := store.Get("legacy-row")
	if err != nil || gotLegacy.ClientSecret != "legacy-plain-secret" {
		t.Fatalf("Get upgraded legacy=%+v err=%v", gotLegacy, err)
	}

	// AAD 绑定：把 github 的密文复制到另一个 provider_id 行上必须无法解密。
	if _, err := store.db.Exec(`UPDATE sso_providers SET client_secret = ? WHERE id = 'legacy-row'`, rawStored); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("legacy-row"); err == nil {
		t.Fatal("expected AAD mismatch when ciphertext moved across provider_id")
	}
}
