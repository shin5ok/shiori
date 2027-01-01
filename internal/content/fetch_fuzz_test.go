package content

import (
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func assertValidNormalizedURL(t interface {
	Helper()
	Fatalf(string, ...any)
}, raw, out string) {
	t.Helper()
	if out == "" {
		t.Fatalf("NormalizeURL(%q) returned empty string with nil error", raw)
	}
	u, err := url.Parse(out)
	if err != nil {
		t.Fatalf("NormalizeURL(%q) produced unparseable URL %q: %v", raw, out, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		t.Fatalf("NormalizeURL(%q) -> %q has disallowed scheme %q", raw, out, u.Scheme)
	}
	if u.User != nil {
		t.Fatalf("NormalizeURL(%q) -> %q must not contain userinfo", raw, out)
	}
	if u.Fragment != "" {
		t.Fatalf("NormalizeURL(%q) -> %q must not contain fragment", raw, out)
	}
	if u.Path == "" {
		t.Fatalf("NormalizeURL(%q) -> %q must have non-empty path", raw, out)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".") {
		t.Fatalf("NormalizeURL(%q) -> %q has disallowed host %q", raw, out, host)
	}
	if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		t.Fatalf("NormalizeURL(%q) -> %q must have dotted or IPv6 host, got %q", raw, out, host)
	}
	if ip, err := netip.ParseAddr(host); err == nil && !PublicIP(ip) {
		t.Fatalf("NormalizeURL(%q) -> %q allowed non-public IP %s", raw, out, ip)
	}
	port := u.Port()
	if port != "" && !(u.Scheme == "http" && port == "80") && !(u.Scheme == "https" && port == "443") {
		t.Fatalf("NormalizeURL(%q) -> %q has non-standard port %q", raw, out, port)
	}
	// 冪等性: 正規化済みURLを再正規化しても変化しないこと
	again, err := NormalizeURL(out)
	if err != nil {
		t.Fatalf("NormalizeURL not idempotent: second call failed for %q (from %q): %v", out, raw, err)
	}
	if again != out {
		t.Fatalf("NormalizeURL not idempotent: %q -> %q -> %q", raw, out, again)
	}
}

func assertBlockedIPNotPublic(t interface {
	Helper()
	Fatalf(string, ...any)
}, ip netip.Addr) {
	t.Helper()
	got := PublicIP(ip)
	// IPv4-mapped IPv6（::ffff:x.x.x.x）は unmap 後と同じ判定になること
	if unmapped := ip.Unmap(); got != PublicIP(unmapped) {
		t.Fatalf("PublicIP(%s)=%v differs from PublicIP(%s)=%v", ip, got, unmapped, PublicIP(unmapped))
	}
	if !got {
		return
	}
	u := ip.Unmap()
	if !u.IsGlobalUnicast() || u.IsPrivate() || u.IsLoopback() || u.IsLinkLocalUnicast() || u.IsMulticast() || u.IsUnspecified() {
		t.Fatalf("PublicIP(%s) returned true for non-global/special address", ip)
	}
	if u.Is6() && !netip.MustParsePrefix("2000::/3").Contains(u) {
		t.Fatalf("PublicIP(%s) returned true outside IPv6 global unicast 2000::/3", ip)
	}
	for _, p := range blocked {
		if p.Contains(u) {
			t.Fatalf("PublicIP(%s) returned true inside blocked prefix %s", ip, p)
		}
	}
}

// FuzzNormalizeURL は任意の文字列に対して SSRF 制約と冪等性を検証する。
func FuzzNormalizeURL(f *testing.F) {
	seeds := []string{
		"https://example.com",
		"HTTP://EXAMPLE.COM:80/path?a=1#frag",
		"https://example.com:443/article",
		"https://user:pass@example.com/",
		"http://localhost/admin",
		"http://127.0.0.1/",
		"http://[::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://100.64.0.1/",
		"http://example.com:8080/",
		"https://example.com./",
		"ftp://example.com/file",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/",
		"https://x.com/user/status/123456789?s=20",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		out, err := NormalizeURL(raw)
		if err != nil {
			return
		}
		assertValidNormalizedURL(t, raw, out)
	})
}

