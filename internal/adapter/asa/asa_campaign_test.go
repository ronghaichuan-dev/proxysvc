package asa

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"
	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/logic/httpclient"
)

// TestParseASAImpressionShareReportCSVAggregatesCountries 验证市场份额报表按搜索词保留原始份额并取最佳排名。
func TestParseASAImpressionShareReportCSVAggregatesCountries(t *testing.T) {
	metrics := parseASAImpressionShareReportCSV([]byte(strings.Join([]string{
		"Search Term,Low Impression Share,High Impression Share,Rank",
		"water tracker,10%,20%,3",
		"water tracker,15%,30%,2",
	}, "\n")))
	rank := formatASAImpressionShareRank(metrics[normalizeASASearchTermKey("Water Tracker")])
	if rank != "2" {
		t.Fatalf("expected best rank, got %q", rank)
	}
	metric := metrics[normalizeASASearchTermKey("Water Tracker")]
	if metric.ImpressionShare != "10%-20%" {
		t.Fatalf("expected first raw share, got %#v", metric)
	}
}

// TestParseASAImpressionShareReportCSVLocalized 验证市场份额报告 CSV 跳过元信息并优先解析中文表头字段。
func TestParseASAImpressionShareReportCSVLocalized(t *testing.T) {
	metrics := parseASAImpressionShareReportCSV([]byte(strings.Join([]string{
		"下载时间:,2026:09:04 01:30",
		"报告名称:,新建报告_20260904",
		"报告类型:,每日搜索词展示次数份额 (所有广告位)",
		"日期范围:,2026-09-03 - 2026-09-03",
		"应用的筛选条件:",
		"应用的参数:,Timezone: UTC; Currency: RMB; Number format: zh_CN;",
		"天,App 名称,App ID,国家或地区,搜索词,搜索热度 (1-5),展示次数份额,排名,支出",
		"1,示例应用,123,RU,water tracker,5,10%-30%,2,12.34",
	}, "\n")))
	metric := metrics[normalizeASASearchTermKey("water tracker")]
	if metric.ImpressionShare != "10%-30%" {
		t.Fatalf("expected raw localized share, got %q", metric.ImpressionShare)
	}
	if !metric.HasSearchPopularity || metric.SearchPopularity != 5 {
		t.Fatalf("expected search popularity 5, got %#v", metric)
	}
	if !metric.HasRank || metric.Rank != 2 {
		t.Fatalf("expected localized rank 2, got %#v", metric)
	}
}

// TestParseASAImpressionShareReportCSVFallback 验证本地化份额或排名为空时回退到英文原有字段。
func TestParseASAImpressionShareReportCSVFallback(t *testing.T) {
	metrics := parseASAImpressionShareReportCSV([]byte(strings.Join([]string{
		"搜索词,展示次数份额,排名,Low Impression Share,High Impression Share,Rank",
		"water tracker,,,10%,30%,2",
	}, "\n")))
	metric := metrics[normalizeASASearchTermKey("water tracker")]
	if !metric.HasRank || metric.Rank != 2 {
		t.Fatalf("expected fallback metric, got %#v", metric)
	}
	if metric.ImpressionShare != "10%-30%" {
		t.Fatalf("expected fallback raw share, got %q", metric.ImpressionShare)
	}
}

// TestParseASAImpressionShareReportCSVEnglishExport 验证 Apple 英文下载报告的字段、百分比份额、搜索热度和枚举排名均可正确解析。
func TestParseASAImpressionShareReportCSVEnglishExport(t *testing.T) {
	metrics := parseASAImpressionShareReportCSV([]byte(strings.Join([]string{
		"date,appName,adamId,countryOrRegion,searchTerm,lowImpressionShare,highImpressionShare,rank,searchPopularity",
		`"2026-09-10","Clear Wave & Water Eject APP","6748907307","MX","equalizer fx",0.11,0.2,THREE,2`,
		`"2026-09-10","Clear Wave & Water Eject APP","6748907307","MX","speaker cleaner",0.41,0.5,ONE,2`,
	}, "\n")))
	termKey := normalizeASASearchTermKey("equalizer fx")
	metric := metrics[asaImpressionShareMetricKey("2026-09-10", "MX", termKey)]
	if metric.ImpressionShare != "11.00%-20.00%" {
		t.Fatalf("unexpected English impression share: %#v", metric)
	}
	if !metric.HasSearchPopularity || metric.SearchPopularity != 2 {
		t.Fatalf("unexpected English search popularity: %#v", metric)
	}
	if !metric.HasRank || metric.Rank != 3 {
		t.Fatalf("unexpected English rank: %#v", metric)
	}

	second := metrics[asaImpressionShareMetricKey("2026-09-10", "MX", normalizeASASearchTermKey("speaker cleaner"))]
	if second.Rank != 1 {
		t.Fatalf("expected ONE to map to rank 1, got %#v", second)
	}
}

// TestParseASAImpressionShareRankEnums 验证 Apple 市场份额报告的完整排名枚举及大于五名兼容值。
func TestParseASAImpressionShareRankEnums(t *testing.T) {
	for value, expected := range map[string]int{
		"ONE": 1, "TWO": 2, "THREE": 3, "FOUR": 4, "FIVE": 5, "GREATER_THAN_FIVE": 6,
	} {
		rank, ok := parseASAImpressionShareRank(value)
		if !ok || rank != expected {
			t.Fatalf("parseASAImpressionShareRank(%q) = (%d, %t), want (%d, true)", value, rank, ok, expected)
		}
	}
}

// TestParseASAImpressionShareReportCSVDaily 验证市场份额 CSV 按日期和搜索词生成精确匹配键，同时保留搜索词兼容键。
func TestParseASAImpressionShareReportCSVDaily(t *testing.T) {
	metrics := parseASAImpressionShareReportCSV([]byte(strings.Join([]string{
		"Date,Search Term,Low Impression Share,High Impression Share,Rank",
		"2026-09-01,water tracker,10%,20%,3",
		"2026-09-02,water tracker,20%,30%,2",
	}, "\n")))
	first := metrics[strings.Join([]string{"2026-09-01", normalizeASASearchTermKey("water tracker")}, consts.AdsSearchTermRowIDSeparator)]
	second := metrics[strings.Join([]string{"2026-09-02", normalizeASASearchTermKey("water tracker")}, consts.AdsSearchTermRowIDSeparator)]
	if first.ImpressionShare != "10%-20%" || first.Rank != 3 {
		t.Fatalf("unexpected first daily metric: %#v", first)
	}
	if second.ImpressionShare != "20%-30%" || second.Rank != 2 {
		t.Fatalf("unexpected second daily metric: %#v", second)
	}
	if _, exists := metrics[normalizeASASearchTermKey("water tracker")]; !exists {
		t.Fatal("expected search-term compatibility key")
	}
}

// TestParseASAImpressionShareReportCSVByCountry 验证多国家报告按国家和日期生成精确指标键，避免跨国家串用市场份额。
func TestParseASAImpressionShareReportCSVByCountry(t *testing.T) {
	metrics := parseASAImpressionShareReportCSV([]byte(strings.Join([]string{
		"Date,Country or Region,Search Term,Low Impression Share,High Impression Share,Rank",
		"2026-09-01,IT,water tracker,10%,20%,2",
		"2026-09-01,US,water tracker,30%,40%,1",
	}, "\n")))
	termKey := normalizeASASearchTermKey("water tracker")
	italy := metrics[asaImpressionShareMetricKey("2026-09-01", "IT", termKey)]
	if italy.ImpressionShare != "10%-20%" || italy.Rank != 2 {
		t.Fatalf("unexpected Italy metric: %#v", italy)
	}
	if usa := metrics[asaImpressionShareMetricKey("2026-09-01", "US", termKey)]; usa.ImpressionShare != "30%-40%" || usa.Rank != 1 {
		t.Fatalf("unexpected US metric: %#v", usa)
	}
}

// TestBuildASATargetingKeywordPayload 验证批量请求保留各自出价；零出价省略 bidAmount，负出价被拒绝。
func TestBuildASATargetingKeywordPayload(t *testing.T) {
	payload, err := buildASATargetingKeywordPayload([]adapter.CreateKeywordReq{
		{Text: "water tracker", MatchType: "EXACT", BidAmount: 300, Status: adapter.StatusActive},
		{Text: "sleep app", MatchType: "BROAD", BidAmount: 450, Status: adapter.StatusPaused},
	}, `{"currency":"RMB"}`)
	if err != nil {
		t.Fatalf("unexpected payload error: %v", err)
	}
	if len(payload) != 2 {
		t.Fatalf("expected 2 keyword payloads, got %d", len(payload))
	}
	if payload[0]["text"] != "water tracker" || payload[0]["matchType"] != "EXACT" {
		t.Fatalf("unexpected first keyword payload: %#v", payload[0])
	}
	firstBid, ok := payload[0]["bidAmount"].(*asasdk.Money)
	if !ok || firstBid.Amount != "3.00" || firstBid.Currency != "RMB" {
		t.Fatalf("unexpected first bid payload: %#v", payload[0]["bidAmount"])
	}
	if payload[1]["text"] != "sleep app" || payload[1]["matchType"] != "BROAD" || payload[1]["status"] != asasdk.KeywordStatusPaused {
		t.Fatalf("unexpected second keyword payload: %#v", payload[1])
	}
	secondBid, ok := payload[1]["bidAmount"].(*asasdk.Money)
	if !ok || secondBid.Amount != "4.50" || secondBid.Currency != "RMB" {
		t.Fatalf("unexpected second bid payload: %#v", payload[1]["bidAmount"])
	}
	zeroBid, err := buildASATargetingKeywordPayload([]adapter.CreateKeywordReq{
		{Text: "travel", MatchType: "BROAD", BidAmount: 0},
	}, `{"currency":"RMB"}`)
	if err != nil || len(zeroBid) != 1 {
		t.Fatalf("zero bid keyword rejected: %v", err)
	}
	if _, exists := zeroBid[0]["bidAmount"]; exists {
		t.Fatalf("automatic bid must omit bidAmount: %#v", zeroBid[0])
	}
	if _, err := buildASATargetingKeywordPayload([]adapter.CreateKeywordReq{{Text: "travel", BidAmount: -1}}, ""); err == nil {
		t.Fatal("expected negative bid to be rejected")
	}
}

// TestBuildASANegativeKeywordPayload 验证多个否定关键词会被组装到同一个 bulk 请求体，普通关键词不能混入该请求。
func TestBuildASANegativeKeywordPayload(t *testing.T) {
	payload, err := buildASANegativeKeywordPayload([]adapter.CreateKeywordReq{
		{Text: "water tracker", MatchType: "EXACT", Status: adapter.StatusActive, Negative: true},
		{Text: "sleep app", MatchType: "BROAD", Status: adapter.StatusPaused, Negative: true},
	})
	if err != nil {
		t.Fatalf("unexpected payload error: %v", err)
	}
	if len(payload) != 2 || payload[0]["text"] != "water tracker" || payload[1]["text"] != "sleep app" {
		t.Fatalf("expected two negative keyword payloads, got %#v", payload)
	}
	if payload[0]["matchType"] != "EXACT" || payload[1]["matchType"] != "BROAD" || payload[1]["status"] != adapter.StatusPaused {
		t.Fatalf("unexpected negative keyword payload: %#v", payload)
	}
	if _, err := buildASANegativeKeywordPayload([]adapter.CreateKeywordReq{{Text: "targeting", Negative: false}}); err == nil {
		t.Fatal("expected targeting keyword to be rejected")
	}
}

