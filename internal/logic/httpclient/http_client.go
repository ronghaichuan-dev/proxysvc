package httpclient

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"
)

// ClientOptions 描述 HTTP client 的创建选项。
// proxy-svc 只直连 Apple；AppleSearchAdsAuth 非空时走 Apple Ads 鉴权传输层。
type ClientOptions struct {
	DialTimeout        time.Duration
	RequestTimeout     time.Duration
	AppleSearchAdsAuth *AppleSearchAdsAuthConfig
	AccountInfo        string
	Path               string
}

// Request 描述一次外部 HTTP 请求。
type Request struct {
	Method  string
	URL     string
	Body    io.Reader
	Headers http.Header
}

// HTTPResponse 是系统共用的 HTTP 响应结果。
type HTTPResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// HTTPClient 统一封装 HTTP 请求执行和响应读取。
type HTTPClient struct {
	client *http.Client
}

// NewHTTPClient 创建直连的普通 HTTP client。
func NewHTTPClient(timeout time.Duration) *HTTPClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return NewHTTPClientWithClient(&http.Client{Timeout: timeout})
}

// NewHTTPClientWithClient 使用已有的标准库 HTTP client 创建统一请求客户端。
func NewHTTPClientWithClient(client *http.Client) *HTTPClient {
	if client == nil {
		client = &http.Client{}
	}
	return &HTTPClient{client: client}
}

// newClient 根据选项创建直连 HTTP client，Apple Ads 场景附加鉴权传输层。
func newClient(options ClientOptions) (*HTTPClient, error) {
	if options.AppleSearchAdsAuth != nil {
		client, err := NewAppleSearchAdsHTTPClient(*options.AppleSearchAdsAuth)
		if err != nil {
			return nil, err
		}
		return &HTTPClient{client: client}, nil
	}
	return NewHTTPClient(options.RequestTimeout), nil
}

// NewCheckClient 创建直连客户端，供直连运行时使用。
func NewCheckClient(options ClientOptions) (*HTTPClient, error) {
	return newClient(options)
}

// NewCompanyClient 创建指定公司的 HTTP client。
// proxy-svc 本机不连中心数据库，始终直连 Apple；保留公司参数以兼容既有调用方。
func NewCompanyClient(_ context.Context, _ int, options ClientOptions) (*HTTPClient, error) {
	return newClient(options)
}

// Client 返回底层标准库 client，仅用于需要注入 *http.Client 的第三方 SDK。
func (c *HTTPClient) Client() *http.Client {
	if c == nil || c.client == nil {
		return &http.Client{}
	}
	return c.client
}

// Do 创建并执行请求，读取响应体后返回，调用方无需再管理 response body。
func (c *HTTPClient) Do(ctx context.Context, request Request) (*HTTPResponse, error) {
	req, err := http.NewRequestWithContext(ctx, request.Method, request.URL, request.Body)
	if err != nil {
		return nil, err
	}
	if request.Headers != nil {
		req.Header = request.Headers.Clone()
	}

	resp, err := c.Client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &HTTPResponse{
		StatusCode: resp.StatusCode,
		Header:     resp.Header.Clone(),
		Body:       respBody,
	}, nil
}

// PostForm 使用 application/x-www-form-urlencoded 发起 POST 请求。
func (c *HTTPClient) PostForm(ctx context.Context, rawURL string, values interface{ Encode() string }) (*HTTPResponse, error) {
	return c.Do(ctx, Request{
		Method: http.MethodPost,
		URL:    rawURL,
		Body:   strings.NewReader(values.Encode()),
		Headers: http.Header{
			"Content-Type": []string{"application/x-www-form-urlencoded"},
		},
	})
}
