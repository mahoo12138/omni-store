// Package sso 实现多提供商单点登录（OIDC + OAuth2）的配置存储、协议交互与声明映射。
package sso

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	TypeOIDC   = "oidc"
	TypeOAuth2 = "oauth2"

	// LegacyDefaultProviderID 是 2.1.0 单 OIDC 配置自动迁移后使用的固定提供商 ID。
	LegacyDefaultProviderID = "default-oidc"
)

var (
	// DefaultOIDCScopes 是 OIDC 提供商的默认授权范围。
	DefaultOIDCScopes = []string{"openid", "profile", "email"}

	providerIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

	validTemplates = map[string]bool{
		"casdoor":   true,
		"github":    true,
		"google":    true,
		"gitlab":    true,
		"authentik": true,
		"keycloak":  true,
		"custom":    true,
	}
)

// Provider 对应 sso_providers 表中的单个身份提供方配置。
type Provider struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Type             string    `json:"type"`
	Template         string    `json:"template"`
	Enabled          bool      `json:"enabled"`
	Issuer           string    `json:"issuer"`
	ClientID         string    `json:"client_id"`
	ClientSecret     string    `json:"-"`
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
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// PublicProvider 是免鉴权登录页与绑定列表可公开展示的提供商摘要。
type PublicProvider struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Template string `json:"template"`
}

// Normalize 规范化各字符串字段的首尾空白与默认值。
func (p *Provider) Normalize() {
	p.ID = strings.ToLower(strings.TrimSpace(p.ID))
	p.Name = strings.TrimSpace(p.Name)
	p.Type = strings.ToLower(strings.TrimSpace(p.Type))
	p.Template = strings.ToLower(strings.TrimSpace(p.Template))
	if !validTemplates[p.Template] {
		p.Template = "custom"
	}
	p.Issuer = strings.TrimSpace(p.Issuer)
	p.ClientID = strings.TrimSpace(p.ClientID)
	p.ClientSecret = strings.TrimSpace(p.ClientSecret)
	p.AuthURL = strings.TrimSpace(p.AuthURL)
	p.TokenURL = strings.TrimSpace(p.TokenURL)
	p.UserInfoURL = strings.TrimSpace(p.UserInfoURL)
	p.IdentifierField = strings.TrimSpace(p.IdentifierField)
	p.DisplayNameField = strings.TrimSpace(p.DisplayNameField)
	p.EmailField = strings.TrimSpace(p.EmailField)
	p.AvatarField = strings.TrimSpace(p.AvatarField)
	p.IdentifierFilter = strings.TrimSpace(p.IdentifierFilter)

	cleanScopes := make([]string, 0, len(p.Scopes))
	seen := make(map[string]bool, len(p.Scopes))
	for _, s := range p.Scopes {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		cleanScopes = append(cleanScopes, s)
	}
	p.Scopes = cleanScopes
}

// ValidateID 校验提供商 slug 格式。
func ValidateID(id string) error {
	if !providerIDPattern.MatchString(id) {
		return fmt.Errorf("提供商 ID 仅支持 1-32 位小写字母、数字和连字符，且须以字母或数字开头")
	}
	return nil
}

// ValidateHTTPURL 校验外部端点地址（仅允许 http / https，且不允许内嵌凭据）。
func ValidateHTTPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("地址无效（须为 http/https URL）")
	}
	return nil
}

// SanitizeAvatarURL 过滤外部头像地址：仅放行合法的 http / https URL，防止 javascript: 等注入。
func SanitizeAvatarURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return raw
}

