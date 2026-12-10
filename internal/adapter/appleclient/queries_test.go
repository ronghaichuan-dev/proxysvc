package appleclient

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"proxy-svc/internal/adapter"
)

// 广告系列查询响应（Platform V1 result.rows 结构，经转换层变成 data[]）。
func campaignListBody(name string, status string) string {
	return `{"result":{"rows":[{"id":101,"name":"` + name + `","status":"` + status + `","adamId":6748907307,"budget":{"amount":"100","currency":"USD"}}],"pagination":{"totalCount":1}}}`
}

// TestListCampaigns 验证广告系列列表解析、分页总数、状态过滤与空结果。
func TestListCampaigns(t *testing.T) {
	queryURL := platformURL("campaigns/query")
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + queryURL: {
			StatusCode: http.StatusOK,
			Body:       []byte(campaignListBody("Camp A", "ENABLED")),
		},
	}}
	c := New(factory)
	res, err := c.ListCampaigns(context.Background(), validAccountInfo, adapter.ListOptions{})
	if err != nil {
		t.Fatalf("ListCampaigns failed: %v", err)
	}
	if len(res.Items) != 1 || res.Total != 1 {
		t.Fatalf("unexpected result: len=%d total=%d", len(res.Items), res.Total)
	}
	if res.Items[0].Name != "Camp A" || res.Items[0].AppId != "6748907307" {
		t.Fatalf("unexpected campaign: %+v", res.Items[0])
	}
	if res.Items[0].Status != adapter.StatusActive {
		t.Fatalf("status = %s, want %s", res.Items[0].Status, adapter.StatusActive)
	}

	// 状态过滤：请求 PAUSED 应过滤掉 ENABLED 的行。
	res2, err := c.ListCampaigns(context.Background(), validAccountInfo, adapter.ListOptions{Status: adapter.StatusPaused})
	if err != nil {
		t.Fatalf("ListCampaigns(filter) failed: %v", err)
	}
	if len(res2.Items) != 0 {
		t.Fatalf("filtered items = %d, want 0", len(res2.Items))
	}
}

// TestGetCampaign 验证详情映射和 NOT_FOUND。
func TestGetCampaign(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodGet + " " + platformURL("campaigns/101"): {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"result":{"id":101,"name":"Camp Detail","status":"PAUSED","adamId":6748907307}}`),
		},
	}}
	c := New(factory)
	got, err := c.GetCampaign(context.Background(), validAccountInfo, "101")
	if err != nil {
		t.Fatalf("GetCampaign failed: %v", err)
	}
	if got.Name != "Camp Detail" || got.Status != adapter.StatusPaused {
		t.Fatalf("unexpected campaign: %+v", got)
	}

	// 空 data → NOT_FOUND。
	factory2 := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodGet + " " + platformURL("campaigns/999"): {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"result":{}}`),
		},
	}}
	c2 := New(factory2)
	_, err = c2.GetCampaign(context.Background(), validAccountInfo, "999")
	if err == nil {
		t.Fatal("expected NOT_FOUND error")
	}
}

// TestGetCampaignInvalidParam 验证非法 campaignId 返回 INVALID_PARAM。
func TestGetCampaignInvalidParam(t *testing.T) {
	c := New(&stubExecutorFactory{responses: map[string]*Response{}})
	_, err := c.GetCampaign(context.Background(), validAccountInfo, "not-a-number")
	if err == nil {
		t.Fatal("expected INVALID_PARAM error")
	}
	pe, ok := err.(*adapter.AdPlatformError)
	if !ok || pe.Code != "INVALID_PARAM" {
		t.Fatalf("unexpected error: %+v", err)
	}
}

// TestListAdGroups 验证广告组列表映射（纯包跳过报表增强，avg cpm 为 0）。
func TestListAdGroups(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + platformURL("adgroups/query"): {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"result":{"rows":[{"id":201,"campaignId":101,"name":"AG A","status":"ENABLED","defaultBidAmount":{"amount":"0.5","currency":"USD"}}],"pagination":{"totalCount":1}}}`),
		},
	}}
	c := New(factory)
	res, err := c.ListAdGroups(context.Background(), validAccountInfo, "101", adapter.ListOptions{})
	if err != nil {
		t.Fatalf("ListAdGroups failed: %v", err)
	}
	if len(res.Items) != 1 || res.Total != 1 {
		t.Fatalf("unexpected result: len=%d total=%d", len(res.Items), res.Total)
	}
	if res.Items[0].Name != "AG A" || res.Items[0].AvgCpmAmount != 0 {
		t.Fatalf("unexpected adgroup: %+v", res.Items[0])
	}
}

// TestListAds 验证广告列表（GET campaigns/x/adgroups/y/ads 经转换走 ads/query）。
func TestListAds(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + platformURL("ads/query"): {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"result":{"rows":[{"id":301,"campaignId":101,"adGroupId":201,"name":"Ad A","status":"ENABLED"}],"pagination":{"totalCount":1}}}`),
		},
	}}
	c := New(factory)
	res, err := c.ListAds(context.Background(), validAccountInfo, "101:201", adapter.ListOptions{})
	if err != nil {
		t.Fatalf("ListAds failed: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Name != "Ad A" {
		t.Fatalf("unexpected ads: %+v", res.Items)
	}
	if res.Items[0].PlatformId != "101:201:301" {
		t.Fatalf("unexpected platform id: %s", res.Items[0].PlatformId)
	}
}

// TestListKeywordsEmpty 验证空关键词响应返回空切片而非 nil。
func TestListKeywordsEmpty(t *testing.T) {
	empty := `{"result":{"rows":[],"pagination":{"totalResults":0}}}`
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + platformURL("keywords/query"):          {StatusCode: http.StatusOK, Body: []byte(empty)},
		http.MethodPost + " " + platformURL("negative-keywords/query"): {StatusCode: http.StatusOK, Body: []byte(empty)},
	}}
	c := New(factory)
	res, err := c.ListKeywords(context.Background(), validAccountInfo, "101", "201", adapter.ListOptions{})
	if err != nil {
		t.Fatalf("ListKeywords failed: %v", err)
	}
	if res.Items == nil || len(res.Items) != 0 || res.Total != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

// TestQueryPlatformErrorMapping 验证非 2xx 响应映射为 PLATFORM_ERROR（含限流码）。
func TestQueryPlatformErrorMapping(t *testing.T) {
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + platformURL("campaigns/query"): {
			StatusCode: http.StatusTooManyRequests,
			Body:       []byte(`{"error":{"errors":[{"message":"rate limited"}]}}`),
		},
	}}
	c := New(factory)
	_, err := c.ListCampaigns(context.Background(), validAccountInfo, adapter.ListOptions{})
	if err == nil {
		t.Fatal("expected error")
	}
	pe, ok := err.(*adapter.AdPlatformError)
	if !ok {
		t.Fatalf("unexpected error type: %+v", err)
	}
	if !strings.Contains(pe.RawMessage, "RATE_LIMIT") {
		t.Fatalf("expected wrapped RATE_LIMIT, got: %+v", pe)
	}
}
