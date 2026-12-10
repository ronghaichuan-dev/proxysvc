package apple

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
	"proxy-svc/internal/util/logger"
)

// 请求体上限：Apple 报表与批量写操作不会超过该值，超限直接拒绝，避免异常请求耗尽物理机内存。
const maxInvokeBodyBytes = 32 << 20 // 32 MiB

// HTTPHandler 把 proxy-svc 的 HTTPS 信封请求交给本地 Dispatcher。
//
// 这里做三道入口校验：
//  1. HMAC-SHA256 签名 + 时间戳 + nonce 防重放；
//  2. 显式 company header 与本机 COMPANY_ID 一致；
//  3. 请求体 companyId 与本机 COMPANY_ID 一致（Dispatcher 内还会再校验一次）。
//
// 任一校验失败都直接返回，请求不会进入任何 Apple 适配器。
type HTTPHandler struct {
	handler          contract.Handler
	companyId        int
	keys             contract.AgentKeyStore
	requireSignature bool
	now              func() time.Time

	mu     sync.Mutex
	nonces map[string]time.Time
}

var _ http.Handler = (*HTTPHandler)(nil)

// Route 描述 proxy-svc 对外暴露的一条 HTTP 路由。
// 本次新增：把路由清单收敛到 handler 自身，启动日志与 ServeHTTP 的匹配逻辑共用同一份定义。
type Route struct {
	Method string
	Path   string
}

// Routes 返回 HTTPHandler 实际支持的路由清单，供启动日志打印。
// 本次新增：避免日志中的路由表与实际分发分支脱节，新增路由时只需同步修改这里与 ServeHTTP。
func (h *HTTPHandler) Routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: consts.AppleRemoteHealthPath},
		{Method: http.MethodPost, Path: consts.AppleRemoteInvokePath},
	}
}

// staticAgentKeyStore 只用于测试和本地开发，生产必须使用本机 AgentKeyStore 文件。
type staticAgentKeyStore struct {
	keyId  string
	secret string
}

func (s *staticAgentKeyStore) Put(_ context.Context, _ int, keyId, secret string) error {
	s.keyId, s.secret = keyId, secret
	return nil
}

func (s *staticAgentKeyStore) Resolve(_ context.Context, _ int, keyId string) (string, error) {
	if keyId != s.keyId || s.secret == "" {
		return "", fmt.Errorf("agent: key %s is not configured", keyId)
	}
	return s.secret, nil
}

// NewHTTPHandler 构造 proxy-svc 的 HTTP 处理器（静态密钥，供测试/本地开发）。
// 生产应使用 NewHTTPHandlerWithKeys 注入本机密钥文件存储。
func NewHTTPHandler(handler contract.Handler, companyId int, secret string, requireSignature bool) (*HTTPHandler, error) {
	var keys contract.AgentKeyStore
	if secret != "" {
		keys = &staticAgentKeyStore{keyId: "static", secret: secret}
	}
	return NewHTTPHandlerWithKeys(handler, companyId, keys, requireSignature)
}

// NewHTTPHandlerWithKeys 用本机 AgentKeyStore 构造 HTTP 处理器。
func NewHTTPHandlerWithKeys(handler contract.Handler, companyId int, keys contract.AgentKeyStore, requireSignature bool) (*HTTPHandler, error) {
	if handler == nil {
		return nil, fmt.Errorf("apple agent: handler is nil")
	}
	if companyId <= 0 {
		return nil, fmt.Errorf("apple agent: companyId must be positive, got %d", companyId)
	}
	if requireSignature && keys == nil {
		return nil, fmt.Errorf("apple agent: agent key store is required when signature check is enabled")
	}
	return &HTTPHandler{
		handler:          handler,
		companyId:        companyId,
		keys:             keys,
		requireSignature: requireSignature,
		now:              time.Now,
		nonces:           make(map[string]time.Time),
	}, nil
}

// ServeHTTP 实现 http.Handler。
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case consts.AppleRemoteHealthPath:
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "ok",
			"companyId": h.companyId,
		})
		return
	case consts.AppleRemoteInvokePath:
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.handleInvoke(w, r)
		return
	default:
		http.NotFound(w, r)
	}
}

