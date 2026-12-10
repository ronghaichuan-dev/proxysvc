package asa

import (
	"context"

	"proxy-svc/internal/logic/httpclient"
)

// directRuntime 是物理机 proxy-svc 专用 ASA 运行时：HTTP 直连 Apple，无任何第三方组件依赖。
type directRuntime struct{}

// NewDirectRuntime 构造直连运行时。
func NewDirectRuntime() *directRuntime {
	return &directRuntime{}
}

// NewHTTPClient 创建直连 Apple 的 HTTP 客户端。
func (r *directRuntime) NewHTTPClient(_ context.Context, _ int, opts httpclient.ClientOptions) (*httpclient.HTTPClient, error) {
	return httpclient.NewCheckClient(opts)
}

// InstallDirectRuntime 把直连运行时注入 asa 适配器，必须在物理机处理请求前调用一次。
func InstallDirectRuntime() {
	SetRuntime(NewDirectRuntime())
}
