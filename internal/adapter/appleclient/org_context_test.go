package appleclient

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// headerCaptureTransport 捕获最后一次请求的 X-AP-Context，用于断言鉴权 transport 的 header 决策。
type headerCaptureTransport struct {
	contextValue string
}

// RoundTrip 记录请求头并返回空响应，不发起真实网络调用。
func (h *headerCaptureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h.contextValue = req.Header.Get("X-AP-Context")
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
}

// TestRequestNeedsAppleAdsOrgContext 验证只有携带非空预算订单的广告系列创建请求需要组织级上下文。
func TestRequestNeedsAppleAdsOrgContext(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		want   bool
	}{
		{"创建且带预算订单", http.MethodPost, "campaigns", `{"sharedBudgets":[{"budgetId":123}]}`, true},
		{"创建但预算订单为空数组", http.MethodPost, "campaigns", `{"sharedBudgets":[]}`, false},
		{"创建但无预算订单", http.MethodPost, "campaigns", `{"name":"c"}`, false},
		{"创建路径带斜杠", http.MethodPost, "campaigns/", `{"sharedBudgets":[{"budgetId":123}]}`, true},
		{"非 POST 方法", http.MethodPut, "campaigns", `{"sharedBudgets":[{"budgetId":123}]}`, false},
		{"非创建路径", http.MethodPost, "campaigns/123", `{"sharedBudgets":[{"budgetId":123}]}`, false},
		{"非法请求体", http.MethodPost, "campaigns", `{`, false},
		{"空请求体", http.MethodPost, "campaigns", ``, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := requestNeedsAppleAdsOrgContext(tc.method, tc.path, []byte(tc.body))
			if got != tc.want {
				t.Fatalf("requestNeedsAppleAdsOrgContext()=%v, want %v", got, tc.want)
			}
		})
	}
}

// TestAppleAdsOrgContextMarker 验证组织级上下文标记只在打标记的 context 上生效。
func TestAppleAdsOrgContextMarker(t *testing.T) {
	base := context.Background()
	if isAppleAdsOrgContext(base) {
		t.Fatal("background context should not be org context")
	}
	marked := withAppleAdsOrgContext(base)
	if !isAppleAdsOrgContext(marked) {
		t.Fatal("marked context should be org context")
	}
	if isAppleAdsOrgContext(base) {
		t.Fatal("withAppleAdsOrgContext must not mutate original context")
	}
}

// TestAuthTransportContextHeader 验证鉴权 transport 对组织级请求省略 X-AP-Context，其余请求注入 adAccountId。
func TestAuthTransportContextHeader(t *testing.T) {
	capture := &headerCaptureTransport{}
	transport := &authTransport{
		adAccountID:          "123456",
		accessToken:          "cached-token",
		accessTokenExpiresAt: time.Now().Add(time.Hour),
		transport:            capture,
	}
	request := func(ctx context.Context, url string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip failed: %v", err)
		}
		resp.Body.Close()
	}

	request(context.Background(), constsPlatformCampaignURL())
	if capture.contextValue != "adAccountId=123456" {
		t.Fatalf("normal request context=%q, want adAccountId=123456", capture.contextValue)
	}

	request(withAppleAdsOrgContext(context.Background()), constsPlatformCampaignURL())
	if capture.contextValue != "" {
		t.Fatalf("org request context=%q, want empty", capture.contextValue)
	}

	request(context.Background(), constsPlatformACLURL())
	if capture.contextValue != "" {
		t.Fatalf("ACL request context=%q, want empty", capture.contextValue)
	}
}

// constsPlatformCampaignURL 返回 Platform API 创建广告系列地址，供测试构造请求。
func constsPlatformCampaignURL() string {
	return "https://api.ads.apple.com/v1/campaigns"
}

// constsPlatformACLURL 返回 Platform API ACL 地址，供测试构造无需账户上下文的请求。
func constsPlatformACLURL() string {
	return "https://api.ads.apple.com/v1/acls"
}
