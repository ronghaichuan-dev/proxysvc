package appleclient

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"
	"github.com/gogf/gf/v2/util/gconv"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

// normalizeCurrencyCode 内联自 util.NormalizeCurrencyCode，保持纯包零中心依赖。
// asaCreativeRecord 保存 Apple Ads Creative 接口返回的核心字段。
type asaCreativeRecord struct {
	Id            int64  `json:"id"`
	AdamId        int64  `json:"adamId"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	ProductPageId string `json:"productPageId"`
	State         string `json:"state"`
}

func normalizeCurrencyCode(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "RMB" {
		return "CNY"
	}
	return c
}

func applyASACampaignCreateBiddingFields(accountInfo string, extra map[string]any, rawPayload map[string]any) {
	if rawPayload == nil {
		return
	}
	delete(rawPayload, consts.AppleAdsRawFieldTargetCpa)
	rawPayload[consts.AppleAdsRawFieldBiddingStrategy] = consts.AppleAdsBiddingStrategyManualCPT

	payload := buildCampaignBiddingPayload(accountInfo, extra)
	campaign, ok := payload["campaign"].(map[string]any)
	if !ok {
		return
	}
	if strategy := strings.TrimSpace(gconv.String(campaign[consts.AppleAdsRawFieldBiddingStrategy])); strategy != "" {
		rawPayload[consts.AppleAdsRawFieldBiddingStrategy] = strategy
	}
	if targetCpa, exists := campaign[consts.AppleAdsRawFieldTargetCpa]; exists {
		rawPayload[consts.AppleAdsRawFieldTargetCpa] = targetCpa
	}
}

func applyASACampaignCreateSettlementFields(extra map[string]any, payload map[string]any) {
	settlementType := strings.ToUpper(strings.TrimSpace(gconv.String(extra[consts.AppleAdsExtraKeySettlementType])))
	if settlementType == consts.AppleAdsSettlementTypeBudgetOrder {
		// 防御性清理：避免上游把预算订单自带的发票明细带入创建请求，触发 Apple 互斥校验。
		delete(payload, "invoiceDetail")
		if budgetID := gconvInt64(extra[consts.AppleAdsExtraKeySharedBudgetID]); budgetID > 0 {
			payload["sharedBudgets"] = []map[string]any{{"budgetId": budgetID}}
		}
		return
	}
	if settlementType == consts.AppleAdsSettlementTypeStandardBilling {
		delete(payload, "sharedBudgets")
		if detail := buildASAInvoiceDetail(extra[consts.AppleAdsExtraKeyInvoiceDetail]); len(detail) > 0 {
			payload["invoiceDetail"] = detail
		}
	}
}

// hasASACampaignSettlementExtra 判断编辑请求是否携带结算字段，仅用于记录“未同步 Apple”的告警。

func applyASACampaignUpdateDateFields(campaign map[string]any, extra map[string]any, endDate *string) error {
	if campaign == nil {
		return nil
	}
	if startTime, err := parseExtraDateTime(extra, consts.AppleAdsExtraKeyStartDate); err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	} else if startTime != nil {
		campaign[consts.AppleAdsRawFieldStartTime] = startTime.UTC().Format(consts.AppleAdsCampaignDateTimeLayout)
	}
	if endDate == nil {
		return nil
	}
	rawEndDate := strings.TrimSpace(*endDate)
	if rawEndDate == "" {
		// 结束日期为空表示恢复为不设结束时间，沿 Platform API 的可选字段语义发送 null。
		campaign[consts.AppleAdsRawFieldEndTime] = nil
		return nil
	}
	parsedEndDate, ok := parseCampaignDateTime(rawEndDate)
	if !ok {
		err := fmt.Errorf("invalid datetime %q for key %s", rawEndDate, consts.AppleAdsExtraKeyEndDate)
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	campaign[consts.AppleAdsRawFieldEndTime] = parsedEndDate.UTC().Format(consts.AppleAdsCampaignDateTimeLayout)
	return nil
}

// normalizeAsaSupplySources 按 ASA 广告类型过滤并补齐兼容的广告位置。

func asaKeywordMatchType(v string) asasdk.KeywordMatchType {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "BROAD":
		return asasdk.KeywordMatchType("BROAD")
	default:
		return asasdk.KeywordMatchType("EXACT")
	}
}

func automatedAdGroupStartTime(campaignStart time.Time, now time.Time) time.Time {
	startTime := now.UTC().Add(time.Duration(consts.AppleAdsAutomatedAdGroupStartDelayMinutes) * time.Minute)
	if campaignStart.UTC().After(startTime) {
		startTime = campaignStart.UTC()
	}
	return startTime.Truncate(time.Second)
}

// retryAdGroupStartTime 根据原始请求开始时间生成不早于当前时间缓冲的重试开始时间。

func buildASACampaignUpdatePayload(currency string, req adapter.UpdateCampaignReq) (map[string]any, error) {
	update := &asasdk.CampaignUpdate{}
	if req.Name != nil {
		update.Name = *req.Name
	}

	// ASA 不接受 0 预算；前端未填写时可能回传 0，这里忽略避免 400。
	if req.BudgetAmount != nil || req.BudgetType != nil {
		budgetType := ""
		if req.BudgetType != nil {
			budgetType = *req.BudgetType
		}
		if req.BudgetAmount != nil && *req.BudgetAmount > 0 {
			if budgetType == "DAILY" {
				update.DailyBudgetAmount = centsToMoney(*req.BudgetAmount, currency)
			} else {
				update.BudgetAmount = centsToMoney(*req.BudgetAmount, currency)
			}
		}
	}

	if v, ok := req.Extra["daily_budget_amount"]; ok {
		switch vv := v.(type) {
		case float64:
			if vv > 0 {
				update.DailyBudgetAmount = centsToMoney(int64(vv), currency)
			}
		case int64:
			if vv > 0 {
				update.DailyBudgetAmount = centsToMoney(vv, currency)
			}
		case int:
			if vv > 0 {
				update.DailyBudgetAmount = centsToMoney(int64(vv), currency)
			}
		}
	}
	if countries, ok := req.Extra["countries_or_regions"]; ok {
		switch vv := countries.(type) {
		case []string:
			for _, c := range vv {
				c = strings.TrimSpace(c)
				if c != "" {
					update.CountriesOrRegions = append(update.CountriesOrRegions, c)
				}
			}
		case []any:
			for _, it := range vv {
				if c, ok := it.(string); ok {
					c = strings.TrimSpace(c)
					if c != "" {
						update.CountriesOrRegions = append(update.CountriesOrRegions, c)
					}
				}
			}
		case string:
			for _, c := range strings.Split(vv, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					update.CountriesOrRegions = append(update.CountriesOrRegions, c)
				}
			}
		}
	}

	updateReq := &asasdk.UpdateCampaignRequest{Campaign: update}
	// 清理 SDK 序列化出的空 locInvoiceDetails，避免 Platform V1 拒绝不支持的空对象。
	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(updateReq); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] buildASACampaignUpdatePayload marshal failed err=%v", marshalErr)
		rawPayload = map[string]any{"campaign": map[string]any{}}
	}
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok {
		return rawPayload, nil
	}
	_ = overrideCampaignMoneyCurrency(campaignObj, currency)
	if v, exists := campaignObj["locInvoiceDetails"]; exists {
		if m, ok := v.(map[string]any); ok && len(m) == 0 {
			delete(campaignObj, "locInvoiceDetails")
		}
	}
	// SDK 的 CampaignUpdate 未声明排期字段，手动补充 startTime/endTime。
	if err := applyASACampaignUpdateDateFields(campaignObj, req.Extra, req.EndDate); err != nil {
		return nil, err
	}
	// 显式清理：即使 SDK 或其他兼容层写入了预算订单字段，也不允许随编辑请求提交给 Apple。
	delete(campaignObj, "sharedBudgets")
	delete(campaignObj, "invoiceDetail")
	return rawPayload, nil
}

// mergeASACampaignBiddingIntoUpdatePayload 将出价策略和目标 CPA 合并进同一次广告系列更新请求体。
// Platform V1 的 CampaignUpdate 同时支持基础字段和 bidStrategy，合并后不再为出价字段单独发一次 PUT。
// 金额币种按实际广告系列币种覆盖，避免账号配置币种与平台币种不一致时被 Apple Ads 拒绝。

func buildASAInvoiceDetail(value any) map[string]any {
	raw, ok := value.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	keys := []string{"name", "orderNumber", "clientName", "primaryBuyerName", "primaryBuyerEmail", "billingEmail"}
	detail := make(map[string]any, len(keys))
	for _, key := range keys {
		if text, ok := raw[key].(string); ok {
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				detail[key] = trimmed
			}
		}
	}
	return detail
}

func buildASAKeywordBidUpdatePayload(currentKeywords map[int64]*asasdk.Keyword, updates []adapter.KeywordBidUpdate, adGroupID int64, currency string) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(updates))
	for _, update := range updates {
		keywordID, err := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if err != nil || keywordID <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		keyword := currentKeywords[keywordID]
		if keyword == nil || keyword.Deleted {
			return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network, RawMessage: update.KeywordId}
		}
		if update.BidAmount <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词出价必须大于 0", Platform: network, RawMessage: update.KeywordId}
		}
		payload = append(payload, map[string]any{
			"id":               keywordID,
			"adGroupId":        adGroupID,
			"matchType":        asaKeywordMatchType(string(keyword.MatchType)),
			"modificationTime": keyword.ModificationTime,
			"bidAmount":        centsToMoney(update.BidAmount, currency),
		})
	}
	return payload, nil
}

// setKeywordStatus 通过 Platform API V1 提交单条普通关键词启停状态。

func buildASAKeywordDetailBidPayload(bidAmount int64, currency string) (map[string]any, error) {
	if bidAmount <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 普通关键词出价必须大于0", Platform: network}
	}
	return map[string]any{"bid": centsToMoney(bidAmount, currency)}, nil
}

// UpdateKeyword 更新关键词出价或状态；仅更新状态时返回成功后的状态，避免零出价关键词编辑后本地缓存仍为旧状态。
// 本次调整：Apple Ads 普通关键词不支持修改匹配类型，匹配类型仅使用平台当前值提交。

func buildASAKeywordStatusUpdatePayload(currentKeywords map[int64]*asasdk.Keyword, updates []adapter.KeywordStatusUpdate, adGroupID int64) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(updates))
	for _, update := range updates {
		keywordID, err := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if err != nil || keywordID <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		keyword := currentKeywords[keywordID]
		if keyword == nil || keyword.Deleted {
			return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network, RawMessage: update.KeywordId}
		}
		status := strings.ToUpper(strings.TrimSpace(update.Status))
		if status != adapter.StatusActive && status != adapter.StatusPaused {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词状态仅支持 ACTIVE 或 PAUSED", Platform: network, RawMessage: status}
		}
		payload = append(payload, map[string]any{
			"id":               keywordID,
			"adGroupId":        adGroupID,
			"matchType":        asaKeywordMatchType(string(keyword.MatchType)),
			"modificationTime": keyword.ModificationTime,
			"status":           status,
		})
	}
	return payload, nil
}

// buildASAKeywordBidUpdatePayload 根据最新关键词对象生成 Apple bulk 出价更新请求体。

func buildASANegativeKeywordPayload(reqs []adapter.CreateKeywordReq) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(reqs))
	for _, req := range reqs {
		if !req.Negative {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词批量接口仅支持否定关键词", Platform: network}
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词文本不能为空", Platform: network}
		}
		matchType := normalizeAsaMatchType(req.MatchType)
		status := adapter.StatusActive
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			status = adapter.StatusPaused
		}
		payload = append(payload, map[string]any{
			"text":      text,
			"matchType": matchType,
			"status":    status,
		})
	}
	return payload, nil
}

// buildASATargetingKeywordPayload 校验普通关键词批量创建参数，并生成 Apple Ads bulk 请求体。
// 本次调整：零出价省略 bidAmount，支持 MAX_CONVERSIONS 自动出价及平台默认出价。

func buildASATargetingKeywordPayload(reqs []adapter.CreateKeywordReq, accountInfo string) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(reqs))
	for _, req := range reqs {
		if req.Negative {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "普通关键词批量接口不支持否定关键词", Platform: network}
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词文本不能为空", Platform: network}
		}
		if req.BidAmount < 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 关键词出价不能为负数", Platform: network}
		}
		matchType := normalizeAsaMatchType(req.MatchType)
		status := asasdk.KeywordStatusActive
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			status = asasdk.KeywordStatusPaused
		}
		item := map[string]any{
			"text":      text,
			"matchType": matchType,
			"status":    status,
		}
		if req.BidAmount > 0 {
			item["bidAmount"] = centsToMoney(req.BidAmount, resolveCurrency(accountInfo, req.Extra))
		}
		payload = append(payload, item)
	}
	return payload, nil
}

// CreateKeyword 创建关键词；普通关键词零出价省略平台出价字段，以兼容最大化转化广告系列。

func buildCampaignBiddingPayload(accountInfo string, extra map[string]any) map[string]any {
	strategy := strings.TrimSpace(gconv.String(extra[consts.AppleAdsExtraKeyBiddingStrategy]))
	if strategy == "" {
		return nil
	}
	campaign := map[string]any{
		"biddingStrategy": strategy,
	}
	if strings.EqualFold(strategy, consts.AppleAdsBiddingStrategyMaxConversions) {
		if targetCPA := parseExtraInt64(extra, consts.AppleAdsExtraKeyTargetCpaAmount); targetCPA > 0 {
			campaign[consts.AppleAdsRawFieldTargetCpa] = centsToMoney(targetCPA, resolveCurrency(accountInfo, extra))
		}
	} else if strings.EqualFold(strategy, consts.AppleAdsBiddingStrategyManualCPT) {
		// 本次调整：切换 MAX_CONVERSIONS 到 MANUAL_CPT 时必须显式清空目标 CPA，否则 ASA 会拒绝更新请求。
		campaign[consts.AppleAdsRawFieldTargetCpa] = nil
	}
	return map[string]any{"campaign": campaign}
}

// applyASACampaignCreateBiddingFields 将创建所需的出价策略字段写入旧 SDK 请求体，供 Platform API 迁移层转换。

func buildTargetDimensions(reqTargetCountries []string, extra map[string]any, includeEmptyUpdateDimensions bool) *asasdk.TargetDimensions {
	targetCountries := reqTargetCountries
	if len(targetCountries) == 0 {
		targetCountries = parseExtraStringSlice(extra, "target_country", "countries_or_regions")
	}
	deviceClasses := parseExtraStringSlice(extra, "device_class", "device_classes")
	genders := parseExtraStringSlice(extra, "gender", "genders")
	audienceUserType := strings.ToUpper(strings.TrimSpace(gconv.String(extra[consts.AppleAdsExtraKeyAudienceUserType])))
	audienceAppIDs := parseExtraStringSlice(extra, "audience_app_ids")
	// 本次调整：请求绑定后的年龄值可能为字符串、浮点或 json.Number，统一转换以保证年龄定向写入 Apple 请求。
	ageMin := gconv.Int(extra["age_min"])
	ageMax := gconv.Int(extra["age_max"])

	var td asasdk.TargetDimensions
	hasAny := false
	if len(targetCountries) > 0 {
		td.Country = &asasdk.CountryCriteria{Included: targetCountries}
		hasAny = true
	}
	if len(deviceClasses) > 0 {
		included := make([]asasdk.AdGroupDeviceClass, 0, len(deviceClasses))
		for _, dc := range deviceClasses {
			switch strings.ToUpper(strings.TrimSpace(dc)) {
			case "IPHONE":
				included = append(included, asasdk.AdGroupDeviceClassIphone)
			case "IPAD":
				included = append(included, asasdk.AdGroupDeviceClassIpad)
			}
		}
		if len(included) > 0 {
			td.DeviceClass = &asasdk.DeviceClassCriteria{Included: included}
			hasAny = true
		}
	}
	if len(genders) > 0 {
		included := make([]asasdk.AdGroupGender, 0, len(genders))
		for _, g := range genders {
			switch strings.ToUpper(strings.TrimSpace(g)) {
			case "F", "FEMALE":
				included = append(included, asasdk.AdGroupGenderFemale)
			case "M", "MALE":
				included = append(included, asasdk.AdGroupGenderMale)
			}
		}
		if len(included) > 0 {
			td.Gender = &asasdk.GenderCriteria{Included: included}
			hasAny = true
		}
	}
	if ageMin > 0 || ageMax > 0 {
		td.Age = &asasdk.AgeCriteria{
			Included: []*asasdk.AgeRange{{
				MinAge: int32(ageMin),
				MaxAge: int32(ageMax),
			}},
		}
		hasAny = true
	}
	if audienceUserType != "" && audienceUserType != consts.AppleAdsAudienceUserTypeAll && len(audienceAppIDs) > 0 {
		criteria := &asasdk.AppDownloaderCriteria{}
		switch audienceUserType {
		case consts.AppleAdsAudienceUserTypeNew:
			criteria.Excluded = audienceAppIDs
		case consts.AppleAdsAudienceUserTypeOtherApps, consts.AppleAdsAudienceUserTypeReturning:
			criteria.Included = audienceAppIDs
		}
		if len(criteria.Included) > 0 || len(criteria.Excluded) > 0 {
			td.AppDownloaders = criteria
			hasAny = true
		}
	}
	if !hasAny {
		return nil
	}
	if includeEmptyUpdateDimensions {
		// 本次调整：ASA 更新广告组时，即使未限制年龄、行政区和城市，也要求携带这三个空对象。
		if td.Age == nil {
			td.Age = &asasdk.AgeCriteria{}
		}
		td.AdminArea = &asasdk.AdminAreaCriteria{}
		td.Locality = &asasdk.LocalityCriteria{}
	}
	return &td
}

// resolveASAAdGroupCountryIDs 将前端传入的 ISO 国家码解析为 Platform API V1 广告组定向所需的 Geo country ID。

func campaignCurrency(c *asasdk.Campaign) string {
	if c == nil {
		return ""
	}
	if c.DailyBudgetAmount != nil {
		if cur := strings.ToUpper(strings.TrimSpace(c.DailyBudgetAmount.Currency)); cur != "" {
			return cur
		}
	}
	if c.BudgetAmount != nil {
		if cur := strings.ToUpper(strings.TrimSpace(c.BudgetAmount.Currency)); cur != "" {
			return cur
		}
	}
	return ""
}

// --- Campaign mapping ---

// mapCampaign 将 ASA 广告系列转换为统一适配器模型，并保留广告位置等平台字段供同步落库；
// 本次修复：Apple 可能在 status=PAUSED 时通过 deleted、displayStatus 或 servingStateReasons 标记已移除，统一映射为 DELETED，避免本地继续显示暂停。
// 千展费用不再从 Apple 报表接口获取，列表按花费/展示数现场计算，故此处不再携带 AvgCpm。

func centsToMoney(cents int64, currency string) *asasdk.Money {
	amount := strconv.FormatFloat(float64(cents)/100.0, 'f', 2, 64)
	return &asasdk.Money{Amount: amount, Currency: currency}
}

// buildCampaignBiddingPayload 根据出价策略生成 Apple Ads 广告系列出价请求体；切回手动策略时显式提交 targetCpa:null，满足 ASA 清除目标 CPA 的接口约束。

func configureMaxConversionsAutomatedAdGroupPayload(rawPayload map[string]any, maxConversionsBidding bool, automatedKeywords bool) {
	if !maxConversionsBidding {
		return
	}
	delete(rawPayload, "defaultBidAmount")
	delete(rawPayload, "cpaGoal")
	if automatedKeywords {
		// Apple 官方自动广告组示例要求该字段，且不携带手动开始、结束时间或出价字段。
		rawPayload[consts.AppleAdsRawFieldAutomatedKeywordsRequired] = true
		delete(rawPayload, "startTime")
		delete(rawPayload, "endTime")
	}
}

func containsAsaSupplySource(sources []asasdk.CampaignSupplySource, target string) bool {
	for _, source := range sources {
		if strings.EqualFold(string(source), target) {
			return true
		}
	}
	return false
}

// resolveASACampaignBillingEvent 解析 ASA 创建请求的计费方式：优先使用显式值，否则产品页面浏览按展示计费，其余位置按点击计费。
// Apple Platform API 将 billingEvent 设为创建必填字段，缺失会返回 REQUIRED_VALUE_FIELD，因此必须兜底。

func extractAdGroupIDFromCreateResponse(resp map[string]any) int64 {
	if resp == nil {
		return 0
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if id := gconv.Int64(data["id"]); id > 0 {
			return id
		}
	}
	if adGroup, ok := resp["adGroup"].(map[string]any); ok {
		if id := gconv.Int64(adGroup["id"]); id > 0 {
			return id
		}
	}
	if id := gconv.Int64(resp["id"]); id > 0 {
		return id
	}
	return 0
}

func extractCampaignIDFromCreateResponse(resp map[string]any) int64 {
	if resp == nil {
		return 0
	}
	// Common ASA envelope: {"data": {"id": ...}}
	if data, ok := resp["data"].(map[string]any); ok {
		if id := gconv.Int64(data["id"]); id > 0 {
			return id
		}
	}
	// Fallback if payload shape differs.
	if campaign, ok := resp["campaign"].(map[string]any); ok {
		if id := gconv.Int64(campaign["id"]); id > 0 {
			return id
		}
	}
	return 0
}

func hasASACampaignSettlementExtra(extra map[string]any) bool {
	if extra == nil {
		return false
	}
	for _, key := range []string{consts.AppleAdsExtraKeySettlementType, consts.AppleAdsExtraKeySharedBudgetID, consts.AppleAdsExtraKeyInvoiceDetail} {
		if _, exists := extra[key]; exists {
			return true
		}
	}
	return false
}

// buildASAInvoiceDetail 从预算订单携带的发票明细中筛选出平台创建广告系列支持的字段。

func isMaxConversionsBiddingPayload(payload map[string]any) bool {
	campaign, ok := payload["campaign"].(map[string]any)
	return ok && strings.EqualFold(gconv.String(campaign["biddingStrategy"]), consts.AppleAdsBiddingStrategyMaxConversions)
}

func mapAsaCreative(row asaCreativeRecord, fallbackAdamID int64, fallbackType, fallbackProductPageID string) *adapter.AppleCreative {
	if row.AdamId == 0 {
		row.AdamId = fallbackAdamID
	}
	if row.Type == "" {
		row.Type = fallbackType
	}
	if row.ProductPageId == "" {
		row.ProductPageId = fallbackProductPageID
	}
	return &adapter.AppleCreative{
		CreativeId:    row.Id,
		AdamId:        row.AdamId,
		Name:          row.Name,
		Type:          row.Type,
		ProductPageId: row.ProductPageId,
		State:         row.State,
		RawData: map[string]any{
			"adam_id":         row.AdamId,
			"creative_id":     row.Id,
			"name":            row.Name,
			"type":            row.Type,
			"product_page_id": row.ProductPageId,
			"state":           row.State,
		},
	}
}

// FindAppleCreative 查询当前 Apple Ads 账号中与应用和产品页面匹配的已有 Creative，支持失败重试时复用平台资源。

func mergeASACampaignBiddingIntoUpdatePayload(rawPayload map[string]any, accountInfo string, currency string, extra map[string]any) map[string]any {
	biddingPayload := buildCampaignBiddingPayload(accountInfo, extra)
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok || biddingPayload == nil {
		return biddingPayload
	}
	biddingObj, ok := biddingPayload["campaign"].(map[string]any)
	if !ok {
		return biddingPayload
	}
	// buildCampaignBiddingPayload 生成的目标 CPA 是 SDK Money 指针；先转成普通 map，
	// 才能复用 overrideCampaignMoneyCurrency 按实际广告系列币种覆盖金额。
	normalizedBidding := biddingObj
	if b, marshalErr := json.Marshal(biddingObj); marshalErr == nil {
		converted := map[string]any{}
		if unmarshalErr := json.Unmarshal(b, &converted); unmarshalErr == nil {
			normalizedBidding = converted
		}
	}
	for key, value := range normalizedBidding {
		campaignObj[key] = value
	}
	overrideCampaignMoneyCurrency(campaignObj, currency)
	return biddingPayload
}

// UpdateCampaign 更新广告系列：基础字段与出价策略合并为一次 Platform V1 PUT，
// 所有平台变更后只回读一次详情，保证本地落库数据与 Apple Ads 后台一致。

func normalizeASAPlatformAdStatus(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case adapter.StatusActive, consts.AppleAdsStatusEnabled:
		return consts.AppleAdsStatusEnabled
	case adapter.StatusPaused:
		return consts.AppleAdsStatusPaused
	default:
		return strings.TrimSpace(status)
	}
}

// mapAsaCreative 将 ASA Creative 原始记录转换为统一的 Creative 结构，并补齐创建接口可能缺失的字段。

func normalizeAsaCurrencyCode(currency string) string {
	code := strings.ToUpper(strings.TrimSpace(currency))
	switch code {
	case "", "RMB":
		return "RMB"
	case "CNY":
		// ASA org currency code for Chinese Yuan is RMB.
		return "RMB"
	default:
		return normalizeCurrencyCode(code)
	}
}

func normalizeAsaMatchType(matchType string) string {
	match := strings.ToUpper(strings.TrimSpace(matchType))
	if strings.Contains(match, "BROAD") {
		return "BROAD"
	}
	return "EXACT"
}

// listASATargetingKeywords 通过 Platform API V1 查询广告组普通关键词，供 bulk 创建响应缺少实体字段时回查使用。

func normalizeAsaSupplySources(adChannelType string, sources []asasdk.CampaignSupplySource) []asasdk.CampaignSupplySource {
	const (
		supplyProductPagesBrowse = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceProductPagesBrowse)
		supplySearchResults      = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchResults)
		supplySearchTab          = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchTab)
		supplyTodayTab           = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceTodayTab)
	)
	channel := strings.ToUpper(strings.TrimSpace(adChannelType))
	if len(sources) == 0 {
		if channel == "DISPLAY" {
			return []asasdk.CampaignSupplySource{
				supplyTodayTab,
			}
		}
		return []asasdk.CampaignSupplySource{
			asasdk.CampaignSupplySourceAppstoreSearchResults,
		}
	}

	allowedByChannel := map[string]map[asasdk.CampaignSupplySource]bool{
		"SEARCH": {
			asasdk.CampaignSupplySourceAppstoreSearchResults: true,
		},
		"DISPLAY": {
			supplyProductPagesBrowse: true,
			// 本次调整：Search Tab 属于 DISPLAY，防止向 Apple 提交不兼容的 SEARCH 组合。
			supplySearchTab: true,
			supplyTodayTab:  true,
		},
	}

	allowed, ok := allowedByChannel[channel]
	if !ok {
		return sources
	}

	filtered := make([]asasdk.CampaignSupplySource, 0, len(sources))
	seen := make(map[asasdk.CampaignSupplySource]bool, len(sources))
	for _, s := range sources {
		if !allowed[s] || seen[s] {
			continue
		}
		seen[s] = true
		filtered = append(filtered, s)
	}
	if len(filtered) > 0 {
		return filtered
	}
	// fallback by channel when all requested sources are incompatible
	if channel == "DISPLAY" {
		return []asasdk.CampaignSupplySource{
			supplyTodayTab,
		}
	}
	return []asasdk.CampaignSupplySource{
		supplySearchResults,
	}
}

// validateAsaSupplySources 校验 ASA 广告类型和广告位置组合，避免向平台发送无效请求。

func normalizeKeywordText(text string) string {
	parts := strings.Fields(strings.ToLower(strings.TrimSpace(text)))
	return strings.Join(parts, " ")
}

func overrideCampaignMoneyCurrency(payload map[string]any, currency string) bool {
	if payload == nil || currency == "" {
		return false
	}
	changed := false
	if v, ok := payload["dailyBudgetAmount"].(map[string]any); ok {
		if cur, exists := v["currency"]; !exists || strings.ToUpper(strings.TrimSpace(gconv.String(cur))) != currency {
			v["currency"] = currency
			changed = true
		}
	}
	if v, ok := payload["budgetAmount"].(map[string]any); ok {
		if cur, exists := v["currency"]; !exists || strings.ToUpper(strings.TrimSpace(gconv.String(cur))) != currency {
			v["currency"] = currency
			changed = true
		}
	}
	if v, ok := payload[consts.AppleAdsRawFieldTargetCpa].(map[string]any); ok {
		if cur, exists := v["currency"]; !exists || strings.ToUpper(strings.TrimSpace(gconv.String(cur))) != currency {
			v["currency"] = currency
			changed = true
		}
	}
	return changed
}

// --- Status helpers ---

func parseCampaignDateTime(value string) (time.Time, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t, true
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// applyASACampaignUpdateDateFields 将广告系列排期转换为 Apple Ads 要求的 UTC 字段并写入更新请求。

func parseExtraBool(extra map[string]any, key string) (bool, bool) {
	if extra == nil {
		return false, false
	}
	v, ok := extra[key]
	if !ok || v == nil {
		return false, false
	}
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		s := strings.TrimSpace(strings.ToLower(t))
		if s == "true" || s == "1" {
			return true, true
		}
		if s == "false" || s == "0" {
			return false, true
		}
	}
	return false, false
}

func parseExtraDateTime(extra map[string]any, keys ...string) (*asasdk.DateTime, error) {
	if extra == nil {
		return nil, nil
	}
	for _, key := range keys {
		raw, ok := extra[key]
		if !ok || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		if t, ok := parseCampaignDateTime(s); ok {
			return &asasdk.DateTime{Time: t.UTC()}, nil
		}
		return nil, fmt.Errorf("invalid datetime %q for key %s", s, key)
	}
	return nil, nil
}

// buildTargetDimensions 组装 Apple Ads 定向对象；更新时保留空维度兼容，创建时仅提交实际选择的字段。

func parseExtraInt64(extra map[string]any, key string) int64 {
	if extra == nil {
		return 0
	}
	v, ok := extra[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case int:
		return int64(t)
	case int64:
		return t
	case float64:
		return int64(t)
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return i
	}
	return 0
}

func parseExtraStringSlice(extra map[string]any, keys ...string) []string {
	if extra == nil {
		return nil
	}
	for _, key := range keys {
		v, ok := extra[key]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			parts := strings.Split(t, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				s := strings.TrimSpace(p)
				if s != "" {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				return out
			}
		case []string:
			out := make([]string, 0, len(t))
			for _, p := range t {
				s := strings.TrimSpace(p)
				if s != "" {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				return out
			}
		case []any:
			out := make([]string, 0, len(t))
			for _, item := range t {
				if s, ok := item.(string); ok {
					s = strings.TrimSpace(s)
					if s != "" {
						out = append(out, s)
					}
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return nil
}

func resolveASACampaignBillingEvent(extra map[string]any, supplySources []asasdk.CampaignSupplySource) string {
	if billingEvent := strings.ToUpper(strings.TrimSpace(gconv.String(extra["billing_event"]))); billingEvent != "" {
		return billingEvent
	}
	if containsAsaSupplySource(supplySources, consts.AppleAdsSupplySourceProductPagesBrowse) {
		return consts.AppleAdsBillingEventImpressions
	}
	return consts.AppleAdsBillingEventTaps
}

func resolveCampaignUpdateCurrency(accountInfo, entityCurrency string, extra map[string]any) string {
	if currency := strings.TrimSpace(entityCurrency); currency != "" {
		return normalizeAsaCurrencyCode(currency)
	}
	return resolveCurrency(accountInfo, extra)
}

func resolveCurrency(accountInfo string, extra map[string]any) string {
	// For ASA, organization currency must match exactly in payload.
	// Always prefer configured org currency from account credentials.
	if creds, err := ParseCredentials(accountInfo); err == nil {
		if c := strings.ToUpper(strings.TrimSpace(creds.Currency)); c != "" {
			return normalizeAsaCurrencyCode(c)
		}
	}

	// Fallback to request currency if credentials are missing.
	if v, ok := extra["currency"].(string); ok {
		if c := strings.ToUpper(strings.TrimSpace(v)); c != "" {
			return normalizeAsaCurrencyCode(c)
		}
	}
	return normalizeAsaCurrencyCode(defaultCurrency)
}

// resolveCampaignUpdateCurrency 优先使用本地广告系列原始数据中的实际币种，缺失时回退广告账号配置。

func retryAdGroupStartTime(rawStartTime any, now time.Time) string {
	campaignStart := time.Time{}
	if value, ok := rawStartTime.(string); ok {
		if parsed, valid := parseCampaignDateTime(value); valid {
			campaignStart = parsed
		}
	}
	return automatedAdGroupStartTime(campaignStart, now).Format("2006-01-02T15:04:05.000")
}

// configureMaxConversionsAutomatedAdGroupPayload 按 Apple Ads 自动广告组规范补齐必填标记并移除手动出价字段。

func sanitizeASACampaignCreatePayload(rawPayload map[string]any) {
	// 本次修复：adChannelType 仅用于响应和本地广告位置校验，Apple Ads 创建接口不接受该字段。
	delete(rawPayload, consts.AppleAdsRawFieldAdChannelType)
	delete(rawPayload, consts.AppleAdsRawFieldModificationTime)
}

// applyASACampaignCreateSettlementFields 在创建广告系列时把预算订单分配或标准账单发票明细写入 Platform V1 请求体。
// Apple 将 campaign 级 invoiceDetail 视为标准账单，与预算订单（sharedBudgets，错误详情中记为 budgets[0]）互斥：
// 选择预算订单时只提交 sharedBudgets，不能携带预算订单自带的 invoiceDetail，否则创建会返回
// VALIDATION_ERROR: INVOICE_DETAILS_AND_BUDGET_ORDER_CANNOT_BE_SET。发票明细仍在本地扩展字段保留供回显。
// 编辑请求不调用此函数：预算订单属于 Apple Ads 组织级资源，PUT /v1/campaigns/{id} 携带
// sharedBudgets/invoiceDetail 时会返回 403 FORBIDDEN “User does not have required permissions”，
// 因此编辑时只同步其他广告系列字段，结算信息仅保留在本地扩展字段。

func shouldRetryCreateAdGroupWithFutureStartTime(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToUpper(err.Error())
	return strings.Contains(message, "TIME_IN_PAST") || strings.Contains(message, "START_TIME_IS_REQUIRED")
}

// automatedAdGroupStartTime 计算自动搜索匹配广告组的有效开始时间，不能早于广告系列开始时间或当前时间缓冲。

func shouldRetryCreateCampaignWithoutStartTime(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	// 本次调整：广告系列开始时间过期时仍保留原有的移除字段重试兼容逻辑。
	return strings.Contains(msg, "INVALID_FORMAT") || strings.Contains(msg, "TIME_IN_PAST")
}

// shouldRetryCreateAdGroupWithFutureStartTime 判断广告组是否因开始时间缺失或过期而需要使用未来时间重试。

func shouldRetryUpdateAdGroupWithoutStartTime(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	return strings.Contains(msg, "START_TIME_CANNOT_BE_MODIFIED") ||
		(strings.Contains(msg, "CANNOT CHANGE") && strings.Contains(msg, "START TIME"))
}

func validateAsaSupplySources(adChannelType string, sources []asasdk.CampaignSupplySource) error {
	channel := strings.ToUpper(strings.TrimSpace(adChannelType))
	if channel != "SEARCH" && channel != "DISPLAY" {
		return nil
	}
	allowed := map[string]map[asasdk.CampaignSupplySource]bool{
		"SEARCH": {
			asasdk.CampaignSupplySourceAppstoreSearchResults: true,
		},
		"DISPLAY": {
			asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceProductPagesBrowse): true,
			// 本次调整：Search Tab 仅允许在 DISPLAY 广告类型下使用。
			asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchTab): true,
			asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceTodayTab):  true,
		},
	}
	for _, source := range sources {
		if !allowed[channel][source] {
			return fmt.Errorf("ASA %s 广告渠道不支持广告位置 %s", channel, source)
		}
	}
	return nil
}

// containsAsaSupplySource 判断 ASA 广告位置列表是否包含指定位置。
