package sso

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/omni-store/omnistore/internal/db"
	"github.com/omni-store/omnistore/internal/security"
)

const legacyOIDCSettingKey = "oidc_config"

var (
	ErrNotFound      = errors.New("SSO 提供商不存在")
	ErrAlreadyExists = errors.New("提供商 ID 已存在")
)

// Store 管理 sso_providers 表的持久化以及 2.1.0 单 OIDC 配置的平滑自动迁移。
type Store struct {
	db        *sql.DB
	readDB    *sql.DB
	secretBox *security.SecretBox
}

// NewStore 创建 SSO 提供商存储（未配置加密器时保持兼容，生产环境请通过 NewStoreWithSecretBox 或 SetSecretBox 注入）。
func NewStore(writeDB *sql.DB) *Store {
	return &Store{db: writeDB}
}

// NewStoreWithSecretBox 创建启用 AES-256-GCM 静态加密（以 provider_id 为 AAD）的 SSO 存储。
func NewStoreWithSecretBox(writeDB *sql.DB, box *security.SecretBox) *Store {
	return &Store{db: writeDB, secretBox: box}
}

// SetSecretBox 注入主密钥加解密器，供 client_secret 静态加密与历史明文平滑升级使用。
func (s *Store) SetSecretBox(box *security.SecretBox) {
	s.secretBox = box
}

// HasSecretBox 返回是否已配置静态加密器。
func (s *Store) HasSecretBox() bool {
	return s.secretBox != nil
}

func (s *Store) sealSecret(providerID, plaintext string) (string, error) {
	if plaintext == "" || s.secretBox == nil {
		return plaintext, nil
	}
	if security.IsEncryptedSecret(plaintext) {
		return plaintext, nil
	}
	return s.secretBox.EncryptString(providerID, plaintext)
}

func (s *Store) openSecret(providerID, stored string) (string, error) {
	if stored == "" || s.secretBox == nil {
		return stored, nil
	}
	plain, _, err := s.secretBox.DecryptString(providerID, stored)
	return plain, err
}

// SetReadDB 注入只读连接池用于读路径。
func (s *Store) SetReadDB(readDB *sql.DB) {
	s.readDB = readDB
}

func (s *Store) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

