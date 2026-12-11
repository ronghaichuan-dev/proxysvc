package appleclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// AuthConfig 是生成 Apple Ads OAuth client_secret 与 access_token 所需的凭证参数。
// 本结构不依赖 util 包，字段与直连鉴权所需参数保持一一对应。
type AuthConfig struct {
	OrgID          string
	AdAccountID    string
	KeyID          string
	TeamID         string
	ClientID       string
	PrivateKeyPEM  string
	TokenLifetime  time.Duration
	DialTimeout    time.Duration
	RequestTimeout time.Duration
}

// accessToken 是 Apple Ads OAuth token 响应。
type accessToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// authTransport 在每次请求前注入 Bearer token 与 X-AP-Context 广告账户上下文。
// 本类是 httpclient.appleSearchAdsAuthTransport 的纯包版本：仅保留 token 刷新与重试逻辑，
// 不含代理配置读取，因此物理机可脱离 util 包直接使用。
type authTransport struct {
	orgID         string
	adAccountID   string
	keyID         string
	teamID        string
	clientID      string
	privateKey    *ecdsa.PrivateKey
	tokenLifetime time.Duration
	tokenClient   *http.Client
	transport     http.RoundTripper

	mu                   sync.Mutex
	accessToken          string
	accessTokenExpiresAt time.Time
	accountMu            sync.Mutex
}

// adAccountCache 缓存 orgID+clientID 解析出的广告账户 ID，避免每次请求都查 ACL。
// 物理机单公司单进程，键中不再包含 companyID；中心侧工厂仍走 util 原实现，行为不变。
var adAccountCache sync.Map

// NewDirectASAHTTPClient 构造直连 Apple Ads 的鉴权 HTTP 客户端。
// requestTimeout 由调用方传入，无代理配置读取，供物理机 proxy-svc 使用。
func NewDirectASAHTTPClient(auth AuthConfig) (*http.Client, error) {
	dialTimeout := auth.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 15 * time.Second
	}
	requestTimeout := auth.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = 30 * time.Second
	}
	tokenLifetime := auth.TokenLifetime
	if tokenLifetime <= 0 {
		tokenLifetime = 20 * time.Minute
	}

	// 物理机必须直连 Apple，Proxy 显式置 nil：不读 HTTP_PROXY/HTTPS_PROXY 环境变量，
	// 避免隔离部署下被外部环境代理截获 Apple 私钥签名的请求。
	baseTransport := &http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: requestTimeout,
		DialContext:           (&net.Dialer{Timeout: dialTimeout}).DialContext,
	}
	privateKey, err := parsePrivateKey(auth.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	t := &authTransport{
		orgID:         strings.TrimSpace(auth.OrgID),
		adAccountID:   strings.TrimSpace(auth.AdAccountID),
		keyID:         strings.TrimSpace(auth.KeyID),
		teamID:        strings.TrimSpace(auth.TeamID),
		clientID:      strings.TrimSpace(auth.ClientID),
		privateKey:    privateKey,
		tokenLifetime: tokenLifetime,
		tokenClient:   &http.Client{Transport: baseTransport, Timeout: requestTimeout},
		transport:     baseTransport,
	}
	return &http.Client{Transport: t, Timeout: requestTimeout}, nil
}

// tokenRetryAttempts 是 token 请求 429/503 时的最大尝试次数，复用 consts 常量避免多处硬编码。
const tokenRetryAttempts = consts.ASATokenRequestRetryAttempts

// isTokenRetryableStatus 判断 token 请求状态是否可重试：仅 429 与 503 属于临时错误。
func isTokenRetryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

