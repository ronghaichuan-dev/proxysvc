package apple

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/adapter"
	"proxy-svc/internal/adapter/appleclient"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
)

// stubAdapter 只用于满足 NewDispatcher 的非空校验；订阅状态路径不会调用它。
type stubAdapter struct{ adapter.AdPlatformAdapter }

type memCredentialStore struct {
	data map[string]string
}

func (s *memCredentialStore) Put(_ context.Context, companyId int, ref *appleapi.AccountRef, accountInfo string) error {
	s.data[contract.LocalKey(ref, companyId)] = accountInfo
	return nil
}

func (s *memCredentialStore) Get(_ context.Context, companyId int, ref *appleapi.AccountRef) (string, error) {
	v, ok := s.data[contract.LocalKey(ref, companyId)]
	if !ok {
		return "", errors.New("credential not found")
	}
	return v, nil
}

func (s *memCredentialStore) Delete(_ context.Context, companyId int, ref *appleapi.AccountRef) error {
	delete(s.data, contract.LocalKey(ref, companyId))
	return nil
}

func (s *memCredentialStore) List(context.Context, int) ([]*appleapi.CredentialSummary, error) {
	return nil, nil
}

type fakeAppleServer struct{ calls int }

func (f *fakeAppleServer) GetAttributionInfo(context.Context, string, int) (*appleapi.AppleAttributionInfoResponse, string, error) {
	return nil, "", nil
}

func (f *fakeAppleServer) GetAllSubscriptionStatuses(context.Context, string, string, string) (*appleapi.AppleSubscriptionStatusResult, error) {
	f.calls++
	return nil, errors.New("local AppleServer must not be used for subscription status on agent")
}

type fakeStoreKitQuerier struct {
	calls  int
	cfg    appleclient.StoreKitAccountConfig
	txn    string
	env    string
	result *appleapi.AppleSubscriptionStatusResult
}

func (f *fakeStoreKitQuerier) fn() storeKitFn {
	return func(_ context.Context, cfg appleclient.StoreKitAccountConfig, txn, env string) (*appleapi.AppleSubscriptionStatusResult, error) {
		f.calls++
		f.cfg, f.txn, f.env = cfg, txn, env
		return f.result, nil
	}
}

func newSubscriptionDispatcher(t *testing.T, store contract.CredentialStore) (*Dispatcher, *fakeAppleServer, *fakeStoreKitQuerier) {
	t.Helper()
	local := &fakeAppleServer{}
	d, err := NewDispatcher(7, &stubAdapter{}, local, nil, nil, store)
	if err != nil {
		t.Fatalf("NewDispatcher failed: %v", err)
	}
	q := &fakeStoreKitQuerier{result: &appleapi.AppleSubscriptionStatusResult{Response: &appleapi.SubscriptionStatusResponse{Environment: "Sandbox"}}}
	d.SetStoreKitFn(q.fn())
	return d, local, q
}

