package appleclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// 迭代4：Apple Ads 花费/图表/报表增强逻辑从 asa 适配器平移到零中心依赖的纯包。
// 所有请求经 c.doJSONRaw（含 legacy↔Platform 转换层）执行，凭证由调用方 accountInfo 提供，
// 不读取任何第三方组件。defaultCurrency 复用 mapping.go 的定义。

var asaAdCostReportSlots = make(chan struct{}, consts.ASAAdCostReportConcurrencyLimit)

// asaCampaignChartReportResponse / asaCampaignChartReportRow 是图表报表的解析结构。
type asaCampaignChartReportResponse struct {
	Data struct {
		ReportingDataResponse struct {
			Rows []asaCampaignChartReportRow `json:"row"`
		} `json:"reportingDataResponse"`
	} `json:"data"`
}

type asaCampaignChartReportRow struct {
	Other       bool           `json:"other"`
	Metadata    map[string]any `json:"metadata"`
	Granularity []struct {
		Date             string                 `json:"date"`
		Impressions      int64                  `json:"impressions"`
		Taps             int64                  `json:"taps"`
		TotalInstalls    int64                  `json:"totalInstalls"`
		TapInstalls      int64                  `json:"tapInstalls"`
		ViewInstalls     int64                  `json:"viewInstalls"`
		TapPreOrders     int64                  `json:"tapPreOrdersPlaced"`
		ViewPreOrders    int64                  `json:"viewPreOrdersPlaced"`
		TotalPreOrders   int64                  `json:"totalPreOrdersPlaced"`
		TotalInstallRate float64                `json:"totalInstallRate"`
		TapInstallRate   float64                `json:"tapInstallRate"`
		LocalSpend       *asaCampaignChartMoney `json:"localSpend"`
		AvgCPM           *asaCampaignChartMoney `json:"avgCPM"`
		AvgCPT           *asaCampaignChartMoney `json:"avgCPT"`
		TotalAvgCPI      *asaCampaignChartMoney `json:"totalAvgCPI"`
		TapInstallCPI    *asaCampaignChartMoney `json:"tapInstallCPI"`
	} `json:"granularity"`
}

type asaCampaignChartMoney struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

func asaCampaignListReportDateRange(campaigns []*asasdk.Campaign) (time.Time, time.Time) {
	now := time.Now().UTC()
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -29)
	for _, campaign := range campaigns {
		if campaign == nil || campaign.StartTime.IsZero() {
			continue
		}
		campaignStart := campaign.StartTime.Time.UTC()
		campaignStart = time.Date(campaignStart.Year(), campaignStart.Month(), campaignStart.Day(), 0, 0, 0, 0, time.UTC)
		if campaignStart.After(start) && !campaignStart.After(end) {
			start = campaignStart
		}
	}
	return start, end
}

func (c *Client) fetchAdGroupReportingMetaForList(ctx context.Context, accountInfo string, campaignID int64) map[string]*asaAdGroupReportingMeta {
	meta := make(map[string]*asaAdGroupReportingMeta)
	startDate, endDate := asaCampaignListReportDateRange(nil)
	const limit uint32 = 1000
	path := fmt.Sprintf("reports/campaigns/%d/adgroups", campaignID)
	for offset := uint32(0); ; offset += limit {
		req := &asasdk.ReportingRequest{
			StartTime:                  asasdk.Date{Time: startDate},
			EndTime:                    asasdk.Date{Time: endDate},
			Granularity:                asasdk.ReportingRequestGranularityTypeDaily,
			TimeZone:                   asasdk.ReportingRequestTimeZoneUTC,
			ReturnGrandTotals:          false,
			ReturnRecordsWithNoMetrics: false,
			ReturnRowTotals:            true,
			Selector: &asasdk.Selector{
				OrderBy: []*asasdk.Sorting{{
					Field:     consts.ASAReportFieldImpressions,
					SortOrder: asasdk.SortingOrderDescending,
				}},
				Pagination: &asasdk.Pagination{Limit: limit, Offset: offset},
			},
		}

		var resp asasdk.ReportingResponseBody
		if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, path, req, &resp); err != nil {
			if isAsaReportDataNotFoundError(err) {
				return meta
			}
			logger.Warnf("[ASA] fetch adgroup avgCPM failed campaignId=%d err=%v", campaignID, err)
			return meta
		}
		rows := asaReportRows(&resp)
		for adGroupID, rowMeta := range asaAdGroupReportingMetaFromRows(rows) {
			meta[adGroupID] = rowMeta
		}
		if asaReportPageDone(&resp, offset, limit, len(rows)) {
			break
		}
	}
	return meta
}

func asaAdGroupReportingMetaFromRows(rows []asasdk.Row) map[string]*asaAdGroupReportingMeta {
	meta := make(map[string]*asaAdGroupReportingMeta)
	for _, row := range rows {
		if row.Metadata == nil || row.Metadata.AdGroupID <= 0 || row.Total == nil || row.Total.AvgCPM == nil {
			continue
		}
		meta[fmt.Sprintf("%d", row.Metadata.AdGroupID)] = &asaAdGroupReportingMeta{
			AvgCpmAmount:   moneyToCents(row.Total.AvgCPM),
			AvgCpmCurrency: strings.ToUpper(strings.TrimSpace(row.Total.AvgCPM.Currency)),
		}
	}
	return meta
}

