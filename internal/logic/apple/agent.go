// Package apple 实现 proxy-svc（部署在公司物理机）的请求分发逻辑。
// 每台实例启动时绑定唯一 COMPANY_ID(必填不可变)，Handle 入口强校验请求的
// companyId 必须相等，不等则直接拒绝且不进入任何重试 —— 这是"一台服务器只处理一个公司"的核心锁。
package apple

import (
	"context"
	"fmt"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/adapter/appleclient"
	asaAdapter "proxy-svc/internal/adapter/asa"
	applecfg "proxy-svc/internal/applecfg"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
	"proxy-svc/internal/logic/apple/credentialstore"
	"proxy-svc/internal/service"
)

// sAppleAgent 是 IAppleAgent 的服务实现，内部持有真正的 Dispatcher。
// 通过 service 单例暴露，避免上层直接依赖本包。
type sAppleAgent struct {
	companyId        int
	requireSignature bool
	agentKeys        contract.AgentKeyStore
	dispatcher       *Dispatcher
}

// init 按项目规范在 logic 层注册服务单例。
func init() {
	service.RegisterAppleAgent(NewAppleAgent())
}

// NewAppleAgent 构造未初始化的 agent，运行时依赖由 Startup 注入。
func NewAppleAgent() *sAppleAgent {
	return &sAppleAgent{}
}

// Startup 从本机配置构造凭证存储、密钥存储、广告适配器与 Dispatcher。
func (s *sAppleAgent) Startup(ctx context.Context) error {
	companyId := applecfg.GetConfigInt(ctx, consts.AppleAgentCompanyIdConfigKey, 0)
	if companyId <= 0 {
		return fmt.Errorf("%s must be a positive integer", consts.AppleAgentCompanyIdConfigKey)
	}
	keyFile := applecfg.GetConfigString(ctx, consts.AppleAgentKeyFileConfigKey, consts.AppleAgentDefaultKeyFile)
	credentialFile := applecfg.GetConfigString(ctx, consts.AppleAgentCredentialFileConfigKey, consts.AppleAgentDefaultCredentialFile)
	requireSignature := applecfg.GetConfigBool(ctx, consts.AppleAgentHMACRequireConfigKey, true)

	keys, err := credentialstore.NewAgentKeyStore(keyFile)
	if err != nil {
		return fmt.Errorf("初始化本机鉴权密钥存储失败: %w", err)
	}
	store, err := credentialstore.NewFileStore(credentialFile)
	if err != nil {
		return fmt.Errorf("初始化本机凭证存储失败: %w", err)
	}
	// 直连 runtime 已从 appleclient 迁入 asa 包，使 appleclient 保持零中心依赖的纯包。
	// 迭代4：账号/广告/报表/图表/StoreKit/产品页/归因统一走 appleclient 纯包（零中心依赖）。
	// asa 适配器仅保留搜索词（ListSearchTerms/ListCampaignSearchTerms）这一有意例外：其链路含
	// 搜索词链路需要 Apple 市场份额报表与进程内缓存，InstallDirectRuntime 保证物理机直连 Apple。
	asaAdapter.InstallDirectRuntime()
	ads := asaAdapter.New()
	client := appleclient.New(appleclient.DirectFactory{})
	d, err := NewDispatcher(companyId, ads, nil, ads, ads, store)
	if err != nil {
		return fmt.Errorf("初始化分发器失败: %w", err)
	}
	d.SetAppleClient(client)
	d.SetAgentKeyStore(keys)

	s.companyId = companyId
	s.requireSignature = requireSignature
	s.agentKeys = keys
	s.dispatcher = d
	return nil
}

// Handle 实现 IAppleAgent：转发给 Dispatcher 处理 RPC 信封。
func (s *sAppleAgent) Handle(ctx context.Context, req *appleapi.Request) (*appleapi.Response, error) {
	if s.dispatcher == nil {
		return nil, fmt.Errorf("apple agent: not started")
	}
	return s.dispatcher.Handle(ctx, req)
}

// CompanyId 返回本机固定的公司 ID。
func (s *sAppleAgent) CompanyId() int { return s.companyId }

// AgentKeyStore 返回本机密钥存储，供 HTTP 层验签。
func (s *sAppleAgent) AgentKeyStore() contract.AgentKeyStore { return s.agentKeys }

// RequireSignature 返回是否强制验签。
func (s *sAppleAgent) RequireSignature() bool { return s.requireSignature }

// PutAgentKey 把 admin 生成的 keyId/secret 写入本机密钥文件。
func (s *sAppleAgent) PutAgentKey(ctx context.Context, path string, keyId, secret string) error {
	companyId := s.companyIdForCLI(ctx)
	if companyId <= 0 {
		return fmt.Errorf("%s must be a positive integer; run put-key with the same config as proxy-svc (e.g. -gf.gcfg.file=config.yaml)", consts.AppleAgentCompanyIdConfigKey)
	}
	store, err := credentialstore.NewAgentKeyStore(path)
	if err != nil {
		return err
	}
	return store.Put(ctx, companyId, keyId, secret)
}

// PutCredential 把凭证写入本机凭证文件。
func (s *sAppleAgent) PutCredential(ctx context.Context, path string, ref *appleapi.AccountRef, accountInfo string) error {
	companyId := s.companyIdForCLI(ctx)
	if companyId <= 0 {
		return fmt.Errorf("%s must be a positive integer; run put-storekit-key with the same config as proxy-svc (e.g. -gf.gcfg.file=config.yaml)", consts.AppleAgentCompanyIdConfigKey)
	}
	store, err := credentialstore.NewFileStore(path)
	if err != nil {
		return err
	}
	return store.Put(ctx, companyId, ref, accountInfo)
}

// companyIdForCLI 为 CLI 子命令读取本机公司 ID（此时 Startup 未执行）。
func (s *sAppleAgent) companyIdForCLI(ctx context.Context) int {
	if s.companyId > 0 {
		return s.companyId
	}
	return applecfg.GetConfigInt(ctx, consts.AppleAgentCompanyIdConfigKey, 0)
}