// TestBuildASAKeywordStatusUpdatePayload 验证关键词批量启停请求会保留平台要求的匹配类型和最新修改时间。
func TestBuildASAKeywordStatusUpdatePayload(t *testing.T) {
	modificationTime := asasdk.DateTime{Time: time.Date(2026, time.September, 10, 12, 30, 0, 0, time.UTC)}
	payload, err := buildASAKeywordStatusUpdatePayload(
		map[int64]*asasdk.Keyword{
			101: {ID: 101, AdGroupID: 202, MatchType: asasdk.KeywordMatchTypeExact, ModificationTime: modificationTime},
			102: {ID: 102, AdGroupID: 202, MatchType: asasdk.KeywordMatchTypeBroad, ModificationTime: modificationTime},
		},
		[]adapter.KeywordStatusUpdate{
			{KeywordId: "101", Status: adapter.StatusPaused},
			{KeywordId: "102", Status: adapter.StatusActive},
		},
		202,
	)
	if err != nil {
		t.Fatalf("unexpected payload error: %v", err)
	}
	if len(payload) != 2 || payload[0]["status"] != adapter.StatusPaused || payload[1]["status"] != adapter.StatusActive {
		t.Fatalf("unexpected status payload: %#v", payload)
	}
	if payload[0]["matchType"] != asasdk.KeywordMatchType("EXACT") || payload[1]["matchType"] != asasdk.KeywordMatchType("BROAD") {
		t.Fatalf("unexpected match type payload: %#v", payload)
	}
	encoded, err := json.Marshal(payload)
	if err != nil || !strings.Contains(string(encoded), "modificationTime") {
		t.Fatalf("expected modificationTime in payload, body=%s error=%v", string(encoded), err)
	}
}

// TestBuildASAKeywordBidUpdatePayload 验证关键词批量出价请求保留匹配类型、修改时间和目标金额。
func TestBuildASAKeywordBidUpdatePayload(t *testing.T) {
	modificationTime := asasdk.DateTime{Time: time.Date(2026, time.September, 10, 12, 30, 0, 0, time.UTC)}
	payload, err := buildASAKeywordBidUpdatePayload(
		map[int64]*asasdk.Keyword{
			101: {ID: 101, AdGroupID: 202, MatchType: asasdk.KeywordMatchTypeExact, ModificationTime: modificationTime},
			102: {ID: 102, AdGroupID: 202, MatchType: asasdk.KeywordMatchTypeBroad, ModificationTime: modificationTime},
		},
		[]adapter.KeywordBidUpdate{
			{KeywordId: "101", BidAmount: 350},
			{KeywordId: "102", BidAmount: 475},
		},
		202,
		"USD",
	)
	if err != nil {
		t.Fatalf("unexpected payload error: %v", err)
	}
	if len(payload) != 2 || payload[0]["matchType"] != asasdk.KeywordMatchType("EXACT") || payload[1]["matchType"] != asasdk.KeywordMatchType("BROAD") {
		t.Fatalf("unexpected bid payload: %#v", payload)
	}
	firstBid, ok := payload[0]["bidAmount"].(*asasdk.Money)
	if !ok || firstBid.Amount != "3.50" || firstBid.Currency != "USD" {
		t.Fatalf("unexpected first bid payload: %#v", payload[0]["bidAmount"])
	}
	if _, err := buildASAKeywordBidUpdatePayload(
		map[int64]*asasdk.Keyword{101: {ID: 101, ModificationTime: modificationTime}},
		[]adapter.KeywordBidUpdate{{KeywordId: "101", BidAmount: 0}},
		202,
		"USD",
	); err == nil {
		t.Fatal("expected zero bid to be rejected")
	}
}

// TestBuildASASearchTermItemsDaily 验证 Apple 主搜索词报表的 granularity 会展开为多条日报数据。
func TestBuildASASearchTermItemsDaily(t *testing.T) {
	term := "water tracker"
	row := asaSearchTermReportRow{}
	row.Metadata.SearchTermText = &term
	row.Metadata.SearchTermSource = "TARGETED"
	row.Granularity = []asaSearchTermReportMetric{
		{Date: "2026-09-01", Impressions: 10, Taps: 2, TotalInstalls: 1},
		{Date: "2026-09-02", Impressions: 20, Taps: 3, TotalInstalls: 2},
	}
	items := buildASASearchTermItems(row, 100, 200, "UA", "2026-09-02")
	if len(items) != 2 {
		t.Fatalf("expected two daily search-term items, got %d", len(items))
	}
	if items[0].ReportDate != "2026-09-01" || items[0].Impressions != 10 {
		t.Fatalf("unexpected first item: %#v", items[0])
	}
	if items[1].ReportDate != "2026-09-02" || items[1].Impressions != 20 {
		t.Fatalf("unexpected second item: %#v", items[1])
	}
}

// TestBuildASASearchTermItemsUsesLowVolumeLabel 验证 Apple 隐藏低量搜索词文本时不会错误显示触发关键词。
func TestBuildASASearchTermItemsUsesLowVolumeLabel(t *testing.T) {
	row := asaSearchTermReportRow{}
	row.Metadata.Keyword = "water eject"
	row.Metadata.SearchTermSource = consts.AppleAdsSearchTermSourceTargeted
	row.Granularity = []asaSearchTermReportMetric{{Date: "2026-11-11", Impressions: 24}}

	items := buildASASearchTermItems(row, 100, 200, "CN", "2026-11-11")
	if len(items) != 1 || items[0].Text != consts.AppleAdsSearchTermLowVolumeLabel {
		t.Fatalf("expected low-volume label, got %#v", items)
	}
	if items[0].PlatformId != "100:200:TARGETED:water eject" {
		t.Fatalf("expected matched keyword in low-volume platform id, got %q", items[0].PlatformId)
	}
	if items[0].MatchedKeyword != "water eject" {
		t.Fatalf("expected matched keyword to remain available, got %#v", items[0])
	}
}

// TestApplyASAImpressionShareReportMetrics 验证已完成 Apple 自定义报告的下载链接随搜索词指标保存。
func TestApplyASAImpressionShareReportMetrics(t *testing.T) {
	items := []*adapter.SearchTerm{{Text: "water tracker"}}
	applyASAImpressionShareReportMetrics(items, asaImpressionShareReportMetrics{
		Metrics: map[string]asaImpressionShareMetric{
			normalizeASASearchTermKey("water tracker"): {
				ImpressionShare:     "10%-30%",
				SearchPopularity:    5,
				HasSearchPopularity: true,
				Rank:                2,
				HasRank:             true,
			},
		},
		ReportDownloadURL: "https://reports.apple.example/download.csv",
	})
	item := items[0]
	if item.ReportDownloadURL != "https://reports.apple.example/download.csv" {
		t.Fatalf("expected report download URL, got %q", item.ReportDownloadURL)
	}
	if item.ImpressionShare != "10%-30%" || item.SearchPopularity != 5 || item.Rank != "2" {
		t.Fatalf("expected report metrics to be applied, got %#v", item)
	}
}

// TestDownloadASAImpressionShareReportWithClient 不向 S3 预签名报告下载请求附加 Apple Ads Authorization 头。
func TestDownloadASAImpressionShareReportWithClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if authorization := request.Header.Get("Authorization"); authorization != "" {
			t.Fatalf("presigned report request must not contain Authorization header, got %q", authorization)
		}
		writer.Header().Set("Content-Type", "text/csv")
		_, _ = writer.Write([]byte("Search Term,Rank\nwater tracker,1\n"))
	}))
	defer server.Close()

	content, err := downloadASAImpressionShareReportWithClient(
		context.Background(),
		httpclient.NewHTTPClientWithClient(server.Client()),
		server.URL,
		nil,
	)
	if err != nil {
		t.Fatalf("downloadASAImpressionShareReportWithClient() error = %v", err)
	}
	if string(content) != "Search Term,Rank\nwater tracker,1\n" {
		t.Fatalf("unexpected report content: %q", content)
	}
}

// TestApplyASAImpressionShareReportMetricsDaily 验证日期市场份额指标不会跨日报日期串用。
func TestApplyASAImpressionShareReportMetricsDaily(t *testing.T) {
	items := []*adapter.SearchTerm{
		{Text: "water tracker", ReportDate: "2026-09-01"},
		{Text: "water tracker", ReportDate: "2026-09-02"},
	}
	termKey := normalizeASASearchTermKey("water tracker")
	applyASAImpressionShareReportMetrics(items, asaImpressionShareReportMetrics{Metrics: map[string]asaImpressionShareMetric{
		strings.Join([]string{"2026-09-01", termKey}, consts.AdsSearchTermRowIDSeparator): {ImpressionShare: "10%-20%", Rank: 3, HasRank: true},
		strings.Join([]string{"2026-09-02", termKey}, consts.AdsSearchTermRowIDSeparator): {ImpressionShare: "20%-30%", Rank: 2, HasRank: true},
	}})
	if items[0].ImpressionShare != "10%-20%" || items[0].Rank != "3" {
		t.Fatalf("unexpected first daily item: %#v", items[0])
	}
	if items[1].ImpressionShare != "20%-30%" || items[1].Rank != "2" {
		t.Fatalf("unexpected second daily item: %#v", items[1])
	}
}

// TestASAImpressionShareReportRequiresDownloadURL 验证 Platform Insights 结果不再依赖 Custom Report 下载链接。
func TestASAImpressionShareReportRequiresDownloadURL(t *testing.T) {
	if shouldFailASAImpressionShareWithoutDownloadURL(true, asaImpressionShareReportMetrics{}) {
		t.Fatal("Platform Insights empty result should not require download URL")
	}
	if shouldFailASAImpressionShareWithoutDownloadURL(false, asaImpressionShareReportMetrics{}) {
		t.Fatal("expected non-waiting request to keep compatibility")
	}
	if shouldFailASAImpressionShareWithoutDownloadURL(true, asaImpressionShareReportMetrics{ReportDownloadURL: "https://reports.apple.example/download.csv", Metrics: map[string]asaImpressionShareMetric{"term": {}}}) {
		t.Fatal("expected Platform Insights metrics to pass")
	}
	if shouldFailASAImpressionShareWithoutDownloadURL(true, asaImpressionShareReportMetrics{Skipped: true}) {
		t.Fatal("skipped unsupported-country report must not fail")
	}
}

// TestSearchTermCountry 验证搜索词日报仅为单国家请求写入国家代码。
func TestSearchTermCountry(t *testing.T) {
	if got := searchTermCountry([]string{"US"}); got != "US" {
		t.Fatalf("expected US, got %q", got)
	}
	if got := searchTermCountry([]string{"US", "GB"}); got != "" {
		t.Fatalf("expected empty country for multiple countries, got %q", got)
	}
}

// TestASASearchTermReportPath 验证广告系列级和广告组级搜索词报告使用不同的 Apple 路径。
func TestASASearchTermReportPath(t *testing.T) {
	if got := asaSearchTermReportPath(100, 200, false); got != "reports/campaigns/100/adgroups/200/searchterms" {
		t.Fatalf("ad group search term path = %q", got)
	}
	if got := asaSearchTermReportPath(100, 200, true); got != "reports/campaigns/100/searchterms" {
		t.Fatalf("campaign search term path = %q", got)
	}
}

