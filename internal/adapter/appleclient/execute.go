package appleclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// doJSONRawOnce 执行一次 Apple Platform API 请求，完成 legacy 路径/请求体/响应体转换，
// 走纯包 Executor（物理机注入直连执行器），可选记录原始请求。
// 逻辑与中心 asa.doJSONRawWithRecorderOnce 等价，但不依赖任何第三方组件。
func (c *Client) doJSONRawOnce(ctx context.Context, accountInfo string, method, path string, reqBody, out any, recorder adapter.RawRequestRecorder) ([]byte, http.Header, error) {
	var requestBody []byte
	fullURL := platformURL(path)
	record := func(status int, header http.Header, responseBody []byte, requestErr error) {
		if recorder == nil {
			return
		}
		var errorMessage string
		if requestErr != nil {
			errorMessage = requestErr.Error()
		}
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{
			Method:          method,
			URL:             fullURL,
			RequestBody:     append([]byte(nil), requestBody...),
			ResponseStatus:  status,
			ResponseHeaders: cloneASAResponseHeaders(header),
			ResponseBody:    append([]byte(nil), responseBody...),
			Error:           errorMessage,
		})
	}

	if reqBody != nil {
		var err error
		requestBody, err = json.Marshal(reqBody)
		if err != nil {
			recordASARequest(ctx, recorder, adapter.RawRequestRecord{Method: method, URL: fullURL, Error: err.Error()})
			return nil, nil, err
		}
	}
	platformPath, platformQuery, platformBody, rewriteErr := rewriteASAPlatformRequest(method, path, "", requestBody)
	if rewriteErr != nil {
		return nil, nil, rewriteErr
	}
	requestBody = platformBody
	requestBody = addASAPlatformAdAccountID(platformPath, method, accountInfo, requestBody)
	requestMethod := asaPlatformRequestMethod(method, platformPath)
	fullURL = platformURL(platformPath)
	if platformQuery != "" {
		fullURL += "?" + platformQuery
	}
	// 本次修复：创建广告系列携带预算订单（sharedBudgets）属于组织级操作，
	// 按官方文档需省略 X-AP-Context；用请求内容判定并打标记，由鉴权 transport 决定 header。
	if requestNeedsAppleAdsOrgContext(requestMethod, platformPath, requestBody) {
		ctx = withAppleAdsOrgContext(ctx)
	}

	executor, _, err := c.newExecutor(ctx, accountInfo, path)
	if err != nil {
		return nil, nil, err
	}
	headers := make(http.Header)
	if reqBody != nil {
		headers.Set("Content-Type", "application/json")
	}
	resp, err := executor.Do(ctx, requestMethod, fullURL, requestBody, headers)
	if err != nil {
		if errorsIsUnexpectedEOF(err) {
			err = fmt.Errorf("Apple Ads 响应体读取被截断: %w", err)
		}
		return nil, nil, err
	}
	respBytes := resp.Body
	if resp.StatusCode >= http.StatusBadRequest {
		errorCode := "PLATFORM_ERROR"
		if resp.StatusCode == http.StatusTooManyRequests {
			errorCode = consts.ASAImpressionShareRateLimitCode
		}
		platformErr := &adapter.AdPlatformError{
			Code:       errorCode,
			Message:    fmt.Sprintf("ASA API %s %s failed", requestMethod, path),
			Platform:   network,
			RawCode:    strconv.Itoa(resp.StatusCode),
			RawMessage: string(respBytes),
		}
		record(resp.StatusCode, resp.Header, respBytes, platformErr)
		return nil, resp.Header, platformErr
	}
	responsePath := legacyASAPath(path)
	if queryIndex := strings.Index(responsePath, "?"); queryIndex >= 0 {
		responsePath = responsePath[:queryIndex]
	}
	respBytes = rewriteASAPlatformResponse(responsePath, method, respBytes)
	if responseErr := parseASAResponseError(respBytes, fmt.Sprintf("ASA API %s %s failed", requestMethod, path)); responseErr != nil {
		record(resp.StatusCode, resp.Header, respBytes, responseErr)
		return nil, resp.Header, responseErr
	}
	record(resp.StatusCode, resp.Header, respBytes, nil)
	if out != nil && len(respBytes) > 0 {
		_ = json.Unmarshal(respBytes, out)
	}
	return respBytes, resp.Header, nil
}

// doJSONRaw 执行一次请求，不记录原始请求。
func (c *Client) doJSONRaw(ctx context.Context, accountInfo string, method, path string, reqBody, out any) ([]byte, http.Header, error) {
	return c.doJSONRawOnce(ctx, accountInfo, method, path, reqBody, out, nil)
}

// doJSONPlatform 执行一次 legacy 转换请求并把响应解析到 out（只读/写方法用，区别于账号方法的原生 doJSON）。
func (c *Client) doJSONPlatform(ctx context.Context, accountInfo string, method, path string, reqBody, out any) error {
	_, _, err := c.doJSONRaw(ctx, accountInfo, method, path, reqBody, out)
	return err
}

// recordASARequest 调用原始请求记录回调并隔离记录异常。
func recordASARequest(ctx context.Context, recorder adapter.RawRequestRecorder, record adapter.RawRequestRecord) {
	if recorder == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Errorf("[AppleClient] save raw request record panic: %v", recovered)
		}
	}()
	recorder(ctx, record)
}

// cloneASAResponseHeaders 复制响应头，避免底层 map 复用导致记录内容变化。
func cloneASAResponseHeaders(header http.Header) map[string][]string {
	if header == nil {
		return nil
	}
	result := make(map[string][]string, len(header))
	for key, values := range header {
		result[key] = append([]string(nil), values...)
	}
	return result
}

// parseASAResponseError 解析 Apple 响应体中的 error 信封（Platform API 兼容结构）。
func parseASAResponseError(responseBody []byte, defaultMessage string) error {
	if len(responseBody) == 0 {
		return nil
	}
	var envelope struct {
		Error *asasdk.ErrorResponseBody `json:"error"`
	}
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		return nil
	}
	return wrapAsaResponseError(defaultMessage, envelope.Error)
}

// wrapAsaResponseError 把 Apple 错误体转换为统一平台错误。
func wrapAsaResponseError(defaultMessage string, errBody *asasdk.ErrorResponseBody) error {
	if errBody == nil || len(errBody.Errors) == 0 {
		return nil
	}
	first := errBody.Errors[0]
	code := strings.TrimSpace(string(first.MessageCode))
	if code == "" {
		code = "PLATFORM_ERROR"
	}
	message := strings.TrimSpace(first.Message)
	if message == "" {
		message = defaultMessage
	}
	rawObj, _ := json.Marshal(errBody)
	rawMessage := string(rawObj)
	if strings.TrimSpace(first.Field) != "" {
		rawMessage = fmt.Sprintf("field=%s, %s", strings.TrimSpace(first.Field), rawMessage)
	}
	return &adapter.AdPlatformError{
		Code:       code,
		Message:    message,
		Platform:   network,
		RawMessage: rawMessage,
	}
}

// errorsIsUnexpectedEOF 判断是否为响应体截断错误。
func errorsIsUnexpectedEOF(err error) bool { return err.Error() == "unexpected EOF" }
