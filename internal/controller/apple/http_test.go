package apple

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
)

type fakeHandler struct {
	calls int
	resp  *appleapi.Response
}

func (f *fakeHandler) Handle(_ context.Context, _ *appleapi.Request) (*appleapi.Response, error) {
	f.calls++
	if f.resp != nil {
		return f.resp, nil
	}
	return contract.OK(json.RawMessage(`{"ok":true}`)), nil
}

func signedRequest(t *testing.T, method contract.Method, companyId int, secret, nonce string) (*http.Request, []byte) {
	t.Helper()
	req, err := contract.NewRequest(method, companyId, &appleapi.AccountRef{
		OrgId:       "ORG123",
		AdAccountId: "ACT123",
		Purpose:     consts.PurposeAppleAds,
	}, &appleapi.Payload{}, "")
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request failed: %v", err)
	}
	httpReq := httptest.NewRequest(http.MethodPost, consts.AppleRemoteInvokePath, bytes.NewReader(body))
	httpReq.Header.Set(consts.HeaderAppleRemoteCompany, strconv.Itoa(companyId))
	if secret != "" {
		const keyId = "static"
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(keyId + "\n" + timestamp + "\n" + nonce + "\n"))
		_, _ = mac.Write(body)
		httpReq.Header.Set(consts.HeaderAppleRemoteKeyId, keyId)
		httpReq.Header.Set(consts.HeaderAppleRemoteTimestamp, timestamp)
		httpReq.Header.Set(consts.HeaderAppleRemoteNonce, nonce)
		httpReq.Header.Set(consts.HeaderAppleRemoteSignature, hex.EncodeToString(mac.Sum(nil)))
	}
	return httpReq, body
}

func newTestHTTPHandler(t *testing.T, handler contract.Handler, secret string, require bool) *HTTPHandler {
	t.Helper()
	h, err := NewHTTPHandler(handler, 7, secret, require)
	if err != nil {
		t.Fatalf("NewHTTPHandler failed: %v", err)
	}
	return h
}

func TestHTTPHandlerSignedInvoke(t *testing.T) {
	fake := &fakeHandler{}
	h := newTestHTTPHandler(t, fake, "shared-secret", true)
	req, _ := signedRequest(t, consts.MethodGetAttributionInfo, 7, "shared-secret", "nonce-1")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp appleapi.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if resp.Code != "" {
		t.Fatalf("unexpected error code: %s %s", resp.Code, resp.Message)
	}
	if fake.calls != 1 {
		t.Fatalf("expected handler called once, got %d", fake.calls)
	}
}

func TestHTTPHandlerRejectsWrongCompanyHeader(t *testing.T) {
	fake := &fakeHandler{}
	h := newTestHTTPHandler(t, fake, "shared-secret", true)
	req, _ := signedRequest(t, consts.MethodGetAttributionInfo, 7, "shared-secret", "nonce-2")
	req.Header.Set(consts.HeaderAppleRemoteCompany, "8")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp appleapi.Response
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Code != consts.ErrCompanyMismatch {
		t.Fatalf("code=%s body=%s", resp.Code, rec.Body.String())
	}
	if fake.calls != 0 {
		t.Fatalf("handler must not be called on company mismatch")
	}
}

func TestHTTPHandlerRejectsBadSignatureAndReplay(t *testing.T) {
	fake := &fakeHandler{}
	h := newTestHTTPHandler(t, fake, "shared-secret", true)

	badReq, _ := signedRequest(t, consts.MethodGetAttributionInfo, 7, "shared-secret", "nonce-3")
	badReq.Header.Set(consts.HeaderAppleRemoteSignature, "deadbeef")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status=%d body=%s", rec.Code, rec.Body.String())
	}

	req1, _ := signedRequest(t, consts.MethodGetAttributionInfo, 7, "shared-secret", "nonce-4")
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first signed request status=%d body=%s", rec1.Code, rec1.Body.String())
	}

	req2, _ := signedRequest(t, consts.MethodGetAttributionInfo, 7, "shared-secret", "nonce-4")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("replayed request status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if fake.calls != 1 {
		t.Fatalf("expected exactly one handler call, got %d", fake.calls)
	}
}

func TestHTTPHandlerRejectsUnknownKeyId(t *testing.T) {
	fake := &fakeHandler{}
	h := newTestHTTPHandler(t, fake, "shared-secret", true)
	req, _ := signedRequest(t, consts.MethodGetAttributionInfo, 7, "shared-secret", "nonce-unknown")
	req.Header.Set(consts.HeaderAppleRemoteKeyId, "unknown-key")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if fake.calls != 0 {
		t.Fatalf("handler must not be called for unknown keyId")
	}
}

func TestHTTPHandlerRoutes(t *testing.T) {
	h := newTestHTTPHandler(t, &fakeHandler{}, "shared-secret", true)
	routes := h.Routes()
	want := map[string]string{
		http.MethodGet:  consts.AppleRemoteHealthPath,
		http.MethodPost: consts.AppleRemoteInvokePath,
	}
	if len(routes) != len(want) {
		t.Fatalf("routes count=%d, want %d", len(routes), len(want))
	}
	for _, route := range routes {
		if got := want[route.Method]; got != route.Path {
			t.Fatalf("route %s path=%s, want %s", route.Method, route.Path, got)
		}
	}
}

func TestHTTPHandlerHealthz(t *testing.T) {
	h := newTestHTTPHandler(t, &fakeHandler{}, "shared-secret", true)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, consts.AppleRemoteHealthPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"companyId":7`)) {
		t.Fatalf("unexpected health body: %s", rec.Body.String())
	}
}

func TestNewHTTPHandlerRequiresSecretWhenSignatureEnabled(t *testing.T) {
	if _, err := NewHTTPHandler(&fakeHandler{}, 7, "", true); err == nil {
		t.Fatal("expected error when signature required but secret empty")
	}
}
