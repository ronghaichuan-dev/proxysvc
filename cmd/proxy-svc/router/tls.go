package router

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"strconv"
	"strings"

	applecfg "proxy-svc/internal/applecfg"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// RequireHardened 判断当前环境是否必须启用 TLS 与 HMAC。
// prod/docker 为真实部署环境，任一安全项缺失都必须拒绝启动；dev/test 允许明文便于本机调试。
// 本次新增：避免误用 dev 配置启动生产进程时 companyId 成为唯一校验。
func RequireHardened(ctx context.Context) bool {
	env := strings.ToLower(strings.TrimSpace(applecfg.GetConfigString(ctx, consts.ServerEnvConfigKey, "")))
	return env == consts.ServerEnvProd || env == consts.ServerEnvDocker
}

// validateTLSFiles 校验服务端 TLS 三项配置是否完整。
// 本次新增：把强制规则抽成纯函数，便于单测覆盖 prod/docker 与 dev/test 两种行为，
// hardened=true 时三项缺一即报错，不再静默降级为明文 HTTP。
func validateTLSFiles(certFile, keyFile, clientCAFile string, hardened bool) error {
	if certFile == "" && keyFile == "" && clientCAFile == "" {
		if hardened {
			return fmt.Errorf("apple agent: TLS certFile/keyFile/clientCAFile are required in prod/docker environment")
		}
		return nil
	}
	if certFile == "" || keyFile == "" {
		return fmt.Errorf("apple agent: TLS certFile and keyFile must be configured together")
	}
	if clientCAFile == "" {
		return fmt.Errorf("apple agent: clientCAFile is required when TLS is enabled")
	}
	return nil
}

// LoadServerTLSConfig 从 apple.agent.tls.* 加载 proxy-svc 的服务端 TLS 配置。
//
// 一旦配置了服务端证书，就必须同时配置 clientCAFile，并强制校验中心客户端证书：
// 这样即使 HMAC 密钥泄露，物理机也只接受中心服务的客户端证书。
// 三者均未配置时返回 nil，仅用于本机开发/调试的明文 HTTP。
// 本次调整：prod/docker 环境三项缺一即报错，不再静默降级为明文 HTTP。
func LoadServerTLSConfig(ctx context.Context) (*tls.Config, error) {
	certFile := strings.TrimSpace(applecfg.GetConfigString(ctx, consts.AppleAgentTLSCertFileConfigKey, ""))
	keyFile := strings.TrimSpace(applecfg.GetConfigString(ctx, consts.AppleAgentTLSKeyFileConfigKey, ""))
	clientCAFile := strings.TrimSpace(applecfg.GetConfigString(ctx, consts.AppleAgentTLSClientCAFileConfigKey, ""))

	if err := validateTLSFiles(certFile, keyFile, clientCAFile, RequireHardened(ctx)); err != nil {
		return nil, err
	}
	if certFile == "" && keyFile == "" && clientCAFile == "" {
		return nil, nil
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("apple agent: load server cert failed: %w", err)
	}
	pem, err := os.ReadFile(clientCAFile)
	if err != nil {
		return nil, fmt.Errorf("apple agent: read client CA failed: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("apple agent: parse client CA failed: %s", clientCAFile)
	}
	// ClientAuth 用 VerifyClientCertIfGiven 而非 RequireAndVerifyClientCert：
	// 握手层对「提供了证书」的请求做完整 CA 链校验，但不强制每个连接都带证书，
	// 这样 /apple/health 可被不带证书的探针直接访问；业务端点 /apple/invoke
	// 的「必须带已验证证书」由 HTTP 层 requireClientCert 中间件强制执行。
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    pool,
	}, nil
}

// CompanyIdFromCert 从服务端证书提取 proxy-svc 绑定的公司 ID。
// 优先取 SAN URI proxy-svc://company/<id>，兼容 CN proxy-svc-company-<id>；均无有效正整数的 ID 时报错。
// 本次新增：证书是公司身份的硬件锚点，put-key 写密钥前据此核对机器归属。
func CompanyIdFromCert(cert *x509.Certificate) (int, error) {
	if cert == nil {
		return 0, fmt.Errorf("apple agent: certificate is nil")
	}
	for _, uri := range cert.URIs {
		if uri == nil {
			continue
		}
		s := uri.String()
		if !strings.HasPrefix(s, consts.AppleAgentCertCompanyURIPrefix) {
			continue
		}
		id, err := strconv.Atoi(strings.TrimPrefix(s, consts.AppleAgentCertCompanyURIPrefix))
		if err == nil && id > 0 {
			return id, nil
		}
	}
	cn := strings.TrimSpace(cert.Subject.CommonName)
	if strings.HasPrefix(cn, consts.AppleAgentCertCompanyCNPrefix) {
		id, err := strconv.Atoi(strings.TrimPrefix(cn, consts.AppleAgentCertCompanyCNPrefix))
		if err == nil && id > 0 {
			return id, nil
		}
	}
	return 0, fmt.Errorf("apple agent: cert must carry company id in SAN URI (%s<id>) or CN (%s<id>)",
		consts.AppleAgentCertCompanyURIPrefix, consts.AppleAgentCertCompanyCNPrefix)
}

// ValidateMachineIdentity 校验本机服务端证书携带的公司 ID 与 apple.agent.companyId 一致。
// 本次新增：put-key / put-storekit-key 写入前调用，防止把某公司的 HMAC secret 或 Apple 私钥写到配错公司的机器上。
// prod/docker 下证书缺失或不可解析直接拒绝；dev/test 下仅在证书存在且能解析出 ID 时强制比对。
func ValidateMachineIdentity(ctx context.Context, companyId int) error {
	certFile := strings.TrimSpace(applecfg.GetConfigString(ctx, consts.AppleAgentTLSCertFileConfigKey, ""))
	return validateMachineIdentity(certFile, companyId, RequireHardened(ctx))
}

// validateMachineIdentity 是机器身份校验的纯函数实现。
// 本次新增：从配置读取中剥离，便于单测覆盖证书缺失、解析失败、ID 不匹配与正常匹配四类场景。
func validateMachineIdentity(certFile string, companyId int, hardened bool) error {
	if companyId <= 0 {
		return fmt.Errorf("apple agent: companyId must be positive, got %d", companyId)
	}
	if certFile == "" {
		if hardened {
			return fmt.Errorf("apple agent: TLS certFile is required to validate machine identity in prod/docker environment")
		}
		logger.Warnf("[AppleAgent] 未配置服务端证书，跳过机器身份校验（仅允许本机调试）")
		return nil
	}
	pemData, err := os.ReadFile(certFile)
	if err != nil {
		return fmt.Errorf("apple agent: read server cert failed: %w", err)
	}
	block, _ := pem.Decode(pemData)
	if block == nil {
		return fmt.Errorf("apple agent: decode server cert failed: %s", certFile)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("apple agent: parse server cert failed: %w", err)
	}
	certCompanyId, err := CompanyIdFromCert(cert)
	if err != nil {
		if hardened {
			return err
		}
		logger.Warnf("[AppleAgent] 服务端证书缺少公司标识，跳过机器身份校验: %v", err)
		return nil
	}
	if certCompanyId != companyId {
		return fmt.Errorf("apple agent: machine identity mismatch: cert=%d config=%d, refusing to write keys", certCompanyId, companyId)
	}
	return nil
}
