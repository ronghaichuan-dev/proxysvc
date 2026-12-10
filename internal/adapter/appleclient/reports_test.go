package appleclient

import (
	"context"
	"net/http"
	"testing"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// TestFetchCostDataCampaign 验证 campaign 级花费报表经 Platform V1 转换后正确解析为 CostRecord。
// 请求路径 reports/campaigns 被转换为 reports/apps/campaigns/query，响应由 result.rows 转回 legacy reportingDataResponse。
func TestFetchCostDataCampaign(t *testing.T) {
	queryURL := platformURL("reports/apps/campaigns/query")
	body := `{"result":{"rows":[{
		"metadata":{"id":"101","adamId":"6748907307"},
		"totalMetrics":{"localSpend":{"amount":"12.34","currency":"USD"},"impressions":100,"taps":5},
		"granularMetrics":[{"date":"2026-12-01","localSpend":{"amount":"12.34","currency":"USD"},"impressions":100,"taps":5,"totalInstalls":2}]
	}],"pagination":{"totalCount":1}}}`
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + queryURL: {StatusCode: http.StatusOK, Body: []byte(body)},
	}}
	c := New(factory)
	records, err := c.FetchCostData(context.Background(), validAccountInfo, "2026-12-01", "2026-12-01", consts.AdCostTimezoneUTC,
		adapter.CostFetchOptions{ReportLevel: consts.AdReportLevelCampaign})
	if err != nil {
		t.Fatalf("FetchCostData failed: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.CampaignId != "101" || rec.Cost != 1234 || rec.Currency != "USD" {
		t.Fatalf("unexpected cost record: %+v", rec)
	}
	if rec.ReportLevel != consts.AdReportLevelCampaign {
		t.Fatalf("unexpected level=%s", rec.ReportLevel)
	}
}

// TestFetchCostDataInvalidDate 验证非法日期返回 INVALID_PARAM。
func TestFetchCostDataInvalidDate(t *testing.T) {
	c := New(&stubExecutorFactory{responses: map[string]*Response{}})
	_, err := c.FetchCostData(context.Background(), validAccountInfo, "not-a-date", "2026-12-01", consts.AdCostTimezoneUTC,
		adapter.CostFetchOptions{ReportLevel: consts.AdReportLevelCampaign})
	if err == nil {
		t.Fatal("expected INVALID_PARAM error")
	}
	pe, ok := err.(*adapter.AdPlatformError)
	if !ok || pe.Code != "INVALID_PARAM" {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestFetchCampaignChartData 验证图表报表解析为 CampaignChartRecord。
func TestFetchCampaignChartData(t *testing.T) {
	queryURL := platformURL("reports/apps/campaigns/query")
	body := `{"result":{"rows":[{
		"metadata":{"id":"101","campaignId":"101"},
		"granularMetrics":[{"date":"2026-12-01","impressions":100,"taps":5,"totalInstalls":2,
			"localSpend":{"amount":"1.5","currency":"USD"},"avgCPM":{"amount":"2","currency":"USD"}}]
	}],"pagination":{"totalCount":1}}}`
	factory := &stubExecutorFactory{responses: map[string]*Response{
		http.MethodPost + " " + queryURL: {StatusCode: http.StatusOK, Body: []byte(body)},
	}}
	c := New(factory)
	records, err := c.FetchCampaignChartData(context.Background(), validAccountInfo, "2026-12-01", "2026-12-01", consts.AdCostTimezoneUTC,
		adapter.CampaignChartFetchOptions{CampaignId: "101"})
	if err != nil {
		t.Fatalf("FetchCampaignChartData failed: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.CampaignId != "101" || rec.Impressions != 100 || rec.Clicks != 5 {
		t.Fatalf("unexpected chart record: %+v", rec)
	}
	if rec.Cost != 150 || rec.AvgCpm != 200 {
		t.Fatalf("unexpected money mapping: cost=%d avgCpm=%d", rec.Cost, rec.AvgCpm)
	}
}
