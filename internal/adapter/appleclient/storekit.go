package appleclient

// 迭代4：StoreKit 订阅状态查询平移到零中心依赖的纯包。
// 凭证由调用方以 JSON 字符串传入（issuer_id/key_id/private_key），私钥只在本机内存中用于签发 JWT，
// 不读取中心数据库或 gf 配置中心。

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
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
	applejwt "proxy-svc/internal/service/appleapi" // ParseJWT 验签工具（纯包）
	"proxy-svc/internal/util/logger"
)

// StoreKitAccountConfig 是 StoreKit 查询所需的凭证配置。
type StoreKitAccountConfig struct {
	IssuerID   string
	KeyID      string
	PrivateKey string
	BundleID   string
}

// ParseStoreKitAccountConfig 从本机凭证 JSON 解析 StoreKit(JWT) 配置，兼容旧账号顶层字段与 app_store_server_api 嵌套。
// 严禁把 private_key 写入任何日志或响应。
func ParseStoreKitAccountConfig(raw string) (StoreKitAccountConfig, error) {
	var info map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &info); err != nil {
		return StoreKitAccountConfig{}, err
	}
	configInfo := info
	if config, ok := info[consts.AppleAccountInfoKeyAppStoreServer].(map[string]any); ok {
		configInfo = config
	}
	cfg := StoreKitAccountConfig{
		IssuerID:   storeKitAccountInfoString(configInfo, consts.AppleAccountInfoKeyIssuerId, consts.AppleAccountInfoKeyIssuerID),
		KeyID:      storeKitAccountInfoString(configInfo, consts.AppleAccountInfoKeyKeyId, consts.AppleAccountInfoKeyKeyID),
		PrivateKey: normalizeApplePrivateKeyPEM(storeKitAccountInfoString(configInfo, consts.AppleAccountInfoKeyPrivateKey, consts.AppleAccountInfoKeyPrivateKeyCamel)),
	}
	missing := make([]string, 0, 3)
	if cfg.IssuerID == "" {
		missing = append(missing, consts.AppleAccountInfoKeyIssuerId)
	}
	if cfg.KeyID == "" {
		missing = append(missing, consts.AppleAccountInfoKeyKeyId)
	}
	if cfg.PrivateKey == "" {
		missing = append(missing, consts.AppleAccountInfoKeyPrivateKey)
	}
	if len(missing) > 0 {
		return StoreKitAccountConfig{}, fmt.Errorf("Apple开发者账号缺少App Store Server API配置: %s", strings.Join(missing, ","))
	}
	return cfg, nil
}

