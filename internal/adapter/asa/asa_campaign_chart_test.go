package asa

import (
	"encoding/json"
	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"testing"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"
)

// TestAsaCampaignChartGroupBy 验证图表拆分维度映射为 Apple Ads 支持的 groupBy 字段。
func TestAsaCampaignChartGroupBy(t *testing.T) {
	if got := asaCampaignChartGroupBy(consts.AdsCampaignChartDimensionDevice); got != consts.ASAChartGroupByDevice {
		t.Fatalf("device groupBy = %s", got)
	}
	if got := asaCampaignChartGroupBy(consts.AdsCampaignChartDimensionDate); got != "" {
		t.Fatalf("date groupBy = %s, want empty", got)
	}
}

// TestAsaCampaignChartDimensionValue 验证 Apple 隐私聚合的 other 标记优先于原始维度值。
func TestAsaCampaignChartDimensionValue(t *testing.T) {
	metadata := map[string]any{consts.ASAChartGroupByCountry: "US"}
	if got := asaCampaignChartDimensionValue(consts.AdsCampaignChartDimensionCountry, metadata, false); got != "US" {
		t.Fatalf("country dimension = %s", got)
	}
	if got := asaCampaignChartDimensionValue(consts.AdsCampaignChartDimensionCountry, metadata, true); got != consts.ASAChartDimensionOther {
		t.Fatalf("other dimension = %s", got)
	}
}

// TestAsaCampaignChartReportPayload 验证图表报表请求始终包含 Apple Ads 要求的 selector.orderBy。
func TestAsaCampaignChartReportPayload(t *testing.T) {
	payload := asaCampaignChartReportPayload("2026-08-01", "2026-08-07", consts.AdCostTimezoneUTC, adapter.CampaignChartFetchOptions{
		CampaignId:  "2144453377",
		Dimension:   consts.AdsCampaignChartDimensionDevice,
		Granularity: consts.AdsCampaignChartGranularityDaily,
	})
	selector, ok := payload["selector"].(map[string]any)
	if !ok {
		t.Fatalf("selector = %#v", payload["selector"])
	}
	orderBy, ok := selector["orderBy"].([]map[string]any)
	if !ok || len(orderBy) != 1 {
		t.Fatalf("orderBy = %#v", selector["orderBy"])
	}
	if orderBy[0]["field"] != consts.ASAReportFieldImpressions || orderBy[0]["sortOrder"] != asasdk.SortingOrderDescending {
		t.Fatalf("unexpected orderBy = %#v", orderBy[0])
	}
	groupBy, ok := payload["groupBy"].([]string)
	if !ok || len(groupBy) != 1 || groupBy[0] != consts.ASAChartGroupByDevice {
		t.Fatalf("groupBy = %#v", payload["groupBy"])
	}
}

// TestAsaCampaignChartExtendedMetrics 验证 Apple Ads 扩展指标能从图表报表响应中正确解析。
func TestAsaCampaignChartExtendedMetrics(t *testing.T) {
	var response asaCampaignChartReportResponse
	err := json.Unmarshal([]byte(`{"data":{"reportingDataResponse":{"row":[{"granularity":[{"date":"2026-08-01","tapInstalls":3,"viewInstalls":2,"tapPreOrdersPlaced":4,"viewPreOrdersPlaced":5,"totalPreOrdersPlaced":9,"totalInstallRate":1.5,"avgCPM":{"amount":"1.25","currency":"USD"},"tapInstallCPI":{"amount":"2.50","currency":"USD"}}]}]}}}`), &response)
	if err != nil {
		t.Fatalf("unmarshal response error = %v", err)
	}
	metric := response.Data.ReportingDataResponse.Rows[0].Granularity[0]
	if metric.TapInstalls != 3 || metric.ViewInstalls != 2 || metric.TotalPreOrders != 9 || metric.TotalInstallRate != 1.5 {
		t.Fatalf("unexpected extended count metrics = %#v", metric)
	}
	if asaCampaignChartMoneyToCents(metric.AvgCPM) != 125 || asaCampaignChartMoneyToCents(metric.TapInstallCPI) != 250 {
		t.Fatalf("unexpected extended money metrics = %#v", metric)
	}
}
