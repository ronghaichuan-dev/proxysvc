package appleclient

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// asaAdRecord 保存 Apple Ads Creative 接口返回的核心字段映射。
type asaAdRecord struct {
	Id                  int64    `json:"id"`
	CampaignId          int64    `json:"campaignId"`
	AdGroupId           int64    `json:"adGroupId"`
	CreativeId          int64    `json:"creativeId"`
	Name                string   `json:"name"`
	CreativeType        string   `json:"creativeType"`
	Status              string   `json:"status"`
	Deleted             bool     `json:"deleted"`
	ServingStatus       string   `json:"servingStatus"`
	ServingStateReasons []string `json:"servingStateReasons"`
}

// asaAdGroupReportingMeta 保存 ASA 广告组报表返回的汇总千展费用。
type asaAdGroupReportingMeta struct {
	AvgCpmAmount   int64
	AvgCpmCurrency string
}

// asaCampaignListRawResponse 兼容解析 Apple Ads 广告系列列表原始响应。
type asaCampaignListRawResponse struct {
	Campaigns  []json.RawMessage  `json:"data"`
	Pagination *asasdk.PageDetail `json:"pagination"`
}

func mapCampaign(c *asasdk.Campaign) *adapter.Campaign {
	startDate := ""
	if !c.StartTime.IsZero() {
		// 保留完整 UTC 挂钟时间（与广告组口径一致），供列表/编辑按组织时区换算展示；截断成日期会导致时间丢失。
		startDate = c.StartTime.Format("2006-01-02 15:04:05")
	}
	endDate := ""
	if c.EndTime != nil && !c.EndTime.IsZero() {
		endDate = c.EndTime.Format("2006-01-02 15:04:05")
	}

	// 分离总预算和日预算
	budgetAmount := moneyToCents(c.BudgetAmount)
	dailyBudgetAmount := int64(0)
	budgetType := "LIFETIME"
	if c.DailyBudgetAmount != nil {
		dailyBudgetAmount = moneyToCents(c.DailyBudgetAmount)
		budgetType = "DAILY"
	}
	marshal, _ := json.Marshal(c)
	appID := ""
	if c.AdamID > 0 {
		appID = strconv.FormatInt(c.AdamID, 10)
	}

	status := asaCampaignStatusToAdapter(c.Status)
	if asaCampaignIsDeleted(c) {
		status = adapter.StatusDeleted
	}

	return &adapter.Campaign{
		PlatformId:         fmt.Sprintf("%d", c.ID),
		AppId:              appID,
		CountriesOrRegions: append([]string(nil), c.CountriesOrRegions...),
		SupplySources:      asaSupplySourceStrings(c.SupplySources),
		Name:               c.Name,
		Status:             status,
		BudgetAmount:       budgetAmount,
		DailyBudgetAmount:  dailyBudgetAmount,
		BudgetType:         budgetType,
		StartDate:          startDate,
		EndDate:            endDate,
		Network:            network,
		RawData:            marshal,
	}
}

// asaCampaignIsDeleted 判断 Apple 广告系列是否已被平台移除，兼容 Platform API 返回的多种删除标记。

func mapCampaignFromRaw(raw json.RawMessage) (*adapter.Campaign, error) {
	var campaign asasdk.Campaign
	if err := json.Unmarshal(raw, &campaign); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列数据失败: %w", err)
	}
	mapped := mapCampaign(&campaign)
	mapped.RawData = append([]byte(nil), raw...)
	mapped.BiddingStrategy, mapped.TargetCpaAmount = asaCampaignBiddingSettings(raw)
	return mapped, nil
}

// --- AdGroup mapping ---

// mapAdGroup 将 ASA 广告组转换为统一模型，报表指标由列表查询单独补充。

func asaCampaignBiddingSettings(raw []byte) (string, int64) {
	var campaign struct {
		BiddingStrategy  string        `json:"biddingStrategy"`
		TargetCpa        *asasdk.Money `json:"targetCpa"`
		DefaultBidAmount *asasdk.Money `json:"defaultBidAmount"`
	}
	if err := json.Unmarshal(raw, &campaign); err != nil {
		return "", 0
	}
	strategy := strings.TrimSpace(campaign.BiddingStrategy)
	targetCpaAmount := moneyToCents(campaign.TargetCpa)
	if targetCpaAmount == 0 && strings.EqualFold(strategy, consts.AppleAdsBiddingStrategyMaxConversions) {
		targetCpaAmount = moneyToCents(campaign.DefaultBidAmount)
	}
	return strategy, targetCpaAmount
}

// asaCampaignListSelector 根据列表选项生成 Apple Ads 广告系列的 adamId、状态查询条件，并固定按 ID 排序保障分页结果稳定。

