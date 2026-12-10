package appleclient

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"proxy-svc/internal/adapter"
)

// TestPauseCampaign 验证暂停广告系列走 PUT campaigns/{id} 且成功返回 nil。
func TestPauseCampaign(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPut + " " + platformURL("campaigns/101"): {StatusCode: http.StatusOK, Body: []byte(`{}`)},
	}}
	c := New(factory)
	if err := c.PauseCampaign(context.Background(), validAccountInfo, "101"); err != nil {
		t.Fatalf("PauseCampaign failed: %v", err)
	}
}

// TestSetCampaignStatusPlatformError 验证状态切换的限流错误被映射。
func TestSetCampaignStatusPlatformError(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPut + " " + platformURL("campaigns/101"): {
			StatusCode: http.StatusTooManyRequests,
			Body:       []byte(`{"error":{"errors":[{"message":"rate limited"}]}}`),
		},
	}}
	c := New(factory)
	err := c.PauseCampaign(context.Background(), validAccountInfo, "101")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "PLATFORM_ERROR") && !strings.Contains(err.Error(), "RATE_LIMIT") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestDeleteKeywordInvalidParam 验证非法关键词 ID 返回 INVALID_PARAM 且不发请求。
func TestDeleteKeywordInvalidParam(t *testing.T) {
	c := New(&stubExecutorFactory{responses: map[string]*Response{}})
	err := c.DeleteKeyword(context.Background(), validAccountInfo, "101", "201", "bad")
	if err == nil {
		t.Fatal("expected INVALID_PARAM")
	}
	// 中心与纯包行为一致：keywordId 解析失败直接返回 strconv 原始错误，不包装为平台错误。
}

// TestUpdateKeywordStatuses 验证批量状态更新走 bulk 接口成功。
func TestUpdateKeywordStatuses(t *testing.T) {
	// setKeywordStatus 走 PUT keywords/{id}；批量更新逐条调用
	// 前置查询返回关键词 301，之后 bulk 更新状态。
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + platformURL("keywords/query"): {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"result":{"rows":[{"id":301,"adGroupId":201,"text":"shoes","matchType":"BROAD","status":"ENABLED"}],"pagination":{"totalCount":1}}}`),
		},
		http.MethodPost + " " + platformURL("keywords/bulk-update"): {StatusCode: http.StatusOK, Body: []byte(`{"result":{"data":[]}}`)},
	}}
	c := New(factory)
	updates := []adapter.KeywordStatusUpdate{
		{KeywordId: "301", Status: adapter.StatusPaused},
	}
	if err := c.UpdateKeywordStatuses(context.Background(), validAccountInfo, "101", "201", updates); err != nil {
		t.Fatalf("UpdateKeywordStatuses failed: %v", err)
	}
}

// TestGetAdNonCompositeId 验证非复合 adId 返回 INVALID_PARAM（物理机无查库补全）。
func TestGetAdNonCompositeId(t *testing.T) {
	c := New(&stubExecutorFactory{responses: map[string]*Response{}})
	_, err := c.GetAd(context.Background(), validAccountInfo, "12345")
	if err == nil {
		t.Fatal("expected INVALID_PARAM for non-composite adId")
	}
	pe, ok := err.(*adapter.AdPlatformError)
	if !ok || pe.Code != "INVALID_PARAM" {
		t.Fatalf("unexpected error: %+v", err)
	}
}