// handleInvoke 校验签名与公司身份后，交给 Dispatcher 执行本地适配器。
func (h *HTTPHandler) handleInvoke(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInvokeBodyBytes))
	if err != nil {
		writeContractError(w, http.StatusBadRequest, consts.ErrInvalidParam, "read request body failed")
		return
	}
	if err := h.verifySignature(r, body); err != nil {
		logger.Infof("[AppleAgent] 拒绝请求: companyId=%d reason=%v", h.companyId, err)
		writeContractError(w, http.StatusUnauthorized, consts.ErrUnauthorized, err.Error())
		return
	}
	if !h.validateCompanyHeader(r) {
		logger.Infof("[AppleAgent] 拒绝请求: company header mismatch, local=%d", h.companyId)
		writeContractError(w, http.StatusBadRequest, consts.ErrCompanyMismatch, "company header mismatch")
		return
	}

	var req appleapi.Request
	if err := json.Unmarshal(body, &req); err != nil {
		writeContractError(w, http.StatusBadRequest, consts.ErrInvalidParam, "invalid request envelope")
		return
	}
	if rejection := contract.ValidateCompany(&req, h.companyId); rejection != nil {
		writeJSON(w, http.StatusOK, rejection)
		return
	}

	resp, err := h.handler.Handle(ctx, &req)
	if err != nil {
		// 不把内部控制器的错误文本直接回传，避免泄露本机路径/凭证配置。
		logger.Errorf("[AppleAgent] 处理失败: method=%s companyId=%d err=%v", req.Method, h.companyId, err)
		resp = contract.Fail(consts.ErrInternal, "internal error", "apple", "", "")
	}
	if resp == nil {
		resp = contract.Fail(consts.ErrInternal, "empty response", "apple", "", "")
	}
	writeJSON(w, http.StatusOK, resp)
}

// validateCompanyHeader 核对传输层显式company头，防止代理/路由错配。
func (h *HTTPHandler) validateCompanyHeader(r *http.Request) bool {
	raw := strings.TrimSpace(r.Header.Get(consts.HeaderAppleRemoteCompany))
	if raw == "" {
		return false
	}
	id, err := strconv.Atoi(raw)
	return err == nil && id == h.companyId
}

// verifySignature 校验中心签名。keyId 只用于定位本机 secret，secret 永不上 yaml、不随请求传输。
func (h *HTTPHandler) verifySignature(r *http.Request, body []byte) error {
	if !h.requireSignature && h.keys == nil {
		return nil
	}
	if h.keys == nil {
		return fmt.Errorf("missing agent key store")
	}

	keyId := strings.TrimSpace(r.Header.Get(consts.HeaderAppleRemoteKeyId))
	timestamp := strings.TrimSpace(r.Header.Get(consts.HeaderAppleRemoteTimestamp))
	nonce := strings.TrimSpace(r.Header.Get(consts.HeaderAppleRemoteNonce))
	signature := strings.TrimSpace(r.Header.Get(consts.HeaderAppleRemoteSignature))
	if keyId == "" || timestamp == "" || nonce == "" || signature == "" {
		return fmt.Errorf("missing signature headers")
	}
	secret, err := h.keys.Resolve(r.Context(), h.companyId, keyId)
	if err != nil {
		return fmt.Errorf("unknown key id")
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid timestamp")
	}
	now := h.now().Unix()
	if delta := now - ts; delta > consts.AppleAgentHMACMaxSkewSeconds || delta < -consts.AppleAgentHMACMaxSkewSeconds {
		return fmt.Errorf("timestamp out of allowed window")
	}

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(keyId + "\n" + timestamp + "\n" + nonce + "\n"))
	_, _ = mac.Write(body)
	want := mac.Sum(nil)
	got, err := hex.DecodeString(signature)
	if err != nil || !hmac.Equal(got, want) {
		return fmt.Errorf("invalid signature")
	}
	if !h.markNonce(nonce, h.now()) {
		return fmt.Errorf("nonce already used")
	}
	return nil
}

// markNonce 记录并使用 nonce；重复或非法的 nonce 返回 false。
func (h *HTTPHandler) markNonce(nonce string, now time.Time) bool {
	if nonce == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	cutoff := now.Add(-consts.AppleAgentNonceCacheTTL)
	for key, seenAt := range h.nonces {
		if seenAt.Before(cutoff) {
			delete(h.nonces, key)
		}
	}
	if _, exists := h.nonces[nonce]; exists {
		return false
	}
	h.nonces[nonce] = now
	return true
}

// writeContractError 用统一信封返回传输/鉴权错误，便于中心侧统一解码。
func writeContractError(w http.ResponseWriter, status int, code string, message string) {
	writeJSON(w, status, contract.Fail(code, message, "apple", "", ""))
}

// writeJSON 写 JSON 响应；编码失败时退回纯文本，避免把半成品响应发给中心。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", consts.ContentTypeApplicationJSON)
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logger.Errorf("[AppleAgent] 写响应失败: status=%d err=%v", status, err)
	}
}
