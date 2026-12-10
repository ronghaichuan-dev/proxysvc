package asa

import (
	"context"
	"sync"

	"proxy-svc/internal/logic/httpclient"
)

// Runtime 是 ASA 适配器依赖的 HTTP 客户端构造能力。
// proxy-svc 是纯服务项目，不连接 MySQL/Redis 等第三方组件，HTTP 始终直连 Apple。
type Runtime interface {
	// NewHTTPClient 创建直连 Apple 且带 Apple Ads 鉴权的 HTTP 客户端。
	NewHTTPClient(ctx context.Context, companyID int, opts httpclient.ClientOptions) (*httpclient.HTTPClient, error)
}

// defaultRuntime 使用本机配置构造直连客户端。
type defaultRuntime struct{}

// NewHTTPClient 创建直连 Apple 的客户端。
func (defaultRuntime) NewHTTPClient(ctx context.Context, companyID int, opts httpclient.ClientOptions) (*httpclient.HTTPClient, error) {
	return httpclient.NewCompanyClient(ctx, companyID, opts)
}

var (
	runtimeMu sync.RWMutex
	runtime   Runtime = defaultRuntime{}
)

// SetRuntime 替换 ASA 运行时。仅允许在服务启动阶段调用一次，重复调用直接忽略。
func SetRuntime(r Runtime) {
	if r == nil {
		return
	}
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	if _, ok := runtime.(defaultRuntime); !ok {
		return
	}
	runtime = r
}

// currentRuntime 返回当前运行时，读取时持读锁避免与启动期注入竞争。
func currentRuntime() Runtime {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return runtime
}

// runtimeHTTPClient 经当前运行时创建 HTTP 客户端。
func runtimeHTTPClient(ctx context.Context, companyID int, opts httpclient.ClientOptions) (*httpclient.HTTPClient, error) {
	return currentRuntime().NewHTTPClient(ctx, companyID, opts)
}