func normalizeAsaReportingTimezone(timezone string) asasdk.ReportingRequestTimeZone {
	switch strings.ToUpper(strings.TrimSpace(timezone)) {
	case "", consts.AdCostTimezoneUTC:
		return asasdk.ReportingRequestTimeZoneUTC
	case consts.AdCostTimezoneORTZ:
		return asasdk.ReportingRequestTimeZoneORTZ
	default:
		return asasdk.ReportingRequestTimeZoneORTZ
	}
}

type asaCostCampaignFilter struct {
	CampaignIDs []string
}

func (f asaCostCampaignFilter) Conditions() []*asasdk.Condition {
	if len(f.CampaignIDs) == 0 {
		return nil
	}
	return []*asasdk.Condition{
		{
			Field:    consts.ASACostReportFieldCampaignID,
			Operator: asasdk.ConditionOperatorIn,
			Values:   f.CampaignIDs,
		},
	}
}

func (c *Client) resolveCostCampaignFilter(ctx context.Context, accountInfo string, opts adapter.CostFetchOptions) (asaCostCampaignFilter, error) {
	if campaignID := strings.TrimSpace(opts.CampaignId); campaignID != "" {
		return asaCostCampaignFilter{CampaignIDs: []string{campaignID}}, nil
	}
	// 中心在调用前从本地 attr_ad_entity 查出广告系列ID并随 opts 传入，
	// 适配器（尤其是部署在物理机上的 proxy-svc）不查中心库，保持无 DB 依赖。
	if ids := normalizeCostCampaignIDs(opts.CampaignIDs); len(ids) > 0 {
		return asaCostCampaignFilter{CampaignIDs: ids}, nil
	}
	appID := strings.TrimSpace(opts.AppId)
	if appID == "" {
		return asaCostCampaignFilter{}, nil
	}

	// 未传本地缓存时直接从 Apple 拉取广告系列作为兜底，
	// 避免手动和定时花费同步因缺少本地过滤条件被静默跳过。
	campaignIDs, err := c.listCostCampaignIDsByApp(ctx, accountInfo, appID)
	if err != nil {
		return asaCostCampaignFilter{}, err
	}
	if len(campaignIDs) == 0 {
		return asaCostCampaignFilter{}, &adapter.AdPlatformError{
			Code:     consts.ASACostCampaignNotFoundCode,
			Message:  fmt.Sprintf(consts.ASACostCampaignNotFoundMessage, appID),
			Platform: network,
		}
	}
	return asaCostCampaignFilter{CampaignIDs: campaignIDs}, nil
}

// normalizeCostCampaignIDs 去除空值、去重，保持顺序稳定。
func normalizeCostCampaignIDs(ids []string) []string {
	result := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, id)
	}
	return result
}

func (c *Client) listCostCampaignIDsByApp(ctx context.Context, accountInfo string, appID string) ([]string, error) {
	page := 1
	campaignIDs := make([]string, 0)
	seen := make(map[string]bool)
	for {
		result, err := c.ListCampaigns(ctx, accountInfo, adapter.ListOptions{
			Page:     page,
			PageSize: consts.AdsSyncCampaignPageSize,
			AppId:    appID,
		})
		if err != nil {
			return nil, err
		}
		for _, campaignID := range campaignIDsByApp(result.Items, appID) {
			if seen[campaignID] {
				continue
			}
			seen[campaignID] = true
			campaignIDs = append(campaignIDs, campaignID)
		}
		if len(result.Items) == 0 || page*consts.AdsSyncCampaignPageSize >= result.Total {
			break
		}
		page++
	}
	return campaignIDs, nil
}

func campaignIDsByApp(campaigns []*adapter.Campaign, appID string) []string {
	campaignIDs := make([]string, 0, len(campaigns))
	seen := make(map[string]bool, len(campaigns))
	for _, campaign := range campaigns {
		if campaign == nil || strings.TrimSpace(campaign.AppId) != appID {
			continue
		}
		campaignID := strings.TrimSpace(campaign.PlatformId)
		if campaignID == "" || seen[campaignID] {
			continue
		}
		seen[campaignID] = true
		campaignIDs = append(campaignIDs, campaignID)
	}
	return campaignIDs
}

func costRecordFromExtendedSpendRowWithLevel(row *asasdk.ExtendedSpendRow, campaignID string, adGroupID string, keywordID string, country string, reportLevel string) *adapter.CostRecord {
	if row == nil {
		return nil
	}
	currency := defaultCurrency
	cost := int64(0)
	avgCpt := int64(0)
	if row.LocalSpend != nil {
		currency = row.LocalSpend.Currency
		cost = moneyToCents(row.LocalSpend)
	}
	if row.AvgCPT != nil {
		avgCpt = moneyToCents(row.AvgCPT)
	}
	// 本次调整：同步 ASA totalAvgCPI，供广告花费表保存平台原始安装成本。
	avgCpi := moneyToCents(row.TotalAvgCPI)
	return &adapter.CostRecord{
		Date:           row.Date.Format("2006-01-02"),
		CampaignId:     campaignID,
		AdGroupId:      adGroupID,
		AdId:           "",
		KeywordId:      keywordID,
		Country:        country,
		Impressions:    row.Impressions,
		Clicks:         row.Taps,
		InstallCount:   row.TotalInstalls,
		AvgCpt:         avgCpt,
		AvgCpi:         avgCpi,
		TapInstallRate: row.TapInstallRate,
		Cost:           cost,
		Currency:       currency,
		ReportLevel:    reportLevel,
	}
}

