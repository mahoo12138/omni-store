package sso

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	coreosoidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/omni-store/omnistore/internal/security"
	"golang.org/x/oauth2"
)

// ClientOptions 控制 SSO 出站网络策略。
type ClientOptions struct {
	// AllowPrivateNetworks 放行私网与环回地址（用于自托管内网 IdP）；链路本地与云元数据始终禁止。
	AllowPrivateNetworks bool
}

const (
	protocolTimeout   = 15 * time.Second
	maxUserInfoBytes  = 1 << 20 // 1 MiB
	httpUserAgentName = "OmniStore"
)

// Claims 是 OIDC 或 OAuth2 交换后归一化出的外部身份声明。
type Claims struct {
	Issuer      string
	Subject     string
	Identifier  string
	DisplayName string
	Email       string
	AvatarURL   string
}

// ProbeResult 表示「测试连接」的探测结果。
type ProbeResult struct {
	OK                    bool   `json:"ok"`
	Error                 string `json:"error,omitempty"`
	AuthorizationEndpoint string `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string `json:"token_endpoint,omitempty"`
	UserInfoEndpoint      string `json:"userinfo_endpoint,omitempty"`
}

// Client 封装单个提供商（OIDC 或 OAuth2）的授权跳转与凭据交换逻辑。
type Client struct {
	provider    *Provider
	endpoint    oauth2.Endpoint
	userInfoURL string
	verifier    *coreosoidc.IDTokenVerifier // 仅 OIDC 非空
	httpClient  *http.Client
}

// ClientFingerprint 生成用于缓存客户端的指纹，配置变化时自动失效重建。
func ClientFingerprint(p *Provider) string {
	return strings.Join([]string{
		p.ID, p.Type, p.Template, p.Issuer, p.ClientID, p.ClientSecret,
		p.AuthURL, p.TokenURL, p.UserInfoURL,
		strings.Join(p.ScopesOrDefault(), ","),
		p.IdentifierField, p.DisplayNameField, p.EmailField, p.AvatarField,
	}, "|")
}

// NewClient 使用默认出站网络策略（拒绝私网/环回/链路本地）构造运行期客户端。
func NewClient(ctx context.Context, p *Provider) (*Client, error) {
	return NewClientWithOptions(ctx, p, ClientOptions{})
}

// NewClientWithOptions 根据提供商协议与网络策略构造运行期客户端。
func NewClientWithOptions(ctx context.Context, p *Provider, opts ClientOptions) (*Client, error) {
	if p == nil {
		return nil, fmt.Errorf("提供商配置为空")
	}
	copyP := *p
	copyP.Normalize()
	httpClient := security.NewSafeHTTPClient(protocolTimeout, opts.AllowPrivateNetworks)

	switch copyP.Type {
	case TypeOIDC:
		issuer := copyP.Issuer
		if err := ValidateHTTPURL(issuer); err != nil {
			return nil, fmt.Errorf("Issuer %w", err)
		}
		discoveryCtx, cancel := context.WithTimeout(ctx, protocolTimeout)
		defer cancel()
		discoveryCtx = coreosoidc.ClientContext(discoveryCtx, httpClient)
		oidcProvider, err := coreosoidc.NewProvider(discoveryCtx, issuer)
		if err != nil {
			return nil, fmt.Errorf("连接身份提供方失败: %w", err)
		}
		endpoint := oidcProvider.Endpoint()
		if copyP.AuthURL != "" {
			endpoint.AuthURL = copyP.AuthURL
		}
		if copyP.TokenURL != "" {
			endpoint.TokenURL = copyP.TokenURL
		}
		if err := ValidateHTTPURL(endpoint.AuthURL); err != nil {
			return nil, fmt.Errorf("发现文档授权端点%w", err)
		}
		if err := ValidateHTTPURL(endpoint.TokenURL); err != nil {
			return nil, fmt.Errorf("发现文档令牌端点%w", err)
		}
		userInfoURL := copyP.UserInfoURL
		if userInfoURL == "" {
			var disc struct {
				UserInfoEndpoint string `json:"userinfo_endpoint"`
			}
			if err := oidcProvider.Claims(&disc); err == nil {
				userInfoURL = strings.TrimSpace(disc.UserInfoEndpoint)
			}
		}
		if userInfoURL != "" {
			if err := ValidateHTTPURL(userInfoURL); err != nil {
				userInfoURL = ""
			}
		}
		return &Client{
			provider:    &copyP,
			endpoint:    endpoint,
			userInfoURL: userInfoURL,
			verifier: oidcProvider.Verifier(&coreosoidc.Config{
				ClientID: copyP.ClientID,
			}),
			httpClient: httpClient,
		}, nil

	case TypeOAuth2:
		if err := ValidateHTTPURL(copyP.AuthURL); err != nil {
			return nil, fmt.Errorf("授权端点%w", err)
		}
		if err := ValidateHTTPURL(copyP.TokenURL); err != nil {
			return nil, fmt.Errorf("令牌端点%w", err)
		}
		if err := ValidateHTTPURL(copyP.UserInfoURL); err != nil {
			return nil, fmt.Errorf("用户信息端点%w", err)
		}
		return &Client{
			provider: &copyP,
			endpoint: oauth2.Endpoint{
				AuthURL:  copyP.AuthURL,
				TokenURL: copyP.TokenURL,
			},
			userInfoURL: copyP.UserInfoURL,
			httpClient:  httpClient,
		}, nil

	default:
		return nil, fmt.Errorf("不支持的 SSO 协议类型: %s", copyP.Type)
	}
}

func (c *Client) oauth2Config(redirectURI string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     c.provider.ClientID,
		ClientSecret: c.provider.ClientSecret,
		Endpoint:     c.endpoint,
		RedirectURL:  redirectURI,
		Scopes:       c.provider.ScopesOrDefault(),
	}
}

// AuthURL 生成带 state、PKCE (S256) 与（OIDC 时）nonce 的授权页跳转地址。
func (c *Client) AuthURL(redirectURI, state, nonce, codeVerifier string) string {
	cfg := c.oauth2Config(redirectURI)
	opts := make([]oauth2.AuthCodeOption, 0, 2)
	if c.provider.Type == TypeOIDC && nonce != "" {
		opts = append(opts, oauth2.SetAuthURLParam("nonce", nonce))
	}
	if codeVerifier != "" {
		opts = append(opts, oauth2.S256ChallengeOption(codeVerifier))
	}
	return cfg.AuthCodeURL(state, opts...)
}

// Exchange 使用授权码与 PKCE code_verifier 换取令牌并解析归一化身份声明。
func (c *Client) Exchange(ctx context.Context, code, redirectURI, expectedNonce, codeVerifier string) (*Claims, error) {
	reqCtx, cancel := context.WithTimeout(ctx, protocolTimeout)
	defer cancel()
	reqCtx = context.WithValue(reqCtx, oauth2.HTTPClient, c.httpClient)

	opts := make([]oauth2.AuthCodeOption, 0, 1)
	if codeVerifier != "" {
		opts = append(opts, oauth2.VerifierOption(codeVerifier))
	}
	token, err := c.oauth2Config(redirectURI).Exchange(reqCtx, code, opts...)
	if err != nil {
		return nil, fmt.Errorf("授权码交换失败: %w", err)
	}

	if c.provider.Type == TypeOIDC {
		return c.exchangeOIDC(reqCtx, token, expectedNonce)
	}
	return c.exchangeOAuth2(reqCtx, token)
}

func (c *Client) exchangeOIDC(ctx context.Context, token *oauth2.Token, expectedNonce string) (*Claims, error) {
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return nil, fmt.Errorf("身份提供方未返回 id_token")
	}
	idToken, err := c.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("ID token 验证失败: %w", err)
	}
	rawClaims := make(map[string]any)
	if err := idToken.Claims(&rawClaims); err != nil {
		return nil, fmt.Errorf("解析 ID token 声明失败: %w", err)
	}
	sub := extractClaimString(rawClaims, "sub")
	if sub == "" {
		return nil, fmt.Errorf("ID token 缺少 sub 声明")
	}
	nonce := extractClaimString(rawClaims, "nonce")
	if subtle.ConstantTimeCompare([]byte(nonce), []byte(expectedNonce)) != 1 {
		return nil, fmt.Errorf("ID token nonce 不匹配")
	}

	claims := c.mapClaims(rawClaims, c.provider.Issuer, sub)

	// 若某些映射字段不在 ID token 中且配置了 UserInfo 端点，则尝试补全。
	if c.userInfoURL != "" && token.AccessToken != "" &&
		(claims.Identifier == "" || claims.DisplayName == "" || claims.Email == "" || claims.AvatarURL == "") {
		if userInfo, err := c.fetchUserInfo(ctx, token.AccessToken); err == nil {
			// OIDC 规范要求 UserInfo 的 sub（若存在）必须与 ID token 的 sub 一致。
			uiSub := extractClaimString(userInfo, "sub")
			if uiSub == "" || uiSub == sub {
				fallback := c.mapClaims(userInfo, c.provider.Issuer, sub)
				if claims.Identifier == "" {
					claims.Identifier = fallback.Identifier
				}
				if claims.DisplayName == "" {
					claims.DisplayName = fallback.DisplayName
				}
				if claims.Email == "" {
					claims.Email = fallback.Email
				}
				if claims.AvatarURL == "" {
					claims.AvatarURL = fallback.AvatarURL
				}
			}
		}
	}
	return claims, nil
}

func (c *Client) exchangeOAuth2(ctx context.Context, token *oauth2.Token) (*Claims, error) {
	if token.AccessToken == "" {
		return nil, fmt.Errorf("身份提供方未返回 access_token")
	}
	raw, err := c.fetchUserInfo(ctx, token.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("读取用户信息失败: %w", err)
	}
	// OAuth2 必须提供不可变的主体标识（sub 或 id），禁止回退到可修改的用户名或邮箱以防账号绑定错乱。
	sub := extractClaimString(raw, "sub")
	if sub == "" {
		sub = extractClaimString(raw, "id")
	}
	if sub == "" {
		return nil, fmt.Errorf("用户信息缺少稳定的不可变身份标识（sub 或 id）")
	}
	return c.mapClaims(raw, c.provider.ID, sub), nil
}

func (c *Client) mapClaims(raw map[string]any, issuer, sub string) *Claims {
	return &Claims{
		Issuer:      issuer,
		Subject:     sub,
		Identifier:  extractClaimString(raw, c.provider.EffectiveIdentifierField()),
		DisplayName: extractClaimString(raw, c.provider.EffectiveDisplayNameField()),
		Email:       extractClaimString(raw, c.provider.EffectiveEmailField()),
		AvatarURL:   SanitizeAvatarURL(extractClaimString(raw, c.provider.EffectiveAvatarField())),
	}
}

func (c *Client) fetchUserInfo(ctx context.Context, accessToken string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.userInfoURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", httpUserAgentName)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("用户信息端点返回 HTTP %d", resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxUserInfoBytes))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析用户信息 JSON 失败: %w", err)
	}
	return payload, nil
}

// extractClaimString 按字段名（支持 a.b 嵌套路径）从 JSON 对象中提取字符串，
// 自动将整数/数值类型转为十进制字符串（适配 GitHub/GitLab 的数字 id）。
func extractClaimString(raw map[string]any, path string) string {
	path = strings.TrimSpace(path)
	if path == "" || raw == nil {
		return ""
	}
	var current any = raw
	// 优先精确顶层键匹配（兼容含点号的 OIDC 命名空间声明）。
	if val, ok := raw[path]; ok {
		current = val
	} else {
		for _, segment := range strings.Split(path, ".") {
			m, ok := current.(map[string]any)
			if !ok {
				return ""
			}
			val, exists := m[segment]
			if !exists {
				return ""
			}
			current = val
		}
	}
	switch v := current.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return strings.TrimSpace(v.String())
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	default:
		return ""
	}
}

// Probe 使用默认出站网络策略执行连通性检查。
func Probe(ctx context.Context, p *Provider) ProbeResult {
	return ProbeWithOptions(ctx, p, ClientOptions{})
}

// ProbeWithOptions 对未保存或已保存的提供商配置执行受 SSRF 防护约束的连通性检查。
// 底层网络错误细节不直接回显给调用方，防止泄露内网拓扑与端口状态。
func ProbeWithOptions(ctx context.Context, p *Provider, opts ClientOptions) ProbeResult {
	if p == nil {
		return ProbeResult{OK: false, Error: "提供商配置不能为空"}
	}
	copyP := *p
	copyP.Normalize()

	if copyP.Type == TypeOIDC || copyP.Type == "" {
		if err := ValidateHTTPURL(copyP.Issuer); err != nil {
			return ProbeResult{OK: false, Error: fmt.Sprintf("Issuer %s", err.Error())}
		}
		discoveryCtx, cancel := context.WithTimeout(ctx, protocolTimeout)
		defer cancel()
		httpClient := security.NewSafeHTTPClient(protocolTimeout, opts.AllowPrivateNetworks)
		discoveryCtx = coreosoidc.ClientContext(discoveryCtx, httpClient)
		oidcProvider, err := coreosoidc.NewProvider(discoveryCtx, copyP.Issuer)
		if err != nil {
			if errors.Is(err, security.ErrSSRFBlocked) {
				return ProbeResult{OK: false, Error: "目标地址不被允许访问（禁止访问内网或受限网络地址）"}
			}
			return ProbeResult{OK: false, Error: "无法连接身份提供方或发现文档无效，请检查端点地址与网络配置"}
		}
		endpoint := oidcProvider.Endpoint()
		var disc struct {
			UserInfoEndpoint string `json:"userinfo_endpoint"`
		}
		_ = oidcProvider.Claims(&disc)
		return ProbeResult{
			OK:                    true,
			AuthorizationEndpoint: endpoint.AuthURL,
			TokenEndpoint:         endpoint.TokenURL,
			UserInfoEndpoint:      strings.TrimSpace(disc.UserInfoEndpoint),
		}
	}

	if copyP.Type == TypeOAuth2 {
		if err := ValidateHTTPURL(copyP.AuthURL); err != nil {
			return ProbeResult{OK: false, Error: fmt.Sprintf("授权端点 %s", err.Error())}
		}
		if err := ValidateHTTPURL(copyP.TokenURL); err != nil {
			return ProbeResult{OK: false, Error: fmt.Sprintf("令牌端点 %s", err.Error())}
		}
		if err := ValidateHTTPURL(copyP.UserInfoURL); err != nil {
			return ProbeResult{OK: false, Error: fmt.Sprintf("用户信息端点 %s", err.Error())}
		}
		client := security.NewSafeHTTPClient(10*time.Second, opts.AllowPrivateNetworks)
		for _, target := range []struct {
			label string
			url   string
		}{
			{"授权端点", copyP.AuthURL},
			{"用户信息端点", copyP.UserInfoURL},
		} {
			if err := probeEndpointReachable(ctx, client, target.url); err != nil {
				if errors.Is(err, security.ErrSSRFBlocked) {
					return ProbeResult{OK: false, Error: "目标地址不被允许访问（禁止访问内网或受限网络地址）"}
				}
				return ProbeResult{OK: false, Error: fmt.Sprintf("%s不可达或返回异常响应，请检查端点地址与网络配置", target.label)}
			}
		}
		return ProbeResult{
			OK:                    true,
			AuthorizationEndpoint: copyP.AuthURL,
			TokenEndpoint:         copyP.TokenURL,
			UserInfoEndpoint:      copyP.UserInfoURL,
		}
	}

	return ProbeResult{OK: false, Error: "不支持的协议类型"}
}

func probeEndpointReachable(ctx context.Context, client *http.Client, targetURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", httpUserAgentName)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusMethodNotAllowed {
		req2, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return err
		}
		req2.Header.Set("User-Agent", httpUserAgentName)
		req2.Header.Set("Accept", "application/json")
		resp2, err := client.Do(req2)
		if err != nil {
			return err
		}
		resp2.Body.Close()
		resp = resp2
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode >= 500 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
