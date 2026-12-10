package asa

import (
	"strings"
	"testing"

	"proxy-svc/internal/consts"
)

// TestASACampaignManagementAPIBaseURL 验证 ASA 请求已统一指向 Apple Ads Platform API 1.0。
func TestASACampaignManagementAPIBaseURL(t *testing.T) {
	if got, want := asaCampaignManagementAPIURL("/campaigns/find"), "https://api.ads.apple.com/v1/campaigns/find"; got != want {
		t.Fatalf("asaCampaignManagementAPIURL() = %q, want %q", got, want)
	}
	if !strings.HasPrefix(consts.AppleAdsPlatformAPIBaseURL, "https://api.ads.apple.com/v1/") {
		t.Fatalf("unexpected Platform API base URL: %q", consts.AppleAdsPlatformAPIBaseURL)
	}
}