func asaCostAdGroupID(adGroupID int64) string {
	return fmt.Sprintf("%d", adGroupID)
}

func asaReportPageDone(resp *asasdk.ReportingResponseBody, offset uint32, limit uint32, rowCount int) bool {
	if rowCount == 0 {
		return true
	}
	if resp == nil || resp.Pagination == nil || resp.Pagination.TotalResults <= 0 {
		return rowCount < int(limit)
	}
	nextOffset := int(offset) + rowCount
	return nextOffset >= resp.Pagination.TotalResults
}

func asaDailyCountryReportRequest(start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, conditions []*asasdk.Condition, offset uint32, limit uint32) *asasdk.ReportingRequest {
	return &asasdk.ReportingRequest{
		StartTime:                  start,
		EndTime:                    end,
		Granularity:                asasdk.ReportingRequestGranularityTypeDaily,
		TimeZone:                   timezone,
		GroupBy:                    []asasdk.ReportingRequestGroupBy{asasdk.ReportingRequestGroupByTypeCountryOrRegion},
		ReturnGrandTotals:          false,
		ReturnRecordsWithNoMetrics: false,
		ReturnRowTotals:            false,
		Selector: &asasdk.Selector{
			Conditions: conditions,
			Pagination: &asasdk.Pagination{Limit: limit, Offset: offset},
			OrderBy: []*asasdk.Sorting{
				{
					Field:     consts.ASAReportFieldCountryOrRegion,
					SortOrder: asasdk.SortingOrderAscending,
				},
			},
		},
	}
}

func parseAsaReportDate(s string) (asasdk.Date, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return asasdk.Date{}, fmt.Errorf("invalid date %q: %w", s, err)
	}
	return asasdk.Date{Time: t}, nil
}

func asaInvalidDateError(err error) *adapter.AdPlatformError {
	return &adapter.AdPlatformError{
		Code:       "INVALID_PARAM",
		Message:    err.Error(),
		Platform:   network,
		RawMessage: err.Error(),
	}
}

func (c *Client) FetchCostData(ctx context.Context, accountInfo string, startDate, endDate, timezone string, opts adapter.CostFetchOptions) ([]*adapter.CostRecord, error) {
	reports, err := c.FetchCostDataWithRaw(ctx, accountInfo, startDate, endDate, timezone, opts)
	if err != nil {
		return nil, err
	}
	return flattenCostReports(reports), nil
}

// FetchCostDataWithRaw 获取广告花费数据及平台原始响应；默认并行执行 campaign、adgroup、keyword 报表，支持账号级 Apple 报表解析应用归属并按应用拆分原始报告。
func (c *Client) FetchCostDataWithRaw(ctx context.Context, accountInfo string, startDate, endDate, timezone string, opts adapter.CostFetchOptions) ([]*adapter.CostReport, error) {
	filter, err := c.resolveCostCampaignFilter(ctx, accountInfo, opts)
	if err != nil {
		return nil, err
	}

	start, err := parseAsaReportDate(startDate)
	if err != nil {
		return nil, asaInvalidDateError(err)
	}
	end, err := parseAsaReportDate(endDate)
	if err != nil {
		return nil, asaInvalidDateError(err)
	}

	reportTimezone := normalizeAsaReportingTimezone(timezone)
	level := strings.TrimSpace(opts.ReportLevel)
	tasks := make([]asaAdCostReportTask, 0, 3)
	if level == "" || level == consts.AdReportLevelCampaign {
		tasks = append(tasks, asaAdCostReportTask{
			name: consts.AdReportLevelCampaign,
			fetch: func(fetchCtx context.Context) ([]*adapter.CostReport, error) {
				return c.fetchCampaignCostDataWithRaw(fetchCtx, accountInfo, start, end, reportTimezone, filter)
			},
		})
	}

	if level == "" || level == consts.AdReportLevelAdgroup {
		tasks = append(tasks, asaAdCostReportTask{
			name: consts.AdReportLevelAdgroup,
			fetch: func(fetchCtx context.Context) ([]*adapter.CostReport, error) {
				return c.fetchAdGroupCostDataWithRaw(fetchCtx, accountInfo, start, end, reportTimezone, filter)
			},
		})
	}

	if level == "" || level == consts.AdReportLevelKeyword {
		tasks = append(tasks, asaAdCostReportTask{
			name: consts.AdReportLevelKeyword,
			fetch: func(fetchCtx context.Context) ([]*adapter.CostReport, error) {
				return c.fetchKeywordCostDataWithRaw(fetchCtx, accountInfo, start, end, reportTimezone, filter)
			},
		})
	}

	// 本次调整：同一账号下的 campaign/adgroup/keyword 三层报表固定串行执行，避免并发请求放大 Apple 侧限流与超时；
	// 不同账号之间仍由上层 worker 并发处理，且各层 fetch 闭包继续透传 companyId，请求统一直连发出。
	// opts.DisableReportConcurrency 保留兼容但不再影响 Apple 花费报表（恒为串行）。
	return fetchASAAdCostReportTasks(ctx, tasks, startDate, endDate, string(reportTimezone), true)
}