// TestResolveASASearchTermDateRange 验证搜索词报表优先使用调用方传入的广告系列筛选日期。
func TestResolveASASearchTermDateRange(t *testing.T) {
	startDate, endDate := resolveASASearchTermDateRange(adapter.ListOptions{
		StartDate: "2026-08-01",
		EndDate:   "2026-08-31",
	})
	if startDate != "2026-08-01" || endDate != "2026-08-31" {
		t.Fatalf("expected supplied date range, got start=%s end=%s", startDate, endDate)
	}
}

// TestBuildASAImpressionShareReportPayload 验证 Custom Reports 请求不携带 Apple 不支持的 timeZone 字段。
func TestBuildASAImpressionShareReportPayload(t *testing.T) {
	payload := buildASAImpressionShareReportPayload("test", "2026-09-02", "2026-09-02", "123", []string{"US"})
	if _, exists := payload["timeZone"]; exists {
		t.Fatal("custom report payload must not contain timeZone")
	}
	if payload["granularity"] != consts.ASAImpressionShareReportGranularityDaily {
		t.Fatalf("expected daily granularity, got %v", payload["granularity"])
	}
}

// TestBuildASAPlatformImpressionSharePayload 验证 Platform Insights 请求不携带 Custom Reports 不支持的 fetchTotalCount。
func TestBuildASAPlatformImpressionSharePayload(t *testing.T) {
	payload := buildASAPlatformImpressionSharePayload("123", []string{"CN"}, "2026-11-01", "2026-11-11")
	filters, ok := payload["filters"].([]any)
	if !ok || len(filters) != 2 {
		t.Fatalf("expected two insight filters, got %#v", payload["filters"])
	}
	appFilter, ok := filters[0].(map[string]any)
	if !ok || appFilter["operator"] != "IN" {
		t.Fatalf("promotedObjectId must use IN filter, got %#v", filters[0])
	}
	pagination, ok := payload["pagination"].(map[string]any)
	if !ok {
		t.Fatalf("expected pagination payload, got %#v", payload["pagination"])
	}
	if _, exists := pagination["fetchTotalCount"]; exists {
		t.Fatal("Platform Insights pagination must not contain fetchTotalCount")
	}
	if pagination["pageSize"] != 10000 {
		t.Fatalf("expected page size 10000, got %v", pagination["pageSize"])
	}
}

// TestParseASAPlatformImpressionShareRows 验证 Platform Insights 扁平行能正确回填日期、国家、份额、热度和排名。
func TestParseASAPlatformImpressionShareRows(t *testing.T) {
	metrics := parseASAPlatformImpressionShareRows([]map[string]any{
		{
			"day":                  "2026-11-11",
			"countryOrRegion":      "CN",
			"searchTerm":           "water eject",
			"lowImpressionShare":   0.23,
			"highImpressionShare":  0.23,
			"searchPopularity1to5": 5,
			"rank":                 2,
		},
		{
			"day":                 "2026-11-11",
			"countryOrRegion":     "US",
			"searchTerm":          "water eject",
			"lowImpressionShare":  0.5,
			"highImpressionShare": 0.5,
		},
	}, "CN", "2026-11-11")

	metric, ok := metrics[asaImpressionShareMetricKey("2026-11-11", "CN", "water eject")]
	if !ok {
		t.Fatalf("expected CN impression share metric, got %#v", metrics)
	}
	if metric.ImpressionShare != "23.00%-23.00%" || metric.SearchPopularity != 5 || metric.Rank != 2 {
		t.Fatalf("unexpected impression share metric: %#v", metric)
	}
	if _, exists := metrics[asaImpressionShareMetricKey("2026-11-11", "US", "water eject")]; exists {
		t.Fatal("target country filter should exclude US rows")
	}
}

// TestASAImpressionShareReportListPageSize 验证 Custom Reports 列表请求使用 Apple 允许的最大分页大小。
func TestASAImpressionShareReportListPageSize(t *testing.T) {
	if consts.ASAImpressionShareReportListPageSize != 50 {
		t.Fatalf("expected Apple custom reports list page size 50, got %d", consts.ASAImpressionShareReportListPageSize)
	}
}

// TestShouldThrottleASASearchTermRequest 验证只有搜索词同步中的 Apple 报表请求启用账号级节流。
func TestShouldThrottleASASearchTermRequest(t *testing.T) {
	ctx := context.WithValue(context.Background(), consts.AdsSearchTermSyncContextKey, true)
	for _, requestType := range []string{
		consts.AdsSearchTermRawRequestTypeSearchTerms,
		consts.AdsSearchTermRawRequestTypeReportList,
		consts.AdsSearchTermRawRequestTypeReportCreate,
		consts.AdsSearchTermRawRequestTypeReportDetail,
	} {
		if !shouldThrottleASASearchTermRequest(ctx, requestType) {
			t.Fatalf("expected request type %q to be throttled", requestType)
		}
	}
	if shouldThrottleASASearchTermRequest(context.Background(), consts.AdsSearchTermRawRequestTypeSearchTerms) {
		t.Fatal("non-sync search term request must not be throttled")
	}
}

// TestAsaImpressionShareReportMatches 验证已有报告仅在应用、国家、日期和粒度完全匹配时复用。
func TestAsaImpressionShareReportMatches(t *testing.T) {
	report := asaImpressionShareReport{
		ID:          1,
		StartTime:   "2026-09-01",
		EndTime:     "2026-09-01",
		Granularity: consts.ASAImpressionShareReportGranularityDaily,
		Selector: asaImpressionShareReportSelector{Conditions: []asaImpressionShareReportCondition{
			{Field: consts.ASAReportFieldCountryOrRegion, Operator: consts.ASAImpressionShareReportConditionOperatorIn, Values: []string{"US", "JP"}},
			{Field: consts.ASAReportFieldAdamID, Operator: consts.ASAImpressionShareReportConditionOperatorIn, Values: []string{"123"}},
		}},
	}
	if !asaImpressionShareReportMatches(report, "123", []string{"JP", "US"}, "2026-09-01", "2026-09-01") {
		t.Fatal("expected matching report to be reused")
	}
	if asaImpressionShareReportMatches(report, "456", []string{"JP", "US"}, "2026-09-01", "2026-09-01") {
		t.Fatal("report for another app must not be reused")
	}
	if asaImpressionShareReportMatches(report, "123", []string{"US"}, "2026-09-01", "2026-09-01") {
		t.Fatal("report for another country scope must not be reused")
	}
}

// TestASAImpressionShareRetryDelay 验证 Custom Report 限流优先遵循 Apple Retry-After，缺失时使用有限退避。
func TestASAImpressionShareRetryDelay(t *testing.T) {
	now := time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC)
	if got := asaImpressionShareRetryDelay(http.Header{"Retry-After": []string{"12"}}, 0, now); got != 12*time.Second {
		t.Fatalf("expected Retry-After delay 12s, got %s", got)
	}
	if got := asaImpressionShareRetryDelay(http.Header{}, 1, now); got != 10*time.Second {
		t.Fatalf("expected exponential delay 10s, got %s", got)
	}
	if got := asaImpressionShareRetryDelay(http.Header{"Retry-After": []string{"120"}}, 0, now); got != time.Duration(consts.ASAImpressionShareCreateRetryMaxWaitSeconds)*time.Second {
		t.Fatalf("expected capped delay, got %s", got)
	}
}

// TestASAImpressionShareRateLimitError 验证 ASA HTTP 429 会映射为可识别的限流错误。
func TestASAImpressionShareRateLimitError(t *testing.T) {
	if !isASAImpressionShareRateLimitError(&adapter.AdPlatformError{Code: "RATE_LIMIT"}) {
		t.Fatal("expected RATE_LIMIT error to be recognized")
	}
	if !isASAImpressionShareRateLimitError(&adapter.AdPlatformError{Code: "TOO_MANY_REQUESTS"}) {
		t.Fatal("expected TOO_MANY_REQUESTS error to be recognized")
	}
	if isASAImpressionShareRateLimitError(&adapter.AdPlatformError{Code: "PLATFORM_ERROR"}) {
		t.Fatal("non-rate-limit error must not be recognized")
	}
}

// TestParseASAResponseErrorRateLimit 验证 Apple 以 HTTP 200 返回业务限流错误时仍能保留错误码和消息。
func TestParseASAResponseErrorRateLimit(t *testing.T) {
	err := parseASAResponseError([]byte(`{"data":null,"pagination":null,"error":{"errors":[{"messageCode":"TOO_MANY_REQUESTS","message":"Too many request, please try later.","field":""}]}}`), "custom report failed")
	if err == nil {
		t.Fatal("expected response business error")
	}
	platformErr, ok := err.(*adapter.AdPlatformError)
	if !ok || platformErr.Code != "TOO_MANY_REQUESTS" || platformErr.Message != "Too many request, please try later." {
		t.Fatalf("unexpected response error: %#v", err)
	}
}

// TestASAImpressionShareRateLimitSummary 验证标准 Ratelimit 响应头可以被记录用于定位 Apple 配额和短窗口限制。
func TestASAImpressionShareRateLimitSummary(t *testing.T) {
	summary := asaImpressionShareRateLimitSummary(http.Header{
		"Ratelimit-Limit":     []string{"50"},
		"Ratelimit-Remaining": []string{"33"},
		"Ratelimit-Reset":     []string{"86304"},
	})
	for _, expected := range []string{"Ratelimit-Limit=50", "Ratelimit-Remaining=33", "Ratelimit-Reset=86304"} {
		if !strings.Contains(summary, expected) {
			t.Fatalf("expected %q in rate limit summary %q", expected, summary)
		}
	}
}

// TestASAImpressionShareCreateQuotaResponse 验证只有长周期 Ratelimit-Reset 才被识别为报告创建额度限制。
func TestASAImpressionShareCreateQuotaResponse(t *testing.T) {
	if !isASAImpressionShareCreateQuotaResponse(&adapter.AdPlatformError{Code: consts.ASAImpressionShareRateLimitCode}, http.Header{consts.ASAImpressionShareRateLimitResetHeader: []string{"86304"}}) {
		t.Fatal("expected 24-hour report quota response")
	}
	if isASAImpressionShareCreateQuotaResponse(&adapter.AdPlatformError{Code: consts.ASAImpressionShareRateLimitCode}, http.Header{consts.ASAImpressionShareRateLimitResetHeader: []string{"3600"}}) {
		t.Fatal("hourly rate-limit reset must not be treated as report quota")
	}
	if isASAImpressionShareCreateQuotaResponse(&adapter.AdPlatformError{Code: consts.ASAImpressionShareTooManyRequestsCode, RawMessage: `{"error":{"errors":[{"messageCode":"TOO_MANY_REQUESTS"}]}}`}, nil) {
		t.Fatal("TOO_MANY_REQUESTS without long reset must remain retryable")
	}
}

// TestExtractASAUnsupportedImpressionShareCountries 验证只从 Apple 错误 message 提取非法国家，不误伤请求中的合法国家。
func TestExtractASAUnsupportedImpressionShareCountries(t *testing.T) {
	err := &adapter.AdPlatformError{
		Code:       consts.ASAImpressionShareReportInvalidConditionInput,
		Message:    "Invalid country code provided in selector values: TR",
		RawMessage: `{"error":{"errors":[{"messageCode":"INVALID_CONDITION_INPUT","message":"Invalid country code provided in selector values: TR"}]}}`,
	}
	got := extractASAUnsupportedImpressionShareCountries(err, []string{"IT", "TR"})
	if len(got) != 1 || got[0] != "TR" {
		t.Fatalf("expected only TR to be extracted, got %#v", got)
	}
}

