package util

import (
	"testing"
	"time"

	"proxy-svc/internal/consts"
)

// TestNewDirectTransportResponseHeaderTimeout 验证直连传输层的默认与自定义响应头等待上限。
func TestNewDirectTransportResponseHeaderTimeout(t *testing.T) {
	defaultTransport := NewDirectTransport(0)
	if got, want := defaultTransport.ResponseHeaderTimeout, time.Duration(consts.DirectResponseHeaderTimeoutSeconds)*time.Second; got != want {
		t.Fatalf("default timeout = %v, want %v", got, want)
	}
	customTransport := NewDirectTransport(2 * time.Minute)
	if got, want := customTransport.ResponseHeaderTimeout, 2*time.Minute; got != want {
		t.Fatalf("custom timeout = %v, want %v", got, want)
	}
}