func asaCampaignStatusToAdapter(s asasdk.CampaignStatus) string {
	switch s {
	case asasdk.CampaignStatusEnabled:
		return adapter.StatusActive
	case asasdk.CampaignStatusPaused:
		return adapter.StatusPaused
	default:
		return string(s)
	}
}

func asaAdGroupStatusToAdapter(s asasdk.AdGroupStatus) string {
	switch s {
	case asasdk.AdGroupStatusEnabled:
		return adapter.StatusActive
	case asasdk.AdGroupStatusPaused:
		return adapter.StatusPaused
	default:
		return string(s)
	}
}

// --- Money helpers ---

// moneyToCents converts an ASA Money amount string to int64 cents.

func mapAdGroup(ag *asasdk.AdGroup) *adapter.AdGroup {
	return mapAdGroupWithReportingMeta(ag, nil)
}

// mapAdGroupWithReportingMeta 将 ASA 广告组及广告组报表千展费用转换为统一模型。

func mapAdGroupWithReportingMeta(ag *asasdk.AdGroup, meta *asaAdGroupReportingMeta) *adapter.AdGroup {
	bidAmount := moneyToCents(ag.DefaultBidAmount)
	bidType := "CPC"
	switch ag.PricingModel {
	case asasdk.AdGroupPricingModelCPM:
		bidType = "CPM"
	}
	targetCpaAmount := int64(0)
	if ag.CpaGoal != nil {
		targetCpaAmount = moneyToCents(ag.CpaGoal)
	}
	targetCountries := make([]string, 0)
	if ag.TargetDimensions != nil && ag.TargetDimensions.Country != nil {
		targetCountries = append(targetCountries, ag.TargetDimensions.Country.Included...)
	}
	startDate := ""
	if !ag.StartTime.IsZero() {
		startDate = ag.StartTime.Format("2006-01-02 15:04:05")
	}
	endDate := ""
	if !ag.EndTime.IsZero() {
		endDate = ag.EndTime.Format("2006-01-02 15:04:05")
	}

	avgCpmAmount := int64(0)
	avgCpmCurrency := ""
	if meta != nil {
		avgCpmAmount = meta.AvgCpmAmount
		avgCpmCurrency = meta.AvgCpmCurrency
	}

	return &adapter.AdGroup{
		PlatformId:      fmt.Sprintf("%d:%d", ag.CampaignID, ag.ID),
		CampaignId:      fmt.Sprintf("%d", ag.CampaignID),
		Name:            ag.Name,
		Status:          asaAdGroupStatusToAdapter(ag.Status),
		BidAmount:       bidAmount,
		BidType:         bidType,
		AvgCpmAmount:    avgCpmAmount,
		AvgCpmCurrency:  avgCpmCurrency,
		TargetCpaAmount: targetCpaAmount,
		TargetCountry:   targetCountries,
		Network:         network,
		RawData: map[string]any{
			"display_status":            ag.DisplayStatus,
			"serving_status":            ag.ServingStatus,
			"serving_state_reasons":     ag.ServingStateReasons,
			"deleted":                   ag.Deleted,
			"pricing_model":             ag.PricingModel,
			"target_cpa_amount":         targetCpaAmount,
			"automated_keywords_opt_in": ag.AutomatedKeywordsOptIn,
			"targeting_dimensions":      ag.TargetDimensions,
			"device_classes":            asaTargetDimensionStrings(ag.TargetDimensions, "device"),
			"genders":                   asaTargetDimensionStrings(ag.TargetDimensions, "gender"),
			"age_min":                   asaTargetDimensionAge(ag.TargetDimensions, true),
			"age_max":                   asaTargetDimensionAge(ag.TargetDimensions, false),
			"start_time":                ag.StartTime,
			"end_time":                  ag.EndTime,
			"start_date":                startDate,
			"end_date":                  endDate,
		},
	}
}

// parseAdGroupId 解析“广告系列平台ID:广告组平台ID”复合标识。
// 本次调整：统一使用常量维护复合标识分隔符，确保否定关键词落库值与平台请求解析规则一致。

func mapAsaAd(ad asaAdRecord) *adapter.Ad {
	mappedStatus := adapter.StatusPaused
	switch strings.ToUpper(ad.Status) {
	case "ENABLED":
		mappedStatus = adapter.StatusActive
	case "PAUSED":
		mappedStatus = adapter.StatusPaused
	case "DELETED":
		mappedStatus = adapter.StatusDeleted
	}
	if ad.Deleted {
		mappedStatus = adapter.StatusDeleted
	}
	return &adapter.Ad{
		PlatformId:   fmt.Sprintf("%d:%d:%d", ad.CampaignId, ad.AdGroupId, ad.Id),
		AdGroupId:    fmt.Sprintf("%d:%d", ad.CampaignId, ad.AdGroupId),
		Name:         ad.Name,
		Status:       mappedStatus,
		CreativeId:   ad.CreativeId,
		CreativeType: ad.CreativeType,
		Network:      network,
		RawData: map[string]any{
			"campaign_id":           ad.CampaignId,
			"adgroup_id":            ad.AdGroupId,
			"creative_id":           ad.CreativeId,
			"creative_type":         ad.CreativeType,
			"status":                ad.Status,
			"deleted":               ad.Deleted,
			"serving_status":        ad.ServingStatus,
			"serving_state_reasons": ad.ServingStateReasons,
		},
	}
}