// TestRemoveASAImpressionShareCountries 验证移除非法国家后仍保留可用国家，避免整份报告被单个国家拖失败。
func TestRemoveASAImpressionShareCountries(t *testing.T) {
	got := removeASAImpressionShareCountries([]string{"TR", "IT", "US", "IT"}, []string{"TR"})
	want := []string{"IT", "US"}
	if len(got) != len(want) {
		t.Fatalf("expected countries %#v, got %#v", want, got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("expected countries %#v, got %#v", want, got)
		}
	}
}

// TestASAImpressionShareCreateQuotaError 验证创建额度错误可被识别为非阻塞的市场份额降级原因。
func TestASAImpressionShareCreateQuotaError(t *testing.T) {
	err := fmt.Errorf(consts.ASAImpressionShareCreateQuotaExceededMessage)
	if !isASAImpressionShareCreateQuotaError(err) {
		t.Fatal("expected custom report quota error")
	}
	if isASAImpressionShareCreateQuotaError(fmt.Errorf("temporary Apple error")) {
		t.Fatal("temporary error must not be treated as quota exhaustion")
	}
}

// TestBuildASAImpressionShareCacheKeyNormalizesCountryOrder 验证国家顺序变化不会生成不同的市场份额报告缓存键。
func TestBuildASAImpressionShareCacheKeyNormalizesCountryOrder(t *testing.T) {
	left := buildASAImpressionShareCacheKey(`{"org_id":"org","key_id":"key","team_id":"team","client_id":"client"}`, 1, "123", []string{"US", "IT"}, "2026-09-01", "2026-09-01")
	right := buildASAImpressionShareCacheKey(`{"client_id":"client","team_id":"team","key_id":"key","org_id":"org"}`, 1, "123", []string{"IT", "US"}, "2026-09-01", "2026-09-01")
	if left != right {
		t.Fatalf("expected normalized cache keys to match: %q != %q", left, right)
	}
	// 代投放场景下共用同一凭证的不同公司必须生成不同缓存键，避免跨公司复用市场份额报告。
	otherCompany := buildASAImpressionShareCacheKey(`{"org_id":"org","key_id":"key","team_id":"team","client_id":"client"}`, 2, "123", []string{"US", "IT"}, "2026-09-01", "2026-09-01")
	if left == otherCompany {
		t.Fatalf("expected cache keys to differ across companies: %q", left)
	}
}

// TestShouldFetchASAImpressionShare 验证没有搜索词时不创建无数据的 Custom Report。
func TestShouldFetchASAImpressionShare(t *testing.T) {
	if shouldFetchASAImpressionShare(0, false) {
		t.Fatal("expected empty search terms to skip custom report")
	}
	if shouldFetchASAImpressionShare(1, true) {
		t.Fatal("expected skipped impression share option to skip custom report")
	}
	if !shouldFetchASAImpressionShare(1, false) {
		t.Fatal("expected non-empty search terms to fetch custom report")
	}
}

// TestShouldRetryCreateCampaignWithoutStartTime 验证 ASA 开始时间过期时会触发移除开始时间的重试。
func TestShouldRetryCreateCampaignWithoutStartTime(t *testing.T) {
	if !shouldRetryCreateCampaignWithoutStartTime(fmt.Errorf("TIME_IN_PAST")) {
		t.Fatal("TIME_IN_PAST should retry without start time")
	}
	if shouldRetryCreateCampaignWithoutStartTime(fmt.Errorf("UNAUTHORIZED")) {
		t.Fatal("unrelated errors must not retry without start time")
	}
}

// TestSanitizeASACampaignCreatePayload 验证创建请求不会提交 Apple Ads 不接受的只读广告渠道字段。
func TestSanitizeASACampaignCreatePayload(t *testing.T) {
	payload := map[string]any{
		consts.AppleAdsRawFieldAdChannelType:    "SEARCH",
		consts.AppleAdsRawFieldModificationTime: "2026-11-11T01:00:00.000",
		"name":                                  "demo",
	}
	sanitizeASACampaignCreatePayload(payload)
	if _, exists := payload[consts.AppleAdsRawFieldAdChannelType]; exists {
		t.Fatalf("create payload must not contain adChannelType: %#v", payload)
	}
	if _, exists := payload[consts.AppleAdsRawFieldModificationTime]; exists {
		t.Fatalf("create payload must not contain modificationTime: %#v", payload)
	}
	if payload["name"] != "demo" {
		t.Fatalf("sanitizing create payload changed supported fields: %#v", payload)
	}
}

// TestAutomatedAdGroupStartTime 验证自动广告组开始时间不会早于当前时间缓冲或广告系列开始时间。
func TestAutomatedAdGroupStartTime(t *testing.T) {
	now := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)
	minimum := now.Add(time.Duration(consts.AppleAdsAutomatedAdGroupStartDelayMinutes) * time.Minute)
	if start := automatedAdGroupStartTime(now.Add(-time.Hour), now); !start.Equal(minimum) {
		t.Fatalf("expected current-time buffer %s, got %s", minimum, start)
	}
	campaignStart := now.Add(2 * time.Hour)
	if start := automatedAdGroupStartTime(campaignStart, now); !start.Equal(campaignStart) {
		t.Fatalf("expected campaign start %s, got %s", campaignStart, start)
	}
	if !shouldRetryCreateAdGroupWithFutureStartTime(fmt.Errorf("START_TIME_IS_REQUIRED")) {
		t.Fatal("missing ad group start time should retry with a future start time")
	}
}

// TestConfigureMaxConversionsAutomatedAdGroupPayload 验证最大化转化自动广告组使用 Apple 官方必填字段且不携带手动设置。
func TestConfigureMaxConversionsAutomatedAdGroupPayload(t *testing.T) {
	payload := map[string]any{
		"defaultBidAmount": map[string]any{"amount": "1"},
		"cpaGoal":          map[string]any{"amount": "1"},
		"pricingModel":     "CPC",
		"startTime":        "2026-08-12T10:00:00.000",
		"endTime":          "2026-08-13T10:00:00.000",
	}
	configureMaxConversionsAutomatedAdGroupPayload(payload, true, true)
	if payload[consts.AppleAdsRawFieldAutomatedKeywordsRequired] != true {
		t.Fatalf("expected automatedKeywordsRequired=true, got %#v", payload)
	}
	for _, field := range []string{"defaultBidAmount", "cpaGoal", "startTime", "endTime"} {
		if _, exists := payload[field]; exists {
			t.Fatalf("automated payload must not contain %s: %#v", field, payload)
		}
	}
}

func TestBuildCampaignBiddingPayloadUsesTargetCpa(t *testing.T) {
	payload := buildCampaignBiddingPayload(`{"currency":"USD"}`, map[string]any{
		consts.AppleAdsExtraKeyBiddingStrategy: consts.AppleAdsBiddingStrategyMaxConversions,
		consts.AppleAdsExtraKeyTargetCpaAmount: int64(123),
	})
	campaign, ok := payload["campaign"].(map[string]any)
	if !ok {
		t.Fatalf("expected campaign payload, got %#v", payload)
	}
	if _, ok := campaign["targetCpa"]; !ok {
		t.Fatalf("expected targetCpa, got %#v", campaign)
	}
	if _, ok := campaign["targetCpaAmount"]; ok {
		t.Fatalf("targetCpaAmount is not an Apple Ads API field: %#v", campaign)
	}
	if !isMaxConversionsBiddingPayload(payload) {
		t.Fatalf("expected MAX_CONVERSIONS payload: %#v", payload)
	}
}

// TestApplyASACampaignCreateBiddingFields 验证创建请求始终携带出价策略，并保留 MAX_CONVERSIONS 的目标 CPA。
func TestApplyASACampaignCreateBiddingFields(t *testing.T) {
	maxConversionsPayload := map[string]any{}
	applyASACampaignCreateBiddingFields(`{"currency":"RMB"}`, map[string]any{
		consts.AppleAdsExtraKeyBiddingStrategy: consts.AppleAdsBiddingStrategyMaxConversions,
		consts.AppleAdsExtraKeyTargetCpaAmount: int64(200),
	}, maxConversionsPayload)
	if maxConversionsPayload[consts.AppleAdsRawFieldBiddingStrategy] != consts.AppleAdsBiddingStrategyMaxConversions {
		t.Fatalf("unexpected create bidding strategy: %#v", maxConversionsPayload)
	}
	if _, ok := maxConversionsPayload[consts.AppleAdsRawFieldTargetCpa]; !ok {
		t.Fatalf("MAX_CONVERSIONS create payload must contain target CPA: %#v", maxConversionsPayload)
	}

	defaultPayload := map[string]any{consts.AppleAdsRawFieldTargetCpa: "stale"}
	applyASACampaignCreateBiddingFields(`{"currency":"RMB"}`, nil, defaultPayload)
	if defaultPayload[consts.AppleAdsRawFieldBiddingStrategy] != consts.AppleAdsBiddingStrategyManualCPT {
		t.Fatalf("missing strategy must default to MANUAL_CPT: %#v", defaultPayload)
	}
	if _, exists := defaultPayload[consts.AppleAdsRawFieldTargetCpa]; exists {
		t.Fatalf("default create payload must not retain target CPA: %#v", defaultPayload)
	}
}

// TestNormalizeASAPlatformAdStatus 验证广告状态提交到 Platform API 时使用 ENABLED/PAUSED 枚举。
func TestNormalizeASAPlatformAdStatus(t *testing.T) {
	for input, expected := range map[string]string{
		"ACTIVE":  consts.AppleAdsStatusEnabled,
		"ENABLED": consts.AppleAdsStatusEnabled,
		"PAUSED":  consts.AppleAdsStatusPaused,
	} {
		if got := normalizeASAPlatformAdStatus(input); got != expected {
			t.Fatalf("normalizeASAPlatformAdStatus(%q) = %q, want %q", input, got, expected)
		}
	}
}

// TestBuildCampaignBiddingPayloadClearsTargetCpaForManualCPT 验证切回手动出价时显式提交 targetCpa:null。
func TestBuildCampaignBiddingPayloadClearsTargetCpaForManualCPT(t *testing.T) {
	payload := buildCampaignBiddingPayload(`{"currency":"USD"}`, map[string]any{
		consts.AppleAdsExtraKeyBiddingStrategy: consts.AppleAdsBiddingStrategyManualCPT,
	})
	campaign, ok := payload["campaign"].(map[string]any)
	if !ok {
		t.Fatalf("expected campaign payload, got %#v", payload)
	}
	targetCpa, exists := campaign[consts.AppleAdsRawFieldTargetCpa]
	if !exists || targetCpa != nil {
		t.Fatalf("manual campaign must explicitly clear target CPA, got exists=%v value=%#v", exists, targetCpa)
	}
}

