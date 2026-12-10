package httpclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"proxy-svc/internal/consts"
	"proxy-svc/internal/util"
	"proxy-svc/internal/util/logger"
)

const (
	appleSearchAdsAudience  = "https://appleid.apple.com"
	appleSearchAdsTokenURL  = "https://appleid.apple.com/auth/oauth2/token"
	appleSearchAdsScope     = "searchadsorg"
	appleAdsPlatformBaseURL = "https://api.ads.apple.com/v1"
)

type AppleSearchAdsAuthConfig struct {
	CompanyID      int
	OrgID          string
	AdAccountID    string
	KeyID          string
	TeamID         string
	ClientID       string
	PrivateKeyPEM  string
	TokenLifetime  time.Duration
	RequestTimeout time.Duration
}

type appleSearchAdsAccessToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

type appleSearchAdsAuthTransport struct {
	companyID     int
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

var appleSearchAdsAdAccountCache sync.Map

// NewAppleSearchAdsHTTPClient 创建直连 Apple Ads 且带鉴权的 HTTP 客户端，响应头等待上限跟随请求总超时。
func NewAppleSearchAdsHTTPClient(auth AppleSearchAdsAuthConfig) (*http.Client, error) {
	requestTimeout := auth.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = 30 * time.Second
	}
	tokenLifetime := auth.TokenLifetime
	if tokenLifetime <= 0 {
		tokenLifetime = 20 * time.Minute
	}

	// Apple Ads 报表查询可能超过默认 15 秒响应头等待时间，改用请求总超时作为上限，避免提前终止 adgroups/query 等查询。
	transport := util.NewDirectTransport(requestTimeout)

	privateKey, err := parseAppleSearchAdsPrivateKey(auth.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}

	authTransport := &appleSearchAdsAuthTransport{
		companyID:     auth.CompanyID,
		orgID:         strings.TrimSpace(auth.OrgID),
		adAccountID:   strings.TrimSpace(auth.AdAccountID),
		keyID:         strings.TrimSpace(auth.KeyID),
		teamID:        strings.TrimSpace(auth.TeamID),
		clientID:      strings.TrimSpace(auth.ClientID),
		privateKey:    privateKey,
		tokenLifetime: tokenLifetime,
		tokenClient:   &http.Client{Transport: transport, Timeout: requestTimeout},
		transport:     transport,
	}

	return &http.Client{
		Transport: authTransport,
		Timeout:   requestTimeout,
	}, nil
}

func (t *appleSearchAdsAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	accessToken, err := t.getAccessToken(req.Context())
	if err != nil {
		return nil, err
	}

	cloned := req.Clone(req.Context())
	cloned.Header = req.Header.Clone()
	cloned.Header.Set("Authorization", "Bearer "+accessToken)
	if isAppleAdsPlatformACLRequest(cloned.URL) {
		cloned.Header.Del("X-AP-Context")
	} else {
		adAccountID, resolveErr := t.resolveAdAccountID(req.Context(), accessToken)
		if resolveErr != nil {
			return nil, resolveErr
		}
		cloned.Header.Set("X-AP-Context", "adAccountId="+adAccountID)
	}

	return t.transport.RoundTrip(cloned)
}

// isAppleAdsPlatformACLRequest 判断请求是否为无需广告账户上下文的 ACL 查询。
func isAppleAdsPlatformACLRequest(rawURL *url.URL) bool {
	return rawURL != nil && strings.TrimRight(rawURL.Path, "/") == "/v1/acls"
}

