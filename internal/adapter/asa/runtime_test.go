package asa

import (
	"context"
	"testing"
	"time"

	"proxy-svc/internal/logic/httpclient"
)

// stubRuntime 记录方法是否被调用，用于验证注入切换。
type stubRuntime struct {
	httpCalls     int
	httpClient    *httpclient.HTTPClient
	httpClientErr error
}

func (s *stubRuntime) NewHTTPClient(context.Context, int, httpclient.ClientOptions) (*httpclient.HTTPClient, error) {
	s.httpCalls++
	return s.httpClient, s.httpClientErr
}

// TestRuntimeInjectionIsOneShot 验证 SetRuntime 仅在默认 runtime 时生效，
// 防止运行中替换导致并发请求使用不同基础设施。
func TestRuntimeInjectionIsOneShot(t *testing.T) {
	original := currentRuntime()
	t.Cleanup(func() {
		runtimeMu.Lock()
		runtime = original
		runtimeMu.Unlock()
	})

	first := &stubRuntime{}
	second := &stubRuntime{}
	SetRuntime(first)
	if currentRuntime() != first {
		t.Fatal("first SetRuntime should take effect")
	}
	SetRuntime(second)
	if currentRuntime() != first {
		t.Fatal("second SetRuntime should be ignored")
	}
}

// TestRuntimeHTTPRoute 验证 runtimeHTTPClient 路由到注入的直连 runtime。
func TestRuntimeHTTPRoute(t *testing.T) {
	original := currentRuntime()
	t.Cleanup(func() {
		runtimeMu.Lock()
		runtime = original
		runtimeMu.Unlock()
	})
	stub := &stubRuntime{httpClient: httpclient.NewHTTPClient(time.Second)}
	SetRuntime(stub)

	got, err := runtimeHTTPClient(context.Background(), 7, httpclient.ClientOptions{RequestTimeout: time.Second})
	if err != nil || got != stub.httpClient {
		t.Fatalf("runtimeHTTPClient got=%v err=%v, want injected client", got, err)
	}
	if stub.httpCalls != 1 {
		t.Fatalf("NewHTTPClient calls=%d, want 1", stub.httpCalls)
	}
}