func parseAdCompositeId(adId string) (campaignId int64, adGroupId int64, realAdId int64, ok bool) {
	parts := strings.Split(adId, ":")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	cid, err1 := strconv.ParseInt(parts[0], 10, 64)
	agid, err2 := strconv.ParseInt(parts[1], 10, 64)
	aid, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, false
	}
	return cid, agid, aid, true
}

func parseAdGroupId(adGroupId string) (int64, int64, error) {
	parts := strings.SplitN(adGroupId, consts.AppleAdsAdGroupEntityIDSeparator, 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid adGroupId format (expected campaignId:adGroupId): %s", adGroupId)
	}
	cid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid campaignId in adGroupId %q: %w", adGroupId, err)
	}
	agid, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid adGroupId in %q: %w", adGroupId, err)
	}
	return cid, agid, nil
}

// ============================================================
// Campaign CRUD
// ============================================================

// ListCampaigns 使用 Apple Ads campaigns/find 按应用 ID、状态和分页条件查询广告系列，保留出价策略和目标 CPA 原始字段供同步任务更新。

func moneyToCents(m *asasdk.Money) int64 {
	if m == nil {
		return 0
	}
	f, err := strconv.ParseFloat(m.Amount, 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(f * 100))
}

// centsToMoney converts int64 cents to an ASA Money value.

func mapAsaKeyword(k *asasdk.Keyword, campaignID int64) *adapter.Keyword {
	if k == nil {
		return nil
	}
	match := strings.ToUpper(strings.TrimSpace(string(k.MatchType)))
	if strings.Contains(match, "BROAD") {
		match = "BROAD"
	} else if strings.Contains(match, "EXACT") {
		match = "EXACT"
	}
	status := strings.ToUpper(strings.TrimSpace(string(k.Status)))
	// 本次调整：Platform V1 返回 ENABLED，统一转换回适配器使用的 ACTIVE，避免列表和更新后的本地状态不一致。
	if status == consts.AppleAdsStatusEnabled {
		status = adapter.StatusActive
	} else if status == consts.AppleAdsStatusPaused {
		status = adapter.StatusPaused
	}
	return &adapter.Keyword{
		PlatformId: strconv.FormatInt(k.ID, 10),
		CampaignId: strconv.FormatInt(campaignID, 10),
		AdGroupId:  strconv.FormatInt(k.AdGroupID, 10),
		Text:       k.Text,
		MatchType:  match,
		BidAmount:  moneyToCents(&k.BidAmount),
		Status:     status,
		Negative:   false,
		Network:    network,
		RawData: map[string]any{
			"id":          k.ID,
			"ad_group_id": k.AdGroupID,
			"match_type":  string(k.MatchType),
			"deleted":     k.Deleted,
		},
	}
}

func mapAsaNegativeKeyword(k *asasdk.NegativeKeyword, campaignID int64, adGroupID int64) *adapter.Keyword {
	if k == nil {
		return nil
	}
	match := strings.ToUpper(strings.TrimSpace(string(k.MatchType)))
	if strings.Contains(match, "BROAD") {
		match = "BROAD"
	} else if strings.Contains(match, "EXACT") {
		match = "EXACT"
	}
	agid := k.AdGroupID
	if agid <= 0 {
		agid = adGroupID
	}
	status := strings.ToUpper(strings.TrimSpace(string(k.Status)))
	// 本次迁移兼容：Platform V1 返回 ENABLED，统一转换回适配器使用的 ACTIVE，保持本地状态和批量接口兼容。
	if status == consts.AppleAdsStatusEnabled {
		status = adapter.StatusActive
	} else if status == consts.AppleAdsStatusPaused {
		status = adapter.StatusPaused
	}
	return &adapter.Keyword{
		PlatformId: strconv.FormatInt(k.ID, 10),
		CampaignId: strconv.FormatInt(campaignID, 10),
		AdGroupId:  strconv.FormatInt(agid, 10),
		Text:       k.Text,
		MatchType:  match,
		BidAmount:  0,
		Status:     status,
		Negative:   true,
		Network:    network,
		RawData: map[string]any{
			"id":          k.ID,
			"ad_group_id": agid,
			"match_type":  string(k.MatchType),
			"deleted":     k.Deleted,
		},
	}
}

