package consts

// Apple 远程服务（proxy-svc）相关常量。
// proxy-svc 部署在各公司物理服务器，中心服务通过 HTTPS 调用；本文件只定义常量，不定义函数。
const (
	// AppleRemoteEndpointsConfigKey companyId -> 物理机 HTTPS 端点映射，键为十进制 companyId 字符串。
	// AppleRemoteTimeoutConfigKey 单次远程调用超时（time.ParseDuration 格式）。
	// AppleRemoteInvokePath 中心调用 proxy-svc 的统一信封端点路径。
	AppleRemoteInvokePath = "/apple/invoke"
	// AppleRemoteHealthPath proxy-svc 健康检查端点路径。
	AppleRemoteHealthPath = "/apple/health"

	// AppleRemoteTLSClientCertConfigKey mTLS 客户端证书文件路径（PEM）。
	// AppleRemoteTLSClientKeyConfigKey mTLS 客户端私钥文件路径（PEM）。
	// AppleRemoteTLSCAConfigKey 校验物理机服务端证书的 CA 文件路径（PEM）；为空则使用系统根证书。
	// AppleRemoteTLSServerNameConfigKey 校验证书时的预期服务端名称（SNI），CA 私有签发时使用。

	// AppleRemoteMaxRetries 网络层最大重试次数（仅对幂等写操作与读操作重试）。
	// AppleRemoteDefaultTimeoutSeconds 默认单次调用超时秒数。
	// 报表类调用（campaign→adgroup→keyword 串行拉取）可能超过 30s，与 AdSyncRequestTimeoutSeconds 对齐到 120s。
	// AppleRemoteRetryBaseMillis 指数退避基准毫秒数。

	// HeaderAppleRemoteTimestamp 请求签名时间戳 header（Unix 秒）。
	HeaderAppleRemoteTimestamp = "X-Apple-Remote-Timestamp"
	// HeaderAppleRemoteNonce 请求签名随机数 header（防重放）。
	HeaderAppleRemoteNonce = "X-Apple-Remote-Nonce"
	// HeaderAppleRemoteSignature 请求签名 header（HMAC-SHA256 十六进制）。
	HeaderAppleRemoteSignature = "X-Apple-Remote-Signature"
	// HeaderAppleRemoteCompany 显式声明目标公司 ID，便于 agent 侧二次核对。
	HeaderAppleRemoteCompany = "X-Apple-Remote-Company"
	// HeaderAppleRemoteKeyId 声明本次签名使用的 keyId（非敏感），agent 按它加载本机 secret。
	HeaderAppleRemoteKeyId = "X-Apple-Remote-Key-Id"
	// ContentTypeApplicationJSON 信封内容类型。
	ContentTypeApplicationJSON = "application/json"
)
