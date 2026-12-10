package app

import "testing"

func TestTrustedProxyList(t *testing.T) {
	cases := []struct {
		name   string
		cidr   string
		nodeIP string
		want   string
	}{
		{"no node ip", "10.42.0.0/16", "", "10.42.0.0/16"},
		{"node ip outside pod cidr", "10.42.0.0/16", "192.168.1.151", "10.42.0.0/16,192.168.1.151/32"},
		{"node ip inside pod cidr", "10.42.0.0/16", "10.42.0.7", "10.42.0.0/16"},
		{"garbage node ip", "10.42.0.0/16", "not-an-ip", "10.42.0.0/16"},
		{"ipv6 node ip", "10.42.0.0/16", "fd00::7", "10.42.0.0/16,fd00::7/128"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trustedProxyList(tc.cidr, tc.nodeIP); got != tc.want {
				t.Errorf("trustedProxyList(%q, %q) = %q, want %q", tc.cidr, tc.nodeIP, got, tc.want)
			}
		})
	}
}

func TestServarrBooksFromValues(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want map[string]bool
	}{
		{
			"both enabled",
			"apps:\n  bindery:\n    enabled: true\n  calibreweb:\n    enabled: true\n",
			map[string]bool{"bindery": true, "calibreweb": true},
		},
		{
			"only bindery mentioned",
			"apps:\n  bindery:\n    enabled: true\n",
			map[string]bool{"bindery": true},
		},
		{
			"explicitly disabled",
			"apps:\n  calibreweb:\n    enabled: false\n",
			map[string]bool{"calibreweb": false},
		},
		{"absent", "bootstrap:\n  enabled: true\n", map[string]bool{}},
		{"garbage", "{{{{", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := servarrBooksFromValues(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("servarrBooksFromValues = %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("servarrBooksFromValues[%q] = %v, want %v", k, got[k], v)
				}
			}
		})
	}
}