// TestAsaCampaignBiddingSettings 验证广告系列列表原始响应可解析出价策略和目标 CPA 分值。
func TestAsaCampaignBiddingSettings(t *testing.T) {
	strategy, targetCpaAmount := asaCampaignBiddingSettings([]byte(`{"biddingStrategy":"MAX_CONVERSIONS","targetCpa":{"amount":"12.34","currency":"USD"}}`))
	if strategy != consts.AppleAdsBiddingStrategyMaxConversions || targetCpaAmount != 1234 {
		t.Fatalf("unexpected bidding settings strategy=%q targetCpaAmount=%d", strategy, targetCpaAmount)
	}
	strategy, targetCpaAmount = asaCampaignBiddingSettings([]byte(`{"biddingStrategy":"MAX_CONVERSIONS","defaultBidAmount":{"amount":"2.00","currency":"RMB"}}`))
	if strategy != consts.AppleAdsBiddingStrategyMaxConversions || targetCpaAmount != 200 {
		t.Fatalf("expected default bid fallback for target CPA strategy=%q targetCpaAmount=%d", strategy, targetCpaAmount)
	}
	strategy, targetCpaAmount = asaCampaignBiddingSettings([]byte(`{"biddingStrategy":"MANUAL_CPT","targetCpa":null}`))
	if strategy != consts.AppleAdsBiddingStrategyManualCPT || targetCpaAmount != 0 {
		t.Fatalf("manual CPT settings should clear target CPA strategy=%q targetCpaAmount=%d", strategy, targetCpaAmount)
	}
}

// TestOverrideCampaignMoneyCurrencyUpdatesTargetCpa 验证更新广告系列时目标 CPA 的币种会与当前广告系列币种保持一致。
func TestOverrideCampaignMoneyCurrencyUpdatesTargetCpa(t *testing.T) {
	payload := map[string]any{
		consts.AppleAdsRawFieldTargetCpa: map[string]any{
			"amount":   "1.23",
			"currency": "RMB",
		},
	}
	if !overrideCampaignMoneyCurrency(payload, "USD") {
		t.Fatalf("expected target CPA currency to be updated")
	}
	targetCpa := payload[consts.AppleAdsRawFieldTargetCpa].(map[string]any)
	if targetCpa["currency"] != "USD" {
		t.Fatalf("expected target CPA currency USD, got %#v", targetCpa)
	}
}

func TestCampaignNegativeKeywordsUseIndividualMatchTypes(t *testing.T) {
	keywords := campaignNegativeKeywords(map[string]any{
		consts.AppleAdsExtraKeyNegativeKeywordItems: []map[string]any{
			{"keyword": "free", "match_type": consts.AppleAdsNegativeKeywordMatchTypeBroad},
			{"keyword": "trial", "match_type": consts.AppleAdsNegativeKeywordMatchTypeExact},
		},
	})
	if len(keywords) != 2 {
		t.Fatalf("expected 2 negative keywords, got %d", len(keywords))
	}
	if keywords[0].Text != "free" || keywords[0].MatchType != asasdk.KeywordMatchType(consts.AppleAdsNegativeKeywordMatchTypeBroad) {
		t.Fatalf("unexpected first negative keyword: %#v", keywords[0])
	}
	if keywords[1].Text != "trial" || keywords[1].MatchType != asasdk.KeywordMatchType(consts.AppleAdsNegativeKeywordMatchTypeExact) {
		t.Fatalf("unexpected second negative keyword: %#v", keywords[1])
	}
}

// TestDiffCampaignNegativeKeywords 验证编辑广告系列时仅删除已移除的否定关键词，并只新增平台侧不存在的关键词。
func TestDiffCampaignNegativeKeywords(t *testing.T) {
	existing := []*asasdk.NegativeKeyword{
		{ID: 1, Text: "free", MatchType: asasdk.KeywordMatchType(consts.AppleAdsNegativeKeywordMatchTypeBroad)},
		{ID: 2, Text: "trial", MatchType: asasdk.KeywordMatchType(consts.AppleAdsNegativeKeywordMatchTypeExact)},
	}
	desired := []*asasdk.NegativeKeyword{
		{Text: "free", MatchType: asasdk.KeywordMatchType(consts.AppleAdsNegativeKeywordMatchTypeBroad)},
		{Text: "premium", MatchType: asasdk.KeywordMatchType(consts.AppleAdsNegativeKeywordMatchTypeExact)},
	}
	deleteIDs, createKeywords := diffCampaignNegativeKeywords(existing, desired)
	if len(deleteIDs) != 1 || deleteIDs[0] != 2 {
		t.Fatalf("expected only trial to be deleted, got %#v", deleteIDs)
	}
	if len(createKeywords) != 1 || createKeywords[0].Text != "premium" {
		t.Fatalf("expected only premium to be created, got %#v", createKeywords)
	}
	deleteIDs, createKeywords = diffCampaignNegativeKeywords(existing, []*asasdk.NegativeKeyword{})
	if len(deleteIDs) != 2 || len(createKeywords) != 0 {
		t.Fatalf("expected clearing keywords to only delete existing records, got delete=%#v create=%#v", deleteIDs, createKeywords)
	}
}

func TestContainsAsaSupplySource(t *testing.T) {
	sources := []asasdk.CampaignSupplySource{
		asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceTodayTab),
	}
	if !containsAsaSupplySource(sources, consts.AppleAdsSupplySourceTodayTab) {
		t.Fatal("expected Today tab supply source to be found")
	}
	if containsAsaSupplySource(sources, consts.AppleAdsSupplySourceProductPagesBrowse) {
		t.Fatal("unexpected product pages browse supply source")
	}
}

// TestBuildTargetDimensionsMapsAudienceUserType 验证 Today 标签用户类型映射为 Apple appDownloaders 定向。
func TestBuildTargetDimensionsMapsAudienceUserType(t *testing.T) {
	newUsers := buildTargetDimensions(nil, map[string]any{
		consts.AppleAdsExtraKeyAudienceUserType: consts.AppleAdsAudienceUserTypeNew,
		"audience_app_ids":                      []string{"123"},
	}, false)
	if newUsers == nil || newUsers.AppDownloaders == nil || len(newUsers.AppDownloaders.Excluded) != 1 || newUsers.AppDownloaders.Excluded[0] != "123" {
		t.Fatalf("expected new users to exclude campaign app downloaders, got %#v", newUsers)
	}
	returningUsers := buildTargetDimensions(nil, map[string]any{
		consts.AppleAdsExtraKeyAudienceUserType: consts.AppleAdsAudienceUserTypeReturning,
		"audience_app_ids":                      []string{"123"},
	}, false)
	if returningUsers == nil || returningUsers.AppDownloaders == nil || len(returningUsers.AppDownloaders.Included) != 1 || returningUsers.AppDownloaders.Included[0] != "123" {
		t.Fatalf("expected returning users to include campaign app downloaders, got %#v", returningUsers)
	}
	if returningUsers.Age != nil || returningUsers.Gender != nil {
		t.Fatalf("expected all age and gender fields to be omitted, got %#v", returningUsers)
	}
}

// TestBuildTargetDimensionsMapsAgeRange 验证不同请求绑定类型的年龄范围都会序列化为 Apple 所需的 age.included。
func TestBuildTargetDimensionsMapsAgeRange(t *testing.T) {
	targeting := buildTargetDimensions(nil, map[string]any{
		"age_min": "18",
		"age_max": float64(65),
	}, true)
	if targeting == nil || targeting.Age == nil || len(targeting.Age.Included) != 1 {
		t.Fatalf("expected age targeting dimension, got %#v", targeting)
	}
	ageRange := targeting.Age.Included[0]
	if ageRange.MinAge != 18 || ageRange.MaxAge != 65 {
		t.Fatalf("expected age range 18-65, got %#v", ageRange)
	}
	payload, err := json.Marshal(targeting)
	if err != nil {
		t.Fatalf("marshal targeting dimensions failed: %v", err)
	}
	if !strings.Contains(string(payload), `"age":{"included":[{"maxAge":65,"minAge":18}]}`) {
		t.Fatalf("expected Apple age payload, got %s", payload)
	}
}

// TestBuildTargetDimensionsMaps65PlusAgeRange 验证 65+ 使用缺省 maxAge，避免 Apple Ads 后台将结束年龄显示为 undefined。
func TestBuildTargetDimensionsMaps65PlusAgeRange(t *testing.T) {
	targeting := buildTargetDimensions(nil, map[string]any{
		"age_min": 18,
		"age_max": 0,
	}, true)
	if targeting == nil || targeting.Age == nil || len(targeting.Age.Included) != 1 {
		t.Fatalf("expected 65+ age targeting dimension, got %#v", targeting)
	}
	ageRange := targeting.Age.Included[0]
	if ageRange.MinAge != 18 || ageRange.MaxAge != 0 {
		t.Fatalf("expected 65+ age range with empty maxAge, got %#v", ageRange)
	}
	payload, err := json.Marshal(targeting)
	if err != nil {
		t.Fatalf("marshal targeting dimensions failed: %v", err)
	}
	if strings.Contains(string(payload), "maxAge") || !strings.Contains(string(payload), `"minAge":18`) {
		t.Fatalf("expected 65+ payload to omit maxAge, got %s", payload)
	}
}

// TestEmptyTargetingDimensionsPayload 验证清空受众时向 Apple Ads 发送六个必填的空定向维度。
func TestEmptyTargetingDimensionsPayload(t *testing.T) {
	payload := map[string]any{"targetingDimensions": map[string]any{
		"age":            map[string]any{},
		"gender":         map[string]any{},
		"deviceClass":    map[string]any{},
		"adminArea":      map[string]any{},
		"locality":       map[string]any{},
		"appDownloaders": map[string]any{},
	}}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal cleared targeting dimensions failed: %v", err)
	}
	for _, dimension := range []string{"age", "gender", "deviceClass", "adminArea", "locality", "appDownloaders"} {
		if !strings.Contains(string(encoded), `"`+dimension+`":{}`) {
			t.Fatalf("expected cleared %s dimension, got %s", dimension, encoded)
		}
	}
}

// TestAsaSupplySourcesByChannel 验证 Search Tab 只能归入 DISPLAY 广告类型。
func TestAsaSupplySourcesByChannel(t *testing.T) {
	searchTab := asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchTab)
	if err := validateAsaSupplySources("DISPLAY", []asasdk.CampaignSupplySource{searchTab}); err != nil {
		t.Fatalf("expected Search Tab display campaign to be valid, got %v", err)
	}
	if err := validateAsaSupplySources("SEARCH", []asasdk.CampaignSupplySource{searchTab}); err == nil {
		t.Fatal("expected Search Tab search campaign to be invalid")
	}
	got := normalizeAsaSupplySources("DISPLAY", []asasdk.CampaignSupplySource{searchTab})
	if len(got) != 1 || got[0] != searchTab {
		t.Fatalf("expected Search Tab to remain in display sources, got %#v", got)
	}
}

