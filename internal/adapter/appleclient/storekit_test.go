package appleclient

import (
	"strings"
	"testing"
)

// TestParseStoreKitAccountConfig 验证本机凭证 JSON 解析，兼容 app_store_server_api 嵌套与顶层旧字段。
func TestParseStoreKitAccountConfig(t *testing.T) {
	raw := `{"issuer_id":"iss-1","key_id":"kid-1","private_key":"pk-1","app_store_server_api":{"issuer_id":"iss-2","key_id":"kid-2","private_key":"pk-2"}}`
	cfg, err := ParseStoreKitAccountConfig(raw)
	if err != nil {
		t.Fatalf("ParseStoreKitAccountConfig failed: %v", err)
	}
	if cfg.IssuerID != "iss-2" || cfg.KeyID != "kid-2" || cfg.PrivateKey != "pk-2" {
		t.Fatalf("nested config not preferred: %+v", cfg)
	}
}

// TestParseStoreKitAccountConfigMissing 验证缺失字段时报错。
func TestParseStoreKitAccountConfigMissing(t *testing.T) {
	if _, err := ParseStoreKitAccountConfig(`{"issuer_id":"iss"}`); err == nil {
		t.Fatal("expected error for missing key_id/private_key")
	}
}

// TestParseAppleASCAccountConfigPure 验证产品页 ASC 凭证解析（纯包版本）兼容 app_store_connect_api 嵌套。
func TestParseAppleASCAccountConfigPure(t *testing.T) {
	raw := `{"app_store_connect_api":{"issuer_id":"iss-asc","key_id":"kid-asc","private_key":"pk-asc"}}`
	cfg, err := parseAppleASCAccountConfig(raw)
	if err != nil {
		t.Fatalf("parseAppleASCAccountConfig failed: %v", err)
	}
	if cfg.IssuerID != "iss-asc" || cfg.KeyID != "kid-asc" {
		t.Fatalf("unexpected asc config: %+v", cfg)
	}
}

// TestNormalizeAppleAttributionToken 验证归因 token 的 BOM/引号/空白归一化。
func TestNormalizeAppleAttributionToken(t *testing.T) {
	cases := []struct{ in, want string }{
		{`  token-1  `, "token-1"},
		{`"token-2"`, "token-2"},
		{"\ufefftoken-3\ufeff", "token-3"},
	}
	for _, c := range cases {
		if got := normalizeAppleAttributionToken(c.in); got != c.want {
			t.Fatalf("normalize(%q)=%q, want %q", c.in, got, c.want)
		}
	}
	if got := normalizeAppleAttributionToken("   "); strings.TrimSpace(got) != "" {
		t.Fatalf("blank token normalized to %q", got)
	}
}
