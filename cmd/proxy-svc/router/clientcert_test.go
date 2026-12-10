package router

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRequireClientCert 验证 healthz 免客户端证书、其余路径必须带已验证证书。
func TestRequireClientCert(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	guard := RequireClientCert(next)

	// 已验证证书的 TLS 状态：PeerCertificates 非空且 VerifiedChains 非空。
	verified := &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{{}},
		VerifiedChains:   [][]*x509.Certificate{{{}}},
	}
	// 仅提供证书但未验证（VerifyClientCertIfGiven 下验证失败会在握手阶段断开，
	// 这里模拟异常状态，应同样拒绝）。
	unverified := &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{{}},
	}

	cases := []struct {
		name       string
		path       string
		tlsState   *tls.ConnectionState
		wantStatus int
	}{
		{name: "healthz without cert", path: "/apple/health", tlsState: nil, wantStatus: http.StatusOK},
		{name: "healthz with cert", path: "/apple/health", tlsState: verified, wantStatus: http.StatusOK},
		{name: "invoke without tls", path: "/apple/invoke", tlsState: nil, wantStatus: http.StatusForbidden},
		{name: "invoke without cert", path: "/apple/invoke", tlsState: &tls.ConnectionState{}, wantStatus: http.StatusForbidden},
		{name: "invoke with unverified cert", path: "/apple/invoke", tlsState: unverified, wantStatus: http.StatusForbidden},
		{name: "invoke with verified cert", path: "/apple/invoke", tlsState: verified, wantStatus: http.StatusOK},
		{name: "unknown path without cert", path: "/other", tlsState: nil, wantStatus: http.StatusForbidden},
		{name: "unknown path with verified cert", path: "/other", tlsState: verified, wantStatus: http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.TLS = tc.tlsState
			rec := httptest.NewRecorder()
			guard.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}
}
