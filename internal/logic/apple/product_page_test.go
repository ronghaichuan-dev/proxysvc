package apple

import (
	"context"
	"strings"
	"testing"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
)

// 本次清理：移除 fakeProductPageQuerier 中未参与断言的 companyId / developerAccountId 字段，
// 测试仍按 (companyId, purpose, developerAccountId) 的凭证键验证本机加载行为。
type fakeProductPageQuerier struct {
	calls       int
	accountInfo string
	appId       string
	pageId      string
}

func (f *fakeProductPageQuerier) fn() productPagesFn {
	return func(_ context.Context, accountInfo, appId, productPageId string) (*appleapi.AdsAppleCustomProductPageListRes, error) {
		f.calls++
		f.accountInfo, f.appId, f.pageId = accountInfo, appId, productPageId
		return &appleapi.AdsAppleCustomProductPageListRes{Total: 1}, nil
	}
}

// TestProductPageUsesLocalCredential 验证 agent 按 (companyId, app_store_connect, developerAccountId)
// 从本机凭证加载，并且不再让私钥经过中心请求。
func TestProductPageUsesLocalCredential(t *testing.T) {
	ctx := context.Background()
	store := &memCredentialStore{data: map[string]string{}}
	ref := &appleapi.AccountRef{Purpose: consts.PurposeAppStoreConnect, AccountId: 42}
	const localCredential = `{"app_store_connect_api":{"issuer_id":"issuer-7","key_id":"key-7","private_key":"LOCAL_SECRET"}}`
	if err := store.Put(ctx, 7, ref, localCredential); err != nil {
		t.Fatalf("put credential: %v", err)
	}
	d, err := NewDispatcher(7, &stubAdapter{}, &fakeAppleServer{}, nil, nil, store)
	if err != nil {
		t.Fatalf("NewDispatcher failed: %v", err)
	}
	q := &fakeProductPageQuerier{}
	d.SetProductPagesFn(q.fn())

	req, err := contract.NewRequest(consts.MethodListAppleCustomProductPages, 7, ref, &appleapi.Payload{
		AppId:         "com.example.app",
		ProductPageId: "p1",
	}, "")
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	resp, err := d.Handle(ctx, req)
	if err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if resp.Code != "" {
		t.Fatalf("unexpected response code=%s message=%s", resp.Code, resp.Message)
	}
	if q.calls != 1 || q.appId != "com.example.app" || q.pageId != "p1" {
		t.Fatalf("unexpected querier call: %+v", q)
	}
	if !strings.Contains(q.accountInfo, "LOCAL_SECRET") {
		t.Fatalf("agent must load credential from local store: %q", q.accountInfo)
	}
}

// TestProductPageRejectsMissingCredential 缺本机凭证时显式失败，不回退中心库。
func TestProductPageRejectsMissingCredential(t *testing.T) {
	ctx := context.Background()
	store := &memCredentialStore{data: map[string]string{}}
	d, err := NewDispatcher(7, &stubAdapter{}, &fakeAppleServer{}, nil, nil, store)
	if err != nil {
		t.Fatalf("NewDispatcher failed: %v", err)
	}
	q := &fakeProductPageQuerier{}
	d.SetProductPagesFn(q.fn())
	req, err := contract.NewRequest(consts.MethodListAppleCustomProductPages, 7,
		&appleapi.AccountRef{Purpose: consts.PurposeAppStoreConnect, AccountId: 42},
		&appleapi.Payload{AppId: "com.example.app"}, "")
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	resp, err := d.Handle(ctx, req)
	if err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if resp.Code != consts.ErrAuthExpired {
		t.Fatalf("expected AUTH_EXPIRED, got code=%s message=%s", resp.Code, resp.Message)
	}
	if q.calls != 0 {
		t.Fatal("querier must not be called without local credential")
	}
}

// TestProductPageRejectsMissingAccountId 验证不带开发者账号主键时拒绝定位凭证，不做 appid 兜底。
func TestProductPageRejectsMissingAccountId(t *testing.T) {
	ctx := context.Background()
	store := &memCredentialStore{data: map[string]string{}}
	d, err := NewDispatcher(7, &stubAdapter{}, &fakeAppleServer{}, nil, nil, store)
	if err != nil {
		t.Fatalf("NewDispatcher failed: %v", err)
	}
	req, err := contract.NewRequest(consts.MethodListAppleCustomProductPages, 7,
		&appleapi.AccountRef{Purpose: consts.PurposeAppStoreConnect, AdAccountId: "com.example.app"},
		&appleapi.Payload{AppId: "com.example.app"}, "")
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	resp, err := d.Handle(ctx, req)
	if err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if resp.Code != consts.ErrAuthExpired {
		t.Fatalf("expected AUTH_EXPIRED, got code=%s message=%s", resp.Code, resp.Message)
	}
}