// tokenRetryDelay 计算重试等待时间：优先遵循 Retry-After，缺失或非法时退化为有限指数退避。
func tokenRetryDelay(header http.Header, attempt int, now time.Time) time.Duration {
	maxWait := time.Duration(consts.ASATokenRequestRetryMaxWaitSeconds) * time.Second
	if value := strings.TrimSpace(header.Get(consts.ASATokenRetryAfterHeader)); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
			wait := time.Duration(seconds) * time.Second
			if wait > maxWait {
				return maxWait
			}
			return wait
		}
		if retryAt, err := http.ParseTime(value); err == nil && retryAt.After(now) {
			wait := retryAt.Sub(now)
			if wait > maxWait {
				return maxWait
			}
			return wait
		}
	}
	if attempt < 0 {
		attempt = 0
	}
	seconds := consts.ASATokenRequestRetryBaseSeconds << attempt
	if seconds > consts.ASATokenRequestRetryMaxWaitSeconds {
		seconds = consts.ASATokenRequestRetryMaxWaitSeconds
	}
	return time.Duration(seconds) * time.Second
}

// waitForRetry 在重试等待期间响应任务取消，避免长 Retry-After 阻塞调用方退出。
func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RoundTrip 注入 Bearer token 与广告账户上下文后转发请求。
func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.getAccessToken(req.Context())
	if err != nil {
		return nil, err
	}
	cloned := req.Clone(req.Context())
	cloned.Header = req.Header.Clone()
	cloned.Header.Set("Authorization", "Bearer "+token)
	// 本次修复：ACL 查询与携带预算订单的广告系列创建都按组织级上下文处理，
	// 必须省略 X-AP-Context，否则 Apple 返回 403 FORBIDDEN "User does not have required permissions"。
	if isACLRequest(cloned.URL) || isAppleAdsOrgContext(req.Context()) {
		cloned.Header.Del("X-AP-Context")
	} else {
		adAccountID, resolveErr := t.resolveAdAccountID(req.Context(), token)
		if resolveErr != nil {
			return nil, resolveErr
		}
		cloned.Header.Set("X-AP-Context", "adAccountId="+adAccountID)
	}
	return t.transport.RoundTrip(cloned)
}

// isACLRequest 判断是否为无需广告账户上下文的 ACL 查询。
func isACLRequest(rawURL *url.URL) bool {
	return rawURL != nil && strings.TrimRight(rawURL.Path, "/") == "/v1/acls"
}

