package httpclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"testing"
	"time"

	"proxy-svc/internal/consts"
)

// TestNewAppleSearchAdsHTTPClientUsesRequestTimeoutForResponseHeader 验证直连 Apple Ads 客户端不会被默认的 15 秒响应头超时提前截断。
func TestNewAppleSearchAdsHTTPClientUsesRequestTimeoutForResponseHeader(t *testing.T) {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate private key: %v", err)
	}
	der, err := x509.MarshalECPrivateKey(privateKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})

	requestTimeout := 2 * time.Minute
	client, err := NewAppleSearchAdsHTTPClient(AppleSearchAdsAuthConfig{
		OrgID:          "org-id",
		AdAccountID:    "account-id",
		KeyID:          "key-id",
		TeamID:         "team-id",
		ClientID:       "client-id",
		PrivateKeyPEM:  string(privateKeyPEM),
		RequestTimeout: requestTimeout,
	})
	if err != nil {
		t.Fatalf("create Apple Ads client: %v", err)
	}

	authTransport, ok := client.Transport.(*appleSearchAdsAuthTransport)
	if !ok {
		t.Fatalf("client transport type = %T, want *appleSearchAdsAuthTransport", client.Transport)
	}
	transport, ok := authTransport.transport.(*http.Transport)
	if !ok {
		t.Fatalf("underlying transport type = %T, want *http.Transport", authTransport.transport)
	}
	if transport.ResponseHeaderTimeout != requestTimeout {
		t.Fatalf("Apple Ads response header timeout = %v, want %v", transport.ResponseHeaderTimeout, requestTimeout)
	}
}

// TestIsASATokenRetryableStatus 验证仅 429/503 触发 token 重试，其他状态不重试。
func TestIsASATokenRetryableStatus(t *testing.T) {
	if !isASATokenRetryableStatus(http.StatusTooManyRequests) {
		t.Fatal("429 should be retryable")
	}
	if !isASATokenRetryableStatus(http.StatusServiceUnavailable) {
		t.Fatal("503 should be retryable")
	}
	for _, status := range []int{http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized, http.StatusInternalServerError, http.StatusGatewayTimeout} {
		if isASATokenRetryableStatus(status) {
			t.Fatalf("status %d should not be retryable", status)
		}
	}
}

// TestASATokenRetryDelay 验证 Retry-After 的秒数/HTTP 时间解析、上限截断与指数退避兜底。
func TestASATokenRetryDelay(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	maxWait := time.Duration(consts.ASATokenRequestRetryMaxWaitSeconds) * time.Second

	cases := []struct {
		name   string
		header http.Header
		want   time.Duration
	}{
		{name: "retry after seconds", header: http.Header{"Retry-After": []string{"7"}}, want: 7 * time.Second},
		{name: "retry after capped", header: http.Header{"Retry-After": []string{"600"}}, want: maxWait},
		{name: "retry after http date", header: http.Header{"Retry-After": []string{now.Add(4 * time.Second).UTC().Format(http.TimeFormat)}}, want: 4 * time.Second},
		{name: "invalid falls back to backoff", header: http.Header{"Retry-After": []string{"not-a-number"}}, want: time.Duration(consts.ASATokenRequestRetryBaseSeconds) * time.Second},
		{name: "missing falls back to backoff", header: http.Header{}, want: time.Duration(consts.ASATokenRequestRetryBaseSeconds) * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := asaTokenRetryDelay(tc.header, 0, now)
			if got != tc.want {
				t.Fatalf("delay = %v, want %v", got, tc.want)
			}
		})
	}

	if got := asaTokenRetryDelay(http.Header{}, 1, now); got != 2*time.Duration(consts.ASATokenRequestRetryBaseSeconds)*time.Second {
		t.Fatalf("attempt=1 backoff = %v, want %v", got, 2*time.Duration(consts.ASATokenRequestRetryBaseSeconds)*time.Second)
	}
	if got := asaTokenRetryDelay(http.Header{}, -1, now); got != time.Duration(consts.ASATokenRequestRetryBaseSeconds)*time.Second {
		t.Fatalf("negative attempt should clamp to base, got %v", got)
	}
}
