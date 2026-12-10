package appleclient

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

// countingFactory 记录 NewClient 调用次数，用于验证执行器(连带 token)是否被复用。
type countingFactory struct {
	calls int32
	mu    sync.Mutex
	seen  []string
}

func (f *countingFactory) NewClient(_ context.Context, creds *Credentials, _ string) (Executor, error) {
	atomic.AddInt32(&f.calls, 1)
	f.mu.Lock()
	f.seen = append(f.seen, creds.OrgID+"/"+creds.KeyID)
	f.mu.Unlock()
	return NewDirectExecutor(&http.Client{}), nil
}

func (f *countingFactory) count() int32 { return atomic.LoadInt32(&f.calls) }

func testAccountInfo(orgID, keyID string) string {
	raw, _ := json.Marshal(map[string]any{
		"org_id": orgID, "key_id": keyID, "team_id": "TEAM", "client_id": "CLIENT",
		"private_key": "PRIVATE", "company_id": 1,
	})
	return string(raw)
}

// TestExecutorCacheReusesSameCredentials 验证同一凭证多次请求只构造一次执行器，
// 从而复用 authTransport 内缓存的 OAuth token。
func TestExecutorCacheReusesSameCredentials(t *testing.T) {
	factory := &countingFactory{}
	client := New(factory)
	ctx := context.Background()
	info := testAccountInfo("ORG1", "KEY1")

	for i := 0; i < 5; i++ {
		if _, _, err := client.newExecutor(ctx, info, "/v1/campaigns/query"); err != nil {
			t.Fatalf("newExecutor #%d failed: %v", i, err)
		}
	}
	if got := factory.count(); got != 1 {
		t.Fatalf("expected executor constructed once for same credentials, got %d", got)
	}
}

// TestExecutorCacheIsolatesDifferentCredentials 验证不同凭证各自构造执行器，互不串用 token。
func TestExecutorCacheIsolatesDifferentCredentials(t *testing.T) {
	factory := &countingFactory{}
	client := New(factory)
	ctx := context.Background()

	client.newExecutor(ctx, testAccountInfo("ORG1", "KEY1"), "")
	client.newExecutor(ctx, testAccountInfo("ORG2", "KEY2"), "")
	client.newExecutor(ctx, testAccountInfo("ORG1", "KEY1"), "")
	client.newExecutor(ctx, testAccountInfo("ORG2", "KEY3"), "")

	if got := factory.count(); got != 3 {
		t.Fatalf("expected 3 distinct executors for credential changes, got %d", got)
	}
}

// TestExecutorCacheConcurrentSafe 验证并发下同一凭证只构造一次执行器。
func TestExecutorCacheConcurrentSafe(t *testing.T) {
	factory := &countingFactory{}
	client := New(factory)
	info := testAccountInfo("ORG1", "KEY1")

	const workers = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, _, err := client.newExecutor(context.Background(), info, ""); err != nil {
				t.Errorf("newExecutor failed: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := factory.count(); got != 1 {
		t.Fatalf("expected exactly one executor under concurrency, got %d", got)
	}
}

// TestCredentialsFingerprintIgnoresDisplayFields 验证展示类字段变化不导致 token 缓存失效。
func TestCredentialsFingerprintIgnoresDisplayFields(t *testing.T) {
	base := &Credentials{OrgID: "O", AdAccountID: "A", KeyID: "K", TeamID: "T", ClientID: "C", PrivateKey: "P", CompanyID: 1}
	changed := *base
	changed.OrgTimezone = "Asia/Shanghai"
	changed.Currency = "USD"
	if credentialsFingerprint(base) != credentialsFingerprint(&changed) {
		t.Fatal("display-only fields must not change fingerprint")
	}
	changedCompany := *base
	changedCompany.CompanyID = 2
	if credentialsFingerprint(base) == credentialsFingerprint(&changedCompany) {
		t.Fatal("company id must change fingerprint")
	}
}
