package consts

import "time"

// Apple 远程服务（proxy-svc）在物理服务器侧的配置常量。
// 注意：本服务的 COMPANY_ID 与凭证文件都必须在本机配置，不来自中心服务。
const (
	// AppleAgentCompanyIdConfigKey 本机固定公司 ID，必填且必须为正整数。
	AppleAgentCompanyIdConfigKey = "apple.agent.companyId"
	// AppleAgentPortConfigKey HTTP/HTTPS 监听地址，默认 :8843。
	AppleAgentPortConfigKey = "apple.agent.port"
	// AppleAgentCredentialFileConfigKey 本机凭证文件路径（0600 JSON）。
	AppleAgentCredentialFileConfigKey = "apple.agent.credentialFile"
	// AppleAgentKeyFileConfigKey 本机 HMAC 密钥文件路径（由 proxy-svc put-key 写入）。
	AppleAgentKeyFileConfigKey = "apple.agent.keyFile"
	// AppleAgentKeyMasterEnv 是中心加密公司密钥所用的主密钥环境变量名（base64 32 字节）。
	// 不写入 yaml：keyId/secret 由 admin 公司管理页生成，secret 加密落库。
	// AppleAgentKeyMasterARNEnv 是主密钥所在 Secrets Manager secret 的环境变量名。
	// 本次调整：与 DB_MASTER_USER_SECRET_ARN 一致，由部署契约传 ARN，程序运行时自行拉取密钥。
	// AppleAgentFileMasterEnv 是本机凭证/密钥文件加密主密钥环境变量名（base64 32 字节）。
	// 不写 yaml；未设置时保持旧明文模式并打印告警，配置错误时拒绝启动。
	AppleAgentFileMasterEnv = "APPLE_AGENT_FILE_MASTER_KEY"
	// AppleAgentHMACRequireConfigKey 是否强制校验 HMAC 签名，默认 true。
	AppleAgentHMACRequireConfigKey = "apple.agent.hmac.require"
	// AppleAgentTLSCertFileConfigKey 服务端证书 PEM 路径。
	AppleAgentTLSCertFileConfigKey = "apple.agent.tls.certFile"
	// AppleAgentTLSKeyFileConfigKey 服务端私钥 PEM 路径。
	AppleAgentTLSKeyFileConfigKey = "apple.agent.tls.keyFile"
	// AppleAgentTLSClientCAFileConfigKey 用于校验中心客户端证书的 CA PEM 路径。
	AppleAgentTLSClientCAFileConfigKey = "apple.agent.tls.clientCAFile"
	// ServerEnvConfigKey 运行环境标识，prod/docker 按生产标准强制 TLS 与 HMAC。
	ServerEnvConfigKey = "server.env"
	// ServerEnvProd 生产环境标识。
	ServerEnvProd = "prod"
	// ServerEnvDocker 容器部署环境标识，按生产同等待遇强制安全配置。
	ServerEnvDocker = "docker"
	// AppleAgentCertCompanyURIPrefix 服务端证书 SAN URI 中携带公司 ID 的前缀，形如 proxy-svc://company/1。
	AppleAgentCertCompanyURIPrefix = "proxy-svc://company/"
	// AppleAgentCertCompanyCNPrefix 服务端证书 CN 中携带公司 ID 的前缀，形如 proxy-svc-company-1。
	AppleAgentCertCompanyCNPrefix = "proxy-svc-company-"
	// AppleAgentKeyIdCompanyPrefix 中心生成的 agent keyId 前缀，形如 apple-agent-5-xxxxxxxx。
	// put-key 据此校验 keyId 所属公司与本机配置一致，避免跨公司密钥错配。
	AppleAgentKeyIdCompanyPrefix = "apple-agent-"

	// AppleAgentHMACMaxSkewSeconds 签名时间戳允许的最大时钟偏移（秒）。
	AppleAgentHMACMaxSkewSeconds = 300
	// AppleAgentNonceCacheTTL 防重放 nonce 缓存有效期。
	AppleAgentNonceCacheTTL = 6 * time.Minute
	// AppleAgentDefaultPort 默认监听端口。
	AppleAgentDefaultPort = ":8843"
	// AppleAgentDefaultCredentialFile 默认本机凭证文件。
	AppleAgentDefaultCredentialFile = "./data/apple_credentials.json"
	// AppleAgentDefaultKeyFile 默认本机鉴权密钥文件。
	AppleAgentDefaultKeyFile = "./data/apple_agent_keys.json"
)
