package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// ErrSSRFBlocked 在目标地址解析到禁止访问的内网、环回、链路本地或云元数据网段时返回。
var ErrSSRFBlocked = errors.New("目标网络地址不被允许访问")

var (
	// 无论是否放行私网，始终阻断的特殊网段：本网 0.0.0.0/8、广播地址、AWS IPv6 IMDS fd00:ec2::254/128。
	alwaysBlockedPrefixes = mustParsePrefixes(
		"0.0.0.0/8",
		"169.254.0.0/16",
		"255.255.255.255/32",
		"fe80::/10",
		"fd00:ec2::254/128",
	)

	// 默认禁止的非公网网段（allowPrivate=true 时放行自托管内网 IdP 所需网段）。
	privateExtraPrefixes = mustParsePrefixes(
		"100.64.0.0/10",   // CGNAT (RFC 6598)
		"192.0.0.0/24",    // IETF Protocol Assignments
		"192.0.2.0/24",    // TEST-NET-1
		"198.18.0.0/15",   // Benchmarking
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // Reserved
		"100::/64",        // Discard-Only IPv6
		"2001:db8::/32",   // Documentation IPv6
	)
)

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, raw := range cidrs {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}

// CheckOutboundIP 校验出站请求解析后的真实 IP 是否允许连接。
// 链路本地（169.254.0.0/16、fe80::/10）、云元数据、多播与未指定地址始终拒绝；
// 当 allowPrivate 为 false 时额外拒绝环回、RFC1918 私网、ULA 与保留网段。
func CheckOutboundIP(addr netip.Addr, allowPrivate bool) error {
	if !addr.IsValid() {
		return ErrSSRFBlocked
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return ErrSSRFBlocked
	}
	for _, p := range alwaysBlockedPrefixes {
		if p.Contains(addr) {
			return ErrSSRFBlocked
		}
	}
	if allowPrivate {
		return nil
	}
	if addr.IsLoopback() || addr.IsPrivate() {
		return ErrSSRFBlocked
	}
	for _, p := range privateExtraPrefixes {
		if p.Contains(addr) {
			return ErrSSRFBlocked
		}
	}
	return nil
}

// SafeDialContext 构造在建立 TCP 连接前解析并校验真实目标 IP 的 DialContext，
// 并直接拨号已校验的 IP 以防 DNS Rebinding 绕过。
func SafeDialContext(allowPrivate bool) func(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("解析目标地址失败: %w", err)
		}
		var addrs []netip.Addr
		if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
			addrs = []netip.Addr{literal}
		} else {
			resolved, lookupErr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if lookupErr != nil {
				return nil, lookupErr
			}
			addrs = resolved
		}
		if len(addrs) == 0 {
			return nil, ErrSSRFBlocked
		}
		// 校验全部解析结果：若任一记录指向受限地址，直接拒绝，避免双栈/多记录绕过。
		for _, ip := range addrs {
			if err := CheckOutboundIP(ip, allowPrivate); err != nil {
				return nil, err
			}
		}
		var lastErr error
		for _, ip := range addrs {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

// NewSafeHTTPClient 返回具备 SSRF 拨号校验与禁用重定向的出站 HTTP 客户端。
func NewSafeHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = SafeDialContext(allowPrivate)
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
