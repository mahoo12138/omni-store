package security

import (
	"net/netip"
	"testing"
)

func TestCheckOutboundIP(t *testing.T) {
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