// resolveAdAccountID 解析 Platform API 所需广告账户 ID：显式配置优先，否则按组织 ACL 唯一匹配。
func (t *authTransport) resolveAdAccountID(ctx context.Context, token string) (string, error) {
	t.accountMu.Lock()
	defer t.accountMu.Unlock()
	if t.adAccountID != "" {
		return t.adAccountID, nil
	}
	cacheKey := t.orgID + "\x00" + t.clientID
	if cached, ok := adAccountCache.Load(cacheKey); ok {
		if id, ok := cached.(string); ok && id != "" {
			t.adAccountID = id
			return id, nil
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, consts.AppleAdsPlatformAPIBaseURL+"acls", nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := t.transport.RoundTrip(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", err
	}
	if response.StatusCode >= http.StatusBadRequest {
		return "", fmt.Errorf("Apple Ads Platform ACL request failed: status=%d body=%s", response.StatusCode, string(body))
	}
	var payload struct {
		Result struct {
			ACLs []struct {
				AdAccount struct {
					ID    int64 `json:"id"`
					OrgID int64 `json:"orgId"`
				} `json:"adAccount"`
			} `json:"acls"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("解析 Apple Ads Platform ACL 响应失败: %w", err)
	}
	matches := make([]string, 0, len(payload.Result.ACLs))
	for _, item := range payload.Result.ACLs {
		if item.AdAccount.ID <= 0 {
			continue
		}
		if t.orgID == "" || strconv.FormatInt(item.AdAccount.OrgID, 10) == t.orgID {
			matches = append(matches, strconv.FormatInt(item.AdAccount.ID, 10))
		}
	}
	if len(matches) == 1 {
		t.adAccountID = matches[0]
		adAccountCache.Store(cacheKey, t.adAccountID)
		return t.adAccountID, nil
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("Apple Ads ACL 未找到组织 %s 对应的广告账户，请配置 ad_account_id", t.orgID)
	}
	return "", fmt.Errorf("Apple Ads 组织 %s 对应多个广告账户，请配置 ad_account_id", t.orgID)
}

// getAccessToken 获取并在有效期内复用 access_token，遇 429/503 按 Retry-After 有限重试。
func (t *authTransport) getAccessToken(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.accessToken != "" && time.Now().Before(t.accessTokenExpiresAt.Add(-time.Minute)) {
		return t.accessToken, nil
	}
	clientSecret, err := t.generateClientSecret()
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", t.clientID)
	form.Set("client_secret", clientSecret)
	form.Set("scope", consts.AppleSearchAdsScope)
	for attempt := 0; ; attempt++ {
		status, header, token, requestErr := t.requestTokenOnce(ctx, form)
		if requestErr == nil {
			expiresIn := token.ExpiresIn
			if expiresIn <= 0 {
				expiresIn = int((20 * time.Minute).Seconds())
			}
			t.accessToken = token.AccessToken
			t.accessTokenExpiresAt = time.Now().Add(time.Duration(expiresIn) * time.Second)
			return t.accessToken, nil
		}
		if !isTokenRetryableStatus(status) || attempt >= tokenRetryAttempts-1 {
			return "", requestErr
		}
		delay := tokenRetryDelay(header, attempt, time.Now())
		logger.Warnf("[AppleClient] Apple Ads token 请求限流/不可用，attempt=%d status=%d 等待 %s 后重试: %v", attempt+1, status, delay, requestErr)
		if waitErr := waitForRetry(ctx, delay); waitErr != nil {
			return "", waitErr
		}
	}
}

// requestTokenOnce 执行单次 token 请求，返回状态码/响应头以支持限流重试判定。
func (t *authTransport) requestTokenOnce(ctx context.Context, form url.Values) (int, http.Header, accessToken, error) {
	var empty accessToken
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, consts.AppleSearchAdsTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, empty, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.tokenClient.Do(req)
	if err != nil {
		return 0, nil, empty, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return resp.StatusCode, resp.Header, empty, readErr
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return resp.StatusCode, resp.Header, empty, fmt.Errorf("apple search ads token request failed: status=%d body=%s", resp.StatusCode, string(body))
	}
	var token accessToken
	if err := json.Unmarshal(body, &token); err != nil {
		return resp.StatusCode, resp.Header, empty, err
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return resp.StatusCode, resp.Header, empty, fmt.Errorf("apple search ads token response missing access_token")
	}
	return resp.StatusCode, resp.Header, token, nil
}

// generateClientSecret 用 ES256 签发 Apple Ads OAuth client_secret。
func (t *authTransport) generateClientSecret() (string, error) {
	claims := jwt.RegisteredClaims{
		Audience:  jwt.ClaimStrings{consts.AppleSearchAdsAudience},
		Subject:   t.clientID,
		Issuer:    t.teamID,
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(t.tokenLifetime)),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["kid"] = t.keyID
	return token.SignedString(t.privateKey)
}

// parsePrivateKey 解析 EC/PKCS8 格式的 ECDSA 私钥 PEM。
func parsePrivateKey(raw string) (*ecdsa.PrivateKey, error) {
	// 兼容三种历史格式：真实换行、字面 \n 转义、换行被压成空格的单行 PEM。
	// 旧中心链路 normalizeAppleSearchAdsPrivateKey 具备空格还原能力，物理拆包后必须保持一致，
	// 否则灰度开启时凭证经 proxy-svc 解析会失败（admin 侧看到 AUTH_EXPIRED）。
	pemText := normalizeApplePrivateKeyPEM(raw)
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("apple search ads private key pem block not found")
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("apple search ads private key is not ECDSA")
	}
	return key, nil
}
