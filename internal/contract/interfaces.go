package contract

import (
	"context"

	appleapi "proxy-svc/api/v1/apple"
)

// Method 是 RPC 方法名类型，值统一取自 internal/consts 的 Method* 常量。
type Method = string

// CredentialStore 是 agent 侧本地凭证存储抽象，由物理服务器上的实现注入。
// 中心永不实现此接口：凭证只在本机读写。
type CredentialStore interface {
	// Put 写入完整凭证(accountInfo JSON，含 private_key)，只在本机调用。
	Put(ctx context.Context, companyId int, ref *appleapi.AccountRef, accountInfo string) error
	// Get 加载完整凭证供本地适配器使用。
	Get(ctx context.Context, companyId int, ref *appleapi.AccountRef) (string, error)
	// Delete 删除本地凭证。
	Delete(ctx context.Context, companyId int, ref *appleapi.AccountRef) error
	// List 列出本机已配置的账号标识(非敏感)。
	List(ctx context.Context, companyId int) ([]*appleapi.CredentialSummary, error)
}

// AgentKeyStore 是 proxy-svc 本机 HMAC 密钥存储抽象。
// keyId/secret 由 admin 生成后在本机写入，不经过 yaml。
type AgentKeyStore interface {
	// Put 写入/替换本机当前生效的 keyId/secret。
	Put(ctx context.Context, companyId int, keyId, secret string) error
	// Resolve 按 keyId 读取 secret；不存在或公司不符时报错。
	Resolve(ctx context.Context, companyId int, keyId string) (string, error)
}

// Transport 是中心侧的远程调用抽象。
type Transport interface {
	Invoke(ctx context.Context, req *appleapi.Request) (*appleapi.Response, error)
}

// Handler 是 agent 侧的请求处理器抽象，由 dispatcher 实现。
type Handler interface {
	Handle(ctx context.Context, req *appleapi.Request) (*appleapi.Response, error)
}