// TestSubscriptionStatusUsesLocalCredential 验证 agent 用 (companyId, storekit, developerAccountId)
// 从本机加载凭证，并且不再调用会查中心库的本地 sAppleServer。
func TestSubscriptionStatusUsesLocalCredential(t *testing.T) {
	ctx := context.Background()
	store := &memCredentialStore{data: map[string]string{}}
	ref := &appleapi.AccountRef{Purpose: consts.PurposeStoreKit, AccountId: 42}
	if err := store.Put(ctx, 7, ref, `{"issuer_id":"issuer-7","key_id":"key-7","private_key":"local-private"}`); err != nil {
		t.Fatalf("put credential: %v", err)
	}
	d, local, q := newSubscriptionDispatcher(t, store)

	req, err := contract.NewRequest(consts.MethodGetAllSubscriptionStatuses, 7, ref, &appleapi.Payload{
		AppId:         "com.example.app",
		BundleId:      "com.example.bundle",
		TransactionId: "txn-1",
		Environment:   "sandbox",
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
	if q.calls != 1 {
		t.Fatalf("storekit querier calls=%d, want 1", q.calls)
	}
	if q.cfg.IssuerID != "issuer-7" || q.cfg.KeyID != "key-7" || q.cfg.PrivateKey != "local-private" {
		t.Fatalf("cfg = %#v, want local credential values", q.cfg)
	}
	if q.cfg.BundleID != "com.example.bundle" {
		t.Fatalf("bundleID = %q, want payload bundle_id", q.cfg.BundleID)
	}
	if q.txn != "txn-1" || q.env != "sandbox" {
		t.Fatalf("txn=%q env=%q, want txn-1/sandbox", q.txn, q.env)
	}
	if local.calls != 0 {
		t.Fatalf("local AppleServer was called %d times", local.calls)
	}
}

// TestSubscriptionStatusWithoutLocalCredentialFailsExplicitly 验证本机没有 StoreKit 凭证时显式失败，
// 不回退到会查中心库的本地实现。
func TestSubscriptionStatusWithoutLocalCredentialFailsExplicitly(t *testing.T) {
	store := &memCredentialStore{data: map[string]string{}}
	d, local, q := newSubscriptionDispatcher(t, store)
	req, err := contract.NewRequest(consts.MethodGetAllSubscriptionStatuses, 7,
		&appleapi.AccountRef{Purpose: consts.PurposeStoreKit, AccountId: 99}, &appleapi.Payload{
			AppId: "com.example.missing", TransactionId: "txn-2",
		}, "")
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	resp, err := d.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if resp.Code != consts.ErrAuthExpired {
		t.Fatalf("code=%q, want %q (message=%s)", resp.Code, consts.ErrAuthExpired, resp.Message)
	}
	if q.calls != 0 || local.calls != 0 {
		t.Fatalf("querier calls=%d local calls=%d, want 0", q.calls, local.calls)
	}
}

// TestSubscriptionStatusHonorsExplicitRef 验证中心显式带 StoreKit AccountRef 时按 ref 定位本机凭证。
func TestSubscriptionStatusHonorsExplicitRef(t *testing.T) {
	ctx := context.Background()
	store := &memCredentialStore{data: map[string]string{}}
	ref := &appleapi.AccountRef{Purpose: consts.PurposeStoreKit, AccountId: 43, KeyId: "key-explicit"}
	if err := store.Put(ctx, 7, ref, `{"issuer_id":"issuer-explicit","key_id":"key-explicit","private_key":"local-private"}`); err != nil {
		t.Fatalf("put credential: %v", err)
	}
	d, _, q := newSubscriptionDispatcher(t, store)
	req, err := contract.NewRequest(consts.MethodGetAllSubscriptionStatuses, 7, ref, &appleapi.Payload{
		AppId: "explicit-app", TransactionId: "txn-3", Environment: "production",
	}, "")
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	resp, err := d.Handle(ctx, req)
	if err != nil || resp.Code != "" {
		t.Fatalf("Handle resp=%+v err=%v", resp, err)
	}
	if q.calls != 1 || q.cfg.IssuerID != "issuer-explicit" || q.env != "production" {
		t.Fatalf("querier calls=%d cfg=%#v env=%q", q.calls, q.cfg, q.env)
	}
}

// TestSanitizeApplePayloadForLog 验证请求参数日志保留普通参数，同时脱敏私钥/secret/token。
func TestSanitizeApplePayloadForLog(t *testing.T) {
	raw := json.RawMessage(`{
		"campaign_id":"campaign-1",
		"token":"attribution-token-should-not-log",
		"account_info":"{\"private_key\":\"private-should-not-log\"}",
		"secret":"hmac-secret-should-not-log",
		"req":{"name":"keep-me","client_secret":"nested-secret-should-not-log"},
		"opts":{"limit":10}
	}`)
	got := sanitizeApplePayloadForLog(raw)

	for _, want := range []string{`"campaign_id":"campaign-1"`, `"name":"keep-me"`, `"limit":10`, `<redacted>`} {
		if !strings.Contains(got, want) {
			t.Fatalf("sanitized payload=%s, want contains %q", got, want)
		}
	}
	for _, leaked := range []string{
		"attribution-token-should-not-log",
		"private-should-not-log",
		"hmac-secret-should-not-log",
		"nested-secret-should-not-log",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("sanitized payload=%s, leaked %q", got, leaked)
		}
	}

	if got := sanitizeApplePayloadForLog(json.RawMessage(`{invalid`)); got != "<invalid-json>" {
		t.Fatalf("invalid payload log=%q, want <invalid-json>", got)
	}
}