type asaAdCostReportTask struct {
	name  string
	fetch func(context.Context) ([]*adapter.CostReport, error)
}

type asaAdCostReportTaskResult struct {
	reports []*adapter.CostReport
	err     error
}

// fetchASAAdCostReportTasks 按选项并发或串行执行 Apple Ads 花费报表层级任务，按 campaign、adgroup、keyword 的稳定顺序合并结果并汇总失败层级错误，同时记录各层级执行耗时。
func fetchASAAdCostReportTasks(ctx context.Context, tasks []asaAdCostReportTask, startDate, endDate, timezone string, serial bool) ([]*adapter.CostReport, error) {
	// 本次调整：并发任务启动前主动完成日志实例初始化，避免多个层级首次写日志时触发懒初始化竞态。
	logger.InitLogger()
	results := make([]asaAdCostReportTaskResult, len(tasks))
	if serial {
		for index, task := range tasks {
			results[index] = runASAAdCostReportTask(ctx, task, startDate, endDate, timezone)
			// 本次调整：账号列表单账号同步任一报表层级失败时立即返回，避免继续拉取后续层级的花费数据。
			if results[index].err != nil {
				return mergeASAAdCostReportTaskResults(tasks[:index+1], results[:index+1])
			}
		}
		return mergeASAAdCostReportTaskResults(tasks, results)
	}

	parallelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var waitGroup sync.WaitGroup
	waitGroup.Add(len(tasks))
	for index, task := range tasks {
		go func(index int, task asaAdCostReportTask) {
			results[index] = runASAAdCostReportTask(parallelCtx, task, startDate, endDate, timezone)
			if results[index].err != nil {
				// 本次调整：并发报表任一层级失败后取消共享上下文，停止其他层级的外部请求。
				cancel()
			}
			waitGroup.Done()
		}(index, task)
	}
	waitGroup.Wait()
	return mergeASAAdCostReportTaskResults(tasks, results)
}

// mergeASAAdCostReportTaskResults 按报表层级稳定顺序合并 Apple Ads 花费结果，并汇总失败层级错误。
// 本次调整：并发层级中由首个真实错误触发的 context canceled 只作为连带结果忽略，避免掩盖原始平台错误。
func mergeASAAdCostReportTaskResults(tasks []asaAdCostReportTask, results []asaAdCostReportTaskResult) ([]*adapter.CostReport, error) {
	reports := make([]*adapter.CostReport, 0)
	var taskErrors []error
	hasPrimaryError := false
	for _, result := range results {
		if result.err != nil && !errors.Is(result.err, context.Canceled) {
			hasPrimaryError = true
			break
		}
	}
	for index, result := range results {
		reports = append(reports, result.reports...)
		if result.err != nil {
			if hasPrimaryError && errors.Is(result.err, context.Canceled) {
				continue
			}
			taskErrors = append(taskErrors, fmt.Errorf("Apple Ads %s 花费报表同步失败: %w", tasks[index].name, result.err))
		}
	}
	if len(taskErrors) > 0 {
		return reports, errors.Join(taskErrors...)
	}
	return reports, nil
}

// runASAAdCostReportTask 执行单个 Apple Ads 花费报表任务，统一处理并发槽位、panic 隔离和耗时日志。
func runASAAdCostReportTask(ctx context.Context, task asaAdCostReportTask, startDate, endDate, timezone string) (result asaAdCostReportTaskResult) {
	requestStartedAt := time.Time{}
	defer func() {
		if recovered := recover(); recovered != nil {
			result.err = fmt.Errorf("Apple Ads %s 花费报表同步 panic: %v\n%s", task.name, recovered, string(debug.Stack()))
			if !requestStartedAt.IsZero() {
				logASAAdCostReportTaskDuration(task.name, startDate, endDate, timezone, time.Since(requestStartedAt), len(result.reports), result.err)
			}
		}
	}()
	if err := acquireASAAdCostReportSlot(ctx); err != nil {
		result.err = err
		logASAAdCostReportTaskDuration(task.name, startDate, endDate, timezone, 0, 0, err)
		return result
	}
	defer releaseASAAdCostReportSlot()
	requestStartedAt = time.Now()
	result.reports, result.err = task.fetch(ctx)
	logASAAdCostReportTaskDuration(task.name, startDate, endDate, timezone, time.Since(requestStartedAt), len(result.reports), result.err)
	return result
}