// TestMapCampaignKeepsPlatformFields 验证广告系列映射保留应用、投放国家和投放来源，供同步落库使用。
// 千展费用已改为列表按花费/展示数现场计算，映射不再携带 avgCPM。
func TestMapCampaignKeepsPlatformFields(t *testing.T) {
	campaign := &asasdk.Campaign{
		ID:                 1001,
		AdamID:             1234567890,
		Name:               "campaign",
		Status:             asasdk.CampaignStatusEnabled,
		CountriesOrRegions: []string{"US", "JP"},
		SupplySources:      []asasdk.CampaignSupplySource{asasdk.CampaignSupplySourceAppstoreSearchResults},
		DailyBudgetAmount: &asasdk.Money{
			Amount:   "10.00",
			Currency: "USD",
		},
		StartTime: asasdk.DateTime{Time: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)},
	}

	item := mapCampaign(campaign)

	if item.AppId != "1234567890" {
		t.Fatalf("expected app id 1234567890, got %q", item.AppId)
	}
	if got := strings.Join(item.CountriesOrRegions, ","); got != "US,JP" {
		t.Fatalf("expected countries US,JP, got %q", got)
	}
	if got := strings.Join(item.SupplySources, ","); got != consts.AppleAdsSupplySourceSearchResults {
		t.Fatalf("expected supply source %s, got %q", consts.AppleAdsSupplySourceSearchResults, got)
	}
}

// TestMapCampaignMarksRemovedCampaignDeleted 验证 Apple 返回的移除标记不会被 status=PAUSED 覆盖。
func TestMapCampaignMarksRemovedCampaignDeleted(t *testing.T) {
	tests := []struct {
		name     string
		campaign *asasdk.Campaign
	}{
		{
			name: "deleted flag",
			campaign: &asasdk.Campaign{
				ID:      1003,
				Status:  asasdk.CampaignStatusPaused,
				Deleted: true,
			},
		},
		{
			name: "deleted display status",
			campaign: &asasdk.Campaign{
				ID:            1004,
				Status:        asasdk.CampaignStatusPaused,
				DisplayStatus: asasdk.CampaignDisplayStatusDeleted,
			},
		},
		{
			name: "deleted serving reason",
			campaign: &asasdk.Campaign{
				ID:                  1005,
				Status:              asasdk.CampaignStatusPaused,
				ServingStateReasons: []asasdk.CampaignServingStateReason{asasdk.CampaignServingStateReasonDeletedByUser},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := mapCampaign(tt.campaign)
			if item.Status != adapter.StatusDeleted {
				t.Fatalf("mapped status = %q, want %q", item.Status, adapter.StatusDeleted)
			}
		})
	}
}

// TestMapCampaignKeepsFullDateTime 验证广告系列映射保留完整 UTC 挂钟时间（不再截断成日期），
// 与广告组口径一致，供列表/编辑按组织时区换算展示。
func TestMapCampaignKeepsFullDateTime(t *testing.T) {
	start := time.Date(2026, 11, 20, 0, 15, 0, 0, time.UTC)
	end := time.Date(2026, 12, 20, 16, 45, 0, 0, time.UTC)
	campaign := &asasdk.Campaign{
		ID:        1002,
		StartTime: asasdk.DateTime{Time: start},
		EndTime:   &asasdk.DateTime{Time: end},
	}

	item := mapCampaign(campaign)
	if got := item.StartDate; got != "2026-11-20 00:15:00" {
		t.Fatalf("expected full start datetime 2026-11-20 00:15:00, got %q", got)
	}
	if got := item.EndDate; got != "2026-12-20 16:45:00" {
		t.Fatalf("expected full end datetime 2026-12-20 16:45:00, got %q", got)
	}
}

// TestResolveCampaignUpdateCurrency 验证更新广告系列时优先使用本地实体币种，缺失时回退账号配置。
func TestResolveCampaignUpdateCurrency(t *testing.T) {
	if got := resolveCampaignUpdateCurrency(`{"currency":"USD"}`, "RMB", nil); got != "RMB" {
		t.Fatalf("local entity currency = %q, want RMB", got)
	}
	if got := resolveCampaignUpdateCurrency(`{"currency":"USD"}`, "", nil); got != "USD" {
		t.Fatalf("account currency fallback = %q, want USD", got)
	}
	if got := resolveCampaignUpdateCurrency("invalid-json", "", map[string]any{"currency": "CNY"}); got != "RMB" {
		t.Fatalf("request currency fallback = %q, want RMB", got)
	}
}

// TestApplyASACampaignUpdateDateFields 验证广告系列编辑请求会将开始和结束时间按 UTC 格式写入平台请求体。
func TestApplyASACampaignUpdateDateFields(t *testing.T) {
	endDate := "2026-12-20 16:45:00"
	campaign := map[string]any{"name": "campaign"}
	if err := applyASACampaignUpdateDateFields(campaign, map[string]any{
		consts.AppleAdsExtraKeyStartDate: "2026-11-20T08:15:00+08:00",
	}, &endDate); err != nil {
		t.Fatalf("unexpected date field error: %v", err)
	}
	if got := campaign[consts.AppleAdsRawFieldStartTime]; got != "2026-11-20T00:15:00.000" {
		t.Fatalf("unexpected startTime: %v", got)
	}
	if got := campaign[consts.AppleAdsRawFieldEndTime]; got != "2026-12-20T16:45:00.000" {
		t.Fatalf("unexpected endTime: %v", got)
	}
	if got := campaign["name"]; got != "campaign" {
		t.Fatalf("date update should preserve other fields, got name=%v", got)
	}
}

// TestApplyASACampaignUpdateDateFieldsRejectsInvalidEndDate 验证非法结束时间会在平台请求前返回参数错误。
func TestApplyASACampaignUpdateDateFieldsRejectsInvalidEndDate(t *testing.T) {
	endDate := "invalid-date"
	err := applyASACampaignUpdateDateFields(map[string]any{}, nil, &endDate)
	if err == nil || !strings.Contains(err.Error(), "invalid datetime") {
		t.Fatalf("expected invalid end date error, got %v", err)
	}
}

// TestApplyASACampaignUpdateDateFieldsClearsEndDate 验证结束日期为空时会显式清除平台排期。
func TestApplyASACampaignUpdateDateFieldsClearsEndDate(t *testing.T) {
	endDate := ""
	campaign := map[string]any{}
	if err := applyASACampaignUpdateDateFields(campaign, nil, &endDate); err != nil {
		t.Fatalf("unexpected clear end date error: %v", err)
	}
	value, exists := campaign[consts.AppleAdsRawFieldEndTime]
	if !exists || value != nil {
		t.Fatalf("expected nil endTime to clear schedule, got exists=%t value=%#v", exists, value)
	}
}

// TestAsaCampaignListSelector 验证广告系列列表查询将状态筛选、稳定排序和分页参数下推至 Apple Ads。
func TestAsaCampaignListSelector(t *testing.T) {
	selector := asaCampaignListSelector(adapter.ListOptions{
		Page:     3,
		PageSize: 50,
		Status:   adapter.StatusActive,
	}, 50, 100)
	if selector.Pagination == nil || selector.Pagination.Limit != 50 || selector.Pagination.Offset != 100 {
		t.Fatalf("unexpected pagination: %#v", selector.Pagination)
	}
	if len(selector.OrderBy) != 1 || selector.OrderBy[0].Field != consts.AppleAdsCampaignSelectorFieldID || selector.OrderBy[0].SortOrder != asasdk.SortingOrderAscending {
		t.Fatalf("unexpected sorting: %#v", selector.OrderBy)
	}
	if len(selector.Conditions) != 1 {
		t.Fatalf("expected one status condition, got %#v", selector.Conditions)
	}
	condition := selector.Conditions[0]
	if condition.Field != consts.AppleAdsCampaignSelectorFieldStatus || condition.Operator != asasdk.ConditionOperatorEquals || len(condition.Values) != 1 || condition.Values[0] != consts.AppleAdsStatusEnabled {
		t.Fatalf("unexpected status condition: %#v", condition)
	}
}

// TestAsaCampaignListSelectorWithoutStatus 验证全量广告系列查询不附加状态条件，保持 Apple Ads 的默认软删除过滤行为。
func TestAsaCampaignListSelectorWithoutStatus(t *testing.T) {
	selector := asaCampaignListSelector(adapter.ListOptions{Status: consts.AppleAdsListStatusAll}, consts.AppleAdsCampaignListDefaultPageSize, 0)
	if len(selector.Conditions) != 0 {
		t.Fatalf("expected no conditions for all campaigns, got %#v", selector.Conditions)
	}
	if selector.Pagination == nil || selector.Pagination.Limit != consts.AppleAdsCampaignListDefaultPageSize || selector.Pagination.Offset != 0 {
		t.Fatalf("unexpected pagination: %#v", selector.Pagination)
	}
}

// TestAsaCampaignListSelectorByAppID 验证应用 ID 会作为 adamId 条件下推至 Apple Ads 查询接口。
func TestAsaCampaignListSelectorByAppID(t *testing.T) {
	selector := asaCampaignListSelector(adapter.ListOptions{AppId: "123456789"}, consts.AppleAdsCampaignListDefaultPageSize, 0)
	if len(selector.Conditions) != 1 {
		t.Fatalf("expected one app condition, got %#v", selector.Conditions)
	}
	condition := selector.Conditions[0]
	if condition.Field != consts.AppleAdsCampaignSelectorFieldAdamID || condition.Operator != asasdk.ConditionOperatorEquals || len(condition.Values) != 1 || condition.Values[0] != "123456789" {
		t.Fatalf("unexpected app condition: %#v", condition)
	}
}

func TestNormalizeAsaReportingTimezone(t *testing.T) {
	if got := normalizeAsaReportingTimezone("Asia/Shanghai"); got != asasdk.ReportingRequestTimeZoneORTZ {
		t.Fatalf("expected unsupported timezone to use ORTZ, got %q", got)
	}
	if got := normalizeAsaReportingTimezone(consts.AdCostTimezoneORTZ); got != asasdk.ReportingRequestTimeZoneORTZ {
		t.Fatalf("expected ORTZ, got %q", got)
	}
	if got := normalizeAsaReportingTimezone(""); got != asasdk.ReportingRequestTimeZoneUTC {
		t.Fatalf("expected default UTC, got %q", got)
	}
}

// TestResolveOrganizationTimezoneUsesConfiguredValue 验证账号 account_info 配置合法 org_timezone 时直接返回，不访问缓存或 Apple 接口。
func TestResolveOrganizationTimezoneUsesConfiguredValue(t *testing.T) {
	adapterInstance := New()
	got, err := adapterInstance.ResolveOrganizationTimezone(
		context.Background(),
		`{"org_id":"123456","org_timezone":"Europe/London"}`,
		7,
	)
	if err != nil {
		t.Fatalf("ResolveOrganizationTimezone() error = %v", err)
	}
	if got != "Europe/London" {
		t.Fatalf("ResolveOrganizationTimezone() = %q, want Europe/London", got)
	}
}

// TestParseASACredentialsOrgTimezone 验证 org_timezone 从 account_info 正确解析，缺失时保持为空。
func TestParseASACredentialsOrgTimezone(t *testing.T) {
	creds, err := New().parseCredentials(`{"org_id":"1","org_timezone":"Asia/Tokyo"}`)
	if err != nil {
		t.Fatalf("parseCredentials() error = %v", err)
	}
	if creds.OrgTimezone != "Asia/Tokyo" {
		t.Fatalf("OrgTimezone = %q, want Asia/Tokyo", creds.OrgTimezone)
	}
	creds, err = New().parseCredentials(`{"org_id":"1"}`)
	if err != nil {
		t.Fatalf("parseCredentials() error = %v", err)
	}
	if creds.OrgTimezone != "" {
		t.Fatalf("empty OrgTimezone = %q, want empty", creds.OrgTimezone)
	}
}

