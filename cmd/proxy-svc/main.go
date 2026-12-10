// proxy-svc 部署在各公司物理服务器上，只处理本公司在配置中固定的 COMPANY_ID。
// 中心服务不持有 Apple 私钥，凭证文件只在本机读写。
//
// 运行方式（前台进程，由 systemd 等外部进程管理器托管）：
//
//	proxy-svc -gf.gcfg.file=config.yaml              启动服务
//	proxy-svc put-key                                写入 HMAC 密钥（stdin 传 JSON）
//	proxy-svc put-storekit-key                       写入 StoreKit/ASC 凭证（stdin 传 JSON）
//
// 后台运行请用 Linux systemd unit（build/linux/systemd/proxy-svc.service），
// 程序本身不提供 -d/daemon/status/stop 等进程管理指令。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/cmd/proxy-svc/router"
	"proxy-svc/internal/consts"

	// 迭代4：只注册 proxy-svc 必需的 IAppleAgent，不再全量 import internal/logic，
	// 避免把中心基础设施（dao/crontab/finance/system 等）编译进物理机二进制。
	applecfg "proxy-svc/internal/applecfg"
	_ "proxy-svc/internal/logic/apple"
	"proxy-svc/internal/service"
	"proxy-svc/internal/util/logger"
)

const shutdownTimeout = 10 * time.Second

func main() {
	ctx := context.Background()

	// 子命令必须是第一个参数（GoFrame 的 -gf.gcfg.file 等参数原样留给它解析）。
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "put-key":
			runPutKey(ctx)
			return
		case "put-storekit-key":
			runPutStoreKitKey(ctx)
			return
		}
	}

	agent := service.AppleAgent()
	if err := agent.Startup(ctx); err != nil {
		logger.Fatalf("[AppleAgent] 启动失败: %v", err)
		return
	}
	// 本次新增：prod/docker 环境禁止关闭 HMAC 验签，避免误用 dev 配置导致物理机只靠 companyId 裸奔。
	if router.RequireHardened(ctx) && !agent.RequireSignature() {
		logger.Fatalf("[AppleAgent] 生产环境禁止关闭 HMAC 验签（apple.agent.hmac.require=false）")
		return
	}
	handler, err := router.InitRouter()
	if err != nil {
		logger.Fatalf("[AppleAgent] 初始化 HTTP 处理器失败: %v", err)
		return
	}
	tlsConfig, err := router.LoadServerTLSConfig(ctx)
	if err != nil {
		logger.Fatalf("[AppleAgent] 加载 TLS 配置失败: %v", err)
		return
	}
	// TLS 模式下由 HTTP 中间件按路径强制客户端证书：healthz 放行，invoke 必须带已验证证书。
	// 明文调试模式不包装，避免拒绝所有请求。
	if tlsConfig != nil {
		handler = router.RequireClientCert(handler)
	}

	port := applecfg.GetConfigString(ctx, consts.AppleAgentPortConfigKey, consts.AppleAgentDefaultPort)
	srv := &http.Server{
		Addr:      port,
		Handler:   handler,
		TLSConfig: tlsConfig,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Infof("[AppleAgent] proxy-svc starting: companyId=%d addr=%s tls=%t hmac=%t",
			agent.CompanyId(), port, tlsConfig != nil, agent.RequireSignature())
		if tlsConfig != nil {
			errCh <- srv.ListenAndServeTLS("", "")
		} else {
			errCh <- srv.ListenAndServe()
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-quit:
		logger.Infof("[AppleAgent] 收到退出信号 %s，准备停止服务", sig)
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			logger.Fatalf("[AppleAgent] HTTP 服务异常退出: %v", err)
			return
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Errorf("[AppleAgent] 优雅退出失败: %v", err)
	}
	logger.Info("[AppleAgent] proxy-svc stopped")
}

// cliCompanyId 返回 CLI 子命令实际使用的公司 ID（此时 Startup 未执行）。
func cliCompanyId(ctx context.Context, agent service.IAppleAgent) int {
	if id := agent.CompanyId(); id > 0 {
		return id
	}
	return applecfg.GetConfigInt(ctx, consts.AppleAgentCompanyIdConfigKey, 0)
}

