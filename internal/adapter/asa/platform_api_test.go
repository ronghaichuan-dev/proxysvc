package asa

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// TestRewriteASAPlatformCampaignQuery 验证广告系列旧 selector 已转换为 Platform query 请求。
func TestRewriteASAPlatformCampaignQuery(t *testing.T) {
	path, query, body, err := rewriteASAPlatformRequest(http.MethodPost, "campaigns/find", "", []byte(`{"conditions":[{"field":"adamId","operator":"EQUALS","values":["123"]}],"pagination":{"offset":10,"limit":20}}`))
	if err != nil {
		t.Fatalf("rewrite campaign query failed: %v", err)
	}
	if path != "campaigns/query" || query != "" {
		t.Fatalf("unexpected campaign query path/query: %q %q", path, query)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode converted payload failed: %v", err)
	}
	if payload["filters"] == nil || payload["pagination"] == nil {
		t.Fatalf("converted campaign query missing filters or pagination: %#v", payload)
	}
	filters, ok := payload["filters"].([]any)
	if !ok || len(filters) != 1 || filters[0].(map[string]any)["field"] != "promotedObjectId" {
		t.Fatalf("adamId should be converted to promotedObjectId: %#v", payload["filters"])
	}
}

// TestRewriteASAPlatformAdGroupQuery 验证广告组列表改用 Platform adgroups/query，并保留分页参数。
func TestRewriteASAPlatformAdGroupQuery(t *testing.T) {
	path, query, body, err := rewriteASAPlatformRequest(http.MethodPost, "adgroups/query", "", []byte(`{"filters":[{"field":"campaignId","operator":"EQUALS","value":"123"}],"pagination":{"offset":20,"pageSize":10,"fetchTotalCount":true}}`))
	if err != nil {
		t.Fatalf("rewrite ad group query failed: %v", err)
	}
	if path != "adgroups/query" || query != "" {
		t.Fatalf("unexpected ad group query path/query: %q %q", path, query)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode converted ad group query failed: %v", err)
	}
	filters, ok := payload["filters"].([]any)
	if !ok || len(filters) != 1 || filters[0].(map[string]any)["value"] != "123" {
		t.Fatalf("unexpected ad group query filters: %#v", payload["filters"])
	}
	pagination, ok := payload["pagination"].(map[string]any)
	if !ok || pagination["offset"] != float64(20) || pagination["pageSize"] != float64(10) {
		t.Fatalf("unexpected ad group query pagination: %#v", payload["pagination"])
	}
}

// TestRewriteASAPlatformReportQuery 验证旧报表路径和 ReportingRequest 已转换为 Platform 报表接口。
func TestRewriteASAPlatformReportQuery(t *testing.T) {
	path, _, body, err := rewriteASAPlatformRequest(http.MethodPost, "reports/campaigns/123/adgroups/456/keywords", "", []byte(`{"startTime":"2026-11-01","endTime":"2026-11-02","granularity":"DAILY","timeZone":"UTC"}`))
	if err != nil {
		t.Fatalf("rewrite report query failed: %v", err)
	}
	if path != "reports/apps/keywords/query" {
		t.Fatalf("unexpected report path: %q", path)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode converted report payload failed: %v", err)
	}
	filters, ok := payload["filters"].([]any)
	if !ok || len(filters) != 2 {
		t.Fatalf("unexpected report filters: %#v", payload["filters"])
	}
	pagination, ok := payload["pagination"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected report pagination: %#v", payload["pagination"])
	}
	if _, exists := pagination["fetchTotalCount"]; exists {
		t.Fatal("Platform report pagination must not contain fetchTotalCount")
	}
}

// TestRewriteASAPlatformCampaignReportMapsCampaignID 验证 Platform V1 广告系列报表的 metadata.id 会转换为旧模型的 campaignId。
func TestRewriteASAPlatformCampaignReportMapsCampaignID(t *testing.T) {
	body := rewriteASAPlatformResponse("reports/campaigns", http.MethodPost, []byte(`{"result":{"rows":[{"metadata":{"id":2144644802,"adGroupId":null,"keyword":null},"granularMetrics":[{"date":"2026-10-27"}]}],"pagination":{"totalCount":1,"offset":0,"pageSize":100}}}`))

	var response asasdk.ReportingResponseBody
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy campaign report failed: %v", err)
	}
	if response.ReportingCampaign == nil || response.ReportingCampaign.ReportingDataResponse == nil || len(response.ReportingCampaign.ReportingDataResponse.Rows) != 1 {
		t.Fatalf("unexpected legacy campaign report response: %s", body)
	}
	row := response.ReportingCampaign.ReportingDataResponse.Rows[0]
	if row.Metadata == nil || row.Metadata.CampaignID != 2144644802 {
		t.Fatalf("campaign id was not restored from metadata.id: %+v", row.Metadata)
	}
}

// TestRewriteASAPlatformAdGroupReportMapsAdGroupID 验证 Platform V1 广告组报表的 metadata.id 会转换为旧模型的 adGroupID。
func TestRewriteASAPlatformAdGroupReportMapsAdGroupID(t *testing.T) {
	body := rewriteASAPlatformResponse("reports/campaigns/123/adgroups", http.MethodPost, []byte(`{"result":{"rows":[{"metadata":{"id":456,"campaignId":123,"countryOrRegion":"SA"},"granularMetrics":[{"date":"2026-10-27"}]}],"pagination":{"totalCount":1,"offset":0,"pageSize":100}}}`))

	var response asasdk.ReportingResponseBody
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy ad group report failed: %v", err)
	}
	if response.ReportingCampaign == nil || response.ReportingCampaign.ReportingDataResponse == nil || len(response.ReportingCampaign.ReportingDataResponse.Rows) != 1 {
		t.Fatalf("unexpected legacy ad group report response: %s", body)
	}
	row := response.ReportingCampaign.ReportingDataResponse.Rows[0]
	if row.Metadata == nil || row.Metadata.AdGroupID != 456 {
		t.Fatalf("ad group id was not restored from metadata.id: %+v", row.Metadata)
	}
}

// TestRewriteASAPlatformReportMapsCpm 验证 Platform V1 报表的 cpm 会转换为旧 SDK 的 avgCPM。
func TestRewriteASAPlatformReportMapsCpm(t *testing.T) {
	body := rewriteASAPlatformResponse("reports/campaigns", http.MethodPost, []byte(`{"result":{"rows":[{"metadata":{"id":2144644802},"totalMetrics":{"cpm":{"amount":"451.0425","currency":"RMB"}}}]},"pagination":{"totalCount":1,"offset":0,"pageSize":100}}`))

	var response asasdk.ReportingResponseBody
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy cpm report failed: %v", err)
	}
	if response.ReportingCampaign == nil || response.ReportingCampaign.ReportingDataResponse == nil || len(response.ReportingCampaign.ReportingDataResponse.Rows) != 1 {
		t.Fatalf("unexpected legacy cpm report response: %s", body)
	}
	row := response.ReportingCampaign.ReportingDataResponse.Rows[0]
	if row.Total == nil || row.Total.AvgCPM == nil || row.Total.AvgCPM.Amount != "451.0425" || row.Total.AvgCPM.Currency != "RMB" {
		t.Fatalf("cpm was not restored as avgCPM: %+v", row.Total)
	}
}