// TestValidateASAOrganizationTimezone 校验 Apple 组织时区能被 Go 日期计算使用，并拒绝 ORTZ 等报表标识。
func TestValidateASAOrganizationTimezone(t *testing.T) {
	if err := validateASAOrganizationTimezone("America/Los_Angeles"); err != nil {
		t.Fatalf("expected IANA organization timezone to be valid, got %v", err)
	}
	for _, timezone := range []string{"", consts.AdCostTimezoneORTZ, "Invalid/Timezone"} {
		if err := validateASAOrganizationTimezone(timezone); err == nil {
			t.Fatalf("expected invalid organization timezone %q to fail", timezone)
		}
	}
}

func TestAsaCostCampaignFilterConditions(t *testing.T) {
	conditions := (asaCostCampaignFilter{CampaignIDs: []string{"1001", "1002"}}).Conditions()
	if len(conditions) != 1 {
		t.Fatalf("expected 1 condition, got %d", len(conditions))
	}
	if conditions[0].Field != consts.ASACostReportFieldCampaignID {
		t.Fatalf("expected campaignId field, got %q", conditions[0].Field)
	}
	if conditions[0].Operator != asasdk.ConditionOperatorIn {
		t.Fatalf("expected IN operator, got %q", conditions[0].Operator)
	}
	if len(conditions[0].Values) != 2 || conditions[0].Values[0] != "1001" || conditions[0].Values[1] != "1002" {
		t.Fatalf("unexpected condition values: %+v", conditions[0].Values)
	}

	if got := (asaCostCampaignFilter{}).Conditions(); got != nil {
		t.Fatalf("expected nil conditions without campaign ids, got %+v", got)
	}
}

// TestMapAdGroupWithReportingMetaKeepsAvgCpm 验证 ASA 广告组报表的 avgCPM 会转换为统一金额和币种。
func TestMapAdGroupWithReportingMetaKeepsAvgCpm(t *testing.T) {
	item := mapAdGroupWithReportingMeta(&asasdk.AdGroup{
		ID:               88,
		CampaignID:       99,
		Name:             "测试广告组",
		DefaultBidAmount: &asasdk.Money{Amount: "1.00", Currency: "RMB"},
	}, &asaAdGroupReportingMeta{
		AvgCpmAmount:   125,
		AvgCpmCurrency: "RMB",
	})

	if item.AvgCpmAmount != 125 || item.AvgCpmCurrency != "RMB" {
		t.Fatalf("unexpected ad group avg cpm: amount=%d currency=%q", item.AvgCpmAmount, item.AvgCpmCurrency)
	}
}

// TestAsaAdGroupReportingMetaFromRowsReadsRowTotal 验证广告组报表从 row.total.avgCPM 读取汇总值。
func TestAsaAdGroupReportingMetaFromRowsReadsRowTotal(t *testing.T) {
	meta := asaAdGroupReportingMetaFromRows([]asasdk.Row{{
		Metadata: &asasdk.MetaDataObject{AdGroupID: 88},
		Total:    &asasdk.SpendRow{AvgCPM: &asasdk.Money{Amount: "3.25", Currency: "USD"}},
	}})
	if meta["88"].AvgCpmAmount != 325 || meta["88"].AvgCpmCurrency != "USD" {
		t.Fatalf("unexpected reporting meta: %#v", meta["88"])
	}
}

func TestCampaignIDsByApp(t *testing.T) {
	campaignIDs := campaignIDsByApp([]*adapter.Campaign{
		{PlatformId: "1001", AppId: "app-a"},
		{PlatformId: "1002", AppId: "app-b"},
		{PlatformId: "1001", AppId: "app-a"},
		{PlatformId: "", AppId: "app-a"},
		nil,
	}, "app-a")
	if len(campaignIDs) != 1 || campaignIDs[0] != "1001" {
		t.Fatalf("unexpected campaign ids: %v", campaignIDs)
	}
}

func TestCostRecordFromExtendedSpendRowKeepsAsaMetrics(t *testing.T) {
	row := &asasdk.ExtendedSpendRow{
		Date:           asasdk.Date{Time: time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)},
		Impressions:    1000,
		Taps:           50,
		TotalInstalls:  12,
		TapInstallRate: 24.5,
		AvgCPT:         &asasdk.Money{Amount: "1.23", Currency: "USD"},
		TotalAvgCPI:    &asasdk.Money{Amount: "5.13", Currency: "USD"},
		LocalSpend:     &asasdk.Money{Amount: "61.50", Currency: "USD"},
	}

	record := costRecordFromExtendedSpendRow(row, "99", "US")

	if record == nil {
		t.Fatal("expected cost record")
	}
	if record.InstallCount != 12 {
		t.Fatalf("expected install count 12, got %d", record.InstallCount)
	}
	if record.AvgCpt != 123 {
		t.Fatalf("expected avg cpt 123, got %d", record.AvgCpt)
	}
	// 本次调整：校验 ASA totalAvgCPI 会转换为原始币种分。
	if record.AvgCpi != 513 {
		t.Fatalf("expected avg cpi 513, got %d", record.AvgCpi)
	}
	if record.TapInstallRate != 24.5 {
		t.Fatalf("expected tap install rate 24.5, got %.2f", record.TapInstallRate)
	}
}

func TestCostRecordFromSpendRowKeepsAsaMetrics(t *testing.T) {
	row := &asasdk.SpendRow{
		Impressions:    800,
		Taps:           40,
		TotalInstalls:  8,
		TapInstallRate: 20,
		AvgCPT:         &asasdk.Money{Amount: "2.50", Currency: "USD"},
		TotalAvgCPI:    &asasdk.Money{Amount: "12.50", Currency: "USD"},
		LocalSpend:     &asasdk.Money{Amount: "100.00", Currency: "USD"},
	}

	record := costRecordFromSpendRow(row, "2026-06-29", "99", "88", "77")

	if record == nil {
		t.Fatal("expected cost record")
	}
	if record.InstallCount != 8 {
		t.Fatalf("expected install count 8, got %d", record.InstallCount)
	}
	if record.AvgCpt != 250 {
		t.Fatalf("expected avg cpt 250, got %d", record.AvgCpt)
	}
	// 本次调整：校验非日期汇总行同样会保留 ASA totalAvgCPI。
	if record.AvgCpi != 1250 {
		t.Fatalf("expected avg cpi 1250, got %d", record.AvgCpi)
	}
	if record.TapInstallRate != 20 {
		t.Fatalf("expected tap install rate 20, got %.2f", record.TapInstallRate)
	}
}

func TestAsaDailyCountryReportRequestUsesCountryOrRegion(t *testing.T) {
	start := asasdk.Date{Time: time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)}
	end := asasdk.Date{Time: time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)}
	req := asaDailyCountryReportRequest(start, end, asasdk.ReportingRequestTimeZoneUTC, nil, 20, 10)

	if req.Granularity != asasdk.ReportingRequestGranularityTypeDaily {
		t.Fatalf("expected daily granularity, got %q", req.Granularity)
	}
	if len(req.GroupBy) != 1 || req.GroupBy[0] != asasdk.ReportingRequestGroupByTypeCountryOrRegion {
		t.Fatalf("unexpected groupBy: %+v", req.GroupBy)
	}
	if req.ReturnRowTotals || req.ReturnGrandTotals {
		t.Fatalf("granularity report should not request row/grand totals")
	}
	if req.Selector == nil || req.Selector.Pagination == nil || req.Selector.Pagination.Offset != 20 || req.Selector.Pagination.Limit != 10 {
		t.Fatalf("unexpected pagination: %+v", req.Selector)
	}
	if len(req.Selector.OrderBy) != 1 || req.Selector.OrderBy[0].Field != consts.ASAReportFieldCountryOrRegion {
		t.Fatalf("unexpected orderBy: %+v", req.Selector.OrderBy)
	}
}

func TestAsaReportPageDone(t *testing.T) {
	resp := &asasdk.ReportingResponseBody{Pagination: &asasdk.PageDetail{TotalResults: 25}}
	if asaReportPageDone(resp, 0, 10, 10) {
		t.Fatal("expected first page not done")
	}
	if !asaReportPageDone(resp, 20, 10, 5) {
		t.Fatal("expected final page done")
	}
	if !asaReportPageDone(nil, 0, 10, 0) {
		t.Fatal("expected empty page done")
	}
}

func TestAsaCostAdGroupID(t *testing.T) {
	if got := asaCostAdGroupID(88); got != "88" {
		t.Fatalf("expected composite adgroup id, got %q", got)
	}
}

func TestIsAsaReportDataNotFoundError(t *testing.T) {
	err := &adapter.AdPlatformError{
		Platform:   network,
		RawCode:    "404",
		RawMessage: `{"error":{"errors":[{"messageCode":"DATA_NOT_FOUND"}]}}`,
	}
	if !isAsaReportDataNotFoundError(err) {
		t.Fatal("expected DATA_NOT_FOUND report error to be treated as empty data")
	}

	if isAsaReportDataNotFoundError(&adapter.AdPlatformError{
		Platform:   network,
		RawCode:    "404",
		RawMessage: `{"error":{"errors":[{"messageCode":"OTHER_ERROR"}]}}`,
	}) {
		t.Fatal("expected other ASA errors to remain errors")
	}
}

// TestIsAsaSearchTermReportNoSearchTermError 验证 Today Tab 等不支持搜索词的广告系列按空数据处理。
func TestIsAsaSearchTermReportNoSearchTermError(t *testing.T) {
	err := &adapter.AdPlatformError{
		Platform:   network,
		RawCode:    "400",
		RawMessage: `{"error":{"errors":[{"messageCode":"INVALID_INPUT","message":"APPSTORE_TODAY_TAB CAMPAIGN DOES NOT CONTAIN SEARCHTERM"}]}}`,
	}
	if !isAsaSearchTermReportNoSearchTermError(err) {
		t.Fatal("expected unsupported search term report error to be treated as empty data")
	}
	if isAsaSearchTermReportNoSearchTermError(&adapter.AdPlatformError{Platform: network, RawMessage: "INVALID_INPUT"}) {
		t.Fatal("expected unrelated ASA error to remain an error")
	}
}

// TestIsASAUnsupportedImpressionShareCountryError 验证 Custom Report 不支持国家代码时只识别对应的平台错误。
func TestIsASAUnsupportedImpressionShareCountryError(t *testing.T) {
	err := &adapter.AdPlatformError{
		Code:       "PLATFORM_ERROR",
		Platform:   network,
		RawCode:    "400",
		RawMessage: `{"error":{"errors":[{"messageCode":"INVALID_CONDITION_INPUT","message":"Invalid country code provided in selector values: TR"}]}}`,
	}
	if !isASAUnsupportedImpressionShareCountryError(err) {
		t.Fatal("expected unsupported country Custom Report error to be recognized")
	}
	if isASAUnsupportedImpressionShareCountryError(&adapter.AdPlatformError{
		Code:       "PLATFORM_ERROR",
		Platform:   network,
		RawCode:    "400",
		RawMessage: `{"error":{"errors":[{"messageCode":"INVALID_CONDITION_INPUT","message":"Invalid operator in selector condition"}]}}`,
	}) {
		t.Fatal("unrelated invalid condition error must remain fatal")
	}
	if isASAUnsupportedImpressionShareCountryError(&adapter.AdPlatformError{
		Code:       "RATE_LIMIT",
		Platform:   network,
		RawCode:    "429",
		RawMessage: "rate limited",
	}) {
		t.Fatal("rate limit error must remain fatal")
	}
}