// logASAAdCostReportTaskDuration 记录 Apple Ads 花费报表层级任务的执行耗时、日期范围、返回报告数量和错误信息，不输出账号凭证。
func logASAAdCostReportTaskDuration(taskName string, startDate, endDate, timezone string, duration time.Duration, reportCount int, taskErr error) {
	if taskErr != nil {
		logger.Errorf("[AppleClient] Apple Ads 花费报表层级请求失败 level=%s startDate=%s endDate=%s timezone=%s durationMs=%d reportCount=%d err=%v", taskName, startDate, endDate, timezone, duration.Milliseconds(), reportCount, taskErr)
		return
	}
	logger.Infof("[AppleClient] Apple Ads 花费报表层级请求完成 level=%s startDate=%s endDate=%s timezone=%s durationMs=%d reportCount=%d", taskName, startDate, endDate, timezone, duration.Milliseconds(), reportCount)
}

// acquireASAAdCostReportSlot 获取 Apple Ads 花费报表并发槽位，等待期间响应同步上下文取消。
func acquireASAAdCostReportSlot(ctx context.Context) error {
	select {
	case asaAdCostReportSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseASAAdCostReportSlot 释放 Apple Ads 花费报表并发槽位。
func releaseASAAdCostReportSlot() {
	<-asaAdCostReportSlots
}

func (c *Client) FetchCampaignChartData(ctx context.Context, accountInfo string, startDate, endDate, timezone string, opts adapter.CampaignChartFetchOptions) ([]*adapter.CampaignChartRecord, error) {
	payload := asaCampaignChartReportPayload(startDate, endDate, timezone, opts)
	var response asaCampaignChartReportResponse
	if _, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, "reports/campaigns", payload, &response); err != nil {
		return nil, wrapErr("FetchCampaignChartData failed", err)
	}
	records := make([]*adapter.CampaignChartRecord, 0)
	for _, row := range response.Data.ReportingDataResponse.Rows {
		for _, metric := range row.Granularity {
			records = append(records, &adapter.CampaignChartRecord{
				CampaignId:       asaCampaignChartMetadataString(row.Metadata, "campaignId"),
				AdGroupId:        asaCampaignChartMetadataString(row.Metadata, "adGroupId"),
				StatTime:         metric.Date,
				DimensionValue:   asaCampaignChartDimensionValue(opts.Dimension, row.Metadata, row.Other),
				Impressions:      metric.Impressions,
				Clicks:           metric.Taps,
				InstallCount:     metric.TotalInstalls,
				TapInstalls:      metric.TapInstalls,
				ViewInstalls:     metric.ViewInstalls,
				TapPreOrders:     metric.TapPreOrders,
				ViewPreOrders:    metric.ViewPreOrders,
				TotalPreOrders:   metric.TotalPreOrders,
				AvgCpm:           asaCampaignChartMoneyToCents(metric.AvgCPM),
				AvgCpt:           asaCampaignChartMoneyToCents(metric.AvgCPT),
				AvgCpi:           asaCampaignChartMoneyToCents(metric.TotalAvgCPI),
				TapInstallCpi:    asaCampaignChartMoneyToCents(metric.TapInstallCPI),
				TotalInstallRate: metric.TotalInstallRate,
				TapInstallRate:   metric.TapInstallRate,
				Cost:             asaCampaignChartMoneyToCents(metric.LocalSpend),
				Currency:         asaCampaignChartMoneyCurrency(metric.LocalSpend),
			})
		}
	}
	return records, nil
}

// asaCampaignChartReportPayload 组装 Apple Ads 图表报表请求，固定提供 orderBy 满足 reports/campaigns 的必填约束。
func asaCampaignChartReportPayload(startDate, endDate, timezone string, opts adapter.CampaignChartFetchOptions) map[string]any {
	dimensionGroupBy := asaCampaignChartGroupBy(opts.Dimension)
	payload := map[string]any{
		"startTime":                  startDate,
		"endTime":                    endDate,
		"granularity":                strings.ToUpper(strings.TrimSpace(opts.Granularity)),
		"timeZone":                   normalizeAsaReportingTimezone(timezone),
		"returnGrandTotals":          false,
		"returnRecordsWithNoMetrics": false,
		"returnRowTotals":            false,
		"selector": map[string]any{
			"conditions": []map[string]any{{"field": "campaignId", "operator": "IN", "values": []string{opts.CampaignId}}},
			// 本次调整：Apple Ads reports/campaigns 强制要求 selector.orderBy；按展示量降序可用于所有图表拆分维度。
			"orderBy":    []map[string]any{{"field": consts.ASAReportFieldImpressions, "sortOrder": asasdk.SortingOrderDescending}},
			"pagination": map[string]any{"offset": 0, "limit": 1000},
		},
	}
	if dimensionGroupBy != "" {
		payload["groupBy"] = []string{dimensionGroupBy}
	}
	return payload
}

// asaCampaignChartGroupBy 将平台无关的图表拆分维度转换为 Apple Ads groupBy 值。
func asaCampaignChartGroupBy(dimension string) string {
	switch strings.TrimSpace(dimension) {
	case consts.AdsCampaignChartDimensionCountry:
		return consts.ASAChartGroupByCountry
	case consts.AdsCampaignChartDimensionDevice:
		return consts.ASAChartGroupByDevice
	case consts.AdsCampaignChartDimensionAge:
		return consts.ASAChartGroupByAge
	case consts.AdsCampaignChartDimensionGender:
		return consts.ASAChartGroupByGender
	case consts.AdsCampaignChartDimensionGeolocation:
		return consts.ASAChartGroupByGeolocation
	default:
		return ""
	}
}

// asaCampaignChartMetadataString 读取 Apple Ads 图表响应中的维度元数据值。
func asaCampaignChartMetadataString(metadata map[string]any, key string) string {
	if metadata == nil {
		return ""
	}
	return strings.TrimSpace(gconvString(metadata[key]))
}

// asaCampaignChartDimensionValue 读取当前拆分维度的展示值，并保留 Apple 的 other 隐私聚合标记。
func asaCampaignChartDimensionValue(dimension string, metadata map[string]any, other bool) string {
	if other {
		return consts.ASAChartDimensionOther
	}
	key := ""
	switch strings.TrimSpace(dimension) {
	case consts.AdsCampaignChartDimensionCountry:
		key = consts.ASAChartGroupByCountry
	case consts.AdsCampaignChartDimensionDevice:
		key = consts.ASAChartGroupByDevice
	case consts.AdsCampaignChartDimensionAge:
		key = consts.ASAChartGroupByAge
	case consts.AdsCampaignChartDimensionGender:
		key = consts.ASAChartGroupByGender
	case consts.AdsCampaignChartDimensionGeolocation:
		key = consts.ASAChartGroupByGeolocation
	}
	if key == "" {
		return ""
	}
	return asaCampaignChartMetadataString(metadata, key)
}

// asaCampaignChartMoneyToCents 将 Apple Ads 图表金额转换为原始币种分。
func asaCampaignChartMoneyToCents(money *asaCampaignChartMoney) int64 {
	if money == nil {
		return 0
	}
	amount, err := strconv.ParseFloat(strings.TrimSpace(money.Amount), 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(amount * 100))
}

// asaCampaignChartMoneyCurrency 获取 Apple Ads 图表金额的原始币种。
func asaCampaignChartMoneyCurrency(money *asaCampaignChartMoney) string {
	if money == nil {
		return ""
	}
	return strings.ToUpper(strings.TrimSpace(money.Currency))
}

func flattenCostReports(reports []*adapter.CostReport) []*adapter.CostRecord {
	var records []*adapter.CostRecord
	for _, report := range reports {
		if report != nil {
			records = append(records, report.Records...)
		}
	}
	return records
}

func (c *Client) fetchCampaignCostDataWithRaw(ctx context.Context, accountInfo string, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostReport, error) {
	const limit uint32 = 1000
	var reports []*adapter.CostReport
	for offset := uint32(0); ; offset += limit {
		req := asaDailyCountryReportRequest(start, end, timezone, filter.Conditions(), offset, limit)
		var resp asasdk.ReportingResponseBody
		rawJSON, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, "reports/campaigns", req, &resp)
		if err != nil {
			if isAsaReportDataNotFoundError(err) {
				return reports, nil
			}
			return reports, wrapErr("FetchCostData campaign report failed", err)
		}
		report := &adapter.CostReport{
			ReportKey: fmt.Sprintf("reports/campaigns#offset=%d", offset),
			RawJSON:   rawJSON,
		}
		if &resp == nil {
			err = json.Unmarshal(rawJSON, &resp)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range asaReportRows(&resp) {
			campaignID := ""
			country := ""
			if row.Metadata != nil {
				campaignID = strconv.FormatInt(row.Metadata.CampaignID, 10)
				country = strings.TrimSpace(row.Metadata.CountryOrRegion)
			}
			for _, granRow := range row.Granularity {
				if record := costRecordFromExtendedSpendRowWithLevel(granRow, campaignID, "", "", country, consts.AdReportLevelCampaign); record != nil {
					record.AppId = asaReportRowAppID(&row)
					report.Records = append(report.Records, record)
				}
			}
		}
		reports = appendASAReportByApp(reports, report)
		if asaReportPageDone(&resp, offset, limit, len(asaReportRows(&resp))) {
			break
		}
	}
	return reports, nil
}

func (c *Client) fetchAdGroupCostDataWithRaw(ctx context.Context, accountInfo string, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostReport, error) {
	campaignIDs, err := c.costCampaignIDs(ctx, accountInfo, filter)
	if err != nil {
		return nil, err
	}
	var reports []*adapter.CostReport
	for _, campaignID := range campaignIDs {
		cid, err := strconv.ParseInt(campaignID, 10, 64)
		if err != nil {
			logger.Warnf("[ASA] FetchCostData parse campaign id failed campaignId=%s err=%v", campaignID, err)
			continue
		}
		campaignReports, err := c.fetchAdGroupCostDataForCampaignWithRaw(ctx, accountInfo, cid, start, end, timezone)
		if err != nil {
			return append(reports, campaignReports...), err
		}
		reports = append(reports, campaignReports...)
	}
	return reports, nil
}

func (c *Client) fetchAdGroupCostDataForCampaignWithRaw(ctx context.Context, accountInfo string, campaignID int64, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone) ([]*adapter.CostReport, error) {
	const limit uint32 = 1000
	var reports []*adapter.CostReport
	path := fmt.Sprintf("reports/campaigns/%d/adgroups", campaignID)
	for offset := uint32(0); ; offset += limit {
		req := asaDailyCountryReportRequest(start, end, timezone, nil, offset, limit)
		var resp asasdk.ReportingResponseBody
		rawJSON, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, path, req, &resp)
		if err != nil {
			if isAsaReportDataNotFoundError(err) {
				return reports, nil
			}
			return reports, err
		}
		report := &adapter.CostReport{
			ReportKey: fmt.Sprintf("%s#offset=%d", path, offset),
			RawJSON:   rawJSON,
		}
		if &resp == nil {
			err = json.Unmarshal(rawJSON, &resp)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range asaReportRows(&resp) {
			if row.Metadata == nil || row.Metadata.AdGroupID <= 0 {
				continue
			}
			country := strings.TrimSpace(row.Metadata.CountryOrRegion)
			for _, granRow := range row.Granularity {
				if record := costRecordFromExtendedSpendRowWithLevel(granRow, strconv.FormatInt(campaignID, 10), asaCostAdGroupID(row.Metadata.AdGroupID), "", country, consts.AdReportLevelAdgroup); record != nil {
					record.AppId = asaReportRowAppID(&row)
					report.Records = append(report.Records, record)
				}
			}
		}
		reports = appendASAReportByApp(reports, report)
		if asaReportPageDone(&resp, offset, limit, len(asaReportRows(&resp))) {
			break
		}
	}
	return reports, nil
}

func (c *Client) fetchKeywordCostDataWithRaw(ctx context.Context, accountInfo string, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostReport, error) {
	campaignIDs, err := c.costCampaignIDs(ctx, accountInfo, filter)
	if err != nil {
		return nil, err
	}
	var reports []*adapter.CostReport
	for _, campaignID := range campaignIDs {
		campaignID = strings.TrimSpace(campaignID)
		if campaignID == "" {
			continue
		}
		adGroups, err := c.listAllAdGroupsForCost(ctx, accountInfo, campaignID)
		if err != nil {
			return reports, err
		}
		for _, adGroup := range adGroups {
			if adGroup == nil || strings.TrimSpace(adGroup.PlatformId) == "" {
				continue
			}
			cid, agid, err := parseAdGroupId(adGroup.PlatformId)
			if err != nil {
				continue
			}
			keywordReports, err := c.fetchKeywordCostDataForAdGroupWithRaw(ctx, accountInfo, cid, agid, start, end, timezone)
			if err != nil {
				return append(reports, keywordReports...), err
			}
			reports = append(reports, keywordReports...)
		}
	}
	return reports, nil
}

func (c *Client) fetchKeywordCostDataForAdGroupWithRaw(ctx context.Context, accountInfo string, campaignID, adGroupID int64, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone) ([]*adapter.CostReport, error) {
	const limit uint32 = 1000
	var reports []*adapter.CostReport
	path := fmt.Sprintf("reports/campaigns/%d/adgroups/%d/keywords", campaignID, adGroupID)
	for offset := uint32(0); ; offset += limit {
		req := asaDailyCountryReportRequest(start, end, timezone, nil, offset, limit)
		var resp asasdk.ReportingResponseBody
		rawJSON, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, path, req, &resp)
		if err != nil {
			if isAsaKeywordReportNoKeywordError(err) || isAsaReportDataNotFoundError(err) {
				return reports, nil
			}
			return reports, err
		}
		report := &adapter.CostReport{
			ReportKey: fmt.Sprintf("%s#offset=%d", path, offset),
			RawJSON:   rawJSON,
		}
		if &resp == nil {
			err = json.Unmarshal(rawJSON, &resp)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range asaReportRows(&resp) {
			if row.Metadata == nil || row.Metadata.KeywordID <= 0 {
				continue
			}
			country := strings.TrimSpace(row.Metadata.CountryOrRegion)
			for _, granRow := range row.Granularity {
				if record := costRecordFromExtendedSpendRowWithLevel(granRow, strconv.FormatInt(campaignID, 10), asaCostAdGroupID(adGroupID), strconv.FormatInt(row.Metadata.KeywordID, 10), country, consts.AdReportLevelKeyword); record != nil {
					record.AppId = asaReportRowAppID(&row)
					report.Records = append(report.Records, record)
				}
			}
		}
		reports = appendASAReportByApp(reports, report)
		if asaReportPageDone(&resp, offset, limit, len(asaReportRows(&resp))) {
			break
		}
	}
	return reports, nil
}

func (c *Client) costCampaignIDs(ctx context.Context, accountInfo string, filter asaCostCampaignFilter) ([]string, error) {
	if len(filter.CampaignIDs) > 0 {
		return filter.CampaignIDs, nil
	}

	const pageSize = 1000
	campaignIDs := make([]string, 0)
	seen := make(map[string]bool)
	for page := 1; ; page++ {
		campaigns, err := c.ListCampaigns(ctx, accountInfo, adapter.ListOptions{Page: page, PageSize: pageSize})
		if err != nil {
			return nil, err
		}
		for _, campaign := range campaigns.Items {
			if campaign == nil {
				continue
			}
			campaignID := strings.TrimSpace(campaign.PlatformId)
			if campaignID == "" || seen[campaignID] {
				continue
			}
			seen[campaignID] = true
			campaignIDs = append(campaignIDs, campaignID)
		}
		if len(campaigns.Items) == 0 || page*pageSize >= campaigns.Total {
			break
		}
	}
	return campaignIDs, nil
}

func (c *Client) listAllAdGroupsForCost(ctx context.Context, accountInfo string, campaignID string) ([]*adapter.AdGroup, error) {
	const pageSize = 1000
	var adGroups []*adapter.AdGroup
	for page := 1; ; page++ {
		result, err := c.ListAdGroups(ctx, accountInfo, campaignID, adapter.ListOptions{Page: page, PageSize: pageSize})
		if err != nil {
			return nil, err
		}
		adGroups = append(adGroups, result.Items...)
		if len(result.Items) == 0 || page*pageSize >= result.Total {
			break
		}
	}
	return adGroups, nil
}

func isAsaKeywordReportNoKeywordError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToUpper(err.Error()), consts.ASAKeywordReportNoKeywordMessage)
}

func isAsaReportDataNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var platformErr *adapter.AdPlatformError
	if !errors.As(err, &platformErr) {
		return false
	}
	return platformErr.Platform == network && strings.Contains(strings.ToUpper(platformErr.RawMessage), consts.ASAReportDataNotFoundMessage)
}

func asaReportRows(resp *asasdk.ReportingResponseBody) []asasdk.Row {
	if resp == nil || resp.ReportingCampaign == nil || resp.ReportingCampaign.ReportingDataResponse == nil {
		return nil
	}
	return resp.ReportingCampaign.ReportingDataResponse.Rows
}

// asaReportRowAppID 读取 Apple 花费报表行中的应用 ID，供账号级报表恢复应用归属。
func asaReportRowAppID(row *asasdk.Row) string {
	if row == nil || row.Metadata == nil || row.Metadata.App == nil || row.Metadata.App.AdamID <= 0 {
		return ""
	}
	return strconv.FormatInt(row.Metadata.App.AdamID, 10)
}

// appendASAReportByApp 将账号级 Apple 原始报表按应用拆分，避免同一份多应用原始 JSON 被重复保存到不同应用。
func appendASAReportByApp(reports []*adapter.CostReport, report *adapter.CostReport) []*adapter.CostReport {
	if report == nil {
		return reports
	}
	rowsByApp, err := asaRawReportRowsByApp(report.RawJSON)
	if err != nil || len(rowsByApp) == 0 {
		return append(reports, report)
	}

	recordsByApp := make(map[string][]*adapter.CostRecord)
	for _, record := range report.Records {
		if record == nil || strings.TrimSpace(record.AppId) == "" {
			continue
		}
		appID := strings.TrimSpace(record.AppId)
		recordsByApp[appID] = append(recordsByApp[appID], record)
	}
	appIDs := make([]string, 0, len(rowsByApp))
	for appID := range rowsByApp {
		appIDs = append(appIDs, appID)
	}
	sort.Strings(appIDs)
	for _, appID := range appIDs {
		scopedRawJSON, marshalErr := marshalASAReportRows(rowsByApp[appID])
		if marshalErr != nil {
			return append(reports, report)
		}
		reports = append(reports, &adapter.CostReport{
			ReportKey: report.ReportKey,
			AppId:     appID,
			RawJSON:   scopedRawJSON,
			Records:   recordsByApp[appID],
		})
	}
	return reports
}