// TestRewriteASAPlatformReportMapsCpt 验证 Platform V1 报表的 cpt 会转换为旧 SDK 的 avgCPT，确保广告花费同步保存 avg_cpt。
func TestRewriteASAPlatformReportMapsCpt(t *testing.T) {
	body := rewriteASAPlatformResponse("reports/campaigns", http.MethodPost, []byte(`{"result":{"rows":[{"metadata":{"id":2144644802},"granularMetrics":[{"date":"2026-11-09","cpt":{"amount":"0.1583","currency":"USD"}}]}]},"pagination":{"totalCount":1,"offset":0,"pageSize":100}}`))

	var response asasdk.ReportingResponseBody
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy cpt report failed: %v", err)
	}
	if response.ReportingCampaign == nil || response.ReportingCampaign.ReportingDataResponse == nil || len(response.ReportingCampaign.ReportingDataResponse.Rows) != 1 {
		t.Fatalf("unexpected legacy cpt report response: %s", body)
	}
	row := response.ReportingCampaign.ReportingDataResponse.Rows[0]
	if len(row.Granularity) != 1 || row.Granularity[0] == nil || row.Granularity[0].AvgCPT == nil || row.Granularity[0].AvgCPT.Amount != "0.1583" || row.Granularity[0].AvgCPT.Currency != "USD" {
		t.Fatalf("cpt was not restored as avgCPT: %+v", row.Granularity)
	}
}

// TestRewriteASAPlatformSearchTermReportFlattensMetadata 验证 Platform 搜索词报表的嵌套关键词字段会恢复为旧适配器可解析的结构。
func TestRewriteASAPlatformSearchTermReportFlattensMetadata(t *testing.T) {
	body := rewriteASAPlatformResponse("reports/campaigns/123/searchterms", http.MethodPost, []byte(`{"result":{"rows":[{"metadata":{"campaignId":123,"adGroupId":456,"searchTermText":"focus planner","searchTermSource":"TARGETED","keyword":{"id":789,"text":"focus","status":"ENABLED","displayStatus":"RUNNING","matchType":"EXACT","bid":{"amount":"1.20","currency":"USD"},"adGroup":{"name":"Focus group"}}},"granularMetrics":[{"date":"2026-11-11","impressions":10}]}]},"pagination":{"totalCount":1,"offset":0,"pageSize":100}}`))

	var response asaSearchTermReportResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy search term report failed: %v", err)
	}
	rows := response.Data.ReportingDataResponse.Rows
	if len(rows) != 1 {
		t.Fatalf("unexpected search term row count: %d body=%s", len(rows), body)
	}
	metadata := rows[0].Metadata
	if metadata.SearchTermText == nil || *metadata.SearchTermText != "focus planner" {
		t.Fatalf("search term text was not preserved: %+v", metadata)
	}
	if metadata.Keyword != "focus" || metadata.KeywordID != 789 || metadata.KeywordStatus != "ENABLED" || metadata.KeywordDisplayStatus != "RUNNING" {
		t.Fatalf("nested keyword metadata was not flattened: %+v", metadata)
	}
	if metadata.AdGroupName != "Focus group" || metadata.BidAmount == nil || metadata.BidAmount.Amount != "1.20" {
		t.Fatalf("nested ad group or bid metadata was not flattened: %+v", metadata)
	}
}

// TestRewriteASAPlatformTargetingKeywordListWithTrailingSlash 验证旧 SDK 的关键词列表结尾斜杠会转换为 Platform V1 查询接口。
func TestRewriteASAPlatformTargetingKeywordListWithTrailingSlash(t *testing.T) {
	path, _, body, err := rewriteASAPlatformRequest(http.MethodGet, "campaigns/123/adgroups/456/targetingkeywords/", "limit=25&offset=10", nil)
	if err != nil {
		t.Fatalf("rewrite targeting keyword list failed: %v", err)
	}
	if path != "keywords/query" {
		t.Fatalf("unexpected targeting keyword list path: %q", path)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode targeting keyword query failed: %v", err)
	}
	filters, ok := payload["filters"].([]any)
	if !ok || len(filters) != 1 || filters[0].(map[string]any)["value"] != "456" {
		t.Fatalf("unexpected targeting keyword filters: %#v", payload["filters"])
	}
	pagination, ok := payload["pagination"].(map[string]any)
	if !ok || pagination["offset"] != float64(10) || pagination["pageSize"] != float64(25) {
		t.Fatalf("unexpected targeting keyword pagination: %#v", payload["pagination"])
	}
}

// TestASAPlatformRequestMethodForQuery 验证旧 SDK 的 GET 查询请求会改为 Platform V1 要求的 POST。
func TestASAPlatformRequestMethodForQuery(t *testing.T) {
	if got := asaPlatformRequestMethod(http.MethodGet, "keywords/query"); got != http.MethodPost {
		t.Fatalf("keywords query method = %s, want POST", got)
	}
	if got := asaPlatformRequestMethod(http.MethodGet, "adgroups/123"); got != http.MethodGet {
		t.Fatalf("resource GET method = %s, want GET", got)
	}
	if got := asaPlatformRequestMethod(http.MethodPost, "keywords/query"); got != http.MethodPost {
		t.Fatalf("existing query POST method = %s, want POST", got)
	}
	if got := asaPlatformRequestMethod(http.MethodPut, "keywords/bulk-update"); got != http.MethodPost {
		t.Fatalf("bulk update method = %s, want POST", got)
	}
}

// TestASAPlatformDeleteCampaignPathKept 验证广告系列删除请求的路径与方法经 Platform 改写后保持不变。
// 本次新增：批量移除走 DELETE /v1/campaigns/{id}，需确认删除请求不被改写为 query 或变更方法。
func TestASAPlatformDeleteCampaignPathKept(t *testing.T) {
	path := fmt.Sprintf(consts.AppleAdsCampaignsDeletePathFormat, 12345)
	if got := asaPlatformRequestMethod(http.MethodDelete, path); got != http.MethodDelete {
		t.Fatalf("campaign delete method = %s, want DELETE", got)
	}
	newPath, query, body, err := rewriteASAPlatformRequest(http.MethodDelete, path, "", nil)
	if err != nil {
		t.Fatalf("rewrite campaign delete failed: %v", err)
	}
	if newPath != "campaigns/12345" || query != "" || body != nil {
		t.Fatalf("unexpected campaign delete rewrite: path=%q query=%q body=%q", newPath, query, string(body))
	}
}

