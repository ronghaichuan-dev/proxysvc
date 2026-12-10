package router

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeTestServerCert 生成带指定 SAN URI 与 CN 的临时自签证书，供机器身份校验测试使用。
func writeTestServerCert(t *testing.T, uri, cn string) string {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	if uri != "" {
		u, err := url.Parse(uri)
		if err != nil {
			t.Fatalf("parse uri %q: %v", uri, err)
		}
		tmpl.URIs = []*url.URL{u}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	path := filepath.Join(t.TempDir(), "server.crt")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	return path
}

// TestValidateTLSFiles 验证 prod/docker 强制 TLS 三项齐全，dev/test 允许三项全空的明文调试模式。
func TestValidateTLSFiles(t *testing.T) {
	cases := []struct {
		name          string
		cert, key, ca string
		hardened      bool
		wantErr       bool
	}{
		{name: "dev with no tls", wantErr: false},
		{name: "prod with no tls", hardened: true, wantErr: true},
		{name: "missing ca", cert: "c", key: "k", hardened: true, wantErr: true},
		{name: "missing key", cert: "c", ca: "a", hardened: true, wantErr: true},
		{name: "complete in prod", cert: "c", key: "k", ca: "a", hardened: true, wantErr: false},
		{name: "complete in dev", cert: "c", key: "k", ca: "a", wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTLSFiles(tc.cert, tc.key, tc.ca, tc.hardened)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateTLSFiles() error=%v, wantErr=%t", err, tc.wantErr)
			}
		})
	}
}

// TestCompanyIdFromCert 验证公司 ID 从 SAN URI 与 CN 两种证书约定中正确提取，且 URI 优先。
func TestCompanyIdFromCert(t *testing.T) {
	cases := []struct {
		name string
		uri  string
		cn   string
		want int
		err  bool
	}{
		{name: "san uri", uri: "proxy-svc://company/7", want: 7},
		{name: "cn fallback", cn: "proxy-svc-company-8", want: 8},
		{name: "uri takes precedence", uri: "proxy-svc://company/7", cn: "proxy-svc-company-8", want: 7},
		{name: "no company id", uri: "https://example.com", cn: "proxy-svc", err: true},
		{name: "invalid id", cn: "proxy-svc-company-abc", err: true},
		{name: "zero id", uri: "proxy-svc://company/0", err: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTestServerCert(t, tc.uri, tc.cn)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read cert: %v", err)
			}
			block, _ := pem.Decode(data)
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatalf("parse cert: %v", err)
			}
			got, err := CompanyIdFromCert(cert)
			if (err != nil) != tc.err {
				t.Fatalf("CompanyIdFromCert() error=%v, wantErr=%t", err, tc.err)
			}
			if err == nil && got != tc.want {
				t.Fatalf("CompanyIdFromCert()=%d, want %d", got, tc.want)
			}
		})
	}
}

// TestValidateMachineIdentity 验证证书公司 ID 与本机配置不一致时拒绝写密钥，
// 并覆盖生产缺证书与本机调试缺证书两种相反行为。
func TestValidateMachineIdentity(t *testing.T) {
	matchingCert := writeTestServerCert(t, "proxy-svc://company/7", "proxy-svc")
	otherCert := writeTestServerCert(t, "proxy-svc://company/8", "proxy-svc")
	noIdCert := writeTestServerCert(t, "https://example.com", "proxy-svc")

	cases := []struct {
		name     string
		certFile string
		company  int
		hardened bool
		wantErr  bool
	}{
		{name: "invalid company id", certFile: matchingCert, company: 0, hardened: true, wantErr: true},
		{name: "dev without cert", company: 7, wantErr: false},
		{name: "prod without cert", company: 7, hardened: true, wantErr: true},
		{name: "matching cert", certFile: matchingCert, company: 7, hardened: true, wantErr: false},
		{name: "mismatched cert", certFile: otherCert, company: 7, hardened: true, wantErr: true},
		{name: "no id cert in dev", certFile: noIdCert, company: 7, wantErr: false},
		{name: "no id cert in prod", certFile: noIdCert, company: 7, hardened: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateMachineIdentity(tc.certFile, tc.company, tc.hardened)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateMachineIdentity() error=%v, wantErr=%t", err, tc.wantErr)
			}
		})
	}
}
