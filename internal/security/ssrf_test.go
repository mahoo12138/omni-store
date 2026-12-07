package security

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestCheckOutboundIP(t *testing.T) {
	if err := CheckOutboundIP(netip.Addr{}, true); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected invalid addr to be blocked, got %v", err)
	}

	cases := []struct {
		ip           string
		allowPrivate bool
		wantBlocked  bool
	}{
		// 公网地址始终放行
		{"93.184.216.34", false, false},
		{"2606:2800:220:1:248:1893:25c8:1946", false, false},
		// 云元数据 / 链路本地 / 多播 / 未指定：即使 allowPrivate=true 也必须始终拒绝
		{"169.254.169.254", false, true},
		{"169.254.169.254", true, true},
		{"::ffff:169.254.169.254", false, true},
		{"::ffff:169.254.169.254", true, true},
		{"fe80::1", false, true},
		{"fe80::1", true, true},
		{"fd00:ec2::254", true, true},
		{"0.0.0.0", true, true},
		{"::", true, true},
		{"224.0.0.1", true, true},
		{"255.255.255.255", true, true},
		// 环回 / 私网 / CGNAT：默认拒绝，显式开启 allowPrivate 时放行
		{"127.0.0.1", false, true},
		{"127.0.0.1", true, false},
		{"::1", false, true},
		{"::1", true, false},
		{"::ffff:127.0.0.1", false, true},
		{"10.0.0.5", false, true},
		{"10.0.0.5", true, false},
		{"172.16.0.1", false, true},
		{"172.16.0.1", true, false},
		{"192.168.1.10", false, true},
		{"192.168.1.10", true, false},
		{"100.64.0.1", false, true},
		{"100.64.0.1", true, false},
		{"fc00::1", false, true},
		{"fc00::1", true, false},
	}

	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.ip)
		err := CheckOutboundIP(addr, tc.allowPrivate)
		blocked := err != nil
		if blocked != tc.wantBlocked {
			t.Errorf("CheckOutboundIP(%s, allowPrivate=%v) blocked=%v (err=%v) want=%v",
				tc.ip, tc.allowPrivate, blocked, err, tc.wantBlocked)
		}
	}
}

func TestSafeDialContextAndHTTPClient(t *testing.T) {
	ctx := context.Background()
	dialStrict := SafeDialContext(false)

	if _, err := dialStrict(ctx, "tcp", "missing-port"); err == nil {
		t.Fatal("expected invalid address without port to fail")
	}
	if _, err := dialStrict(ctx, "tcp", "127.0.0.1:80"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected loopback dial blocked, got %v", err)
	}
	if _, err := dialStrict(ctx, "tcp", "169.254.169.254:80"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected metadata IP blocked, got %v", err)
	}
	if _, err := SafeDialContext(true)(ctx, "tcp", "169.254.169.254:80"); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected metadata IP blocked even when allowPrivate=true, got %v", err)
	}
	if _, err := dialStrict(ctx, "tcp", "localhost:80"); err == nil {
		t.Fatal("expected localhost hostname dial blocked in strict mode")
	}
	if _, err := dialStrict(ctx, "tcp", "nonexistent.invalid:80"); err == nil {
		t.Fatal("expected nonexistent host lookup error")
	}

	// 启动本地测试服务，验证 allowPrivate=false 被拦截、allowPrivate=true 可达且禁止自动跟随重定向。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	strictClient := NewSafeHTTPClient(3*time.Second, false)
	if _, err := strictClient.Get(srv.URL); err == nil {
		t.Fatal("expected strict client to block loopback test server")
	}

	privateClient := NewSafeHTTPClient(3*time.Second, true)
	resp, err := privateClient.Get(srv.URL + "/redirect")
	if err != nil {
		t.Fatalf("expected private client to reach localhost test server: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected redirect not followed (302), got %d", resp.StatusCode)
	}
}