// Validate 校验提供商配置完整性与正则合法性。
// hasExistingSecret 用于更新时允许 ClientSecret 留空以保留已存密钥。
func (p *Provider) Validate(hasExistingSecret bool) error {
	p.Normalize()
	if err := ValidateID(p.ID); err != nil {
		return err
	}
	if p.Name == "" {
		return fmt.Errorf("提供商名称不能为空")
	}
	if utf8.RuneCountInString(p.Name) > 64 {
		return fmt.Errorf("提供商名称不能超过 64 个字符")
	}
	if p.Type != TypeOIDC && p.Type != TypeOAuth2 {
		return fmt.Errorf("协议类型仅支持 oidc 或 oauth2")
	}
	if p.IdentifierFilter != "" {
		if len(p.IdentifierFilter) > 512 {
			return fmt.Errorf("标识符过滤正则过长（最多 512 字符）")
		}
		if _, err := regexp.Compile(p.IdentifierFilter); err != nil {
			return fmt.Errorf("标识符过滤正则表达式无效: %w", err)
		}
	}

	// 即使未启用，只要填写了 URL 也须格式合法。
	if p.Issuer != "" {
		if err := ValidateHTTPURL(p.Issuer); err != nil {
			return fmt.Errorf("Issuer %w", err)
		}
	}
	if p.AuthURL != "" {
		if err := ValidateHTTPURL(p.AuthURL); err != nil {
			return fmt.Errorf("授权端点 %w", err)
		}
	}
	if p.TokenURL != "" {
		if err := ValidateHTTPURL(p.TokenURL); err != nil {
			return fmt.Errorf("令牌端点 %w", err)
		}
	}
	if p.UserInfoURL != "" {
		if err := ValidateHTTPURL(p.UserInfoURL); err != nil {
			return fmt.Errorf("用户信息端点 %w", err)
		}
	}

	if !p.Enabled {
		return nil
	}

	if p.ClientID == "" {
		return fmt.Errorf("启用 SSO 时 Client ID 不能为空")
	}
	if p.ClientSecret == "" && !hasExistingSecret {
		return fmt.Errorf("启用 SSO 时 Client Secret 不能为空")
	}

	switch p.Type {
	case TypeOIDC:
		if p.Issuer == "" {
			return fmt.Errorf("启用 OIDC 时 Issuer 地址不能为空")
		}
	case TypeOAuth2:
		if p.AuthURL == "" {
			return fmt.Errorf("启用 OAuth2 时授权端点不能为空")
		}
		if p.TokenURL == "" {
			return fmt.Errorf("启用 OAuth2 时令牌端点不能为空")
		}
		if p.UserInfoURL == "" {
			return fmt.Errorf("启用 OAuth2 时用户信息端点不能为空")
		}
		if p.EffectiveIdentifierField() == "" {
			return fmt.Errorf("启用 OAuth2 时标识符字段不能为空")
		}
	}
	return nil
}

// ScopesOrDefault 返回生效的授权范围。OIDC 始终保证包含 openid。
func (p *Provider) ScopesOrDefault() []string {
	scopes := make([]string, 0, len(p.Scopes)+1)
	for _, s := range p.Scopes {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, s)
		}
	}
	if p.Type == TypeOIDC {
		if len(scopes) == 0 {
			return append([]string(nil), DefaultOIDCScopes...)
		}
		for _, s := range scopes {
			if s == "openid" {
				return scopes
			}
		}
		return append([]string{"openid"}, scopes...)
	}
	return scopes
}

// EffectiveIdentifierField 返回生效的标识符字段名。
func (p *Provider) EffectiveIdentifierField() string {
	if p.IdentifierField != "" {
		return p.IdentifierField
	}
	if p.Type == TypeOIDC {
		return "preferred_username"
	}
	switch p.Template {
	case "github":
		return "login"
	case "google":
		return "email"
	case "gitlab":
		return "username"
	default:
		return ""
	}
}

// EffectiveDisplayNameField 返回生效的显示名称字段名。
func (p *Provider) EffectiveDisplayNameField() string {
	if p.DisplayNameField != "" {
		return p.DisplayNameField
	}
	return "name"
}

// EffectiveEmailField 返回生效的邮箱字段名。
func (p *Provider) EffectiveEmailField() string {
	if p.EmailField != "" {
		return p.EmailField
	}
	return "email"
}

// EffectiveAvatarField 返回生效的头像字段名。
func (p *Provider) EffectiveAvatarField() string {
	if p.AvatarField != "" {
		return p.AvatarField
	}
	if p.Type == TypeOAuth2 && (p.Template == "github" || p.Template == "gitlab") {
		return "avatar_url"
	}
	return "picture"
}

// CheckIdentifierFilter 检查外部标识符是否满足可选正则过滤规则。
func (p *Provider) CheckIdentifierFilter(identifier string) (bool, error) {
	filter := strings.TrimSpace(p.IdentifierFilter)
	if filter == "" {
		return true, nil
	}
	re, err := regexp.Compile(filter)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(identifier) == "" {
		return false, nil
	}
	return re.MatchString(identifier), nil
}

// RedirectURI 由实例公开地址与提供商 ID 派生回调地址。
func RedirectURI(publicURL, providerID string) string {
	return strings.TrimRight(publicURL, "/") + "/api/v1/auth/sso/" + providerID + "/callback"
}

// LegacyRedirectURI 是 2.1.0 兼容回调地址。
func LegacyRedirectURI(publicURL string) string {
	return strings.TrimRight(publicURL, "/") + "/api/v1/auth/oidc/callback"
}
