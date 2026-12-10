package util

import (
	"net/http"
	"time"

	"proxy-svc/internal/consts"
)

// NewDirectTransport 创建直连 Apple 的 HTTP 传输层。
// 响应头等待上限默认取配置值；报表类慢接口可显式传入更大的上限。
func NewDirectTransport(responseHeaderTimeout time.Duration) *http.Transport {
	if responseHeaderTimeout <= 0 {
		responseHeaderTimeout = time.Duration(consts.DirectResponseHeaderTimeoutSeconds) * time.Second
	}
	return &http.Transport{
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}