// TestASAPlatformDeleteAdGroupPathRewritten 验证广告组删除请求会改写为 Apple 官方 DELETE /v1/adgroups/{id}。
// 本次新增：批量移除复用 DeleteAdGroup，需确认 SDK 的 campaigns/{cid}/adgroups/{agid} 路径被重写且方法保持 DELETE。
func TestASAPlatformDeleteAdGroupPathRewritten(t *testing.T) {
	legacyPath := "campaigns/111/adgroups/222"
	if got := asaPlatformRequestMethod(http.MethodDelete, legacyPath); got != http.MethodDelete {
		t.Fatalf("adgroup delete method = %s, want DELETE", got)
	}
	newPath, query, body, err := rewriteASAPlatformRequest(http.MethodDelete, legacyPath, "", nil)
	if err != nil {
		t.Fatalf("rewrite adgroup delete failed: %v", err)
	}
	if newPath != "adgroups/222" || query != "" || body != nil {
		t.Fatalf("unexpected adgroup delete rewrite: path=%q query=%q body=%q", newPath, query, string(body))
	}
}

// captureRoundTripper 捕获 transport 改写后真正发出的 HTTP 请求，用于断言最终请求的完整 URL。
type captureRoundTripper struct {
	req *http.Request
}

func (c *captureRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.req = req.Clone(req.Context())
	return &http.Response{
		StatusCode: http.StatusNoContent,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("")),
	}, nil
}

// TestASAPlatformDeleteAdGroupFinalRequest 端到端验证旧 SDK 请求经 asaPlatformTransport 改写后
// 真正发出的请求。本次统一改造后 DeleteAdGroup 已改走 doJSON，该测试继续锁定仍在使用 SDK
// 的写操作（如 UpdateNegativeKeyword）的 transport 改写链路，断言其命中 Platform V1。
func TestASAPlatformDeleteAdGroupFinalRequest(t *testing.T) {
	capture := &captureRoundTripper{}
	sdkClient := asasdk.NewClient(&http.Client{
		Transport: &asaPlatformTransport{next: capture},
	})

	if _, err := sdkClient.AdGroups.DeleteAdGroup(
		context.Background(), 111, 222,
	); err != nil {
		t.Fatalf("DeleteAdGroup failed: %v", err)
	}
	if capture.req == nil {
		t.Fatal("no outgoing request captured")
	}
	if capture.req.Method != http.MethodDelete {
		t.Fatalf("outgoing method = %s, want DELETE", capture.req.Method)
	}
	gotURL := capture.req.URL.Scheme + "://" + capture.req.URL.Host + capture.req.URL.Path
	wantURL := "https://api.ads.apple.com/v1/adgroups/222"
	if gotURL != wantURL {
		t.Fatalf("outgoing URL = %s, want %s", gotURL, wantURL)
	}
}

// TestASADeleteAdGroupDoJSONRequest 验证 DeleteAdGroup 统一走 doJSON 后，
// 传入的 campaigns/{cid}/adgroups/{agid} 会被改写并拼成官方 DELETE /v1/adgroups/{id}。
func TestASADeleteAdGroupDoJSONRequest(t *testing.T) {
	path := fmt.Sprintf("campaigns/%d/adgroups/%d", 111, 222)
	platformPath, query, body, err := rewriteASAPlatformRequest(http.MethodDelete, path, "", nil)
	if err != nil {
		t.Fatalf("rewrite delete ad group path failed: %v", err)
	}
	if platformPath != "adgroups/222" || query != "" || body != nil {
		t.Fatalf("unexpected rewrite: path=%q query=%q body=%q", platformPath, query, string(body))
	}
	if method := asaPlatformRequestMethod(http.MethodDelete, platformPath); method != http.MethodDelete {
		t.Fatalf("outgoing method = %s, want DELETE", method)
	}
	gotURL := asaPlatformURL(platformPath)
	wantURL := "https://api.ads.apple.com/v1/adgroups/222"
	if gotURL != wantURL {
		t.Fatalf("outgoing URL = %s, want %s", gotURL, wantURL)
	}
}

