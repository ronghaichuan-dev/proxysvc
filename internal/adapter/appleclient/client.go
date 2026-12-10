package appleclient

import (
	"bytes"
	"context"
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

	"github.com/gogf/gf/v2/util/gconv"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// Response 是纯包内部的 HTTP 响应结果，字段与中心 httpclient.HTTPResponse 对齐。
// 单独定义是为了让 appleclient 不再 import 依赖 service/dao 的 httpclient 包。
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// HTTPClientFactory 由调用方注入，负责构造带鉴权的直连 HTTP 客户端。
// proxy-svc 注入直连实现。
// 接口返回的是最小执行器，使纯包本身不感知第三方组件。
type HTTPClientFactory interface {
	// NewClient 根据凭证构造 HTTP 执行器；path 用于需要按路径定制鉴权的场景，可为空。
	NewClient(ctx context.Context, creds *Credentials, path string) (Executor, error)
}

// Executor 是纯包对底层 HTTP 客户端的最小依赖。
type Executor interface {
	// Do 执行请求并返回完整响应（含状态码/响应头/响应体）。
	Do(ctx context.Context, method, rawURL string, body []byte, headers http.Header) (*Response, error)
	// Raw 暴露底层标准库 client，供 asasdk 等第三方 SDK 注入。
	Raw() *http.Client
}

// newDirectHTTPClient 构造显式禁用代理的直连 HTTP 客户端。
// 物理机必须直连 Apple：不能继承进程环境变量里的 HTTP_PROXY/HTTPS_PROXY，
// 否则隔离约束会被运行环境里偶然设置的代理悄悄破坏。
// 基于 http.DefaultTransport 克隆以保留连接复用等默认调优，仅把 Proxy 置 nil。
func newDirectHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, Timeout: timeout}
}

// directExecutor 是基于标准库 http.Client 的直连执行器，供物理机与单测使用。
type directExecutor struct {
	client *http.Client
}

// NewDirectExecutor 用标准库 client 构造直连执行器。
func NewDirectExecutor(client *http.Client) *directExecutor {
	if client == nil {
		client = newDirectHTTPClient(time.Duration(consts.AdSyncRequestTimeoutSeconds) * time.Second)
	}
	return &directExecutor{client: client}
}

// Do 执行请求并读取完整响应体，调用方无需管理 response body。
func (d *directExecutor) Do(ctx context.Context, method, rawURL string, body []byte, headers http.Header) (*Response, error) {
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, err
	}
	if len(headers) > 0 {
		req.Header = headers.Clone()
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: respBody}, nil
}

// Raw 返回底层标准库 client。
func (d *directExecutor) Raw() *http.Client { return d.client }

// DirectFactory 是物理机 proxy-svc 使用的直连工厂：只走 Apple Ads 鉴权 transport。
type DirectFactory struct{}

// NewClient 构造直连 Apple Ads 的执行器，凭证私钥只在本机内存中使用。
func (DirectFactory) NewClient(_ context.Context, creds *Credentials, _ string) (Executor, error) {
	client, err := NewDirectASAHTTPClient(AuthConfig{
		OrgID:          creds.OrgID,
		AdAccountID:    creds.AdAccountID,
		KeyID:          creds.KeyID,
		TeamID:         creds.TeamID,
		ClientID:       creds.ClientID,
		PrivateKeyPEM:  creds.PrivateKey,
		TokenLifetime:  20 * time.Minute,
		DialTimeout:    15 * time.Second,
		RequestTimeout: time.Duration(consts.AdSyncRequestTimeoutSeconds) * time.Second,
	})
	if err != nil {
		return nil, err
	}
	return NewDirectExecutor(client), nil
}

// Client 是 Apple Ads 纯 HTTP 客户端，所有请求能力按迭代逐步迁入。
// 本迭代（迭代 1）先迁移账号发现类方法，其余方法仍由中心 asa 适配器提供。
type Client struct {
	factory HTTPClientFactory
	// executorCache 按凭证指纹缓存执行器，使 authTransport 内的 OAuth token 在有效期内
	// 跨请求复用。否则报表同步的 campaign→adgroup→keyword 串行链路每请求一次 Apple API
	// 就要重换一次 token，token 端点耗时叠加会顶爆上游远程调用超时。
	executorCache sync.Map // fingerprint(string) -> Executor
}

// New 构造纯包客户端；factory 为空时默认使用直连工厂（物理机行为）。
func New(factory HTTPClientFactory) *Client {
	if factory == nil {
		factory = DirectFactory{}
	}
	return &Client{factory: factory}
}

// credentialsFingerprint 生成凭证指纹，作为执行器缓存键。
// 只纳入真正影响鉴权/代理的字段，避免 OrgTimezone 等展示字段变化导致 token 缓存无谓失效；
// 用摘要而非原始 accountInfo 作为 key，避免私钥明文长时间驻留 map 键。
func credentialsFingerprint(creds *Credentials) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		creds.OrgID, creds.AdAccountID, creds.KeyID, creds.TeamID,
		creds.ClientID, strconv.Itoa(creds.CompanyID), creds.PrivateKey,
		creds.Username, creds.Password,
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}

