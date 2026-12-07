package oidc

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	coreosoidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/omni-store/omnistore/internal/security"
	"golang.org/x/oauth2"
)

// discoveryTimeout 限制 discovery 请求耗时，避免回调被缓慢 IdP 拖住。
const discoveryTimeout = 15 * time.Second

// Client 是针对单个 issuer 的 OIDC 客户端。
// discovery 文档与 JWKS 公钥由 go-oidc 缓存，实例进程内复用。
type Client struct {
	issuer       string
	clientID     string
	clientSecret string
	scopes       []string
	endpoint     oauth2.Endpoint
	verifier     *coreosoidc.IDTokenVerifier
	httpClient   *http.Client
}

// Claims 是登录所需的 ID token 声明子集。
// 登录名一律取标准 OIDC 的 preferred_username 声明；IdP 不提供该声明时
// 自动绑定与 JIT 显式失败（oidc_username_missing），不做任何按 IdP 的猜测回退。
type Claims struct {
	Subject           string `json:"sub"`
	Nonce             string `json:"nonce"`
	PreferredUsername string `json:"preferred_username"`
	Name              string `json:"name"`
	Email             string `json:"email"`
}

// NewClient 连接 IdP 完成 discovery 并构建 ID token 验证器。
func NewClient(ctx context.Context, cfg *Config) (*Client, error) {
	issuer := strings.TrimSpace(cfg.Issuer)
	httpClient := security.NewSafeHTTPClient(discoveryTimeout, false)
	discoveryCtx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	discoveryCtx = coreosoidc.ClientContext(discoveryCtx, httpClient)
	provider, err := coreosoidc.NewProvider(discoveryCtx, issuer)
	if err != nil {
		return nil, fmt.Errorf("连接身份提供方失败: %w", err)
	}
	return &Client{
		issuer:       issuer,
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		scopes:       cfg.ScopesOrDefault(),
		endpoint:     provider.Endpoint(),
		verifier: provider.Verifier(&coreosoidc.Config{
			ClientID: cfg.ClientID,
		}),
		httpClient: httpClient,
	}, nil
}

// AuthURL 构造带 state、nonce 与可选 PKCE (S256) 的授权跳转地址。
func (c *Client) AuthURL(redirectURI, state, nonce, codeVerifier string) string {
	opts := []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("nonce", nonce)}
	if codeVerifier != "" {
		opts = append(opts, oauth2.S256ChallengeOption(codeVerifier))
	}
	return c.oauth2Config(redirectURI).AuthCodeURL(state, opts...)
}

// Exchange 用授权码与 PKCE code_verifier 换取 ID token 并验签（签名、aud、exp、iss），nonce 由调用方传入比对。
func (c *Client) Exchange(ctx context.Context, code, redirectURI, expectedNonce, codeVerifier string) (*Claims, error) {
	reqCtx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	if c.httpClient != nil {
		reqCtx = context.WithValue(reqCtx, oauth2.HTTPClient, c.httpClient)
	}
	opts := make([]oauth2.AuthCodeOption, 0, 1)
	if codeVerifier != "" {
		opts = append(opts, oauth2.VerifierOption(codeVerifier))
	}
	token, err := c.oauth2Config(redirectURI).Exchange(reqCtx, code, opts...)
	if err != nil {
		return nil, fmt.Errorf("授权码交换失败: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return nil, fmt.Errorf("身份提供方未返回 id_token")
	}
	idToken, err := c.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("ID token 验证失败: %w", err)
	}
	var claims Claims
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("解析 ID token 声明失败: %w", err)
	}
	if claims.Subject == "" {
		return nil, fmt.Errorf("ID token 缺少 sub 声明")
	}
	if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
		return nil, fmt.Errorf("ID token nonce 不匹配")
	}
	return &claims, nil
}

func (c *Client) oauth2Config(redirectURI string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     c.clientID,
		ClientSecret: c.clientSecret,
		Endpoint:     c.endpoint,
		RedirectURL:  redirectURI,
		Scopes:       c.scopes,
	}
}

// Probe 只做 discovery 连通性检查，供管理员「测试连接」在保存前验证表单值。
func Probe(ctx context.Context, issuer string) (authorization, token string, err error) {
	discoveryCtx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	discoveryCtx = coreosoidc.ClientContext(discoveryCtx, security.NewSafeHTTPClient(discoveryTimeout, false))
	provider, err := coreosoidc.NewProvider(discoveryCtx, strings.TrimSpace(issuer))
	if err != nil {
		if errors.Is(err, security.ErrSSRFBlocked) {
			return "", "", fmt.Errorf("目标地址不被允许访问")
		}
		return "", "", fmt.Errorf("无法连接身份提供方或发现文档无效")
	}
	endpoint := provider.Endpoint()
	return endpoint.AuthURL, endpoint.TokenURL, nil
}

// RedirectURI 由实例公开地址派生 Casdoor 侧应登记的回调地址。
func RedirectURI(publicURL string) string {
	return strings.TrimRight(publicURL, "/") + "/api/v1/auth/oidc/callback"
}