// TestRewriteASAPlatformKeywordDetailResponse 验证 Platform 单条关键词详情可转换为旧 SDK 的 data 响应。
func TestRewriteASAPlatformKeywordDetailResponse(t *testing.T) {
	body := rewriteASAPlatformResponse("keywords/123", http.MethodGet, []byte(`{"result":{"id":123,"adGroupId":456,"text":"demo","matchType":"EXACT","status":"ENABLED","bid":{"amount":"1.20","currency":"USD"},"modificationTime":"2026-11-11T05:00:00Z"}}`))
	var response struct {
		Data asasdk.Keyword `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy keyword detail failed: %v", err)
	}
	if response.Data.ID != 123 || response.Data.AdGroupID != 456 || response.Data.BidAmount.Amount != "1.20" || response.Data.Status != asasdk.KeywordStatus("ENABLED") {
		t.Fatalf("unexpected legacy keyword detail: %+v", response.Data)
	}
}

// TestBuildASAKeywordDetailBidPayload 验证单条关键词出价更新只生成 Platform V1 接受的 bid 字段。
func TestBuildASAKeywordDetailBidPayload(t *testing.T) {
	payload, err := buildASAKeywordDetailBidPayload(200, "RMB")
	if err != nil {
		t.Fatalf("build keyword bid payload failed: %v", err)
	}
	if len(payload) != 1 {
		t.Fatalf("single keyword update should contain only bid: %#v", payload)
	}
	money, ok := payload["bid"].(*asasdk.Money)
	if !ok || money.Amount != "2.00" || money.Currency != "RMB" {
		t.Fatalf("unexpected bid payload: %#v", payload["bid"])
	}
	if _, err := buildASAKeywordDetailBidPayload(0, "RMB"); err == nil {
		t.Fatal("zero bid should be rejected")
	}
}

// TestRewriteASAPlatformSingleKeywordUpdateRequest 验证单条关键词更新直接使用 Platform V1 资源路径和 PUT 方法。
func TestRewriteASAPlatformSingleKeywordUpdateRequest(t *testing.T) {
	path, query, body, err := rewriteASAPlatformRequest(http.MethodPut, "keywords/123", "", []byte(`{"bid":{"amount":"2.00","currency":"RMB"}}`))
	if err != nil {
		t.Fatalf("rewrite single keyword update failed: %v", err)
	}
	if path != "keywords/123" || query != "" || asaPlatformRequestMethod(http.MethodPut, path) != http.MethodPut {
		t.Fatalf("unexpected single keyword update path/query/method: %q %q %s", path, query, asaPlatformRequestMethod(http.MethodPut, path))
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode single keyword update payload failed: %v", err)
	}
	if len(payload) != 1 || payload["bid"] == nil {
		t.Fatalf("single keyword update should contain only bid: %#v", payload)
	}
}

// TestRewriteASAPlatformCampaignNegativeKeywordCreateAddsCampaignID 验证广告系列级否定关键词创建请求会补充 Platform V1 所需的 campaignId。
func TestRewriteASAPlatformCampaignNegativeKeywordCreateAddsCampaignID(t *testing.T) {
	path, _, body, err := rewriteASAPlatformRequest(http.MethodPost, "campaigns/123/negativekeywords/bulk", "", []byte(`[{"text":"free","matchType":"BROAD","status":"ACTIVE"}]`))
	if err != nil {
		t.Fatalf("rewrite campaign negative keyword create failed: %v", err)
	}
	if path != "negative-keywords/bulk-create" {
		t.Fatalf("unexpected campaign negative keyword path: %q", path)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode campaign negative keyword payload failed: %v", err)
	}
	items, ok := payload["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("unexpected campaign negative keyword items: %#v", payload["items"])
	}
	item := items[0].(map[string]any)["data"].(map[string]any)
	if item["campaignId"] != float64(123) || item["adGroupId"] != nil || item["status"] != "ENABLED" {
		t.Fatalf("unexpected campaign negative keyword scope: %#v", item)
	}
}

// TestRewriteASAPlatformBulkResponseUsesResultEntity 验证 Platform V1 bulk 响应的 result 实体会转换为旧 SDK data。
func TestRewriteASAPlatformBulkResponseUsesResultEntity(t *testing.T) {
	body := rewriteASAPlatformResponse("campaigns/123/negativekeywords/bulk", http.MethodPost, []byte(`{"result":[{"correlationId":0,"operation":"CREATE","success":true,"result":{"id":456,"campaignId":123,"text":"free","matchType":"BROAD","status":"ACTIVE"}}]}`))

	var response asasdk.NegativeKeywordListResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy bulk negative keyword response failed: %v", err)
	}
	if len(response.Keywords) != 1 || response.Keywords[0] == nil || response.Keywords[0].ID != 456 {
		t.Fatalf("bulk result entity was not restored: %+v", response.Keywords)
	}
}

// TestRewriteASAPlatformReportDropsLegacySorting 验证旧报表排序字段不会传给 Platform 报表接口。
func TestRewriteASAPlatformReportDropsLegacySorting(t *testing.T) {
	_, _, body, err := rewriteASAPlatformRequest(http.MethodPost, "reports/campaigns", "", []byte(`{"startTime":"2026-11-01","endTime":"2026-11-02","selector":{"orderBy":[{"field":"countryOrRegion","sortOrder":"ASCENDING"}]}}`))
	if err != nil {
		t.Fatalf("rewrite report sorting failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode converted report failed: %v", err)
	}
	if _, exists := payload["sorting"]; exists {
		t.Fatalf("legacy sorting should be omitted: %#v", payload["sorting"])
	}
}

// TestRewriteASAPlatformBulkDeleteArray 验证旧接口直接提交的 ID 数组会转换为 Platform bulk-delete items。
func TestRewriteASAPlatformBulkDeleteArray(t *testing.T) {
	path, _, body, err := rewriteASAPlatformRequest(http.MethodPost, "campaigns/123/adgroups/456/negativekeywords/delete/bulk", "", []byte(`[10,11]`))
	if err != nil {
		t.Fatalf("rewrite bulk delete failed: %v", err)
	}
	if path != "negative-keywords/bulk-delete" {
		t.Fatalf("unexpected bulk delete path: %q", path)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode converted bulk delete payload failed: %v", err)
	}
	items, ok := payload["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("unexpected bulk delete items: %#v", payload["items"])
	}
}

// TestRewriteASAPlatformResponse 验证 Platform result.rows 会转换为旧适配器可解析的 data 列表。
func TestRewriteASAPlatformResponse(t *testing.T) {
	body := rewriteASAPlatformResponse("campaigns/find", http.MethodPost, []byte(`{"result":{"rows":[{"id":123,"name":"demo"}],"pagination":{"totalCount":1,"offset":0,"pageSize":20}}}`))
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode legacy response failed: %v", err)
	}
	data, ok := payload["data"].([]any)
	if !ok || len(data) != 1 {
		t.Fatalf("unexpected legacy data: %#v", payload["data"])
	}
}

// TestRewriteASAPlatformAdGroupResponse 验证 Platform 广告组查询结果可被旧适配器模型解析。
func TestRewriteASAPlatformAdGroupResponse(t *testing.T) {
	body := rewriteASAPlatformResponse("adgroups/query", http.MethodPost, []byte(`{"result":{"rows":[{"id":456,"campaignId":123,"name":"demo","status":"ENABLED","cpaCap":{"value":{"amount":"5.00","currency":"USD"}}}],"pagination":{"totalCount":1,"offset":0,"pageSize":20}}}`))
	var payload struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode legacy ad group response failed: %v", err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("unexpected legacy ad group data: %#v", payload.Data)
	}
	var adGroup asasdk.AdGroup
	if err := json.Unmarshal(payload.Data[0], &adGroup); err != nil {
		t.Fatalf("decode SDK ad group failed: %v", err)
	}
	if adGroup.ID != 456 || adGroup.CampaignID != 123 || adGroup.Name != "demo" {
		t.Fatalf("unexpected ad group: %+v", adGroup)
	}
	if adGroup.CpaGoal == nil || adGroup.CpaGoal.Amount != "5.00" || adGroup.CpaGoal.Currency != "USD" {
		t.Fatalf("unexpected ad group cpa goal: %+v", adGroup.CpaGoal)
	}
	if mapped := mapAdGroup(&adGroup); mapped.TargetCpaAmount != 500 {
		t.Fatalf("unexpected mapped target CPA amount: %d", mapped.TargetCpaAmount)
	}
}

// TestLegacyASAEntityFromPlatformCampaignFields 验证 Platform V1 广告系列字段可恢复为旧同步模型。
func TestLegacyASAEntityFromPlatformCampaignFields(t *testing.T) {
	entity := legacyASAEntityFromPlatform(map[string]any{
		"id":               float64(456),
		"promotedObjectId": "123456",
		"dailyBudget": map[string]any{
			"value": map[string]any{"amount": "100.00", "currency": "USD"},
		},
		"bidStrategy": map[string]any{
			"bidStrategyType": "MAX_CONVERSIONS",
			"targetCpa": map[string]any{
				"value": map[string]any{"amount": "12.34", "currency": "USD"},
			},
		},
		"targeting": map[string]any{
			"supplyPlacement": map[string]any{"include": []any{"APPSTORE_SEARCH_RESULTS"}},
		},
	})

	if got := entity["dailyBudgetAmount"].(map[string]any)["amount"]; got != "100.00" {
		t.Fatalf("unexpected daily budget amount: %#v", got)
	}
	if got := entity["targetCpa"].(map[string]any)["amount"]; got != "12.34" {
		t.Fatalf("unexpected target CPA amount: %#v", got)
	}
	if got := entity["biddingStrategy"]; got != "MAX_CONVERSIONS" {
		t.Fatalf("unexpected bidding strategy: %#v", got)
	}
	if got := entity["adChannelType"]; got != consts.AppleAdsAdChannelSearch {
		t.Fatalf("unexpected ad channel type: %#v", got)
	}
	strategy, targetCpaAmount := asaCampaignBiddingSettings(mustMarshalASA(entity))
	if strategy != "MAX_CONVERSIONS" || targetCpaAmount != 1234 {
		t.Fatalf("unexpected parsed bidding settings strategy=%q targetCpaAmount=%d", strategy, targetCpaAmount)
	}
}

// TestLegacyASACampaignToPlatformBiddingPayload 验证旧广告系列编辑体转换为 Platform V1 的预算和自动出价结构。
func TestLegacyASACampaignToPlatformBiddingPayload(t *testing.T) {
	converted := legacyASACampaignToPlatform(map[string]any{
		"dailyBudgetAmount": map[string]any{"amount": "800", "currency": "RMB"},
		"biddingStrategy":   "MAX_CONVERSIONS",
		"targetCpa":         map[string]any{"amount": "2", "currency": "RMB"},
	})
	dailyBudget := converted["dailyBudget"].(map[string]any)["value"].(map[string]any)
	if dailyBudget["amount"] != "800" {
		t.Fatalf("unexpected Platform daily budget: %#v", converted["dailyBudget"])
	}
	if _, exists := converted["targetCpa"]; exists {
		t.Fatalf("targetCpa must not be sent to Platform V1: %#v", converted)
	}
	strategy := converted["bidStrategy"].(map[string]any)
	if strategy["bidStrategyGoal"] != "INSTALL" || strategy["bid"].(map[string]any)["amount"] != "2" {
		t.Fatalf("unexpected Platform bid strategy: %#v", strategy)
	}
}

// TestRewriteASAPlatformCampaignCreatePreservesLargeAdamID 验证大整数 App ID 转换为 Platform API 时不会变成科学计数法。
func TestRewriteASAPlatformCampaignCreatePreservesLargeAdamID(t *testing.T) {
	path, _, body, err := rewriteASAPlatformRequest(http.MethodPost, "campaigns", "", []byte(`{"adamId":6748907307,"billingEvent":"TAPS","countriesOrRegions":["AT"],"biddingStrategy":"MAX_CONVERSIONS","targetCpa":{"amount":"2.00","currency":"RMB"}}`))
	if err != nil {
		t.Fatalf("rewrite campaign create failed: %v", err)
	}
	if path != "campaigns" {
		t.Fatalf("unexpected campaign create path: %q", path)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode converted campaign create payload failed: %v", err)
	}
	if payload[consts.AppleAdsPlatformFieldPromotedObjectID] != "6748907307" {
		t.Fatalf("unexpected promoted object ID: %#v", payload[consts.AppleAdsPlatformFieldPromotedObjectID])
	}
	if payload[consts.AppleAdsPlatformFieldPromotedObjectType] != consts.AppleAdsPlatformObjectTypeAppStoreApp {
		t.Fatalf("unexpected promoted object type: %#v", payload[consts.AppleAdsPlatformFieldPromotedObjectType])
	}
	if payload["billingEvent"] != consts.AppleAdsBillingEventTaps {
		t.Fatalf("billingEvent must be preserved in Platform V1 payload: %#v", payload)
	}
	bidStrategy, ok := payload["bidStrategy"].(map[string]any)
	if !ok || bidStrategy["bidStrategyType"] != consts.AppleAdsBiddingStrategyMaxConversions || bidStrategy["bidStrategyGoal"] != "INSTALL" {
		t.Fatalf("unexpected Platform bidding strategy: %#v", payload["bidStrategy"])
	}
}

// TestRewriteASAPlatformAdGroupCreateResponsePreservesEntity 验证广告组创建响应不会被误转换为空列表并丢失 ID。
func TestRewriteASAPlatformAdGroupCreateResponsePreservesEntity(t *testing.T) {
	body := rewriteASAPlatformResponse("campaigns/2145103652/adgroups", http.MethodPost, []byte(`{"result":{"id":886958599,"campaignId":2145103652,"name":"Automated Search Match","pricingModel":"CPT"}}`))
	var response struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode legacy ad group create response failed: %v", err)
	}
	if response.Data == nil || response.Data["id"] != float64(886958599) {
		t.Fatalf("ad group create response lost entity ID: %s", body)
	}
}

// TestLegacyASAAdGroupUpdateTargetingToPlatform 验证旧广告组年龄定向字段转换为 Platform V1 支持的 minAge/maxAge。
func TestLegacyASAAdGroupUpdateTargetingToPlatform(t *testing.T) {
	converted := legacyASAAdGroupUpdateToPlatform(map[string]any{
		"targetingDimensions": map[string]any{
			"age":    map[string]any{"included": []any{map[string]any{"minAge": float64(20), "maxAge": float64(25)}}},
			"gender": map[string]any{"included": []any{"F", "M"}},
		},
	})
	targeting := converted["targeting"].(map[string]any)
	if _, exists := targeting["age"]; exists {
		t.Fatalf("legacy age field must not be sent to Platform V1: %#v", targeting)
	}
	if targeting["minAge"].(map[string]any)["include"].([]string)[0] != "20" || targeting["maxAge"].(map[string]any)["include"].([]string)[0] != "25" {
		t.Fatalf("unexpected Platform age targeting: %#v", targeting)
	}
	if targeting["gender"].(map[string]any)["include"].([]any)[0] != "F" {
		t.Fatalf("unexpected Platform gender targeting: %#v", targeting)
	}
}

// TestLegacyASAAdGroupUpdateMapsCpaGoalToCpaCap 验证旧 SDK 的 CPA 上限字段会转换为 Platform API 的 cpaCap。
func TestLegacyASAAdGroupUpdateMapsCpaGoalToCpaCap(t *testing.T) {
	converted := legacyASAAdGroupUpdateToPlatform(map[string]any{
		consts.AppleAdsRawFieldCpaGoal: map[string]any{"amount": "5.00", "currency": "USD"},
	})
	if _, exists := converted[consts.AppleAdsRawFieldCpaGoal]; exists {
		t.Fatalf("legacy cpaGoal must not be sent to Platform API: %#v", converted)
	}
	cpaCap, ok := converted[consts.AppleAdsPlatformFieldCpaCap].(map[string]any)
	if !ok {
		t.Fatalf("unexpected Platform cpaCap: %#v", converted[consts.AppleAdsPlatformFieldCpaCap])
	}
	cpaValue, ok := cpaCap["value"].(map[string]any)
	if !ok || cpaValue["amount"] != "5.00" || cpaValue["currency"] != "USD" {
		t.Fatalf("unexpected Platform cpaCap value: %#v", cpaCap["value"])
	}
	_, _, body, err := rewriteASAPlatformRequest(http.MethodPut, "campaigns/123/adgroups/456", "", mustMarshalASA(map[string]any{
		consts.AppleAdsRawFieldCpaGoal: map[string]any{"amount": "5.00", "currency": "USD"},
	}))
	if err != nil {
		t.Fatalf("rewrite ad group update failed: %v", err)
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode rewritten ad group update failed: %v", err)
	}
	if _, ok := request[consts.AppleAdsPlatformFieldCpaCap]; !ok {
		t.Fatalf("rewritten ad group update missing cpaCap: %#v", request)
	}
}

// TestLegacyASAAdGroupToPlatformConvertsCPCPricingModel 验证旧 SDK 的 CPC 计费模型会转换为 Platform API 的 CPT。
func TestLegacyASAAdGroupToPlatformConvertsCPCPricingModel(t *testing.T) {
	converted := legacyASAAdGroupToPlatform(map[string]any{
		"pricingModel":              consts.AppleAdsPricingModelCPC,
		"automatedKeywordsRequired": true,
		"targetingDimensions": map[string]any{
			"country": map[string]any{"included": []any{"AT"}},
		},
	}, "2145103652")
	if converted["pricingModel"] != consts.AppleAdsPlatformPricingModelCPT {
		t.Fatalf("expected Platform pricing model CPT, got %#v", converted["pricingModel"])
	}
	if converted["campaignId"] != int64(2145103652) {
		t.Fatalf("unexpected campaign ID: %#v", converted["campaignId"])
	}
	if _, exists := converted["targetingDimensions"]; exists {
		t.Fatalf("legacy targetingDimensions must not be sent to Platform API: %#v", converted)
	}
	targeting, ok := converted["targeting"].(map[string]any)
	if !ok || targeting["country"] == nil {
		t.Fatalf("expected converted country targeting: %#v", converted["targeting"])
	}
}

// TestLegacyASAAdGroupToPlatformConvertsCPMPricingModel 验证旧 SDK 的 CPM 广告组使用 Platform API 的 MANUAL_CPM/IMPRESSION 出价组合。
func TestLegacyASAAdGroupToPlatformConvertsCPMPricingModel(t *testing.T) {
	converted := legacyASAAdGroupToPlatform(map[string]any{
		"pricingModel":     consts.AppleAdsPricingModelCPM,
		"defaultBidAmount": map[string]any{"amount": "3.00", "currency": "USD"},
		"cpaGoal":          map[string]any{"amount": "1.00", "currency": "USD"},
	}, "2145103652")
	if converted["pricingModel"] != consts.AppleAdsPricingModelCPM {
		t.Fatalf("unexpected CPM pricing model: %#v", converted["pricingModel"])
	}
	strategy, ok := converted["bidStrategy"].(map[string]any)
	if !ok || strategy["bidStrategyType"] != consts.AppleAdsBiddingStrategyManualCPM || strategy["bidStrategyGoal"] != consts.AppleAdsBiddingGoalImpression {
		t.Fatalf("unexpected CPM bid strategy: %#v", converted["bidStrategy"])
	}
	if _, exists := converted["cpaGoal"]; exists {
		t.Fatalf("deprecated cpaGoal must not be sent to Platform API: %#v", converted)
	}
}

// TestLegacyASACampaignPlacementUsesPlatformEnum 验证旧产品页广告位置会转换为 Platform API 的 APPSTORE_PRODUCT_PAGES。
func TestLegacyASACampaignPlacementUsesPlatformEnum(t *testing.T) {
	converted := legacyASACampaignToPlatform(map[string]any{
		"supplySources": []any{consts.AppleAdsSupplySourceProductPagesBrowse},
	})
	targeting := converted["targeting"].(map[string]any)
	placement := targeting["supplyPlacement"].(map[string]any)["include"].([]string)
	if len(placement) != 1 || placement[0] != consts.AppleAdsPlatformSupplyPlacementProductPages {
		t.Fatalf("unexpected Platform placement: %#v", placement)
	}
}

// TestLegacyASAEntityFromPlatformRestoresProductPagePlacement 验证 Platform 产品页广告位置可恢复为旧 SDK 兼容值。
func TestLegacyASAEntityFromPlatformRestoresProductPagePlacement(t *testing.T) {
	entity := legacyASAEntityFromPlatform(map[string]any{
		"targeting": map[string]any{
			"supplyPlacement": map[string]any{"include": []any{consts.AppleAdsPlatformSupplyPlacementProductPages}},
		},
	})
	placements, ok := entity["supplySources"].([]string)
	if !ok || len(placements) != 1 || placements[0] != consts.AppleAdsSupplySourceProductPagesBrowse {
		t.Fatalf("unexpected legacy placement: %#v", entity["supplySources"])
	}
}

// TestLegacyASACampaignUpdatePreservesSchedule 验证 Platform CampaignUpdate 的开始和结束时间不会在迁移转换中丢失。
func TestLegacyASACampaignUpdatePreservesSchedule(t *testing.T) {
	converted := legacyASACampaignUpdateToPlatform(map[string]any{
		"startTime": "2026-12-01T00:00:00.000",
		"endTime":   "2026-12-31T00:00:00.000",
	})
	if converted["startTime"] != "2026-12-01T00:00:00.000" {
		t.Fatalf("campaign update lost startTime: %#v", converted)
	}
	if converted["endTime"] != "2026-12-31T00:00:00.000" {
		t.Fatalf("campaign update lost endTime: %#v", converted)
	}
}

// TestLegacyASAAdAndKeywordToPlatformUseNumericIDs 验证广告和关键词创建请求使用 Platform API 要求的 int64 关联 ID。
func TestLegacyASAAdAndKeywordToPlatformUseNumericIDs(t *testing.T) {
	ad := legacyASAAdToPlatform(map[string]any{"creativeId": float64(123)}, "456")
	if ad["adGroupId"] != int64(456) || ad["creativeId"] != int64(123) {
		t.Fatalf("unexpected ad IDs: %#v", ad)
	}
	keyword := legacyASAKeywordToPlatform(map[string]any{"text": "photo", "bidAmount": map[string]any{"amount": "1.00"}}, "456")
	if keyword["adGroupId"] != int64(456) {
		t.Fatalf("unexpected keyword ad group ID: %#v", keyword["adGroupId"])
	}
	if _, exists := keyword["bidAmount"]; exists {
		t.Fatalf("legacy bidAmount must be converted to bid: %#v", keyword)
	}
}

// TestLegacyASAAdUpdateToPlatformDropsCreativeID 验证广告更新请求不会提交 Platform API 只读的 creativeId。
func TestLegacyASAAdUpdateToPlatformDropsCreativeID(t *testing.T) {
	converted := legacyASAAdUpdateToPlatform(map[string]any{"name": "demo", "status": "ENABLED", "creativeId": float64(123)})
	if _, exists := converted["creativeId"]; exists {
		t.Fatalf("creativeId must not be sent in ad update: %#v", converted)
	}
}

// TestLegacyASACreativeToPlatformUsesStringAdamID 验证 Creative destination.parameters.adamId 使用 Platform API 要求的字符串类型。
func TestLegacyASACreativeToPlatformUsesStringAdamID(t *testing.T) {
	converted := legacyASACreativeToPlatform(map[string]any{
		"adamId":        float64(6748907307),
		"name":          "demo",
		"type":          consts.AppleAdsCreativeTypeDefaultProductPage,
		"productPageId": "",
	})
	destination := converted["destination"].(map[string]any)
	parameters := destination["parameters"].(map[string]any)
	if parameters["adamId"] != "6748907307" {
		t.Fatalf("unexpected creative adamId: %#v", parameters["adamId"])
	}
}

// TestLegacyASACreativeResponseFlattensPlatformFields 验证 Creative 查询响应可恢复为旧 SDK 所需的 type、adamId、productPageId 和 state 字段。
func TestLegacyASACreativeResponseFlattensPlatformFields(t *testing.T) {
	converted := legacyASAEntityFromPlatform(map[string]any{
		"id":           float64(123),
		"creativeType": consts.AppleAdsCreativeTypeCustomProductPage,
		"systemStatus": "VALID",
		"destination": map[string]any{
			"parameters": map[string]any{
				"adamId":        "6748907307",
				"productPageId": "page-1",
			},
		},
	})
	if converted["type"] != consts.AppleAdsCreativeTypeCustomProductPage || converted["adamId"] != int64(6748907307) || converted["productPageId"] != "page-1" || converted["state"] != "VALID" {
		t.Fatalf("unexpected creative response conversion: %#v", converted)
	}
}

// TestAddASAPlatformAdAccountIDUsesNumericValue 验证 CampaignCreate 的 adAccountId 使用 int64 而不是账号配置字符串。
func TestAddASAPlatformAdAccountIDUsesNumericValue(t *testing.T) {
	body := addASAPlatformAdAccountID("campaigns", http.MethodPost, `{"ad_account_id":"123456789"}`, []byte(`{"name":"demo"}`))
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode campaign payload failed: %v", err)
	}
	if payload["adAccountId"] != float64(123456789) {
		t.Fatalf("unexpected adAccountId: %#v", payload["adAccountId"])
	}
}

// TestRewriteASAPlatformGeoSearchPreservesQuery 验证 Platform Geo Search 的必需 query 参数不会被迁移层丢弃。
func TestRewriteASAPlatformGeoSearchPreservesQuery(t *testing.T) {
	path, query, body, err := rewriteASAPlatformRequest(http.MethodGet, "search/geo?supplySource=APPSTORE&entity=Country&query=*", "", nil)
	if err != nil {
		t.Fatalf("rewrite geo search failed: %v", err)
	}
	if path != "search/geo" || query != "supplySource=APPSTORE&entity=Country&query=*" || body != nil {
		t.Fatalf("unexpected geo search rewrite path=%q query=%q body=%s", path, query, string(body))
	}
}

// TestPlatformASAAdGroupTargetingToLegacy 验证 Platform V1 广告组详情的 minAge/maxAge 可恢复为旧 SDK 定向模型。
func TestPlatformASAAdGroupTargetingToLegacy(t *testing.T) {
	entity := legacyASAEntityFromPlatform(map[string]any{
		"id":         float64(456),
		"campaignId": float64(123),
		"targeting": map[string]any{
			"minAge":      map[string]any{"include": []any{"20"}},
			"maxAge":      map[string]any{"include": []any{"25"}},
			"deviceClass": map[string]any{"include": []any{"IPHONE"}},
		},
	})
	targetDimensions := entity["targetDimensions"].(map[string]any)
	age := targetDimensions["age"].(map[string]any)["included"].([]any)[0].(map[string]any)
	if age["minAge"] != 20 || age["maxAge"] != 25 {
		t.Fatalf("unexpected legacy age targeting: %#v", targetDimensions)
	}
}

// TestLegacyASAEntityFromPlatformRestoresCpaCap 验证 Platform API 返回的 cpaCap 会恢复为旧 SDK 的 cpaGoal。
func TestLegacyASAEntityFromPlatformRestoresCpaCap(t *testing.T) {
	entity := legacyASAEntityFromPlatform(map[string]any{
		consts.AppleAdsPlatformFieldCpaCap: map[string]any{
			"value": map[string]any{
				"amount":   "5.00",
				"currency": "USD",
			},
		},
	})
	cpaGoal, ok := entity[consts.AppleAdsRawFieldCpaGoal].(map[string]any)
	if !ok || cpaGoal["amount"] != "5.00" || cpaGoal["currency"] != "USD" {
		t.Fatalf("unexpected legacy cpaGoal: %#v", entity[consts.AppleAdsRawFieldCpaGoal])
	}
}

// TestRewriteASAPlatformKeywordQueries 验证 Platform V1 关键词查询结果可转换为旧关键词模型。
func TestRewriteASAPlatformKeywordQueries(t *testing.T) {
	for _, path := range []string{consts.AppleAdsPlatformKeywordsQueryPath, consts.AppleAdsPlatformNegativeKeywordsQueryPath} {
		body := rewriteASAPlatformResponse(path, http.MethodPost, []byte(`{"result":{"rows":[{"id":789,"adGroupId":456,"text":"demo","bid":{"amount":"1.00","currency":"USD"},"status":"ACTIVE"}],"pagination":{"totalCount":1,"offset":0,"pageSize":20}}}`))
		var payload struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode %s response failed: %v", path, err)
		}
		if len(payload.Data) != 1 {
			t.Fatalf("unexpected %s response rows: %#v", path, payload.Data)
		}
	}
}

// TestRewriteASAPlatformNegativeKeywordListWithTrailingSlash 验证旧 SDK 的结尾斜杠列表路径会转换为 Platform query 接口。
func TestRewriteASAPlatformNegativeKeywordListWithTrailingSlash(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "campaign", path: "campaigns/123/negativekeywords/", want: "negative-keywords/query"},
		{name: "ad group", path: "campaigns/123/adgroups/456/negativekeywords/", want: "negative-keywords/query"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, _, body, err := rewriteASAPlatformRequest(http.MethodGet, tt.path, "limit=100&offset=0", nil)
			if err != nil {
				t.Fatalf("rewrite negative keyword list failed: %v", err)
			}
			if path != tt.want {
				t.Fatalf("unexpected path: got %q want %q", path, tt.want)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("decode converted payload failed: %v", err)
			}
			if payload["filters"] == nil || payload["pagination"] == nil {
				t.Fatalf("converted query missing filters or pagination: %#v", payload)
			}
		})
	}
}

// TestRewriteASAPlatformSharedBudgetQuery 验证预算订单查询请求路径与响应保持 Platform V1 原生结构。
func TestRewriteASAPlatformSharedBudgetQuery(t *testing.T) {
	body := []byte(`{"filters":[{"field":"deleted","operator":"EQUALS","value":false}],"pagination":{"offset":0,"pageSize":100,"fetchTotalCount":true}}`)
	path, _, rewritten, err := rewriteASAPlatformRequest(http.MethodPost, consts.AppleAdsSharedBudgetsQueryPath, "", body)
	if err != nil {
		t.Fatalf("rewrite shared budget query failed: %v", err)
	}
	if path != consts.AppleAdsSharedBudgetsQueryPath {
		t.Fatalf("path = %q, want %q", path, consts.AppleAdsSharedBudgetsQueryPath)
	}
	var payload map[string]any
	if err := json.Unmarshal(rewritten, &payload); err != nil || payload["filters"] == nil || payload["pagination"] == nil {
		t.Fatalf("rewritten query lost filters/pagination: %s err=%v", rewritten, err)
	}

	raw := []byte(`{"result":[{"id":777,"invoiceDetail":{"name":"A","billingEmail":"b@example.com"}}],"pagination":{"totalCount":1}}`)
	if got := rewriteASAPlatformResponse(consts.AppleAdsSharedBudgetsQueryPath, http.MethodPost, raw); string(got) != string(raw) {
		t.Fatalf("shared budget response was rewritten: got %s, want %s", got, raw)
	}
}

// TestApplyASACampaignCreateSettlementFields 验证创建请求按结算方式提交预算订单或发票明细，二者不共存。
func TestApplyASACampaignCreateSettlementFields(t *testing.T) {
	// Apple 拒绝 budget order 与 invoiceDetail 同时出现，预算订单自带的发票明细只在本地保留。
	payload := map[string]any{
		"invoiceDetail": map[string]any{"name": "stale"},
	}
	applyASACampaignCreateSettlementFields(map[string]any{
		consts.AppleAdsExtraKeySettlementType: consts.AppleAdsSettlementTypeBudgetOrder,
		consts.AppleAdsExtraKeySharedBudgetID: float64(777890001),
		consts.AppleAdsExtraKeyInvoiceDetail: map[string]any{
			"name": "A", "billingEmail": "b@example.com", "ignored": "x",
		},
	}, payload)
	assignments, ok := payload["sharedBudgets"].([]map[string]any)
	if !ok || len(assignments) != 1 || assignments[0]["budgetId"] != int64(777890001) {
		t.Fatalf("sharedBudgets = %#v", payload["sharedBudgets"])
	}
	if _, exists := payload["invoiceDetail"]; exists {
		t.Fatalf("budget order request must not contain invoiceDetail, got %#v", payload["invoiceDetail"])
	}

	standard := map[string]any{
		"sharedBudgets": []map[string]any{{"budgetId": int64(777890001)}},
	}
	applyASACampaignCreateSettlementFields(map[string]any{
		consts.AppleAdsExtraKeySettlementType: consts.AppleAdsSettlementTypeStandardBilling,
		consts.AppleAdsExtraKeyInvoiceDetail: map[string]any{
			"name": "A", "billingEmail": "b@example.com", "ignored": "x",
		},
	}, standard)
	if _, exists := standard["sharedBudgets"]; exists {
		t.Fatalf("standard billing should not send sharedBudgets, got %#v", standard["sharedBudgets"])
	}
	detail, ok := standard["invoiceDetail"].(map[string]any)
	if !ok || detail["billingEmail"] != "b@example.com" || len(detail) != 2 {
		t.Fatalf("standard billing invoiceDetail = %#v", standard["invoiceDetail"])
	}
}

// TestBuildASACampaignUpdatePayloadSkipsSettlementFields 验证编辑请求不会把预算订单字段发给 Apple，
// 否则 PUT campaigns/{id} 会因组织级权限不足返回 403 FORBIDDEN。
func TestBuildASACampaignUpdatePayloadSkipsSettlementFields(t *testing.T) {
	name := "edited campaign"
	endDate := ""
	budgetAmount := int64(3500)
	payload, err := buildASACampaignUpdatePayload("USD", adapter.UpdateCampaignReq{
		Name:         &name,
		BudgetAmount: &budgetAmount,
		BudgetType:   ptrString("DAILY"),
		EndDate:      &endDate,
		Extra: map[string]any{
			consts.AppleAdsExtraKeySettlementType: consts.AppleAdsSettlementTypeBudgetOrder,
			consts.AppleAdsExtraKeySharedBudgetID: float64(777890001),
			consts.AppleAdsExtraKeyInvoiceDetail: map[string]any{
				"name": "A", "billingEmail": "b@example.com",
			},
			consts.AppleAdsExtraKeyStartDate: "2026-11-27T00:00:00.000",
		},
	})
	if err != nil {
		t.Fatalf("build update payload failed: %v", err)
	}
	campaign, ok := payload["campaign"].(map[string]any)
	if !ok {
		t.Fatalf("campaign payload missing: %#v", payload)
	}
	for _, key := range []string{"sharedBudgets", "invoiceDetail", "locInvoiceDetails"} {
		if _, exists := campaign[key]; exists {
			t.Fatalf("update payload must not contain %s, got %#v", key, campaign[key])
		}
	}
	if campaign["name"] != name {
		t.Fatalf("name = %#v, want %q", campaign["name"], name)
	}
	if campaign["dailyBudgetAmount"] == nil {
		t.Fatalf("dailyBudgetAmount missing from update payload: %#v", campaign)
	}
	if campaign["startTime"] != "2026-11-27T00:00:00.000" {
		t.Fatalf("startTime = %#v", campaign["startTime"])
	}
	if _, exists := campaign["endTime"]; !exists {
		t.Fatalf("endTime missing from update payload: %#v", campaign)
	}
	if !hasASACampaignSettlementExtra(map[string]any{consts.AppleAdsExtraKeySharedBudgetID: 1}) {
		t.Fatal("hasASACampaignSettlementExtra should detect shared_budget_id")
	}
}

func ptrString(value string) *string {
	return &value
}