// resolveAdAccountID 解析 Platform API 所需的广告账户 ID；显式配置优先，缺省时按组织 ACL 唯一匹配。
func (t *appleSearchAdsAuthTransport) resolveAdAccountID(ctx context.Context, accessToken string) (string, error) {
	t.accountMu.Lock()
	defer t.accountMu.Unlock()
	if t.adAccountID != "" {
		return t.adAccountID, nil
	}
	// 本次调整：缓存键加入 companyID，避免代投放场景下共用 orgID+clientID 的不同公司账号
	// 复用到首个账号解析出的广告账户 ID，进而串用其他公司的凭证。
	cacheKey := strconv.Itoa(t.companyID) + "\x00" + t.orgID + "\x00" + t.clientID
	if cached, ok := appleSearchAdsAdAccountCache.Load(cacheKey); ok {
		if adAccountID, ok := cached.(string); ok && adAccountID != "" {
			t.adAccountID = adAccountID
			return adAccountID, nil
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, appleAdsPlatformBaseURL+"/acls", nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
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
		appleSearchAdsAdAccountCache.Store(cacheKey, t.adAccountID)
		return t.adAccountID, nil
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("Apple Ads ACL 未找到组织 %s 对应的广告账户，请配置 ad_account_id", t.orgID)
	}
	return "", fmt.Errorf("Apple Ads 组织 %s 对应多个广告账户，请配置 ad_account_id", t.orgID)
}

// isASATokenRetryableStatus 判断 Apple Ads token 请求的 HTTP 状态是否值得重试：
// 仅 429（限流）与 503（服务不可用）属于可恢复的临时错误，其余状态直接失败。
func isASATokenRetryableStatus(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests || statusCode == http.StatusServiceUnavailable
}

// asaTokenRetryDelay 计算 token 请求重试等待时间：优先遵循 Retry-After（支持秒数与 HTTP 时间格式），
// 缺失或非法时退化为有限指数退避；两类结果都被 ASATokenRequestRetryMaxWaitSeconds 截断，避免长阻塞。
func asaTokenRetryDelay(header http.Header, attempt int, now time.Time) time.Duration {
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

// getAccessToken 获取（并在有效期内复用）Apple Ads token；本次调整：token 请求遇 429/503 时按 Retry-After 做有限重试，
// 避免 Apple 认证端短暂限流/过载直接导致整个花费同步任务失败。重试在同一 client 实例的 t.mu 持锁期间进行，
// 保证 token 刷新串行；每个 HTTP client 实例独立，重试等待不会阻塞其他账号的并发请求。
func (t *appleSearchAdsAuthTransport) getAccessToken(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.accessToken != "" && time.Now().Before(t.accessTokenExpiresAt.Add(-1*time.Minute)) {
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
	form.Set("scope", appleSearchAdsScope)

	var tokenResp appleSearchAdsAccessToken
	for attempt := 0; ; attempt++ {
		statusCode, header, token, requestErr := t.requestTokenOnce(ctx, form)
		if requestErr == nil {
			tokenResp = token
			break
		}
		// 仅 429/503 且仍有重试次数时按 Retry-After 等待后重试；其余错误保持原样返回，兼容既有错误文案。
		if !isASATokenRetryableStatus(statusCode) || attempt >= consts.ASATokenRequestRetryAttempts-1 {
			return "", requestErr
		}
		delay := asaTokenRetryDelay(header, attempt, time.Now())
		logger.Warnf("[ASA] Apple Ads token 请求限流/不可用，attempt=%d status=%d 等待 %s 后重试: %v", attempt+1, statusCode, delay, requestErr)
		if waitErr := waitForASATokenRetry(ctx, delay); waitErr != nil {
			return "", waitErr
		}
	}

	expiresIn := tokenResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = int((20 * time.Minute).Seconds())
	}
	t.accessToken = tokenResp.AccessToken
	t.accessTokenExpiresAt = time.Now().Add(time.Duration(expiresIn) * time.Second)

	return t.accessToken, nil
}

// requestTokenOnce 执行单次 token 请求并返回解析结果、HTTP 状态码与响应头，供上层判定是否重试。
// 本次调整：从 getAccessToken 中拆出单次请求，状态码/响应头随错误一起返回以支持 429/503 重试。
func (t *appleSearchAdsAuthTransport) requestTokenOnce(ctx context.Context, form url.Values) (int, http.Header, appleSearchAdsAccessToken, error) {
	var empty appleSearchAdsAccessToken
	tokenReq, err := http.NewRequestWithContext(ctx, http.MethodPost, appleSearchAdsTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, empty, err
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenReq.Header.Set("Host", "appleid.apple.com")

	resp, err := t.tokenClient.Do(tokenReq)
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

	var tokenResp appleSearchAdsAccessToken
	if err = json.Unmarshal(body, &tokenResp); err != nil {
		return resp.StatusCode, resp.Header, empty, err
	}
	if strings.TrimSpace(tokenResp.AccessToken) == "" {
		return resp.StatusCode, resp.Header, empty, fmt.Errorf("apple search ads token response missing access_token")
	}
	return resp.StatusCode, resp.Header, tokenResp, nil
}

// waitForASATokenRetry 在重试等待期间响应任务取消，避免长 Retry-After 阻塞定时任务退出。
func waitForASATokenRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (t *appleSearchAdsAuthTransport) generateClientSecret() (string, error) {
	claims := jwt.RegisteredClaims{
		Audience:  jwt.ClaimStrings{appleSearchAdsAudience},
		Subject:   t.clientID,
		Issuer:    t.teamID,
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(t.tokenLifetime)),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["kid"] = t.keyID
	return token.SignedString(t.privateKey)
}

func parseAppleSearchAdsPrivateKey(raw string) (*ecdsa.PrivateKey, error) {
	pemText := normalizeAppleSearchAdsPrivateKey(raw)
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

func normalizeAppleSearchAdsPrivateKey(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, `\n`, "\n"))
	if strings.Contains(s, "\n") {
		return s
	}

	for _, pair := range [][2]string{
		{"-----BEGIN EC PRIVATE KEY-----", "-----END EC PRIVATE KEY-----"},
		{"-----BEGIN PRIVATE KEY-----", "-----END PRIVATE KEY-----"},
	} {
		if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) {
			body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, pair[0]), pair[1]))
			body = strings.ReplaceAll(body, " ", "\n")
			return pair[0] + "\n" + body + "\n" + pair[1]
		}
	}

	return s
}
