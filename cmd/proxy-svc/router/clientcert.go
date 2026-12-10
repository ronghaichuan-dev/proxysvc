package router

import (
	"net/http"

	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// RequireClientCert 在 HTTP 层强制校验客户端证书，仅豁免 /apple/health。
//
// 背景：TLS 握手发生在 HTTP 路径解析之前，tls.Config 无法按路径区分是否需要客户端证书。
// 因此 tls.go 使用 tls.VerifyClientCertIfGiven（提供了证书就校验 CA 链，不强制提供），
// 再由本中间件对除 healthz 以外的所有路径要求「已通过 TLS 层验证的客户端证书」。
//
// 效果：
//   - /apple/health：不带客户端证书即可访问，供探针/负载均衡健康检查；
//   - /apple/invoke：必须带由同一 clientCAFile 签发、且通过 CA 链校验的证书。
//
// 采用默认拒绝策略（除显式豁免路径外都要证书），将来新增端点自动受保护。
// 仅在 TLS 模式下安装；明文调试模式（tlsConfig==nil）不装此中间件。
func RequireClientCert(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == consts.AppleRemoteHealthPath {
			next.ServeHTTP(w, r)
			return
		}
		// VerifyClientCertIfGiven：带了证书且验证失败会在握手阶段就断开；
		// 能走到这里的非豁免请求若没有已验证证书，说明客户端未提供证书，直接拒绝。
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || len(r.TLS.VerifiedChains) == 0 {
			logger.Warnf("[AppleAgent] 拒绝无有效客户端证书的请求: method=%s path=%s remote=%s",
				r.Method, r.URL.Path, r.RemoteAddr)
			http.Error(w, "client certificate required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
