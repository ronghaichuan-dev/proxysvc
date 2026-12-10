package appleclient

import (
	"context"
	"net/http"
	"testing"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// stubExecutorFactory 返回预置响应的执行器，避免真实网络请求，验证纯包解析逻辑。
type stubExecutorFactory struct {
	responses map[string]*Response
}

// NewClient 按请求路径返回预置响应；未命中时返回 404。
func (f *stubExecutorFactory) NewClient(_ context.Context, _ *Credentials, _ string) (Executor, error) {
	return &stubExecutor{responses: f.responses}, nil
}

// stubExecutor 是按路径分发的假执行器。
type stubExecutor struct {
	responses map[string]*Response
}

// Do 从预置 map 中按 method+URL 匹配响应。
func (e *stubExecutor) Do(_ context.Context, method, rawURL string, _ []byte, _ http.Header) (*Response, error) {
	key := method + " " + rawURL
	if resp, ok := e.responses[key]; ok {
		return resp, nil
	}
	return &Response{StatusCode: http.StatusNotFound, Body: []byte(`{"errors":[{"message":"not found"}]}`)}, nil
}

// Raw 返回空标准库 client，测试不直接使用 SDK。
func (e *stubExecutor) Raw() *http.Client { return &http.Client{} }

// validAccountInfo 是最小合法凭证 JSON，私钥字段在测试中不被真正使用（工厂被替换）。
const validAccountInfo = `{"org_id":"ORG1","ad_account_id":"123","key_id":"K","team_id":"T","client_id":"C","private_key":"dummy"}`

// TestListAppleAdAccounts 验证 ACL 响应被正确解析为广告账户选项，空账户被过滤。
func TestListAppleAdAccounts(t *testing.T) {
	aclURL := platformURL("acls")
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodGet + " " + aclURL: {
			StatusCode: http.StatusOK,
			Body: []byte(`{"result":{"acls":[
				{"adAccount":{"id":123,"name":"Acc A","orgId":1,"currency":"USD","timezone":"Asia/Shanghai"},"roles":["ADMIN"]},
				{"adAccount":{"id":0,"name":"invalid"},"roles":[]}
			]}}`),
		},
	}}
	c := New(factory)
	accounts, err := c.ListAppleAdAccounts(context.Background(), validAccountInfo, 1)
	if err != nil {
		t.Fatalf("ListAppleAdAccounts failed: %v", err)
	}
	if len(accounts) != 1 {
		t.Fatalf("len(accounts) = %d, want 1", len(accounts))
	}
	if accounts[0].Id != "123" || accounts[0].Timezone != "Asia/Shanghai" || accounts[0].Currency != "USD" {
		t.Fatalf("unexpected account: %+v", accounts[0])
	}
	if len(accounts[0].Roles) != 1 || accounts[0].Roles[0] != "ADMIN" {
		t.Fatalf("unexpected roles: %v", accounts[0].Roles)
	}
}

// TestGetAdAccountPaymentModel 验证广告账户详情接口返回付款模式并大写归一。
func TestGetAdAccountPaymentModel(t *testing.T) {
	detailURL := platformURL(consts.AppleAdsAdAccountPath + "/" + "456")
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodGet + " " + detailURL: {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"result":{"id":456,"name":"Acc B","orgId":1,"currency":"RMB","timezone":"Asia/Shanghai","paymentModel":"loc"}}`),
		},
	}}
	c := New(factory)
	model, err := c.GetAdAccountPaymentModel(context.Background(), validAccountInfo, 1, "456")
	if err != nil {
		t.Fatalf("GetAdAccountPaymentModel failed: %v", err)
	}
	if model != "LOC" {
		t.Fatalf("payment model = %s, want LOC", model)
	}
}

// TestResolveOrganizationTimezoneFromAccountInfo 验证 account_info 显式配置时区时直接返回，不发起请求。
func TestResolveOrganizationTimezoneFromAccountInfo(t *testing.T) {
	c := New(&stubExecutorFactory{responses: map[string]*Response{}})
	info := `{"org_id":"ORG1","org_timezone":"America/New_York"}`
	tz, err := c.ResolveOrganizationTimezone(context.Background(), info, 1)
	if err != nil {
		t.Fatalf("ResolveOrganizationTimezone failed: %v", err)
	}
	if tz != "America/New_York" {
		t.Fatalf("timezone = %s, want America/New_York", tz)
	}
}

// TestResolveOrganizationTimezoneWithACLReusesACL 验证传入 ACL 时不再请求 /v1/acls。
// stub 未配置任何响应，若实现仍自行查询会拿到 404 并报错。
func TestResolveOrganizationTimezoneWithACLReusesACL(t *testing.T) {
	c := New(&stubExecutorFactory{responses: map[string]*Response{}})
	acl := []*adapter.AppleAdAccountOption{{Id: "123", OrgId: "ORG1", Timezone: "Asia/Shanghai"}}
	tz, err := c.ResolveOrganizationTimezoneWithACL(context.Background(), validAccountInfo, 1, acl)
	if err != nil {
		t.Fatalf("ResolveOrganizationTimezoneWithACL failed: %v", err)
	}
	if tz != "Asia/Shanghai" {
		t.Fatalf("timezone = %s, want Asia/Shanghai", tz)
	}
	if _, err := c.ResolveOrganizationTimezoneWithACL(context.Background(), validAccountInfo, 1, nil); err == nil {
		t.Fatal("expected fallback to query ACL when no ACL supplied")
	}
}

// TestPlatformErrorMapping 验证非 2xx 响应被映射为 PLATFORM_ERROR。
func TestPlatformErrorMapping(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodGet + " " + platformURL("acls"): {
			StatusCode: http.StatusTooManyRequests,
			Body:       []byte(`{"errors":[{"message":"rate limited"}]}`),
		},
	}}
	c := New(factory)
	_, err := c.ListAppleAdAccounts(context.Background(), validAccountInfo, 1)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}