type legacyOIDCConfig struct {
	Enabled          bool     `json:"enabled"`
	Issuer           string   `json:"issuer"`
	ClientID         string   `json:"client_id"`
	ClientSecret     string   `json:"client_secret,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	AutoLinkUsername bool     `json:"auto_link_username"`
	AutoCreateUsers  bool     `json:"auto_create_users"`
}

// MigrateLegacyIfNeeded 将 2.1.0 的 system_settings['oidc_config'] 与 users.(oidc_iss, oidc_sub)
// 幂等迁移至 sso_providers 与 user_sso_identities，确保已有实例无感升级。
func (s *Store) MigrateLegacyIfNeeded() error {
	now := time.Now().UTC()

	// 1. 迁移 system_settings['oidc_config'] -> sso_providers('default-oidc')
	var raw string
	err := s.db.QueryRow(`SELECT value FROM system_settings WHERE key = ?`, legacyOIDCSettingKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("读取历史 OIDC 配置失败: %w", err)
	}
	if err == nil {
		var count int
		if qErr := s.db.QueryRow(`SELECT COUNT(*) FROM sso_providers`).Scan(&count); qErr != nil {
			return fmt.Errorf("检查 SSO 提供商表失败: %w", qErr)
		}
		if count == 0 {
			var legacy legacyOIDCConfig
			if uErr := json.Unmarshal([]byte(raw), &legacy); uErr == nil {
				if legacy.Enabled || strings.TrimSpace(legacy.Issuer) != "" || strings.TrimSpace(legacy.ClientID) != "" {
					p := &Provider{
						ID:               LegacyDefaultProviderID,
						Name:             "SSO",
						Type:             TypeOIDC,
						Template:         "casdoor",
						Enabled:          legacy.Enabled,
						Issuer:           strings.TrimSpace(legacy.Issuer),
						ClientID:         strings.TrimSpace(legacy.ClientID),
						ClientSecret:     strings.TrimSpace(legacy.ClientSecret),
						Scopes:           legacy.Scopes,
						IdentifierField:  "preferred_username",
						DisplayNameField: "name",
						EmailField:       "email",
						AvatarField:      "picture",
						AutoLinkUsername: legacy.AutoLinkUsername,
						AutoCreateUsers:  legacy.AutoCreateUsers,
						SortOrder:        0,
						CreatedAt:        now,
						UpdatedAt:        now,
					}
					p.Normalize()
					if _, iErr := s.insertProvider(s.db, p); iErr != nil && !errors.Is(iErr, ErrAlreadyExists) {
						return fmt.Errorf("迁移历史 OIDC 提供商失败: %w", iErr)
					}
				}
			}
		}
		// 迁移完成后删除旧键，避免管理员删除 default-oidc 后重启被复活。
		if _, dErr := s.db.Exec(`DELETE FROM system_settings WHERE key = ?`, legacyOIDCSettingKey); dErr != nil {
			return fmt.Errorf("清理历史 OIDC 键失败: %w", dErr)
		}
	}

	// 2. 迁移存量 users.(oidc_iss, oidc_sub) -> user_sso_identities
	if err := s.migrateLegacyUserBindings(now); err != nil {
		return err
	}
	// 3. 将存量明文 sso_providers.client_secret 平滑升级为 AES-256-GCM 密文。
	return s.encryptPlaintextSecrets()
}

func (s *Store) encryptPlaintextSecrets() error {
	if s.secretBox == nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT id, client_secret FROM sso_providers WHERE client_secret != ''`)
	if err != nil {
		return fmt.Errorf("检查存量 SSO 密钥失败: %w", err)
	}
	type pendingSecret struct {
		id     string
		secret string
	}
	var toEncrypt []pendingSecret
	for rows.Next() {
		var item pendingSecret
		if err := rows.Scan(&item.id, &item.secret); err != nil {
			rows.Close()
			return err
		}
		if !security.IsEncryptedSecret(item.secret) {
			toEncrypt = append(toEncrypt, item)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range toEncrypt {
		sealed, err := s.sealSecret(item.id, item.secret)
		if err != nil {
			return fmt.Errorf("加密提供商 %s 存量密钥失败: %w", item.id, err)
		}
		if _, err := s.db.Exec(`UPDATE sso_providers SET client_secret = ? WHERE id = ?`, sealed, item.id); err != nil {
			return fmt.Errorf("写回提供商 %s 加密密钥失败: %w", item.id, err)
		}
	}
	return nil
}

func (s *Store) migrateLegacyUserBindings(now time.Time) error {
	rows, err := s.db.Query(`SELECT id, username, email, oidc_iss, oidc_sub FROM users WHERE oidc_sub != ''`)
	if err != nil {
		return fmt.Errorf("查询存量 OIDC 用户绑定失败: %w", err)
	}
	type legacyBinding struct {
		userID   int64
		username string
		email    string
		issuer   string
		subject  string
	}
	var bindings []legacyBinding
	for rows.Next() {
		var b legacyBinding
		if err := rows.Scan(&b.userID, &b.username, &b.email, &b.issuer, &b.subject); err != nil {
			rows.Close()
			return err
		}
		bindings = append(bindings, b)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(bindings) == 0 {
		return nil
	}

	providers, err := s.List()
	if err != nil {
		return err
	}
	if len(providers) == 0 {
		return nil
	}

	var defaultID string
	issuerToProvider := make(map[string]string, len(providers))
	for _, p := range providers {
		if p.ID == LegacyDefaultProviderID {
			defaultID = p.ID
		}
		if p.Type == TypeOIDC && p.Issuer != "" {
			norm := strings.TrimRight(strings.TrimSpace(p.Issuer), "/")
			if _, exists := issuerToProvider[norm]; !exists {
				issuerToProvider[norm] = p.ID
			}
		}
	}

	for _, b := range bindings {
		pid := issuerToProvider[strings.TrimRight(strings.TrimSpace(b.issuer), "/")]
		if pid == "" {
			pid = defaultID
		}
		if pid == "" {
			continue
		}
		_, err := s.db.Exec(`INSERT OR IGNORE INTO user_sso_identities
  (user_id, provider_id, issuer, subject, external_identifier, external_email, avatar_url, created_at, updated_at)
  VALUES (?, ?, ?, ?, ?, ?, '', ?, ?)`,
			b.userID, pid, b.issuer, b.subject, b.username, b.email, now, now)
		if err != nil {
			return fmt.Errorf("迁移用户 %d 的 OIDC 绑定失败: %w", b.userID, err)
		}
	}
	return nil
}

const providerColumns = `id, name, type, template, enabled, issuer, client_id, client_secret,
  auth_url, token_url, user_info_url, scopes, identifier_field, display_name_field,
  email_field, avatar_field, identifier_filter, auto_link_username, auto_create_users,
  sort_order, created_at, updated_at`

func (s *Store) scanProvider(row interface{ Scan(...any) error }) (*Provider, error) {
	var p Provider
	var scopesRaw string
	err := row.Scan(
		&p.ID, &p.Name, &p.Type, &p.Template, &p.Enabled, &p.Issuer, &p.ClientID, &p.ClientSecret,
		&p.AuthURL, &p.TokenURL, &p.UserInfoURL, &scopesRaw, &p.IdentifierField, &p.DisplayNameField,
		&p.EmailField, &p.AvatarField, &p.IdentifierFilter, &p.AutoLinkUsername, &p.AutoCreateUsers,
		&p.SortOrder, &p.CreatedAt, &p.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plainSecret, err := s.openSecret(p.ID, p.ClientSecret)
	if err != nil {
		return nil, err
	}
	p.ClientSecret = plainSecret
	p.Scopes = decodeScopes(scopesRaw)
	return &p, nil
}

func encodeScopes(scopes []string) string {
	clean := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if s = strings.TrimSpace(s); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return strings.Join(clean, " ")
	}
	return string(raw)
}

func decodeScopes(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err == nil {
			return list
		}
	}
	return strings.Fields(raw)
}

func (s *Store) insertProvider(execer interface {
	Exec(string, ...any) (sql.Result, error)
}, p *Provider) (*Provider, error) {
	sealedSecret, err := s.sealSecret(p.ID, p.ClientSecret)
	if err != nil {
		return nil, fmt.Errorf("加密 SSO client_secret 失败: %w", err)
	}
	_, err = execer.Exec(`INSERT INTO sso_providers
  (`+providerColumns+`)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Type, p.Template, p.Enabled, p.Issuer, p.ClientID, sealedSecret,
		p.AuthURL, p.TokenURL, p.UserInfoURL, encodeScopes(p.Scopes), p.IdentifierField, p.DisplayNameField,
		p.EmailField, p.AvatarField, p.IdentifierFilter, p.AutoLinkUsername, p.AutoCreateUsers,
		p.SortOrder, p.CreatedAt, p.UpdatedAt,
	)
	if err != nil {
		if db.IsUniqueConstraint(err, "sso_providers.id") {
			return nil, ErrAlreadyExists
		}
		return nil, err
	}
	return p, nil
}

// List 返回全部 SSO 提供商，按 sort_order 与创建时间排序。
func (s *Store) List() ([]*Provider, error) {
	rows, err := s.reader().Query(`SELECT ` + providerColumns + ` FROM sso_providers ORDER BY sort_order ASC, created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*Provider, 0)
	for rows.Next() {
		p, err := s.scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListEnabled 返回所有已启用的提供商。
func (s *Store) ListEnabled() ([]*Provider, error) {
	rows, err := s.reader().Query(`SELECT ` + providerColumns + ` FROM sso_providers WHERE enabled = 1 ORDER BY sort_order ASC, created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*Provider, 0)
	for rows.Next() {
		p, err := s.scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPublicEnabled 返回已启用提供商的公开展示摘要。
func (s *Store) ListPublicEnabled() ([]PublicProvider, error) {
	rows, err := s.reader().Query(`SELECT id, name, type, template FROM sso_providers WHERE enabled = 1 ORDER BY sort_order ASC, created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PublicProvider, 0)
	for rows.Next() {
		var item PublicProvider
		if err := rows.Scan(&item.ID, &item.Name, &item.Type, &item.Template); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// HasAnyEnabled 返回是否存在任意已启用的 SSO 提供商。
func (s *Store) HasAnyEnabled() (bool, error) {
	var exists int
	err := s.reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM sso_providers WHERE enabled = 1)`).Scan(&exists)
	return exists == 1, err
}

// Get 按 ID 读取单个提供商。
func (s *Store) Get(id string) (*Provider, error) {
	return s.scanProvider(s.reader().QueryRow(`SELECT `+providerColumns+` FROM sso_providers WHERE id = ?`, strings.TrimSpace(id)))
}

// GetLegacyDefault 读取供 2.1.0 兼容路由使用的默认 OIDC 提供商：
// 优先返回 default-oidc；否则返回第一个已启用的 OIDC 提供商。
func (s *Store) GetLegacyDefault() (*Provider, error) {
	if p, err := s.Get(LegacyDefaultProviderID); err == nil {
		return p, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	return s.scanProvider(s.reader().QueryRow(`SELECT ` + providerColumns + ` FROM sso_providers
	  WHERE type = 'oidc' AND enabled = 1 ORDER BY sort_order ASC, created_at ASC, id ASC LIMIT 1`))
}

// Create 新增 SSO 提供商。
func (s *Store) Create(p *Provider) (*Provider, error) {
	if p == nil {
		return nil, fmt.Errorf("提供商配置不能为空")
	}
	copyP := *p
	if err := copyP.Validate(false); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	copyP.CreatedAt = now
	copyP.UpdatedAt = now
	if _, err := s.insertProvider(s.db, &copyP); err != nil {
		return nil, err
	}
	return s.Get(copyP.ID)
}

// Update 更新指定提供商；若 incoming ClientSecret 为空则保留已有密钥。
func (s *Store) Update(id string, p *Provider) (*Provider, error) {
	if p == nil {
		return nil, fmt.Errorf("提供商配置不能为空")
	}
	existing, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	copyP := *p
	copyP.ID = existing.ID
	if strings.TrimSpace(copyP.ClientSecret) == "" {
		copyP.ClientSecret = existing.ClientSecret
	}
	if err := copyP.Validate(existing.ClientSecret != ""); err != nil {
		return nil, err
	}
	copyP.UpdatedAt = time.Now().UTC()
	sealedSecret, err := s.sealSecret(existing.ID, copyP.ClientSecret)
	if err != nil {
		return nil, fmt.Errorf("加密 SSO client_secret 失败: %w", err)
	}
	res, err := s.db.Exec(`UPDATE sso_providers SET
  name = ?, type = ?, template = ?, enabled = ?, issuer = ?, client_id = ?, client_secret = ?,
  auth_url = ?, token_url = ?, user_info_url = ?, scopes = ?, identifier_field = ?,
  display_name_field = ?, email_field = ?, avatar_field = ?, identifier_filter = ?,
  auto_link_username = ?, auto_create_users = ?, sort_order = ?, updated_at = ?
  WHERE id = ?`,
		copyP.Name, copyP.Type, copyP.Template, copyP.Enabled, copyP.Issuer, copyP.ClientID, sealedSecret,
		copyP.AuthURL, copyP.TokenURL, copyP.UserInfoURL, encodeScopes(copyP.Scopes), copyP.IdentifierField,
		copyP.DisplayNameField, copyP.EmailField, copyP.AvatarField, copyP.IdentifierFilter,
		copyP.AutoLinkUsername, copyP.AutoCreateUsers, copyP.SortOrder, copyP.UpdatedAt, existing.ID,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.Get(existing.ID)
}

// UpsertLegacyDefault 供 2.1.0 兼容接口保存默认 OIDC 配置。
func (s *Store) UpsertLegacyDefault(p *Provider) (*Provider, error) {
	if p == nil {
		return nil, fmt.Errorf("提供商配置不能为空")
	}
	existing, err := s.Get(LegacyDefaultProviderID)
	if errors.Is(err, ErrNotFound) {
		copyP := *p
		copyP.ID = LegacyDefaultProviderID
		if strings.TrimSpace(copyP.Name) == "" {
			copyP.Name = "SSO"
		}
		copyP.Type = TypeOIDC
		if strings.TrimSpace(copyP.Template) == "" {
			copyP.Template = "casdoor"
		}
		if copyP.IdentifierField == "" {
			copyP.IdentifierField = "preferred_username"
		}
		if copyP.DisplayNameField == "" {
			copyP.DisplayNameField = "name"
		}
		if copyP.EmailField == "" {
			copyP.EmailField = "email"
		}
		if copyP.AvatarField == "" {
			copyP.AvatarField = "picture"
		}
		copyP.Normalize()
		now := time.Now().UTC()
		copyP.CreatedAt = now
		copyP.UpdatedAt = now
		if _, err := s.insertProvider(s.db, &copyP); err != nil {
			return nil, err
		}
		return s.Get(LegacyDefaultProviderID)
	}
	if err != nil {
		return nil, err
	}
	copyP := *existing
	copyP.Enabled = p.Enabled
	copyP.Issuer = strings.TrimSpace(p.Issuer)
	copyP.ClientID = strings.TrimSpace(p.ClientID)
	if strings.TrimSpace(p.ClientSecret) != "" {
		copyP.ClientSecret = strings.TrimSpace(p.ClientSecret)
	}
	copyP.Scopes = p.Scopes
	copyP.AutoLinkUsername = p.AutoLinkUsername
	copyP.AutoCreateUsers = p.AutoCreateUsers
	copyP.Normalize()
	copyP.UpdatedAt = time.Now().UTC()
	sealedSecret, err := s.sealSecret(LegacyDefaultProviderID, copyP.ClientSecret)
	if err != nil {
		return nil, fmt.Errorf("加密 SSO client_secret 失败: %w", err)
	}
	_, err = s.db.Exec(`UPDATE sso_providers SET
  enabled = ?, issuer = ?, client_id = ?, client_secret = ?, scopes = ?,
  auto_link_username = ?, auto_create_users = ?, updated_at = ?
  WHERE id = ?`,
		copyP.Enabled, copyP.Issuer, copyP.ClientID, sealedSecret, encodeScopes(copyP.Scopes),
		copyP.AutoLinkUsername, copyP.AutoCreateUsers, copyP.UpdatedAt, LegacyDefaultProviderID,
	)
	if err != nil {
		return nil, err
	}
	return s.Get(LegacyDefaultProviderID)
}

// Delete 删除 SSO 提供商，并级联清理其绑定记录（外键 ON DELETE CASCADE）以及历史列。
func (s *Store) Delete(id string) error {
	id = strings.TrimSpace(id)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if id == LegacyDefaultProviderID {
		if _, err := tx.Exec(`UPDATE users SET oidc_iss = '', oidc_sub = '' WHERE oidc_sub != ''`); err != nil {
			return err
		}
		_, _ = tx.Exec(`DELETE FROM system_settings WHERE key = ?`, legacyOIDCSettingKey)
	}
	if _, err := tx.Exec(`DELETE FROM user_sso_identities WHERE provider_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM sso_providers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// BoundCounts 统计每个提供商当前绑定的用户数。
func (s *Store) BoundCounts() (map[string]int, error) {
	rows, err := s.reader().Query(`SELECT provider_id, COUNT(*) FROM user_sso_identities GROUP BY provider_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var pid string
		var cnt int
		if err := rows.Scan(&pid, &cnt); err != nil {
			return nil, err
		}
		out[pid] = cnt
	}
	return out, rows.Err()
}