// asaRawReportRowsByApp 按原始报表行中的应用 ID 分组，保留每个应用对应的原始行。
func asaRawReportRowsByApp(rawJSON json.RawMessage) (map[string][]json.RawMessage, error) {
	var payload struct {
		Data struct {
			ReportingDataResponse struct {
				Rows []json.RawMessage `json:"row"`
			} `json:"reportingDataResponse"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		return nil, err
	}
	rowsByApp := make(map[string][]json.RawMessage)
	for _, rawRow := range payload.Data.ReportingDataResponse.Rows {
		var row asasdk.Row
		if err := json.Unmarshal(rawRow, &row); err != nil {
			return nil, err
		}
		appID := asaReportRowAppID(&row)
		if appID == "" {
			// 本次调整：只要存在无法识别应用的报表行，就保留原始报告交由上层映射，避免拆分时丢失该行。
			return nil, nil
		}
		rowsByApp[appID] = append(rowsByApp[appID], rawRow)
	}
	return rowsByApp, nil
}

// marshalASAReportRows 生成包含指定 Apple 应用报表行的原始 JSON，供同步记录和历史指标修正复用。
func marshalASAReportRows(rows []json.RawMessage) (json.RawMessage, error) {
	payload := map[string]any{
		"data": map[string]any{
			"reportingDataResponse": map[string]any{
				"row": rows,
			},
		},
	}
	return json.Marshal(payload)
}