// newExecutor 解析凭证并取执行器：命中缓存直接复用（连带复用 OAuth token），
// 未命中才调用工厂构造并写入缓存。LoadOrStore 保证并发下同一凭证只构造一次执行器。
func (c *Client) newExecutor(ctx context.Context, accountInfo, path string) (Executor, *Credentials, error) {
	creds, err := ParseCredentials(accountInfo)
	if err != nil {
		return nil, nil, err
	}
	fingerprint := credentialsFingerprint(creds)
	if cached, ok := c.executorCache.Load(fingerprint); ok {
		return cached.(Executor), creds, nil
	}
	executor, err := c.factory.NewClient(ctx, creds, path)
	if err != nil {
		return nil, nil, &adapter.AdPlatformError{
			Code:       "AUTH_EXPIRED",
			Message:    "failed to create ASA HTTP client",
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	actual, _ := c.executorCache.LoadOrStore(fingerprint, executor)
	return actual.(Executor), creds, nil
}

// platformError 把非 2xx 状态统一映射为平台错误，码与文案与中心 asa 保持一致。
func platformError(message string, resp *Response) error {
	return &adapter.AdPlatformError{
		Code:       "PLATFORM_ERROR",
		Message:    message,
		Platform:   network,
		RawCode:    strconv.Itoa(resp.StatusCode),
		RawMessage: string(resp.Body),
	}
}

// platformURL 拼接 Platform API 完整地址。
func platformURL(path string) string {
	return consts.AppleAdsPlatformAPIBaseURL + strings.TrimLeft(path, "/")
}

// wrapErr 包装请求错误为平台错误，兼容中心 asa 的错误形态。
func wrapErr(msg string, err error) error {
	return &adapter.AdPlatformError{
		Code:       "PLATFORM_ERROR",
		Message:    msg,
		Platform:   network,
		RawMessage: err.Error(),
	}
}

// gconvInt64 把 JSON 解码后的数值统一转为 int64，兼容 string/float64/json.Number 等形态。
func gconvInt64(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case float64:
		return int64(typed)
	case json.Number:
		result, _ := typed.Int64()
		return result
	case string:
		result, _ := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return result
	default:
		return 0
	}
}

// cloneMap 浅拷贝 map，避免修改平台返回的原始对象。
func cloneMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	result := make(map[string]any, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

// doJSON 执行 JSON 请求并把响应解析到 out；供本迭代方法复用。
func (c *Client) doJSON(ctx context.Context, accountInfo string, method, path string, reqBody, out any) error {
	executor, _, err := c.newExecutor(ctx, accountInfo, path)
	if err != nil {
		return err
	}
	var body []byte
	if reqBody != nil {
		body, err = json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("序列化请求体失败: %w", err)
		}
	}
	headers := http.Header{}
	if len(body) > 0 {
		headers.Set("Content-Type", "application/json")
	}
	resp, err := executor.Do(ctx, method, platformURL(path), body, headers)
	if err != nil {
		return err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return parseResponseError(resp)
	}
	if out != nil && len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return fmt.Errorf("解析响应失败: %w", err)
		}
	}
	return nil
}

// parseResponseError 解析平台错误响应体，优先读取 errors[0] 的 message，失败时回退原始 body。
func parseResponseError(resp *Response) error {
	var payload struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err == nil && len(payload.Errors) > 0 && strings.TrimSpace(payload.Errors[0].Message) != "" {
		return &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    strings.TrimSpace(payload.Errors[0].Message),
			Platform:   network,
			RawCode:    strconv.Itoa(resp.StatusCode),
			RawMessage: string(resp.Body),
		}
	}
	return &adapter.AdPlatformError{
		Code:       "PLATFORM_ERROR",
		Message:    "Apple Ads Platform API request failed",
		Platform:   network,
		RawCode:    strconv.Itoa(resp.StatusCode),
		RawMessage: string(resp.Body),
	}
}

// gconvString 把任意值转为字符串，替代本包对 gconv.String 的直接依赖收敛点。
func gconvString(value any) string {
	return gconv.String(value)
}

// jsonUnmarshal 是 json.Unmarshal 的薄封装，收敛纯包内的 JSON 解析调用点。
func jsonUnmarshal(data []byte, out any) error {
	return json.Unmarshal(data, out)
}

// loggerWarn 记录非致命警告（如广告账户详情解析失败后回退 ACL），保持与中心日志风格一致。
func loggerWarn(err error) {
	if err != nil {
		logger.Warnf("[AppleClient] 查询广告账户详情失败，将回退其他方式: %v", err)
	}
}