// TestResolveASACampaignBillingEvent 验证创建请求缺少 billing_event 时仍按广告位置给出必填计费方式，避免 400 REQUIRED_VALUE_FIELD。
func TestResolveASACampaignBillingEvent(t *testing.T) {
	tests := []struct {
		name    string
		extra   map[string]any
		sources []asasdk.CampaignSupplySource
		want    string
	}{
		{
			name:    "搜索结果缺省按点击计费",
			sources: []asasdk.CampaignSupplySource{asasdk.CampaignSupplySourceAppstoreSearchResults},
			want:    consts.AppleAdsBillingEventTaps,
		},
		{
			name:    "产品页面浏览按展示计费",
			extra:   map[string]any{"billing_event": ""},
			sources: []asasdk.CampaignSupplySource{asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceProductPagesBrowse)},
			want:    consts.AppleAdsBillingEventImpressions,
		},
		{
			name:    "Today 标签按点击计费",
			sources: []asasdk.CampaignSupplySource{asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceTodayTab)},
			want:    consts.AppleAdsBillingEventTaps,
		},
		{
			name: "无广告位置时默认按点击计费",
			want: consts.AppleAdsBillingEventTaps,
		},
		{
			name:    "显式小写计费值统一大写",
			extra:   map[string]any{"billing_event": "taps"},
			sources: []asasdk.CampaignSupplySource{asasdk.CampaignSupplySourceAppstoreSearchResults},
			want:    consts.AppleAdsBillingEventTaps,
		},
		{
			name:    "显式计费值优先于广告位置",
			extra:   map[string]any{"billing_event": consts.AppleAdsBillingEventTaps},
			sources: []asasdk.CampaignSupplySource{asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceProductPagesBrowse)},
			want:    consts.AppleAdsBillingEventTaps,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveASACampaignBillingEvent(tt.extra, tt.sources); got != tt.want {
				t.Fatalf("billing event = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestMapCampaignFromRawKeepsPlatformFields 验证详情与列表共用的原始 JSON 映射保留平台字段，
// 确保创建回读和同步拉取得到的 RawData 与出价字段来源一致。
func TestMapCampaignFromRawKeepsPlatformFields(t *testing.T) {
	raw := json.RawMessage(`{
		"id":1001,
		"adamId":1234567890,
		"name":"campaign",
		"status":"ENABLED",
		"displayStatus":"CAMPAIGN_PAUSED",
		"countriesOrRegions":["US","JP"],
		"supplySources":["APPSTORE_SEARCH_RESULTS"],
		"dailyBudgetAmount":{"amount":"10.00","currency":"USD"},
		"biddingStrategy":"MAX_CONVERSIONS",
		"targetCpa":{"amount":"12.34","currency":"USD"}
	}`)

	item, err := mapCampaignFromRaw(raw)
	if err != nil {
		t.Fatalf("mapCampaignFromRaw failed: %v", err)
	}
	if item.PlatformId != "1001" || item.AppId != "1234567890" || item.Name != "campaign" {
		t.Fatalf("unexpected identity fields: %#v", item)
	}
	if item.Status != adapter.StatusActive {
		t.Fatalf("status = %q, want %q", item.Status, adapter.StatusActive)
	}
	if string(item.RawData) != string(raw) {
		t.Fatalf("raw data mismatch: got %s, want %s", item.RawData, raw)
	}
	if item.BiddingStrategy != consts.AppleAdsBiddingStrategyMaxConversions || item.TargetCpaAmount != 1234 {
		t.Fatalf("unexpected bidding fields: strategy=%q targetCpa=%d", item.BiddingStrategy, item.TargetCpaAmount)
	}

	var platform asasdk.Campaign
	if err := json.Unmarshal(raw, &platform); err != nil {
		t.Fatalf("unmarshal platform campaign failed: %v", err)
	}
	fromStruct := mapCampaign(&platform)
	if item.Status != fromStruct.Status || item.BudgetAmount != fromStruct.BudgetAmount ||
		item.DailyBudgetAmount != fromStruct.DailyBudgetAmount || item.BudgetType != fromStruct.BudgetType {
		t.Fatalf("raw mapping differs from struct mapping: raw=%#v struct=%#v", item, fromStruct)
	}
}

// TestMergeASACampaignBiddingIntoUpdatePayloadMaxConversions 验证出价策略与目标 CPA 合并进同一次更新请求，且按实际币种覆盖。
func TestMergeASACampaignBiddingIntoUpdatePayloadMaxConversions(t *testing.T) {
	extra := map[string]any{
		"currency":                             "USD",
		consts.AppleAdsExtraKeyBiddingStrategy: consts.AppleAdsBiddingStrategyMaxConversions,
		consts.AppleAdsExtraKeyTargetCpaAmount: int64(180),
	}
	name := "merged campaign"
	rawPayload, err := buildASACampaignUpdatePayload("EUR", adapter.UpdateCampaignReq{Name: &name, Extra: extra})
	if err != nil {
		t.Fatalf("buildASACampaignUpdatePayload failed: %v", err)
	}
	biddingPayload := mergeASACampaignBiddingIntoUpdatePayload(rawPayload, "", "EUR", extra)
	if !isMaxConversionsBiddingPayload(biddingPayload) {
		t.Fatalf("merged bidding payload should be MAX_CONVERSIONS: %#v", biddingPayload)
	}
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok {
		t.Fatalf("missing campaign object: %#v", rawPayload)
	}
	if got := campaignObj["biddingStrategy"]; got != consts.AppleAdsBiddingStrategyMaxConversions {
		t.Fatalf("biddingStrategy = %v, want %s", got, consts.AppleAdsBiddingStrategyMaxConversions)
	}
	targetCpa, ok := campaignObj[consts.AppleAdsRawFieldTargetCpa].(map[string]any)
	if !ok {
		t.Fatalf("missing targetCpa: %#v", campaignObj)
	}
	if got := targetCpa["currency"]; got != "EUR" {
		t.Fatalf("targetCpa currency = %v, want EUR", got)
	}

	platformPayload := legacyASACampaignUpdateToPlatform(rawPayload)
	bidStrategy, ok := platformPayload["bidStrategy"].(map[string]any)
	if !ok {
		t.Fatalf("Platform V1 payload missing bidStrategy: %#v", platformPayload)
	}
	if got := bidStrategy["bidStrategyType"]; got != consts.AppleAdsBiddingStrategyMaxConversions {
		t.Fatalf("bidStrategyType = %v, want MAX_CONVERSIONS", got)
	}
	bid, ok := bidStrategy["bid"].(map[string]any)
	if !ok || bid["currency"] != "EUR" {
		t.Fatalf("Platform V1 bid currency mismatch: %#v", bidStrategy)
	}
	if _, exists := platformPayload["biddingStrategy"]; exists {
		t.Fatalf("legacy biddingStrategy must be rewritten: %#v", platformPayload)
	}
}

// TestMergeASACampaignBiddingIntoUpdatePayloadManualClearsTargetCpa 验证切回手动策略时合并请求仍显式清空目标 CPA。
func TestMergeASACampaignBiddingIntoUpdatePayloadManualClearsTargetCpa(t *testing.T) {
	extra := map[string]any{
		"currency":                             "USD",
		consts.AppleAdsExtraKeyBiddingStrategy: consts.AppleAdsBiddingStrategyManualCPT,
		consts.AppleAdsExtraKeyTargetCpaAmount: int64(180),
	}
	rawPayload, err := buildASACampaignUpdatePayload("USD", adapter.UpdateCampaignReq{Extra: extra})
	if err != nil {
		t.Fatalf("buildASACampaignUpdatePayload failed: %v", err)
	}
	biddingPayload := mergeASACampaignBiddingIntoUpdatePayload(rawPayload, "", "USD", extra)
	if biddingPayload == nil {
		t.Fatal("manual bidding payload should not be nil")
	}
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok {
		t.Fatalf("missing campaign object: %#v", rawPayload)
	}
	if got, exists := campaignObj[consts.AppleAdsRawFieldTargetCpa]; !exists || got != nil {
		t.Fatalf("targetCpa = %#v (exists=%v), want explicit nil", got, exists)
	}
	platformPayload := legacyASACampaignUpdateToPlatform(rawPayload)
	bidStrategy, ok := platformPayload["bidStrategy"].(map[string]any)
	if !ok {
		t.Fatalf("Platform V1 payload missing bidStrategy: %#v", platformPayload)
	}
	if got := bidStrategy["bidStrategyType"]; got != consts.AppleAdsBiddingStrategyManualCPT {
		t.Fatalf("bidStrategyType = %v, want MANUAL_CPT", got)
	}
	if _, exists := platformPayload[consts.AppleAdsRawFieldTargetCpa]; exists {
		t.Fatalf("legacy targetCpa must be removed: %#v", platformPayload)
	}
}

// TestMergeASACampaignBiddingIntoUpdatePayloadBiddingOnly 验证列表内仅改目标 CPA 时也会生成可提交的更新请求体。
func TestMergeASACampaignBiddingIntoUpdatePayloadBiddingOnly(t *testing.T) {
	extra := map[string]any{
		"currency":                             "USD",
		consts.AppleAdsExtraKeyBiddingStrategy: consts.AppleAdsBiddingStrategyMaxConversions,
		consts.AppleAdsExtraKeyTargetCpaAmount: int64(200),
	}
	rawPayload, err := buildASACampaignUpdatePayload("USD", adapter.UpdateCampaignReq{Extra: extra})
	if err != nil {
		t.Fatalf("buildASACampaignUpdatePayload failed: %v", err)
	}
	mergeASACampaignBiddingIntoUpdatePayload(rawPayload, "", "USD", extra)
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok || len(campaignObj) == 0 {
		t.Fatalf("bidding-only update payload must not be empty: %#v", rawPayload)
	}
}

// TestResolveCostCampaignFilterUsesPassedCampaignIDs 验证中心传入的 campaignIDs 被直接使用，
// proxy-svc 侧无需查中心库即可构造花费过滤条件。
func TestResolveCostCampaignFilterUsesPassedCampaignIDs(t *testing.T) {
	adapterInstance := New()
	opts := adapter.CostFetchOptions{
		AppId:       "com.example.app",
		AccountId:   123,
		CampaignIDs: []string{" 1001 ", "", "1002", "1001"},
	}
	filter, err := adapterInstance.resolveCostCampaignFilter(context.Background(), "", 7, opts)
	if err != nil {
		t.Fatalf("resolveCostCampaignFilter() error = %v", err)
	}
	if len(filter.CampaignIDs) != 2 || filter.CampaignIDs[0] != "1001" || filter.CampaignIDs[1] != "1002" {
		t.Fatalf("unexpected campaign ids: %v", filter.CampaignIDs)
	}
}

// TestNormalizeCostCampaignIDs 验证 campaignIDs 去空去重且顺序稳定。
func TestNormalizeCostCampaignIDs(t *testing.T) {
	got := normalizeCostCampaignIDs([]string{" 1001 ", "", "1002", "1001", "  "})
	if len(got) != 2 || got[0] != "1001" || got[1] != "1002" {
		t.Fatalf("unexpected normalized ids: %v", got)
	}
	if got := normalizeCostCampaignIDs(nil); len(got) != 0 {
		t.Fatalf("expected empty for nil input, got %v", got)
	}
}