// FuzzPublicIP は任意の IPv4 / IPv6 / IPv4-mapped IPv6 バイト列で PublicIP の境界を検証する。
func FuzzPublicIP(f *testing.F) {
	seeds := [][]byte{
		{0, 0, 0, 0},
		{127, 0, 0, 1},
		{10, 0, 0, 1},
		{172, 16, 0, 1},
		{192, 168, 1, 1},
		{169, 254, 169, 254},
		{100, 64, 0, 1},
		{8, 8, 8, 8},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 127, 0, 0, 1},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 169, 254, 169, 254},
		{0xfc, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
		{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
		{0x26, 0x06, 0x28, 0x00, 0x02, 0x20, 0, 1, 0x02, 0x48, 0x18, 0x93, 0x25, 0xc8, 0x19, 0x46},
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		switch len(b) {
		case 4:
			assertBlockedIPNotPublic(t, netip.AddrFrom4([4]byte(b)))
		case 16:
			assertBlockedIPNotPublic(t, netip.AddrFrom16([16]byte(b)))
		}
	})
}

// FuzzXStatusURL は X/Twitter URL 判定が許可ホスト・ASCII 数字 ID のみ返すことを検証する。
func FuzzXStatusURL(f *testing.F) {
	seeds := []string{
		"https://x.com/jack/status/20",
		"https://mobile.twitter.com/i/web/status/1234567890123456789",
		"https://www.x.com/user/statuses/42?s=20",
		"https://x.com/user/status/../admin",
		"https://x.com/user/status/１２３",
		"https://evil-x.com/user/status/123",
		"ftp://x.com/user/status/123",
		"https://x.com/",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		_, id, ok := XStatusURL(raw)
		if !ok {
			return
		}
		if id == "" || !allDigits(id) {
			t.Fatalf("XStatusURL(%q) returned invalid status ID %q", raw, id)
		}
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			t.Fatalf("XStatusURL(%q) returned ok=true for unparseable URL: %v", raw, err)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https":
		default:
			t.Fatalf("XStatusURL(%q) allowed scheme %q", raw, u.Scheme)
		}
		switch strings.ToLower(u.Hostname()) {
		case "x.com", "www.x.com", "mobile.x.com", "twitter.com", "www.twitter.com", "mobile.twitter.com":
		default:
			t.Fatalf("XStatusURL(%q) allowed host %q", raw, u.Hostname())
		}
	})
}

// TestNormalizeURLProperties は構造化生成した攻撃的 URL に対して SSRF 制約と冪等性を検証する。
func TestNormalizeURLProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "HTTP", "HTTPS", "ftp", "javascript", "file"}).Draw(t, "scheme")
		userinfo := rapid.SampledFrom([]string{"", "user@", "user:pass@"}).Draw(t, "userinfo")
		host := rapid.SampledFrom([]string{
			"example.com", "EXAMPLE.COM", "localhost", "sub.localhost", "example.com.",
			"intranet", "127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1",
			"192.168.0.1", "8.8.8.8", "[::1]", "[::ffff:127.0.0.1]", "[2001:db8::1]",
			"[2606:2800:220:1:248:1893:25c8:1946]",
		}).Draw(t, "host")
		port := rapid.SampledFrom([]string{"", ":80", ":443", ":8080", ":8085", ":65535"}).Draw(t, "port")
		path := rapid.SampledFrom([]string{"", "/", "/a/b", "/a?x=1&y=2", "/p#frag"}).Draw(t, "path")
		raw := scheme + "://" + userinfo + host + port + path
		out, err := NormalizeURL(raw)
		if err != nil {
			return
		}
		assertValidNormalizedURL(t, raw, out)
	})
}
