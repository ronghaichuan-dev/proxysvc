// ================================================================================
// proxy-svc agent 的服务定位器接口。
// 因当前环境无 gf cli，本文件按 service 包既有格式手工维护。
// ================================================================================

package service

import (
	"context"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/contract"
)

type (
	// IAppleAgent 是 proxy-svc 分发器的服务接口。
	// 上层（controller、服务入口）只通过本接口访问 logic/apple 的实现，
	// 不直接 import internal/logic/apple。
	IAppleAgent interface {
		// Startup 从本机配置初始化运行时依赖（公司 ID、凭证、密钥、适配器）。
		Startup(ctx context.Context) error
		// Handle 处理一个 RPC 信封请求。
		Handle(ctx context.Context, req *appleapi.Request) (*appleapi.Response, error)
		// CompanyId 返回本机固定的公司 ID。
		CompanyId() int
		// AgentKeyStore 返回本机密钥存储，供 HTTP 层验签。
		AgentKeyStore() contract.AgentKeyStore
		// RequireSignature 返回是否强制验签。
		RequireSignature() bool
		// PutAgentKey 把 admin 生成的 keyId/secret 写入本机密钥文件。
		PutAgentKey(ctx context.Context, path string, keyId, secret string) error
		// PutCredential 把凭证写入本机凭证文件（CLI 手工导入 StoreKit/ASC 凭证）。
		PutCredential(ctx context.Context, path string, ref *appleapi.AccountRef, accountInfo string) error
	}
)

var (
	localAppleAgent IAppleAgent
)

// AppleAgent 获取已注册的 agent 实现；未注册时直接 panic（与同包其他服务一致）。
func AppleAgent() IAppleAgent {
	if localAppleAgent == nil {
		panic("implement not found for interface IAppleAgent, forgot register?")
	}
	return localAppleAgent
}

// RegisterAppleAgent 注册 agent 实现，由 logic/apple 的 init() 调用。
func RegisterAppleAgent(i IAppleAgent) {
	localAppleAgent = i
}