func resolveKeywordCampaignAndAdGroupID(campaignId string, adGroupId string) (int64, int64, error) {
	if strings.Contains(adGroupId, ":") {
		cid, agid, err := parseAdGroupId(adGroupId)
		if err != nil {
			return 0, 0, err
		}
		return cid, agid, nil
	}
	cid, err := strconv.ParseInt(strings.TrimSpace(campaignId), 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid campaignId: %w", err)
	}
	agid, err := strconv.ParseInt(strings.TrimSpace(adGroupId), 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid adGroupId: %w", err)
	}
	return cid, agid, nil
}

// ListKeywords 查询普通关键词和广告组否定关键词；本次调整改用 Platform V1 keywords/query 和 negative-keywords/query，避免旧 SDK GET 链路返回 HTML。

func resolveKeywordCampaignID(campaignID string) (int64, error) {
	cid, err := strconv.ParseInt(strings.TrimSpace(campaignID), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid campaignId: %w", err)
	}
	return cid, nil
}

func asaCampaignIsDeleted(c *asasdk.Campaign) bool {
	if c == nil {
		return false
	}
	if c.Deleted || strings.EqualFold(strings.TrimSpace(string(c.DisplayStatus)), consts.AppleAdsCampaignDisplayStatusDeleted) {
		return true
	}
	for _, reason := range c.ServingStateReasons {
		if strings.EqualFold(strings.TrimSpace(string(reason)), consts.AppleAdsCampaignServingStateReasonDeletedByUser) {
			return true
		}
	}
	return false
}

// asaSupplySourceStrings 将 ASA SDK 的广告位置枚举转换为统一适配器模型，供实体同步直接落库。

func asaSupplySourceStrings(sources []asasdk.CampaignSupplySource) []string {
	result := make([]string, 0, len(sources))
	for _, source := range sources {
		if value := strings.TrimSpace(string(source)); value != "" {
			result = append(result, value)
		}
	}
	return result
}

// mapCampaignFromRaw 从 Apple Platform V1 返回的广告系列原始 JSON 生成统一模型。
// 详情接口（GET campaigns/{id}）与列表接口（POST campaigns/find）返回同一 Campaign 资源，
// 共用此函数可保证状态、RawData 和出价字段在两条链路完全一致，供创建与同步落库复用。

func asaTargetDimensionStrings(td *asasdk.TargetDimensions, kind string) []string {
	if td == nil {
		return []string{}
	}
	if kind == "device" && td.DeviceClass != nil {
		result := make([]string, 0, len(td.DeviceClass.Included))
		for _, value := range td.DeviceClass.Included {
			result = append(result, string(value))
		}
		return result
	}
	if kind == "gender" && td.Gender != nil {
		result := make([]string, 0, len(td.Gender.Included))
		for _, value := range td.Gender.Included {
			result = append(result, string(value))
		}
		return result
	}
	return []string{}
}

func asaTargetDimensionAge(td *asasdk.TargetDimensions, min bool) int {
	if td == nil || td.Age == nil || len(td.Age.Included) == 0 || td.Age.Included[0] == nil {
		return 0
	}
	if min {
		return int(td.Age.Included[0].MinAge)
	}
	return int(td.Age.Included[0].MaxAge)
}

// defaultCurrency fallback when no currency is known.
const defaultCurrency = "RMB"

func asaCampaignListSelector(opts adapter.ListOptions, pageSize int, offset int) *asasdk.Selector {
	selector := &asasdk.Selector{
		OrderBy: []*asasdk.Sorting{{
			Field:     consts.AppleAdsCampaignSelectorFieldID,
			SortOrder: asasdk.SortingOrderAscending,
		}},
		Pagination: &asasdk.Pagination{
			Limit:  uint32(pageSize),
			Offset: uint32(offset),
		},
	}

	if appID := strings.TrimSpace(opts.AppId); appID != "" {
		selector.Conditions = append(selector.Conditions, &asasdk.Condition{
			Field:    consts.AppleAdsCampaignSelectorFieldAdamID,
			Operator: asasdk.ConditionOperatorEquals,
			Values:   []string{appID},
		})
	}

	switch opts.Status {
	case adapter.StatusActive:
		selector.Conditions = append(selector.Conditions, &asasdk.Condition{
			Field:    consts.AppleAdsCampaignSelectorFieldStatus,
			Operator: asasdk.ConditionOperatorEquals,
			Values:   []string{consts.AppleAdsStatusEnabled},
		})
	case adapter.StatusPaused:
		selector.Conditions = append(selector.Conditions, &asasdk.Condition{
			Field:    consts.AppleAdsCampaignSelectorFieldStatus,
			Operator: asasdk.ConditionOperatorEquals,
			Values:   []string{consts.AppleAdsStatusPaused},
		})
	}
	return selector
}

// GetCampaign 通过 Apple Ads Platform V1 查询单个广告系列并转换为统一模型。