func storeKitAccountInfoString(info map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := info[key]; ok {
			if s := strings.TrimSpace(fmt.Sprint(value)); s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

// GetAllSubscriptionStatuses 使用传入的本机凭证查询订阅状态，HTTP 直连 App Store Server API。
func (c *Client) GetAllSubscriptionStatuses(ctx context.Context, cfg StoreKitAccountConfig, anyTransactionId, environment string) (*appleapi.AppleSubscriptionStatusResult, error) {
	anyTransactionId = strings.TrimSpace(anyTransactionId)
	if anyTransactionId == "" {
		return nil, nil
	}
	token, err := buildStoreKitJWT(cfg)
	if err != nil {
		return nil, err
	}
	endpoint := storeKitSubscriptionStatusURL(environment, anyTransactionId)
	httpClient := newDirectHTTPClient(30 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(consts.AppleStoreKitHeaderAuthorization, consts.AppleStoreKitAuthorizationType+" "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		logger.Warnf("[AppleClient] StoreKit 订阅状态查询未找到交易 transaction_id=%s", anyTransactionId)
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Apple订阅状态查询失败 status=%d response=%s", resp.StatusCode, string(respBody))
	}
	statusResp := &appleapi.SubscriptionStatusResponse{}
	if err := json.Unmarshal(respBody, statusResp); err != nil {
		return nil, err
	}
	item, err := decodeStoreKitSubscriptionStatusTransactions(statusResp, anyTransactionId)
	if err != nil {
		return nil, err
	}
	return &appleapi.AppleSubscriptionStatusResult{Response: statusResp, LastTransaction: item}, nil
}

func decodeStoreKitSubscriptionStatusTransactions(resp *appleapi.SubscriptionStatusResponse, anyTransactionId string) (*appleapi.LastTransactionsItem, error) {
	if resp == nil {
		return nil, nil
	}
	var fallback *appleapi.LastTransactionsItem
	for _, group := range resp.Data {
		if group == nil {
			continue
		}
		for _, item := range group.LastTransactions {
			if item == nil {
				continue
			}
			if fallback == nil {
				fallback = item
			}
			if item.OriginalTransactionID == anyTransactionId {
				fallback = item
				break
			}
		}
	}
	if fallback == nil {
		return nil, nil
	}
	if fallback.SignedTransactionInfo != "" {
		tx, err := parseStoreKitSignedTransaction(fallback.SignedTransactionInfo)
		if err != nil {
			return nil, err
		}
		fallback.TransactionInfo = tx
	}
	if fallback.SignedRenewalInfo != "" {
		renewal, err := parseStoreKitSignedRenewal(fallback.SignedRenewalInfo)
		if err != nil {
			return nil, err
		}
		fallback.RenewalInfo = renewal
	}
	return fallback, nil
}

func parseStoreKitSignedTransaction(signed string) (*applejwt.TransactionInfo, error) {
	payload, err := applejwt.ParseJWT(signed)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var tx applejwt.TransactionInfo
	if err = json.Unmarshal(data, &tx); err != nil {
		return nil, err
	}
	return &tx, nil
}

func parseStoreKitSignedRenewal(signed string) (*applejwt.RenewalInfo, error) {
	payload, err := applejwt.ParseJWT(signed)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var renewal applejwt.RenewalInfo
	if err = json.Unmarshal(data, &renewal); err != nil {
		return nil, err
	}
	return &renewal, nil
}

func buildStoreKitJWT(cfg StoreKitAccountConfig) (string, error) {
	privateKey, err := parseAppleECPrivateKeyPEM(cfg.PrivateKey)
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": cfg.IssuerID,
		"iat": now,
		"exp": now + consts.AppleStoreKitJWTExpireSeconds,
		"aud": consts.AppleStoreKitJWTAudience,
		"bid": cfg.BundleID,
	})
	token.Header["kid"] = cfg.KeyID
	token.Header["typ"] = consts.AppleStoreKitJWTType
	return token.SignedString(privateKey)
}

func storeKitSubscriptionStatusURL(environment, anyTransactionId string) string {
	baseURL := consts.AppleStoreKitProductionBaseURL
	if strings.EqualFold(strings.TrimSpace(environment), consts.Sandbox) ||
		strings.EqualFold(strings.TrimSpace(environment), consts.AppleSubscriptionEnvironmentSandbox) {
		baseURL = consts.AppleStoreKitSandboxBaseURL
	}
	return baseURL + consts.AppleStoreKitSubscriptionPath + url.PathEscape(anyTransactionId)
}

// --- 内联自 util/apple_private_key.go（纯标准库依赖，避免引入含 dao 的 util 主包）---

func normalizeApplePrivateKeyPEM(privateKey string) string {
	privateKey = strings.TrimSpace(strings.TrimPrefix(privateKey, "\uFEFF"))
	if len(privateKey) >= 2 && privateKey[0] == '"' && privateKey[len(privateKey)-1] == '"' {
		if unquoted, err := strconv.Unquote(privateKey); err == nil {
			privateKey = unquoted
		}
	}
	for strings.Contains(privateKey, `\n`) || strings.Contains(privateKey, `\r`) {
		privateKey = strings.ReplaceAll(privateKey, `\r\n`, "\n")
		privateKey = strings.ReplaceAll(privateKey, `\n`, "\n")
		privateKey = strings.ReplaceAll(privateKey, `\r`, "\n")
	}
	privateKey = strings.ReplaceAll(privateKey, "\r\n", "\n")
	privateKey = strings.ReplaceAll(privateKey, "\r", "\n")
	privateKey = strings.ReplaceAll(privateKey, "\\\n", "\n")
	return normalizeApplePEMBlock(strings.TrimSpace(privateKey))
}

func parseAppleECPrivateKeyPEM(privateKey string) (*ecdsa.PrivateKey, error) {
	normalized := normalizeApplePrivateKeyPEM(privateKey)
	block, _ := pem.Decode([]byte(normalized))
	if block == nil {
		return nil, fmt.Errorf("Apple私钥不是有效的PEM格式")
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析Apple私钥失败: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("Apple私钥不是ECDSA私钥")
	}
	return key, nil
}

func normalizeApplePEMBlock(privateKey string) string {
	blocks := [][2]string{
		{consts.ApplePrivateKeyPEMHeader, consts.ApplePrivateKeyPEMFooter},
		{consts.AppleECPrivateKeyPEMHeader, consts.AppleECPrivateKeyPEMFooter},
	}
	for _, block := range blocks {
		start := strings.Index(privateKey, block[0])
		if start < 0 {
			continue
		}
		bodyStart := start + len(block[0])
		endOffset := strings.Index(privateKey[bodyStart:], block[1])
		if endOffset < 0 {
			continue
		}
		body := strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, privateKey[bodyStart:bodyStart+endOffset])
		if body == "" {
			continue
		}
		var builder strings.Builder
		builder.WriteString(block[0])
		builder.WriteByte('\n')
		for start := 0; start < len(body); start += 64 {
			end := start + 64
			if end > len(body) {
				end = len(body)
			}
			builder.WriteString(body[start:end])
			builder.WriteByte('\n')
		}
		builder.WriteString(block[1])
		return builder.String()
	}
	return privateKey
}