// validateKeyIdCompany 在 put-key 写入前校验 keyId 中携带的公司 ID 与本机配置一致。
// 本次新增：防止把中心为其他公司生成的 keyId/secret 写到默认 companyId=1 的物理机，
// 避免覆盖本机 active 密钥并造成跨公司越权风险；keyId 格式不符合中心生成规则时同样拒绝。
func validateKeyIdCompany(keyId string, companyId int) error {
	keyId = strings.TrimSpace(keyId)
	if keyId == "" {
		return fmt.Errorf("key_id is required")
	}
	rest := strings.TrimPrefix(keyId, consts.AppleAgentKeyIdCompanyPrefix)
	if rest == keyId {
		return fmt.Errorf("unexpected key_id format: %q", keyId)
	}
	idx := strings.IndexByte(rest, '-')
	if idx <= 0 {
		return fmt.Errorf("unexpected key_id format: %q", keyId)
	}
	id, err := strconv.Atoi(rest[:idx])
	if err != nil || id <= 0 {
		return fmt.Errorf("unexpected company id in key_id: %q", keyId)
	}
	if id != companyId {
		return fmt.Errorf("key_id company mismatch: key_id=%s belongs to company %d, local config companyId=%d; refusing to write", keyId, id, companyId)
	}
	return nil
}

// runPutKey 从标准输入读取 admin 页面生成的 keyId/secret，写入物理机本地密钥文件。
// 用法：echo '{"key_id":"...","secret":"..."}' | ./proxy-svc put-key
// secret 不经过命令行参数，避免留在 shell history / 进程列表。
// 本次新增：写入前校验本机证书公司 ID 与配置一致，防止 secret 落到配错公司的机器。
// 本次新增：写入前校验 keyId 携带的公司 ID 与配置一致，防止跨公司密钥错配覆盖本机 active 密钥。
func runPutKey(ctx context.Context) {
	keyFile := applecfg.GetConfigString(ctx, consts.AppleAgentKeyFileConfigKey, consts.AppleAgentDefaultKeyFile)
	var input struct {
		KeyId  string `json:"key_id"`
		Secret string `json:"secret"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		logger.Fatalf("[AppleAgent] 读取密钥 JSON 失败: %v", err)
		return
	}
	agent := service.AppleAgent()
	companyId := cliCompanyId(ctx, agent)
	// 本次新增：keyId 所属公司必须先于落盘校验，避免错误密钥覆盖本机当前生效密钥。
	if err := validateKeyIdCompany(input.KeyId, companyId); err != nil {
		logger.Fatalf("[AppleAgent] keyId 公司校验失败: %v", err)
		return
	}
	if err := router.ValidateMachineIdentity(ctx, companyId); err != nil {
		logger.Fatalf("[AppleAgent] 机器身份校验失败: %v", err)
		return
	}
	if err := agent.PutAgentKey(ctx, keyFile, input.KeyId, input.Secret); err != nil {
		logger.Fatalf("[AppleAgent] 写入本机密钥失败: %v", err)
		return
	}
	fmt.Printf("已写入 %s：companyId=%d keyId=%s\n", keyFile, companyId, input.KeyId)
}

// runPutStoreKitKey 从标准输入读取本机 StoreKit/ASC 凭证并写入本机凭证文件。
// 用法：echo '{"account_id":2,"purpose":"storekit","account_info":{...}}' | ./proxy-svc put-storekit-key
// 私钥不经过命令行参数，凭证只落在本机文件；运行期 agent 按 (companyId, purpose, developerAccountId) 加载。
// 本次调整：StoreKit/ASC 私钥归属开发者账号而非 App，入参由 app_id 改为 account_id，
// 与 AccountRef.LocalKey 的新键规则保持一致，避免 CLI 写入空键。
// 本次新增：写入前同样校验机器身份，Apple 私钥与 HMAC secret 遵循同一落盘约束。
func runPutStoreKitKey(ctx context.Context) {
	credentialFile := applecfg.GetConfigString(ctx, consts.AppleAgentCredentialFileConfigKey, consts.AppleAgentDefaultCredentialFile)
	var input struct {
		AccountId   int64           `json:"account_id"`
		Purpose     string          `json:"purpose"`
		AccountInfo json.RawMessage `json:"account_info"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		logger.Fatalf("[AppleAgent] 读取凭证 JSON 失败: %v", err)
		return
	}
	if input.AccountId <= 0 || len(input.AccountInfo) == 0 {
		logger.Fatalf("[AppleAgent] account_id 与 account_info 均为必填")
		return
	}
	purpose := strings.TrimSpace(input.Purpose)
	if purpose == "" {
		purpose = consts.PurposeStoreKit
	}
	ref := &appleapi.AccountRef{Purpose: purpose, AccountId: input.AccountId}
	agent := service.AppleAgent()
	companyId := cliCompanyId(ctx, agent)
	if err := router.ValidateMachineIdentity(ctx, companyId); err != nil {
		logger.Fatalf("[AppleAgent] 机器身份校验失败: %v", err)
		return
	}
	if err := agent.PutCredential(ctx, credentialFile, ref, string(input.AccountInfo)); err != nil {
		logger.Fatalf("[AppleAgent] 写入凭证失败: %v", err)
		return
	}
	fmt.Printf("已写入 %s：companyId=%d purpose=%s accountId=%d\n", credentialFile, companyId, purpose, input.AccountId)
}
