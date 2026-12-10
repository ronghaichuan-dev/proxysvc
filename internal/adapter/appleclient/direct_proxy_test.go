package appleclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"testing"
	"time"
)

// testECPEM 生成一个临时 EC 私钥 PEM，仅供解析测试使用。
func testECPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

// TestNewDirectHTTPClientDisablesProxy 验证统一直连客户端显式禁用代理：
// 即使进程设置了 HTTP_PROXY 环境变量，transport.Proxy 仍为 nil，请求不会走环境代理。
func TestNewDirectHTTPClientDisablesProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")

	client := newDirectHTTPClient(5 * time.Second)
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("expected Proxy to be explicitly nil (no env proxy), got non-nil")
	}
	if client.Timeout != 5*time.Second {
		t.Fatalf("unexpected timeout: %v", client.Timeout)
	}
}

// TestDirectASAHTTPClientDisablesProxy 验证 Apple Ads 鉴权客户端（含 token 端点）
// 的底层 transport 同样显式禁用代理。
func TestDirectASAHTTPClientDisablesProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")

	creds := &Credentials{OrgID: "ORG", KeyID: "KEY", TeamID: "TEAM", ClientID: "CLIENT", PrivateKey: testECPEM(t)}
	client, err := NewDirectASAHTTPClient(AuthConfig{
		OrgID: creds.OrgID, KeyID: creds.KeyID, TeamID: creds.TeamID,
		ClientID: creds.ClientID, PrivateKeyPEM: creds.PrivateKey,
		TokenLifetime: 20 * time.Minute, DialTimeout: time.Second, RequestTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewDirectASAHTTPClient failed: %v", err)
	}
	auth, ok := client.Transport.(*authTransport)
	if !ok {
		t.Fatalf("expected *authTransport, got %T", client.Transport)
	}
	base, ok := auth.transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", auth.transport)
	}
	if base.Proxy != nil {
		t.Fatal("expected ASA base transport Proxy to be explicitly nil")
	}
	tokenBase, ok := auth.tokenClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected token client *http.Transport, got %T", auth.tokenClient.Transport)
	}
	if tokenBase.Proxy != nil {
		t.Fatal("expected token client Proxy to be explicitly nil")
	}
}
