package appleclient

// 迭代4：AdServices 归因查询平移到零中心依赖的纯包。
// 归因 token 由调用方传入，HTTP 走标准库直连 Apple AdServices，不读取中心数据库。

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gogf/gf/v2/errors/gerror"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// GetAttributionInfo 用传入的归因 token 直连 Apple AdServices 查询归因信息，返回解析结果与原始响应体。
func (c *Client) GetAttributionInfo(ctx context.Context, token string) (*appleapi.AppleAttributionInfoResponse, string, error) {
	normalizedToken := normalizeAppleAttributionToken(token)
	if normalizedToken == "" {
		return nil, "", gerror.New("苹果归因 token 为空")
	}
	if normalizedToken != token {
		logger.Infof("[AppleClient] 苹果归因 token 已去除首尾空白后重试")
	}
	statusCode, headers, body, err := c.doAttributionRequest(ctx, normalizedToken)
	if err != nil {
		return nil, "", err
	}
	logger.Infof("[AppleClient] 苹果归因接口响应 statusCode:%d headers:%v", statusCode, headers)
	if statusCode == http.StatusNotFound {
		return nil, "", nil
	}
	if statusCode == http.StatusBadRequest && strings.EqualFold(strings.TrimSpace(string(body)), consts.AppleAdServicesInvalidTokenResponse) && normalizedToken != token {
		logger.Warnf("[AppleClient] 苹果归因 token 首尾空白归一化后仍无效")
	}
	if statusCode != http.StatusOK {
		return nil, string(body), gerror.Newf("%s苹果归因接口错误 statusCode:%d response:%s", consts.FeishuNotificationKeywords, statusCode, string(body))
	}
	result := &appleapi.AppleAttributionInfoResponse{}
	if err := json.Unmarshal(body, result); err != nil {
		return nil, string(body), err
	}
	return result, string(body), nil
}

func (c *Client) doAttributionRequest(ctx context.Context, token string) (int, http.Header, []byte, error) {
	client := newDirectHTTPClient(time.Duration(consts.AdSyncRequestTimeoutSeconds) * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, consts.AppleAdServicesAttributionURL, bytes.NewReader([]byte(token)))
	if err != nil {
		return 0, nil, nil, gerror.Newf("%s发送请求失败: %v", consts.FeishuNotificationKeywords, err)
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Content-Type", consts.AppleAdServicesContentTypeTextPlain)
	req.Header.Set("X-Apple-App-Store-Region", consts.AppleAdServicesDefaultAppStoreRegion)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, gerror.Newf("%s发送请求失败: %v", consts.FeishuNotificationKeywords, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, nil, gerror.Newf("%s读取响应失败: %v", consts.FeishuNotificationKeywords, err)
	}
	return resp.StatusCode, resp.Header, body, nil
}

func normalizeAppleAttributionToken(token string) string {
	trimmed := strings.Trim(strings.TrimSpace(token), "\ufeff")
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"") {
		if unquoted, err := strconv.Unquote(trimmed); err == nil {
			return strings.Trim(strings.TrimSpace(unquoted), "\ufeff")
		}
	}
	return trimmed
}
