package appleclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"
	"github.com/gogf/gf/v2/util/gconv"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/util/logger"
)

func (c *Client) CreateAd(ctx context.Context, accountInfo string, adGroupId string, req adapter.CreateAdReq) (*adapter.Ad, error) {
	if req.CreativeId <= 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "INVALID_PARAM",
			Message:  "creative_id is required for ASA adcreate",
			Platform: network,
		}
	}
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	status := normalizeASAPlatformAdStatus(req.Status)
	if status == "" {
		status = consts.AppleAdsStatusEnabled
	}
	if status == consts.AppleAdsStatusEnabled {
		if err := c.ensureAdSlotAvailable(ctx, accountInfo, cid, agid, 0); err != nil {
			return nil, err
		}
	}
	payload := map[string]any{
		"creativeId": req.CreativeId,
		"name":       req.Name,
		"status":     status,
	}
	var parsed struct {
		Data         asaAdRecord `json:"data"`
		Id           int64       `json:"id"`
		CampaignId   int64       `json:"campaignId"`
		AdGroupId    int64       `json:"adGroupId"`
		CreativeId   int64       `json:"creativeId"`
		Name         string      `json:"name"`
		CreativeType string      `json:"creativeType"`
		Status       string      `json:"status"`
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads", cid, agid)
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, path, payload, &parsed); err != nil {
		return nil, err
	}
	row := parsed.Data
	if row.Id == 0 {
		row = asaAdRecord{
			Id:           parsed.Id,
			CampaignId:   parsed.CampaignId,
			AdGroupId:    parsed.AdGroupId,
			CreativeId:   parsed.CreativeId,
			Name:         parsed.Name,
			CreativeType: parsed.CreativeType,
			Status:       parsed.Status,
		}
	}
	if row.CampaignId == 0 {
		row.CampaignId = cid
	}
	if row.AdGroupId == 0 {
		row.AdGroupId = agid
	}
	return mapAsaAd(row), nil
}

// normalizeASAPlatformAdStatus 将适配器内部 ACTIVE/PAUSED 状态转换为 Platform API V1 的 ENABLED/PAUSED。

func (c *Client) CreateAdGroup(ctx context.Context, accountInfo string, campaignId string, req adapter.CreateAdGroupReq) (*adapter.AdGroup, error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	currency := resolveCurrency(accountInfo, req.Extra)
	automatedKeywords, _ := parseExtraBool(req.Extra, "automated_keywords_opt_in")
	maxConversionsBidding, _ := parseExtraBool(req.Extra, consts.AppleAdsExtraKeyMaxConversionsBidding)
	if !maxConversionsBidding && !automatedKeywords && req.BidAmount <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 手动广告组出价必须大于0", Platform: network}
	}

	pricingModel := asasdk.AdGroupPricingModelCPC
	if !maxConversionsBidding {
		switch req.BidType {
		case "", consts.AppleAdsPricingModelCPC:
		case consts.AppleAdsPricingModelCPM:
			pricingModel = asasdk.AdGroupPricingModelCPM
		default:
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 广告组出价类型只支持 CPC 或 CPM", Platform: network}
		}
	}

	adGroup := &asasdk.AdGroup{
		Name:         req.Name,
		CampaignID:   cid,
		PricingModel: pricingModel,
		Status:       asasdk.AdGroupStatusEnabled,
	}
	if !maxConversionsBidding {
		adGroup.DefaultBidAmount = centsToMoney(req.BidAmount, currency)
	}
	adGroup.AutomatedKeywordsOptIn = automatedKeywords
	if startTime, err := parseExtraDateTime(req.Extra, "start_time", "start_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if startTime != nil {
		adGroup.StartTime = *startTime
	}
	if endTime, err := parseExtraDateTime(req.Extra, "end_time", "end_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if endTime != nil {
		adGroup.EndTime = *endTime
	}
	if td := buildTargetDimensions(req.TargetCountry, req.Extra, false); td != nil {
		if td.Country != nil && len(td.Country.Included) > 0 {
			countryIDs, resolveErr := c.resolveASAAdGroupCountryIDs(ctx, accountInfo, td.Country.Included)
			if resolveErr != nil {
				return nil, resolveErr
			}
			td.Country.Included = countryIDs
		}
		adGroup.TargetDimensions = td
	}

	if req.TargetCpaAmount > 0 {
		adGroup.CpaGoal = centsToMoney(req.TargetCpaAmount, currency)
	}

	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(adGroup); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] CreateAdGroup request payload marshal failed campaignId=%d err=%v", cid, marshalErr)
	}
	// Normalize datetime text format to what ASA examples accept.
	if v, ok := rawPayload["startTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			rawPayload["startTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(rawPayload, "startTime")
		}
	}
	if v, ok := rawPayload["endTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			rawPayload["endTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(rawPayload, "endTime")
		}
	}
	// Endpoint already conveys campaign id in path; sending campaignID in body causes UNRECOGNIZED_PROPERTY.
	delete(rawPayload, "campaignID")
	delete(rawPayload, "id")
	delete(rawPayload, "orgId")
	// Remove readonly or SDK-default fields that are invalid/noisy for create requests.
	delete(rawPayload, "deleted")
	delete(rawPayload, "displayStatus")
	delete(rawPayload, "servingStatus")
	// 本次调整：最大化转化自动广告组使用 Apple 官方 automatedKeywordsRequired 请求字段。
	configureMaxConversionsAutomatedAdGroupPayload(rawPayload, maxConversionsBidding, automatedKeywords)
	// v5 endpoint uses targetingDimensions in payload.
	if td, ok := rawPayload["targetDimensions"]; ok {
		rawPayload["targetingDimensions"] = td
		delete(rawPayload, "targetDimensions")
	}
	if v, ok := rawPayload["modificationTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "modificationTime")
	}
	if v, ok := rawPayload["endTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "endTime")
	}
	if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
		logger.Infof("[ASA] CreateAdGroup request payload campaignId=%d body=%s", cid, string(b))
	}

	var createResp map[string]any
	lastErr := error(nil)
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups", cid), rawPayload, &createResp); err != nil {
		lastErr = err
		if shouldRetryCreateAdGroupWithFutureStartTime(err) {
			retryPayload := cloneMap(rawPayload)
			retryPayload["startTime"] = retryAdGroupStartTime(rawPayload["startTime"], time.Now())
			if b, marshalErr := json.Marshal(retryPayload); marshalErr == nil {
				logger.Warnf("[ASA] CreateAdGroup retry with future startTime campaignId=%d payload=%s", cid, string(b))
			}
			createResp = map[string]any{}
			if retryErr := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups", cid), retryPayload, &createResp); retryErr == nil {
				goto created
			} else {
				lastErr = retryErr
				logger.Warnf("[ASA] CreateAdGroup retry with future startTime failed campaignId=%d err=%v", cid, retryErr)
			}
		}
		if shouldRetryCreateCampaignWithoutStartTime(lastErr) {
			retryPayloads := make([]struct {
				label   string
				payload map[string]any
			}, 0, 3)
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				retryPayload := cloneMap(rawPayload)
				delete(retryPayload, "startTime")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without startTime", payload: retryPayload})
			}
			if _, hasStatus := rawPayload["status"]; hasStatus {
				retryPayload := cloneMap(rawPayload)
				delete(retryPayload, "status")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without status", payload: retryPayload})
			}
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				if _, hasStatus := rawPayload["status"]; hasStatus {
					retryPayload := cloneMap(rawPayload)
					delete(retryPayload, "startTime")
					delete(retryPayload, "status")
					retryPayloads = append(retryPayloads, struct {
						label   string
						payload map[string]any
					}{label: "without startTime and status", payload: retryPayload})
				}
			}
			for _, retry := range retryPayloads {
				if b, marshalErr := json.Marshal(retry.payload); marshalErr == nil {
					logger.Warnf("[ASA] CreateAdGroup retry %s due to INVALID_FORMAT campaignId=%d payload=%s", retry.label, cid, string(b))
				}
				createResp = map[string]any{}
				if retryErr := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups", cid), retry.payload, &createResp); retryErr == nil {
					goto created
				} else {
					lastErr = retryErr
					logger.Warnf("[ASA] CreateAdGroup retry %s failed campaignId=%d err=%v", retry.label, cid, retryErr)
				}
			}
		}
		if lastErr == nil {
			lastErr = err
		}
		return nil, wrapErr("CreateAdGroup failed", lastErr)
	}
created:
	adGroupID := extractAdGroupIDFromCreateResponse(createResp)
	if adGroupID <= 0 {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "CreateAdGroup response missing adgroup id",
			Platform:   network,
			RawMessage: gconv.String(createResp),
		}
	}

	return c.GetAdGroup(ctx, accountInfo, fmt.Sprintf("%d:%d", cid, adGroupID))
}

// ensureAutomatedAdGroup 为最大化转化广告系列按 Apple 官方自动广告组请求补齐 Search Match 广告组。

func (c *Client) CreateAppleCreative(ctx context.Context, accountInfo string, adamId string, name string, creativeType string, productPageId string) (*adapter.AppleCreative, error) {
	adamID, err := strconv.ParseInt(strings.TrimSpace(adamId), 10, 64)
	if err != nil || adamID <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 应用ID无效", Platform: network}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 创意名称不能为空", Platform: network}
	}

	creativeType = strings.ToUpper(strings.TrimSpace(creativeType))
	if creativeType != consts.AppleAdsCreativeTypeDefaultProductPage && creativeType != consts.AppleAdsCreativeTypeCustomProductPage {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 创意类型无效", Platform: network}
	}
	productPageId = strings.TrimSpace(productPageId)
	if creativeType == consts.AppleAdsCreativeTypeCustomProductPage && productPageId == "" {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 自定产品页面ID不能为空", Platform: network}
	}

	payload := map[string]any{
		"adamId": adamID,
		"name":   name,
		"type":   creativeType,
	}
	if creativeType == consts.AppleAdsCreativeTypeCustomProductPage {
		payload["productPageId"] = productPageId
	}
	var parsed struct {
		Data          asaCreativeRecord `json:"data"`
		Id            int64             `json:"id"`
		AdamId        int64             `json:"adamId"`
		Name          string            `json:"name"`
		Type          string            `json:"type"`
		ProductPageId string            `json:"productPageId"`
		State         string            `json:"state"`
	}
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, "creatives", payload, &parsed); err != nil {
		return nil, err
	}
	row := parsed.Data
	if row.Id == 0 {
		row = asaCreativeRecord{
			Id:            parsed.Id,
			AdamId:        parsed.AdamId,
			Name:          parsed.Name,
			Type:          parsed.Type,
			ProductPageId: parsed.ProductPageId,
			State:         parsed.State,
		}
	}
	if row.Id <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_RESPONSE", Message: "Apple Ads 创建 Creative 未返回创意ID", Platform: network}
	}
	if row.AdamId == 0 {
		row.AdamId = adamID
	}
	if row.Type == "" {
		row.Type = creativeType
	}
	if row.ProductPageId == "" {
		row.ProductPageId = productPageId
	}
	if row.Name == "" {
		row.Name = name
	}
	return mapAsaCreative(row, adamID, creativeType, productPageId), nil
}

func (c *Client) CreateCampaign(ctx context.Context, accountInfo string, req adapter.CreateCampaignReq) (*adapter.Campaign, error) {
	currency := resolveCurrency(accountInfo, req.Extra)
	campaign := &asasdk.Campaign{
		Name: req.Name,
	}

	// 处理预算类型
	switch req.BudgetType {
	case "DAILY":
		// 日预算优先使用 DailyBudgetAmount,如果为0则使用 BudgetAmount
		if req.Extra != nil {
			if dailyAmt := parseExtraInt64(req.Extra, "daily_budget_amount"); dailyAmt > 0 {
				campaign.DailyBudgetAmount = centsToMoney(dailyAmt, currency)
			} else if req.BudgetAmount > 0 {
				campaign.DailyBudgetAmount = centsToMoney(req.BudgetAmount, currency)
			}
		} else if req.BudgetAmount > 0 {
			campaign.DailyBudgetAmount = centsToMoney(req.BudgetAmount, currency)
		}
	default:
		// 总预算
		if req.BudgetAmount > 0 {
			campaign.BudgetAmount = centsToMoney(req.BudgetAmount, currency)
		}
	}

	if t, ok := parseCampaignDateTime(req.StartDate); ok {
		campaign.StartTime = asasdk.DateTime{Time: t}
	}
	if t, ok := parseCampaignDateTime(req.EndDate); ok {
		campaign.EndTime = &asasdk.DateTime{Time: t}
	}

	// Supply sources from extra
	if ss, ok := req.Extra["supply_sources"]; ok {
		switch vv := ss.(type) {
		case []string:
			for _, s := range vv {
				s = strings.TrimSpace(s)
				if s != "" {
					campaign.SupplySources = append(campaign.SupplySources, asasdk.CampaignSupplySource(s))
				}
			}
		case []any:
			for _, it := range vv {
				if s, ok := it.(string); ok {
					s = strings.TrimSpace(s)
					if s != "" {
						campaign.SupplySources = append(campaign.SupplySources, asasdk.CampaignSupplySource(s))
					}
				}
			}
		case string:
			for _, s := range strings.Split(vv, ",") {
				s = strings.TrimSpace(s)
				if s != "" {
					campaign.SupplySources = append(campaign.SupplySources, asasdk.CampaignSupplySource(s))
				}
			}
		}
	}
	if len(campaign.SupplySources) == 0 {
		campaign.SupplySources = []asasdk.CampaignSupplySource{asasdk.CampaignSupplySourceAppstoreSearchResults}
	}

	// adamId from req.app_id (preferred), fallback to extra.adam_id
	if req.AppId != "" {
		if adamId, err := strconv.ParseInt(req.AppId, 10, 64); err == nil {
			campaign.AdamID = adamId
		}
	} else if v, ok := req.Extra["adam_id"]; ok {
		switch adamId := v.(type) {
		case float64:
			campaign.AdamID = int64(adamId)
		case int64:
			campaign.AdamID = adamId
		case string:
			if parsed, err := strconv.ParseInt(adamId, 10, 64); err == nil {
				campaign.AdamID = parsed
			}
		}
	}

	// Countries or regions
	if countries, ok := req.Extra["countries_or_regions"]; ok {
		switch vv := countries.(type) {
		case []string:
			for _, c := range vv {
				c = strings.TrimSpace(c)
				if c != "" {
					campaign.CountriesOrRegions = append(campaign.CountriesOrRegions, c)
				}
			}
		case []any:
			for _, it := range vv {
				if c, ok := it.(string); ok {
					c = strings.TrimSpace(c)
					if c != "" {
						campaign.CountriesOrRegions = append(campaign.CountriesOrRegions, c)
					}
				}
			}
		case string:
			for _, c := range strings.Split(vv, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					campaign.CountriesOrRegions = append(campaign.CountriesOrRegions, c)
				}
			}
		}
	}

	// ad channel type
	if adChannelType, ok := req.Extra["ad_channel_type"].(string); ok && adChannelType != "" {
		campaign.AdChannelType = asasdk.CampaignAdChannelType(adChannelType)
	}
	if err := validateAsaSupplySources(string(campaign.AdChannelType), campaign.SupplySources); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network}
	}
	campaign.SupplySources = normalizeAsaSupplySources(string(campaign.AdChannelType), campaign.SupplySources)

	// billing event：Platform API 要求必填，缺省时按广告位置兜底，避免创建请求缺少 billingEvent。
	campaign.BillingEvent = resolveASACampaignBillingEvent(req.Extra, campaign.SupplySources)
	if status := normalizeASAPlatformAdStatus(gconv.String(req.Extra[consts.AppleAdsExtraKeyStatus])); status != "" {
		campaign.Status = asasdk.CampaignStatus(status)
	}
	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(campaign); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] CreateCampaign request payload marshal failed err=%v", marshalErr)
	}
	// 清理 SDK 生成的创建接口不支持字段，避免读取模型字段被原样提交到 ASA。
	sanitizeASACampaignCreatePayload(rawPayload)
	// 本次修复：Platform API 创建广告系列要求首个请求携带出价策略，缺省时按原有行为使用 MANUAL_CPT。
	applyASACampaignCreateBiddingFields(accountInfo, req.Extra, rawPayload)
	// LOC 账号选择预算订单结算时只附加 sharedBudgets（发票明细与预算订单互斥）；日预算仍为平台必填项，继续保留。
	applyASACampaignCreateSettlementFields(req.Extra, rawPayload)
	if v, ok := rawPayload["budgetAmount"]; ok && v == nil {
		delete(rawPayload, "budgetAmount")
	}
	if v, ok := rawPayload["dailyBudgetAmount"]; ok && v == nil {
		delete(rawPayload, "dailyBudgetAmount")
	}
	if v, ok := rawPayload["startTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "startTime")
	}
	if v, ok := rawPayload["endTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "endTime")
	}
	// Use ASA-friendly datetime layout with millisecond precision.
	if t, ok := parseCampaignDateTime(req.StartDate); !ok {
		delete(rawPayload, "startTime")
	} else {
		rawPayload["startTime"] = t.Format("2006-01-02T15:04:05.000")
	}
	if t, ok := parseCampaignDateTime(req.EndDate); !ok {
		delete(rawPayload, "endTime")
	} else {
		rawPayload["endTime"] = t.Format("2006-01-02T15:04:05.000")
	}
	if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
		logger.Infof("[ASA] CreateCampaign request payload body=%s", string(b))
	} else {
		logger.Warnf("[ASA] CreateCampaign request payload marshal failed err=%v", marshalErr)
	}

	var createResp map[string]any
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, "campaigns", rawPayload, &createResp); err != nil {
		if shouldRetryCreateCampaignWithoutStartTime(err) {
			retryPayloads := make([]struct {
				label   string
				payload map[string]any
			}, 0, 3)
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				noStartTime := cloneMap(rawPayload)
				delete(noStartTime, "startTime")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without startTime", payload: noStartTime})
			}
			if _, hasSupplySources := rawPayload["supplySources"]; hasSupplySources {
				noSupplySources := cloneMap(rawPayload)
				delete(noSupplySources, "supplySources")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without supplySources", payload: noSupplySources})
			}
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				if _, hasSupplySources := rawPayload["supplySources"]; hasSupplySources {
					lightPayload := cloneMap(rawPayload)
					delete(lightPayload, "startTime")
					delete(lightPayload, "supplySources")
					retryPayloads = append(retryPayloads, struct {
						label   string
						payload map[string]any
					}{label: "without startTime and supplySources", payload: lightPayload})
				}
			}
			for _, retry := range retryPayloads {
				if b, marshalErr := json.Marshal(retry.payload); marshalErr == nil {
					logger.Warnf("[ASA] CreateCampaign retry %s due to INVALID_FORMAT payload=%s", retry.label, string(b))
				}
				createResp = map[string]any{}
				if retryErr := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, "campaigns", retry.payload, &createResp); retryErr == nil {
					goto created
				}
			}
		}
		return nil, wrapErr("CreateCampaign failed", err)
	}
created:
	campaignID := extractCampaignIDFromCreateResponse(createResp)
	if campaignID <= 0 {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "CreateCampaign response missing campaign id",
			Platform:   network,
			RawMessage: gconv.String(createResp),
		}
	}
	// 本次修复：创建成功后的详情回读统一复用 Platform API V1 链路，避免旧 SDK 解析非 JSON 响应失败。
	// 与列表同步共用原始 JSON 映射逻辑，确保创建后落库的状态和 raw_data 与后续同步一致。
	rawResp, err := c.getASACampaignRaw(ctx, accountInfo, campaignID)
	if err != nil {
		return nil, wrapErr("GetCampaign after CreateCampaign failed", err)
	}
	if len(rawResp) == 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "PLATFORM_ERROR",
			Message:  "GetCampaign after CreateCampaign returned nil campaign",
			Platform: network,
		}
	}
	var resp asasdk.Campaign
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		return nil, wrapErr("GetCampaign after CreateCampaign failed", err)
	}

	// bidding strategy: MANUAL_CPT (default) / MAX_CONVERSIONS
	if payload := buildCampaignBiddingPayload(accountInfo, req.Extra); payload != nil {
		biddingCurrency := currency
		if currentCurrency := campaignCurrency(&resp); currentCurrency != "" {
			biddingCurrency = currentCurrency
		}
		// 本次调整：目标 CPA 必须使用当前广告系列实际币种，避免账号配置币种已变更时被 Apple Ads 以组织币种不一致拒绝。
		if campaignObj, ok := payload["campaign"].(map[string]any); ok {
			_ = overrideCampaignMoneyCurrency(campaignObj, biddingCurrency)
		}
		if b, marshalErr := json.Marshal(payload); marshalErr == nil {
			logger.Infof("[ASA] CreateCampaign biddingStrategy payload campaignId=%d body=%s", resp.ID, string(b))
		}
		if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf("campaigns/%d", resp.ID), payload, nil); err != nil {
			return nil, wrapErr("UpdateCampaign bidding strategy failed", err)
		}
		if isMaxConversionsBiddingPayload(payload) {
			if err := c.ensureAutomatedAdGroup(ctx, accountInfo, resp.ID); err != nil {
				return nil, wrapErr("Create MAX_CONVERSIONS automated ad group failed", err)
			}
		}
	}
	createdCampaign, err := mapCampaignFromRaw(rawResp)
	if err != nil {
		return nil, wrapErr("MapCampaign after CreateCampaign failed", err)
	}
	return createdCampaign, nil
}

// buildASACampaignUpdatePayload 组装 Platform V1 更新广告系列的请求体。
// 编辑请求不附带 sharedBudgets/invoiceDetail：预算订单属于 Apple Ads 组织级资源，
// PUT /v1/campaigns/{id} 携带这些字段时会返回 403 FORBIDDEN
// "User does not have required permissions"，导致名称、预算、排期等普通更新一并失败。

func (c *Client) CreateKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, req adapter.CreateKeywordReq) (*adapter.Keyword, error) {
	// 本次调整：广告系列级否定关键词不携带 adGroupId，需调用 ASA 广告系列级资源端点。
	if req.Negative && strings.TrimSpace(adGroupId) == "" {
		cid, err := resolveKeywordCampaignID(campaignId)
		if err != nil {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
		}
		matchType := strings.ToUpper(strings.TrimSpace(req.MatchType))
		if matchType == "" {
			matchType = "EXACT"
		}
		if matchType != "EXACT" && matchType != "BROAD" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词匹配类型只支持 EXACT 或 BROAD", Platform: network}
		}
		payloadCandidates := [][]map[string]any{
			{{"text": strings.TrimSpace(req.Text), "matchType": matchType}},
		}
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			payloadCandidates = append(payloadCandidates, []map[string]any{{"text": strings.TrimSpace(req.Text), "matchType": matchType, "status": "PAUSED"}})
		}
		var lastErr error
		for idx, payload := range payloadCandidates {
			if b, marshalErr := json.Marshal(payload); marshalErr == nil {
				logger.Infof("[ASA] CreateCampaignNegativeKeyword request payload attempt=%d campaignId=%d body=%s", idx+1, cid, string(b))
			}
			var resp asasdk.NegativeKeywordListResponse
			err = c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/negativekeywords/bulk", cid), payload, &resp)
			if err == nil {
				err = wrapAsaResponseError("CreateCampaignNegativeKeyword failed", resp.Error)
			}
			if err == nil {
				if len(resp.Keywords) > 0 {
					return mapAsaNegativeKeyword(resp.Keywords[0], cid, 0), nil
				}
				break
			}
			lastErr = err
			if !strings.Contains(strings.ToUpper(err.Error()), "INVALID_FORMAT") {
				return nil, err
			}
		}
		created, err := c.findCampaignNegativeKeywordByText(ctx, accountInfo, cid, strings.TrimSpace(req.Text), matchType)
		if err != nil {
			return nil, err
		}
		if created == nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateCampaignNegativeKeyword returned empty data and lookup not found", Platform: network}
		}
		return mapAsaNegativeKeyword(created, cid, 0), nil
	}
	var err error
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	if req.Negative {
		matchType := strings.ToUpper(strings.TrimSpace(req.MatchType))
		if matchType == "" {
			matchType = "EXACT"
		}
		if matchType != "EXACT" && matchType != "BROAD" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词匹配类型只支持 EXACT 或 BROAD", Platform: network}
		}
		status := "ACTIVE"
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			status = "PAUSED"
		}
		payloadCandidates := [][]map[string]any{
			{
				{
					"text":      strings.TrimSpace(req.Text),
					"matchType": matchType,
					"status":    status,
				},
			},
			{
				{
					"adGroupId": agid,
					"text":      strings.TrimSpace(req.Text),
					"matchType": matchType,
					"status":    status,
				},
			},
			{
				{
					"text":      strings.TrimSpace(req.Text),
					"matchType": matchType,
				},
			},
		}
		var lastErr error
		for idx, payload := range payloadCandidates {
			if b, marshalErr := json.Marshal(payload); marshalErr == nil {
				logger.Infof("[ASA] CreateNegativeKeyword request payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
			} else {
				logger.Warnf("[ASA] CreateNegativeKeyword request payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
			}
			var resp asasdk.NegativeKeywordListResponse
			err = c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/negativekeywords/bulk", cid, agid), payload, &resp)
			if err == nil {
				if b, marshalErr := json.Marshal(resp); marshalErr == nil {
					logger.Infof("[ASA] CreateNegativeKeyword response payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
				} else {
					logger.Warnf("[ASA] CreateNegativeKeyword response payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
				}
				if respErr := wrapAsaResponseError("CreateNegativeKeyword failed", resp.Error); respErr != nil {
					return nil, respErr
				}
				if len(resp.Keywords) == 0 {
					// 某些 ASA 账户/接口版本在创建成功时不会返回 data，需二次查询回填平台关键词ID。
					created, lookupErr := c.findAdGroupNegativeKeywordByText(ctx, accountInfo, cid, agid, strings.TrimSpace(req.Text), matchType)
					if lookupErr != nil {
						return nil, lookupErr
					}
					if created != nil {
						return mapAsaNegativeKeyword(created, cid, agid), nil
					}
					return nil, &adapter.AdPlatformError{
						Code:     "PLATFORM_ERROR",
						Message:  "CreateNegativeKeyword returned empty data and lookup not found",
						Platform: network,
					}
				}
				return mapAsaNegativeKeyword(resp.Keywords[0], cid, agid), nil
			}
			logger.Warnf("[ASA] CreateNegativeKeyword request failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, err)
			lastErr = err
			if !strings.Contains(err.Error(), "INVALID_FORMAT") {
				break
			}
		}
		return nil, wrapErr("CreateNegativeKeyword failed", lastErr)
	}
	if req.BidAmount < 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 关键词出价不能为负数", Platform: network}
	}
	matchType := strings.ToUpper(strings.TrimSpace(req.MatchType))
	if matchType == "" {
		matchType = "EXACT"
	}
	if matchType != "EXACT" && matchType != "BROAD" {
		matchType = "EXACT"
	}
	status := asasdk.KeywordStatusActive
	if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
		status = asasdk.KeywordStatusPaused
	}
	item := map[string]any{
		"text":      strings.TrimSpace(req.Text),
		"matchType": matchType,
		"status":    status,
	}
	if req.BidAmount > 0 {
		item["bidAmount"] = centsToMoney(req.BidAmount, resolveCurrency(accountInfo, req.Extra))
	}
	payloadCandidates := [][]map[string]any{
		{item},
		{
			func() map[string]any {
				withAdGroupID := map[string]any{}
				for k, v := range item {
					withAdGroupID[k] = v
				}
				withAdGroupID["adGroupId"] = agid
				return withAdGroupID
			}(),
		},
	}

	var (
		lastErr error
		resp    asasdk.KeywordListResponse
	)
	for idx, payload := range payloadCandidates {
		if b, marshalErr := json.Marshal(payload); marshalErr == nil {
			logger.Infof("[ASA] CreateKeyword request payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
		} else {
			logger.Warnf("[ASA] CreateKeyword request payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
		}
		resp = asasdk.KeywordListResponse{}
		err = c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/targetingkeywords/bulk", cid, agid), payload, &resp)
		if err == nil {
			if b, marshalErr := json.Marshal(resp); marshalErr == nil {
				logger.Infof("[ASA] CreateKeyword response payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
			} else {
				logger.Warnf("[ASA] CreateKeyword response payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
			}
			if respErr := wrapAsaResponseError("CreateKeyword failed", resp.Error); respErr != nil {
				return nil, respErr
			}
			if len(resp.Keywords) == 0 {
				return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateKeyword returned empty data", Platform: network}
			}
			return mapAsaKeyword(resp.Keywords[0], cid), nil
		}
		logger.Warnf("[ASA] CreateKeyword request failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, err)
		lastErr = err
		if !strings.Contains(err.Error(), "INVALID_FORMAT") {
			break
		}
	}
	return nil, wrapErr("CreateKeyword failed", lastErr)
}

// buildASAKeywordDetailBidPayload 构造 Platform API V1 单条关键词出价更新体，并校验出价必须为正数。

func (c *Client) CreateKeywords(ctx context.Context, accountInfo string, campaignId string, adGroupId string, reqs []adapter.CreateKeywordReq) ([]*adapter.Keyword, error) {
	if len(reqs) == 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量创建关键词列表不能为空", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	payload, err := buildASATargetingKeywordPayload(reqs, accountInfo)
	if err != nil {
		return nil, err
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] CreateKeywords request payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(payload), string(body))
	} else {
		logger.Warnf("[ASA] CreateKeywords request payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}

	var resp asasdk.KeywordListResponse
	if err = c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/targetingkeywords/bulk", cid, agid), payload, &resp); err != nil {
		// 本次调整：失败时同步打印 Apple 原始错误内容，便于定位出价、币种等平台校验问题。
		logger.Warnf("[ASA] CreateKeywords response failed campaignId=%d adGroupId=%d err=%v", cid, agid, err)
		return nil, err
	}
	// 本次调整：记录批量创建接口完整响应，便于核对 Apple 返回的关键词 ID、匹配类型和状态。
	if body, marshalErr := json.Marshal(resp); marshalErr == nil {
		logger.Infof("[ASA] CreateKeywords response payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(resp.Keywords), string(body))
	} else {
		logger.Warnf("[ASA] CreateKeywords response payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}
	if responseErr := wrapAsaResponseError("CreateKeywords failed", resp.Error); responseErr != nil {
		return nil, responseErr
	}
	if len(resp.Keywords) != len(reqs) {
		// 本次修复：Apple bulk 成功响应数量不完整时也回查广告组关键词，兼容部分实体已创建但响应未完整返回的情况。
		return c.findAdGroupTargetingKeywordsByText(ctx, accountInfo, cid, agid, reqs)
	}

	// Apple 通常按请求顺序返回，但这里按文本和匹配类型建立队列，避免返回顺序变化时写错本地关键词。
	resultByKey := make(map[string][]*adapter.Keyword, len(resp.Keywords))
	responseValid := true
	for _, keyword := range resp.Keywords {
		mapped := mapAsaKeyword(keyword, cid)
		if mapped == nil || mapped.PlatformId == "0" {
			responseValid = false
			break
		}
		if mapped.AdGroupId == "0" {
			mapped.AdGroupId = strconv.FormatInt(agid, 10)
			if mapped.RawData != nil {
				mapped.RawData["ad_group_id"] = agid
			}
		}
		key := normalizeKeywordText(mapped.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(mapped.MatchType)
		resultByKey[key] = append(resultByKey[key], mapped)
	}

	results := make([]*adapter.Keyword, 0, len(reqs))
	for _, req := range reqs {
		key := normalizeKeywordText(req.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(req.MatchType)
		matches := resultByKey[key]
		if len(matches) == 0 {
			responseValid = false
			break
		}
		results = append(results, matches[0])
		resultByKey[key] = matches[1:]
	}
	if !responseValid {
		// 本次修复：部分 Apple 账号的 bulk 创建成功响应只返回出价和修改时间，缺少关键词 ID/文本；创建已成功时回查关键词列表补齐平台实体，避免误报失败。
		return c.findAdGroupTargetingKeywordsByText(ctx, accountInfo, cid, agid, reqs)
	}
	return results, nil
}

// CreateNegativeKeywords 使用 Apple Ads negativekeywords bulk 接口一次创建多个否定关键词，并按请求内容匹配返回结果。
// 本次调整：批量设置否定关键词不再循环调用单条创建接口，多个关键词只发起一次平台批量请求。

func (c *Client) CreateNegativeKeywords(ctx context.Context, accountInfo string, campaignId string, adGroupId string, reqs []adapter.CreateKeywordReq) ([]*adapter.Keyword, error) {
	if len(reqs) == 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量创建否定关键词列表不能为空", Platform: network}
	}
	payload, err := buildASANegativeKeywordPayload(reqs)
	if err != nil {
		return nil, err
	}

	var endpoint string
	var campaignID, adGroupID int64
	if strings.TrimSpace(adGroupId) == "" {
		campaignID, err = resolveKeywordCampaignID(campaignId)
		if err != nil {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
		}
		endpoint = fmt.Sprintf("campaigns/%d/negativekeywords/bulk", campaignID)
	} else {
		campaignID, adGroupID, err = resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
		if err != nil {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
		}
		endpoint = fmt.Sprintf("campaigns/%d/adgroups/%d/negativekeywords/bulk", campaignID, adGroupID)
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] CreateNegativeKeywords request campaignId=%d adGroupId=%d count=%d body=%s", campaignID, adGroupID, len(payload), string(body))
	} else {
		logger.Warnf("[ASA] CreateNegativeKeywords request marshal failed campaignId=%d adGroupId=%d err=%v", campaignID, adGroupID, marshalErr)
	}

	var resp asasdk.NegativeKeywordListResponse
	if err = c.doJSONPlatform(ctx, accountInfo, http.MethodPost, endpoint, payload, &resp); err != nil {
		logger.Warnf("[ASA] CreateNegativeKeywords response failed campaignId=%d adGroupId=%d error=%v", campaignID, adGroupID, err)
		return nil, err
	}
	if body, marshalErr := json.Marshal(resp); marshalErr == nil {
		logger.Infof("[ASA] CreateNegativeKeywords response campaignId=%d adGroupId=%d count=%d body=%s", campaignID, adGroupID, len(resp.Keywords), string(body))
	} else {
		logger.Warnf("[ASA] CreateNegativeKeywords response marshal failed campaignId=%d adGroupId=%d err=%v", campaignID, adGroupID, marshalErr)
	}
	if responseErr := wrapAsaResponseError("CreateNegativeKeywords failed", resp.Error); responseErr != nil {
		return nil, responseErr
	}
	if len(resp.Keywords) != len(reqs) {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "CreateNegativeKeywords returned an unexpected number of keywords",
			Platform:   network,
			RawMessage: fmt.Sprintf("requested=%d returned=%d", len(reqs), len(resp.Keywords)),
		}
	}

	// Apple 通常按请求顺序返回，这里按文本和匹配类型建立队列，避免返回顺序变化时写错本地关键词。
	resultByKey := make(map[string][]*adapter.Keyword, len(resp.Keywords))
	for _, keyword := range resp.Keywords {
		mapped := mapAsaNegativeKeyword(keyword, campaignID, adGroupID)
		if mapped == nil || mapped.PlatformId == "0" {
			return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateNegativeKeywords returned an invalid keyword", Platform: network}
		}
		key := normalizeKeywordText(mapped.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(mapped.MatchType)
		resultByKey[key] = append(resultByKey[key], mapped)
	}

	results := make([]*adapter.Keyword, 0, len(reqs))
	for _, req := range reqs {
		key := normalizeKeywordText(req.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(req.MatchType)
		matches := resultByKey[key]
		if len(matches) == 0 {
			return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateNegativeKeywords response does not match request", Platform: network, RawMessage: key}
		}
		results = append(results, matches[0])
		resultByKey[key] = matches[1:]
	}
	return results, nil
}

// buildASANegativeKeywordPayload 校验否定关键词批量创建参数，并生成 Apple Ads negativekeywords bulk 请求体。

func (c *Client) DeleteAd(ctx context.Context, accountInfo string, adId string) error {
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		return invalidParam("invalid adId (expected campaignId:adGroupId:adId): "+adId, nil)
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	return c.doJSONPlatform(ctx, accountInfo, http.MethodDelete, path, nil, nil)
}

func (c *Client) DeleteAdGroup(ctx context.Context, accountInfo string, adGroupId string) error {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	// 本次调整：与其他 ASA 写操作统一走 doJSON，由适配器直接拼接 Platform V1 地址并发起请求，
	// 不再依赖旧 SDK client + asaPlatformTransport 的路径改写。doJSON 内部会把
	// campaigns/{cid}/adgroups/{agid} 改写为官方 DELETE /v1/adgroups/{id}。
	path := fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid)
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodDelete, path, nil, nil); err != nil {
		return wrapErr("DeleteAdGroup failed", err)
	}
	return nil
}

// ============================================================
// Ad operations — not supported by ASA (uses Creative Sets)
// ============================================================

func (c *Client) DeleteCampaign(ctx context.Context, accountInfo string, campaignId string) error {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	path := fmt.Sprintf(consts.AppleAdsCampaignsDeletePathFormat, cid)
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodDelete, path, nil, nil); err != nil {
		return wrapErr("delete campaign failed", err)
	}
	return nil
}

// ============================================================
// AdGroup CRUD
// ============================================================

// ListAdGroups 查询 ASA 广告组列表，并按选项补充广告组报表汇总指标。
// 本次调整：列表请求改用 Platform API adgroups/query 的统一 JSON 链路，避免旧 SDK 仍访问 v5 地址并将 HTML 错误页交给 JSON 解析器。

func (c *Client) DeleteKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) error {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return err
	}
	return c.doJSONPlatform(ctx, accountInfo, http.MethodDelete, fmt.Sprintf("campaigns/%d/adgroups/%d/targetingkeywords/%d", cid, agid, kid), nil, nil)
}

func (c *Client) DeleteNegativeKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) error {
	// 本次调整：广告系列级否定关键词没有 adGroupId，使用独立的广告系列级批量删除端点。
	if strings.TrimSpace(adGroupId) == "" {
		cid, err := resolveKeywordCampaignID(campaignId)
		if err != nil {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
		}
		kid, err := strconv.ParseInt(keywordId, 10, 64)
		if err != nil {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
		}
		var resp asasdk.IntegerResponse
		if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/negativekeywords/delete/bulk", cid), []int64{kid}, &resp); err != nil {
			return err
		}
		return wrapAsaResponseError("DeleteCampaignNegativeKeyword failed", resp.Error)
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}

	// ASA 否定关键词与普通关键词不是同一资源，官方删除接口为 bulk POST。
	var resp asasdk.IntegerResponse
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/negativekeywords/delete/bulk", cid, agid), []int64{kid}, &resp); err != nil {
		return err
	}
	return wrapAsaResponseError("DeleteNegativeKeyword failed", resp.Error)
}

// ============================================================
// FetchCostData
// ============================================================

func (c *Client) FindAppleCreative(ctx context.Context, accountInfo string, adamId string, creativeType string, productPageId string) (*adapter.AppleCreative, error) {
	adamID, err := strconv.ParseInt(strings.TrimSpace(adamId), 10, 64)
	if err != nil || adamID <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 应用ID无效", Platform: network}
	}
	creativeType = strings.ToUpper(strings.TrimSpace(creativeType))
	productPageId = strings.TrimSpace(productPageId)
	pageSize := consts.AppleAdsCreativeListPageSize

	for offset := 0; ; offset += pageSize {
		var parsed struct {
			Data       []asaCreativeRecord `json:"data"`
			Pagination struct {
				TotalResults int `json:"totalResults"`
			} `json:"pagination"`
		}
		path := fmt.Sprintf("creatives?limit=%d&offset=%d", pageSize, offset)
		if err := c.doJSONPlatform(ctx, accountInfo, http.MethodGet, path, nil, &parsed); err != nil {
			return nil, err
		}
		for _, row := range parsed.Data {
			if row.Id <= 0 || row.AdamId != adamID || !strings.EqualFold(strings.TrimSpace(row.Type), creativeType) {
				continue
			}
			if creativeType == consts.AppleAdsCreativeTypeCustomProductPage && strings.TrimSpace(row.ProductPageId) != productPageId {
				continue
			}
			return mapAsaCreative(row, adamID, creativeType, productPageId), nil
		}
		if len(parsed.Data) == 0 || parsed.Pagination.TotalResults <= offset+len(parsed.Data) || len(parsed.Data) < pageSize {
			return nil, nil
		}
	}
}

// CreateAppleCreative 创建 Apple Ads Creative，支持默认产品页面和 App Store Connect 自定产品页面。

func (c *Client) GetNegativeKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) (*adapter.Keyword, error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, err
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, err
	}
	// 本次调整：否定关键词详情统一走 Platform API V1，避免旧 SDK 访问下线的 v5 详情路径。
	keyword, err := c.getASANegativeKeyword(ctx, accountInfo, kid)
	if err != nil {
		return nil, wrapErr("GetNegativeKeyword failed", err)
	}
	if keyword == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "negative keyword not found", Platform: network}
	}
	if keyword.AdGroupID <= 0 {
		keyword.AdGroupID = agid
	}
	return mapAsaNegativeKeyword(keyword, cid, agid), nil
}

// getASANegativeKeyword 通过 Platform API V1 查询单条否定关键词，并转换为旧 SDK 结构供更新请求复用。

func (c *Client) PauseAd(ctx context.Context, accountInfo string, adId string) error {
	return c.setAdStatus(ctx, accountInfo, adId, "PAUSED")
}

func (c *Client) PauseAdGroup(ctx context.Context, accountInfo string, adGroupId string) error {
	return c.setAdGroupStatus(ctx, accountInfo, adGroupId, asasdk.AdGroupStatusPaused)
}

func (c *Client) PauseCampaign(ctx context.Context, accountInfo string, campaignId string) error {
	return c.setCampaignStatus(ctx, accountInfo, campaignId, asasdk.CampaignStatusPaused)
}

func (c *Client) PauseKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) error {
	return c.setKeywordStatus(ctx, accountInfo, campaignId, adGroupId, keywordId, "PAUSED")
}

func (c *Client) PauseNegativeKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) error {
	return c.setNegativeKeywordStatus(ctx, accountInfo, campaignId, adGroupId, keywordId, "PAUSED")
}

func (c *Client) ResumeAd(ctx context.Context, accountInfo string, adId string) error {
	return c.setAdStatus(ctx, accountInfo, adId, "ENABLED")
}

func (c *Client) ResumeAdGroup(ctx context.Context, accountInfo string, adGroupId string) error {
	return c.setAdGroupStatus(ctx, accountInfo, adGroupId, asasdk.AdGroupStatusEnabled)
}

func (c *Client) ResumeCampaign(ctx context.Context, accountInfo string, campaignId string) error {
	return c.setCampaignStatus(ctx, accountInfo, campaignId, asasdk.CampaignStatusEnabled)
}

func (c *Client) ResumeKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) error {
	return c.setKeywordStatus(ctx, accountInfo, campaignId, adGroupId, keywordId, "ACTIVE")
}

// UpdateNegativeKeyword 更新 Apple Ads 否定关键词状态；匹配类型和文本均不可编辑。
// 本次调整：移除匹配类型改写逻辑，避免提交 Apple Ads 不支持的字段变更。

func (c *Client) ResumeNegativeKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string) error {
	return c.setNegativeKeywordStatus(ctx, accountInfo, campaignId, adGroupId, keywordId, "ACTIVE")
}

func (c *Client) UpdateAd(ctx context.Context, accountInfo string, adId string, req adapter.UpdateAdReq) (*adapter.Ad, error) {
	if creativeID := parseExtraInt64(req.Extra, "creative_id"); creativeID > 0 {
		// 本次修复：Platform API V1 创建后不允许更换 creativeId，避免平台拒绝后本地仍错误更新关联创意。
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 广告创建后不允许修改创意ID", Platform: network}
	}
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		return nil, invalidParam("invalid adId (expected campaignId:adGroupId:adId): "+adId, nil)
	}
	payload := map[string]any{}
	if req.Name != nil {
		payload["name"] = *req.Name
	}
	if statusRaw, ok := req.Extra["status"].(string); ok && strings.TrimSpace(statusRaw) != "" {
		status := normalizeASAPlatformAdStatus(statusRaw)
		payload["status"] = status
		if status == consts.AppleAdsStatusEnabled {
			if err := c.ensureAdSlotAvailable(ctx, accountInfo, cid, agid, aid); err != nil {
				return nil, err
			}
		}
	}
	if len(payload) == 0 {
		return c.GetAd(ctx, accountInfo, adId)
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	var resp struct {
		Data asaAdRecord `json:"data"`
	}
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, path, payload, &resp); err != nil {
		return nil, err
	}
	return mapAsaAd(resp.Data), nil
}

func (c *Client) UpdateAdGroup(ctx context.Context, accountInfo string, adGroupId string, req adapter.UpdateAdGroupReq) (*adapter.AdGroup, error) {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	currency := resolveCurrency(accountInfo, req.Extra)

	update := &asasdk.AdGroupUpdateRequest{}
	if v, ok := parseExtraBool(req.Extra, "automated_keywords_opt_in"); ok {
		update.AutomatedKeywordsOptIn = v
	}
	if startTime, err := parseExtraDateTime(req.Extra, "start_time", "start_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if startTime != nil {
		update.StartTime = *startTime
	}
	if endTime, err := parseExtraDateTime(req.Extra, "end_time", "end_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if endTime != nil {
		update.EndTime = *endTime
	}
	if clear, _ := parseExtraBool(req.Extra, "targeting_dimensions_clear"); clear {
		update.TargetingDimensions = &asasdk.TargetDimensions{}
	} else if td := buildTargetDimensions(req.TargetCountry, req.Extra, true); td != nil {
		if td.Country != nil && len(td.Country.Included) > 0 {
			countryIDs, resolveErr := c.resolveASAAdGroupCountryIDs(ctx, accountInfo, td.Country.Included)
			if resolveErr != nil {
				return nil, resolveErr
			}
			td.Country.Included = countryIDs
		}
		update.TargetingDimensions = td
	}
	if req.Name != nil {
		update.Name = *req.Name
	}
	if req.BidAmount != nil {
		if *req.BidAmount <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 广告组出价必须大于0", Platform: network}
		}
		update.DefaultBidAmount = centsToMoney(*req.BidAmount, currency)
	}
	if req.TargetCpaAmount != nil && *req.TargetCpaAmount > 0 {
		update.CpaGoal = centsToMoney(*req.TargetCpaAmount, currency)
	}

	updatePayload := map[string]any{}
	if b, marshalErr := json.Marshal(update); marshalErr == nil {
		_ = json.Unmarshal(b, &updatePayload)
	} else {
		logger.Warnf("[ASA] UpdateAdGroup request payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}

	// SDK struct 没有 omitempty，nil 时会生成 targetingDimensions:null；ASA 可能返回 400。
	if v, ok := updatePayload["targetingDimensions"]; ok && v == nil {
		delete(updatePayload, "targetingDimensions")
	}
	if clear, _ := parseExtraBool(req.Extra, "targeting_dimensions_clear"); clear {
		// 本次调整：Apple Ads 清空受众时要求六个定向维度均存在，空对象不足以清除原有条件。
		updatePayload["targetingDimensions"] = map[string]any{
			"age":            map[string]any{},
			"gender":         map[string]any{},
			"deviceClass":    map[string]any{},
			"adminArea":      map[string]any{},
			"locality":       map[string]any{},
			"appDownloaders": map[string]any{},
		}
	}
	if req.BidAmount != nil && *req.BidAmount > 0 {
		bidStrategyType := consts.AppleAdsBiddingStrategyManualCPT
		bidStrategyGoal := consts.AppleAdsBiddingGoalTap
		if req.BidType != nil && strings.EqualFold(strings.TrimSpace(*req.BidType), consts.AppleAdsPricingModelCPM) {
			bidStrategyType = consts.AppleAdsBiddingStrategyManualCPM
			bidStrategyGoal = consts.AppleAdsBiddingGoalImpression
		}
		// 本次修复：广告组更新按当前提交的计费模型生成匹配的 V1 bidStrategy，避免 CPM 广告组被误发为 MANUAL_CPT。
		updatePayload["bidStrategy"] = map[string]any{
			"bidStrategyType": bidStrategyType,
			"bidStrategyGoal": bidStrategyGoal,
			"bid":             updatePayload["defaultBidAmount"],
		}
		delete(updatePayload, "defaultBidAmount")
	}
	// Normalize datetime text format to what ASA examples accept.
	if v, ok := updatePayload["startTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			updatePayload["startTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(updatePayload, "startTime")
		}
	}
	if _, ok := updatePayload["cpaGoal"]; !ok {
		updatePayload["cpaGoal"] = nil
	}
	if v, ok := updatePayload["endTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			updatePayload["endTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(updatePayload, "endTime")
		}
	}
	if v, ok := updatePayload["startTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(updatePayload, "startTime")
	}
	if v, ok := updatePayload["endTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(updatePayload, "endTime")
	}
	if b, marshalErr := json.Marshal(updatePayload); marshalErr == nil {
		logger.Infof("[ASA] UpdateAdGroup request payload campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
	}

	var updateResp map[string]any
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid), updatePayload, &updateResp); err != nil {
		if _, hasStartTime := updatePayload["startTime"]; hasStartTime && shouldRetryUpdateAdGroupWithoutStartTime(err) {
			retryPayload := cloneMap(updatePayload)
			delete(retryPayload, "startTime")
			if b, marshalErr := json.Marshal(retryPayload); marshalErr == nil {
				logger.Infof("[ASA] UpdateAdGroup retry without startTime campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
			}
			if retryErr := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid), retryPayload, &updateResp); retryErr == nil {
				goto updated
			} else {
				logger.Warnf("[ASA] UpdateAdGroup retry without startTime failed campaignId=%d adGroupId=%d err=%v", cid, agid, retryErr)
			}
		}
		logger.Errorf("[ASA] UpdateAdGroup request failed campaignId=%d adGroupId=%d err=%v", cid, agid, err)
		return nil, wrapErr("UpdateAdGroup failed", err)
	}
updated:
	if b, marshalErr := json.Marshal(updateResp); marshalErr == nil {
		logger.Infof("[ASA] UpdateAdGroup response payload campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
	}

	return c.GetAdGroup(ctx, accountInfo, fmt.Sprintf("%d:%d", cid, agid))
}

func (c *Client) UpdateCampaign(ctx context.Context, accountInfo string, campaignId string, req adapter.UpdateCampaignReq) (*adapter.Campaign, error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	// 币种已由控制器从本地广告系列原始数据传入，缺失时回退账号配置，避免更新前额外查询 Apple Ads。
	currency := resolveCampaignUpdateCurrency(accountInfo, req.Currency, req.Extra)

	rawPayload, err := buildASACampaignUpdatePayload(currency, req)
	if err != nil {
		return nil, err
	}
	biddingPayload := mergeASACampaignBiddingIntoUpdatePayload(rawPayload, accountInfo, currency, req.Extra)
	if hasASACampaignSettlementExtra(req.Extra) {
		logger.Warnf("[ASA] UpdateCampaign skips budget order settlement fields campaignId=%d; Apple Ads PUT campaigns/{id} requires organization-level permission for sharedBudgets/invoiceDetail", cid)
	}
	// Platform V1 一次 PUT 同时更新基础字段和出价策略；若合并后仍为空，则只回读当前广告系列。
	if campaignObj, ok := rawPayload["campaign"].(map[string]any); ok && len(campaignObj) > 0 {
		if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
			logger.Infof("[ASA] UpdateCampaign request payload campaignId=%d body=%s", cid, string(b))
		} else {
			logger.Warnf("[ASA] UpdateCampaign request payload marshal failed campaignId=%d err=%v", cid, marshalErr)
		}
		if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf("campaigns/%d", cid), rawPayload, nil); err != nil {
			return nil, wrapErr("UpdateCampaign failed", err)
		}
	}
	// MAX_CONVERSIONS 必须在出价策略生效后确认自动广告组存在；该步骤不改动广告系列本身，合并后仍保留。
	if isMaxConversionsBiddingPayload(biddingPayload) {
		if err := c.ensureAutomatedAdGroup(ctx, accountInfo, cid); err != nil {
			return nil, wrapErr("Ensure MAX_CONVERSIONS automated ad group failed", err)
		}
	}
	// 所有平台变更完成后只回读一次详情，供控制器落库并展示平台最新状态、排期与出价配置。
	rawResp, err := c.getASACampaignRaw(ctx, accountInfo, cid)
	if err != nil {
		return nil, wrapErr("GetCampaign after UpdateCampaign failed", err)
	}
	if len(rawResp) == 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "PLATFORM_ERROR",
			Message:  "GetCampaign after UpdateCampaign returned nil campaign",
			Platform: network,
		}
	}

	mapped, err := mapCampaignFromRaw(rawResp)
	if err != nil {
		return nil, wrapErr("MapCampaign after UpdateCampaign failed", err)
	}
	return mapped, nil
}

func (c *Client) UpdateKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string, req adapter.UpdateKeywordReq) (*adapter.Keyword, error) {
	if req.Text != nil || (req.MatchType != nil && strings.TrimSpace(*req.MatchType) != "") {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 普通关键词只允许修改出价和状态；修改文本或匹配类型请删除后重新创建", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：更新前读取改为 Platform API V1 单条详情，避免 v5 详情接口返回 HTML 导致 invalid character '<' 错误。
	curr, err := c.getASAKeyword(ctx, accountInfo, kid)
	if err != nil {
		return nil, wrapErr("GetKeyword before UpdateKeyword failed", err)
	}
	if curr == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network}
	}
	// 本次调整：单条 V1 更新只接收关键词 ID，因此沿用原 bulk 请求的广告组归属校验，避免错误的广告组参数更新到其他关键词。
	if curr.AdGroupID > 0 && curr.AdGroupID != agid {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network}
	}
	if req.BidAmount != nil && *req.BidAmount <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 普通关键词出价必须大于0", Platform: network}
	}
	if req.BidAmount == nil {
		if req.Status != nil {
			if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusPaused) {
				if err := c.PauseKeyword(ctx, accountInfo, campaignId, adGroupId, keywordId); err != nil {
					return nil, err
				}
				curr.Status = asasdk.KeywordStatusPaused
			} else if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusActive) {
				if err := c.ResumeKeyword(ctx, accountInfo, campaignId, adGroupId, keywordId); err != nil {
					return nil, err
				}
				curr.Status = asasdk.KeywordStatusActive
			}
		}
		return mapAsaKeyword(curr, cid), nil
	}
	currency := resolveCurrency(accountInfo, req.Extra)
	updatePayload, err := buildASAKeywordDetailBidPayload(*req.BidAmount, currency)
	if err != nil {
		return nil, err
	}
	// 本次调整：单条出价改用 Platform API V1 的关键词详情更新接口，仅提交允许修改的 bid 字段，避免旧 bulk 请求携带只读字段后返回 HTML 错误页。
	if b, marshalErr := json.Marshal(updatePayload); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeyword request payload campaignId=%d adGroupId=%d keywordId=%d body=%s", cid, agid, kid, string(b))
	} else {
		logger.Warnf("[ASA] UpdateKeyword request payload marshal failed campaignId=%d adGroupId=%d keywordId=%d err=%v", cid, agid, kid, marshalErr)
	}
	var updateResp struct {
		Data *asasdk.Keyword `json:"data"`
	}
	responseBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPut, fmt.Sprintf(consts.AppleAdsPlatformKeywordDetailPathFormat, kid), updatePayload, nil)
	if err != nil {
		return nil, wrapErr("UpdateKeyword failed", err)
	}
	if len(bytes.TrimSpace(responseBody)) > 0 {
		if err := json.Unmarshal(responseBody, &updateResp); err != nil {
			return nil, wrapErr("UpdateKeyword response decode failed", err)
		}
	}
	if b, marshalErr := json.Marshal(updateResp); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeyword response payload campaignId=%d adGroupId=%d keywordId=%d body=%s", cid, agid, kid, string(b))
	} else {
		logger.Warnf("[ASA] UpdateKeyword response payload marshal failed campaignId=%d adGroupId=%d keywordId=%d err=%v", cid, agid, kid, marshalErr)
	}
	updatedASA := updateResp.Data
	if updatedASA == nil || updatedASA.ID <= 0 {
		updatedASA = curr
		updatedASA.BidAmount = *centsToMoney(*req.BidAmount, currency)
	}
	if updatedASA.AdGroupID <= 0 {
		updatedASA.AdGroupID = agid
	}
	updated := mapAsaKeyword(updatedASA, cid)
	if req.Status != nil {
		if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusPaused) {
			if err := c.PauseKeyword(ctx, accountInfo, campaignId, adGroupId, keywordId); err != nil {
				return nil, err
			}
			updated.Status = adapter.StatusPaused
		} else if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusActive) {
			if err := c.ResumeKeyword(ctx, accountInfo, campaignId, adGroupId, keywordId); err != nil {
				return nil, err
			}
			updated.Status = adapter.StatusActive
		}
	}
	return updated, nil
}

func (c *Client) UpdateKeywordBids(ctx context.Context, accountInfo string, campaignId string, adGroupId string, updates []adapter.KeywordBidUpdate) error {
	if len(updates) == 0 {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词出价列表不能为空", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}

	keywordIDs := make(map[int64]struct{}, len(updates))
	for _, update := range updates {
		keywordID, parseErr := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if parseErr != nil || keywordID <= 0 {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		if update.BidAmount <= 0 {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词出价必须大于 0", Platform: network, RawMessage: update.KeywordId}
		}
		if _, exists := keywordIDs[keywordID]; exists {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词出价列表包含重复关键词", Platform: network, RawMessage: update.KeywordId}
		}
		keywordIDs[keywordID] = struct{}{}
	}

	currentKeywords, err := c.getASATargetingKeywordsByID(ctx, accountInfo, agid, keywordIDs)
	if err != nil {
		return err
	}
	payload, err := buildASAKeywordBidUpdatePayload(currentKeywords, updates, agid, resolveCurrency(accountInfo, nil))
	if err != nil {
		return err
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeywordBids request payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(payload), string(body))
	}

	var resp asasdk.KeywordListResponse
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf(consts.AppleAdsTargetingKeywordsBulkPath, cid, agid), payload, &resp); err != nil {
		return err
	}
	if responseErr := wrapAsaResponseError("UpdateKeywordBids failed", resp.Error); responseErr != nil {
		return responseErr
	}
	return nil
}

// getASATargetingKeywordsByID 通过 Platform V1 keywords/query 分页读取广告组关键词，并仅保留批量状态或出价更新所需的关键词。
// 本次调整：移除旧 SDK 的 GET targetingkeywords 链路，直接使用 Platform V1 POST 查询，避免旧地址或请求方法返回 HTML。

func (c *Client) UpdateKeywordStatuses(ctx context.Context, accountInfo string, campaignId string, adGroupId string, updates []adapter.KeywordStatusUpdate) error {
	if len(updates) == 0 {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词状态列表不能为空", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}

	keywordIDs := make(map[int64]struct{}, len(updates))
	for _, update := range updates {
		keywordID, parseErr := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if parseErr != nil || keywordID <= 0 {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		status := strings.ToUpper(strings.TrimSpace(update.Status))
		if status != adapter.StatusActive && status != adapter.StatusPaused {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词状态仅支持 ACTIVE 或 PAUSED", Platform: network, RawMessage: status}
		}
		if _, exists := keywordIDs[keywordID]; exists {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词状态列表包含重复关键词", Platform: network, RawMessage: update.KeywordId}
		}
		keywordIDs[keywordID] = struct{}{}
	}

	currentKeywords, err := c.getASATargetingKeywordsByID(ctx, accountInfo, agid, keywordIDs)
	if err != nil {
		return err
	}
	payload, err := buildASAKeywordStatusUpdatePayload(currentKeywords, updates, agid)
	if err != nil {
		return err
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeywordStatuses request payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(payload), string(body))
	}

	var resp asasdk.KeywordListResponse
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf(consts.AppleAdsTargetingKeywordsBulkPath, cid, agid), payload, &resp); err != nil {
		return err
	}
	if responseErr := wrapAsaResponseError("UpdateKeywordStatuses failed", resp.Error); responseErr != nil {
		return responseErr
	}
	return nil
}

// UpdateKeywordBids 使用 Apple Ads targetingkeywords bulk 接口一次更新同一广告组的多条普通关键词出价。
// 本次调整：批量修改先获取各关键词最新修改时间，再一次性提交 bidAmount，避免逐条调用平台接口。

func (c *Client) UpdateNegativeKeyword(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string, req adapter.UpdateKeywordReq) (*adapter.Keyword, error) {
	if (req.Text != nil && strings.TrimSpace(*req.Text) != "") || (req.MatchType != nil && strings.TrimSpace(*req.MatchType) != "") {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 否定关键词文本和匹配类型不可修改，请删除后重新创建", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：否定关键词更新前读取统一走 Platform API V1，避免旧 SDK 单条详情接口返回 HTML。
	current, err := c.getASANegativeKeyword(ctx, accountInfo, kid)
	if err != nil {
		return nil, wrapErr("GetNegativeKeyword before update failed", err)
	}
	if current == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "negative keyword not found", Platform: network}
	}
	matchType := strings.ToUpper(strings.TrimSpace(string(current.MatchType)))
	if matchType != "EXACT" && matchType != "BROAD" {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词匹配类型只支持 EXACT 或 BROAD", Platform: network}
	}
	status := string(current.Status)
	if req.Status != nil && strings.TrimSpace(*req.Status) != "" {
		status = strings.ToUpper(strings.TrimSpace(*req.Status))
	}
	update := &asasdk.NegativeKeyword{
		ID:               kid,
		AdGroupID:        agid,
		MatchType:        asasdk.KeywordMatchType(matchType),
		ModificationTime: current.ModificationTime,
		Status:           asasdk.KeywordStatus(status),
	}
	// 物理机直连：Platform V1 原生 bulk-update，替代中心经 asaPlatformTransport 包装的旧 SDK 调用。
	platformStatus := string(update.Status)
	if strings.EqualFold(platformStatus, adapter.StatusActive) {
		platformStatus = consts.AppleAdsStatusEnabled
	} else if strings.EqualFold(platformStatus, adapter.StatusPaused) {
		platformStatus = consts.AppleAdsStatusPaused
	}
	bulkBody := map[string]any{
		"items": []any{map[string]any{
			"correlationId": 0,
			"data": map[string]any{
				"id":         kid,
				"campaignId": cid,
				"adGroupId":  agid,
				"matchType":  string(update.MatchType),
				"status":     platformStatus,
			},
		}},
		"allowPartialSuccess": true,
	}
	var bulkResp struct {
		Data []map[string]any `json:"data"`
	}
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, "negative-keywords/bulk-update", bulkBody, &bulkResp); err != nil {
		return nil, wrapErr("UpdateNegativeKeyword failed", err)
	}
	if len(bulkResp.Data) > 0 {
		var updated asasdk.NegativeKeyword
		if raw, marshalErr := json.Marshal(bulkResp.Data[0]); marshalErr == nil {
			if unmarshalErr := json.Unmarshal(raw, &updated); unmarshalErr == nil && updated.ID > 0 {
				return mapAsaNegativeKeyword(&updated, cid, agid), nil
			}
		}
	}
	return c.GetNegativeKeyword(ctx, accountInfo, campaignId, adGroupId, keywordId)
}

// GetNegativeKeyword 查询 Apple Ads 广告组否定关键词详情并返回统一关键词模型。

func (c *Client) ensureAdSlotAvailable(ctx context.Context, accountInfo string, campaignID, adGroupID, currentAdID int64) error {
	result, err := c.ListAds(ctx, accountInfo, fmt.Sprintf("%d:%d", campaignID, adGroupID), adapter.ListOptions{Page: 1, PageSize: 100, Status: "ALL"})
	if err != nil {
		return err
	}
	for _, item := range result.Items {
		if item == nil || item.Status != adapter.StatusActive {
			continue
		}
		parts := strings.Split(item.PlatformId, ":")
		if len(parts) == 3 && parts[2] == strconv.FormatInt(currentAdID, 10) {
			continue
		}
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 每个广告组只能有一个启用中的广告", Platform: network}
	}
	return nil
}

// mapAsaKeyword 将 Apple Ads 普通关键词转换为统一适配器模型，并兼容 Platform V1 状态枚举。

func (c *Client) ensureAutomatedAdGroup(ctx context.Context, accountInfo string, campaignID int64) error {
	result, err := c.ListAdGroups(ctx, accountInfo, strconv.FormatInt(campaignID, 10), adapter.ListOptions{Page: 1, PageSize: 100})
	if err != nil {
		return err
	}
	for _, item := range result.Items {
		if item != nil {
			automated, _ := parseExtraBool(item.RawData, "automated_keywords_opt_in")
			if automated {
				return nil
			}
		}
	}
	_, err = c.CreateAdGroup(ctx, accountInfo, strconv.FormatInt(campaignID, 10), adapter.CreateAdGroupReq{
		Name: "Automated Search Match",
		Extra: map[string]any{
			"automated_keywords_opt_in":                  true,
			consts.AppleAdsExtraKeyMaxConversionsBidding: true,
		},
	})
	return err
}

func (c *Client) findAdGroupNegativeKeywordByText(ctx context.Context, accountInfo string, campaignID int64, adGroupID int64, keywordText string, matchType string) (*asasdk.NegativeKeyword, error) {
	keywords, err := c.listASANegativeKeywords(ctx, accountInfo, campaignID, adGroupID)
	if err != nil {
		return nil, wrapErr("lookup negative keyword after create failed", err)
	}

	targetText := normalizeKeywordText(keywordText)
	targetMatchType := normalizeAsaMatchType(matchType)
	var best *asasdk.NegativeKeyword
	for _, kw := range keywords {
		if kw == nil || kw.Deleted {
			continue
		}
		if normalizeKeywordText(kw.Text) != targetText {
			continue
		}
		if normalizeAsaMatchType(string(kw.MatchType)) != targetMatchType {
			continue
		}
		if best == nil || kw.ID > best.ID {
			best = kw
		}
	}
	return best, nil
}

// findCampaignNegativeKeywordByText 按文本和匹配类型回查广告系列级否定关键词，补齐创建响应缺失的平台 ID。

func (c *Client) findAdGroupTargetingKeywordsByText(ctx context.Context, accountInfo string, campaignID, adGroupID int64, reqs []adapter.CreateKeywordReq) ([]*adapter.Keyword, error) {
	keywords, err := c.listASATargetingKeywords(ctx, accountInfo, adGroupID)
	if err != nil {
		return nil, wrapErr("lookup targeting keyword after create failed", err)
	}

	resultByKey := make(map[string][]*adapter.Keyword, len(keywords))
	for _, keyword := range keywords {
		mapped := mapAsaKeyword(keyword, campaignID)
		if mapped == nil || mapped.PlatformId == "0" {
			continue
		}
		if mapped.AdGroupId == "0" {
			mapped.AdGroupId = strconv.FormatInt(adGroupID, 10)
			if mapped.RawData != nil {
				mapped.RawData["ad_group_id"] = adGroupID
			}
		}
		key := normalizeKeywordText(mapped.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(mapped.MatchType)
		resultByKey[key] = append(resultByKey[key], mapped)
	}

	results := make([]*adapter.Keyword, 0, len(reqs))
	for _, req := range reqs {
		key := normalizeKeywordText(req.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(req.MatchType)
		matches := resultByKey[key]
		if len(matches) == 0 {
			return nil, &adapter.AdPlatformError{
				Code:       "PLATFORM_ERROR",
				Message:    "CreateKeywords response does not match request",
				Platform:   network,
				RawMessage: key,
			}
		}
		results = append(results, matches[len(matches)-1])
		resultByKey[key] = matches[:len(matches)-1]
	}
	return results, nil
}

// listASANegativeKeywords 通过 Platform API V1 查询指定范围的否定关键词，供创建后的平台ID回查复用。

func (c *Client) findCampaignNegativeKeywordByText(ctx context.Context, accountInfo string, campaignID int64, keywordText string, matchType string) (*asasdk.NegativeKeyword, error) {
	keywords, err := c.listASANegativeKeywords(ctx, accountInfo, campaignID, 0)
	if err != nil {
		return nil, wrapErr("lookup campaign negative keyword after create failed", err)
	}
	targetText := normalizeKeywordText(keywordText)
	targetMatchType := normalizeAsaMatchType(matchType)
	var best *asasdk.NegativeKeyword
	for _, kw := range keywords {
		if kw == nil || kw.Deleted || normalizeKeywordText(kw.Text) != targetText || normalizeAsaMatchType(string(kw.MatchType)) != targetMatchType {
			continue
		}
		if best == nil || kw.ID > best.ID {
			best = kw
		}
	}
	return best, nil
}

// resolveKeywordCampaignID 解析广告系列平台ID，供广告系列级否定关键词接口使用。

func (c *Client) getASANegativeKeyword(ctx context.Context, accountInfo string, keywordID int64) (*asasdk.NegativeKeyword, error) {
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodGet, fmt.Sprintf(consts.AppleAdsPlatformNegativeKeywordDetailPathFormat, keywordID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var keyword asasdk.NegativeKeyword
	if err := json.Unmarshal(response.Data, &keyword); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词详情失败: %w", err)
	}
	if keyword.ID <= 0 {
		return nil, nil
	}
	return &keyword, nil
}

func (c *Client) getASATargetingKeywordsByID(ctx context.Context, accountInfo string, adGroupID int64, keywordIDs map[int64]struct{}) (map[int64]*asasdk.Keyword, error) {
	result := make(map[int64]*asasdk.Keyword, len(keywordIDs))
	limit := int32(consts.AdsSyncKeywordPageSize)
	offset := int32(0)
	for {
		keywordQuery := map[string]any{
			"filters":    []any{map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": adGroupID}},
			"pagination": map[string]any{"offset": offset, "pageSize": limit, "fetchTotalCount": true},
		}
		rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformKeywordsQueryPath, keywordQuery, nil)
		if err != nil {
			return nil, wrapErr("List targeting keywords before bulk update failed", err)
		}
		var response struct {
			Keywords   []json.RawMessage  `json:"data"`
			Pagination *asasdk.PageDetail `json:"pagination"`
		}
		if err = json.Unmarshal(rawBody, &response); err != nil {
			return nil, wrapErr("List targeting keywords before bulk update failed", err)
		}
		for _, rawKeyword := range response.Keywords {
			var keyword asasdk.Keyword
			if err = json.Unmarshal(rawKeyword, &keyword); err != nil {
				return nil, wrapErr("List targeting keywords before bulk update failed", err)
			}
			if keyword.ID <= 0 {
				continue
			}
			if _, needed := keywordIDs[keyword.ID]; needed {
				keywordCopy := keyword
				result[keyword.ID] = &keywordCopy
			}
		}
		if len(result) == len(keywordIDs) || len(response.Keywords) == 0 {
			break
		}
		offset += int32(len(response.Keywords))
		if response.Pagination == nil || offset >= int32(response.Pagination.TotalResults) {
			break
		}
	}
	return result, nil
}

// buildASAKeywordStatusUpdatePayload 根据最新关键词对象生成 Apple bulk 状态更新请求体。

func (c *Client) listASANegativeKeywords(ctx context.Context, accountInfo string, campaignID, adGroupID int64) ([]*asasdk.NegativeKeyword, error) {
	filters := []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(campaignID, 10)}}
	if adGroupID > 0 {
		filters = append(filters, map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": strconv.FormatInt(adGroupID, 10)})
	}
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformNegativeKeywordsQueryPath, map[string]any{
		"filters":    filters,
		"pagination": map[string]any{"offset": 0, "pageSize": 1000, "fetchTotalCount": true},
	}, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Keywords []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词列表响应失败: %w", err)
	}
	keywords := make([]*asasdk.NegativeKeyword, 0, len(response.Keywords))
	for _, rawKeyword := range response.Keywords {
		var keyword asasdk.NegativeKeyword
		if err := json.Unmarshal(rawKeyword, &keyword); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 否定关键词失败: %w", err)
		}
		keywords = append(keywords, &keyword)
	}
	return keywords, nil
}

// findAdGroupNegativeKeywordByText 按文本和匹配类型回查广告组级否定关键词，补齐创建响应缺失的平台 ID。

func (c *Client) listASATargetingKeywords(ctx context.Context, accountInfo string, adGroupID int64) ([]*asasdk.Keyword, error) {
	query := map[string]any{
		"filters": []any{map[string]any{
			"field":    "adGroupId",
			"operator": "EQUALS",
			"value":    strconv.FormatInt(adGroupID, 10),
		}},
		"pagination": map[string]any{
			"offset":          0,
			"pageSize":        consts.AdsSearchTermSyncPageSize,
			"fetchTotalCount": true,
		},
	}
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformKeywordsQueryPath, query, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Keywords []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 普通关键词列表响应失败: %w", err)
	}
	keywords := make([]*asasdk.Keyword, 0, len(response.Keywords))
	for _, rawKeyword := range response.Keywords {
		var keyword asasdk.Keyword
		if err := json.Unmarshal(rawKeyword, &keyword); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 普通关键词失败: %w", err)
		}
		keywords = append(keywords, &keyword)
	}
	return keywords, nil
}

// findAdGroupTargetingKeywordsByText 按文本和匹配类型回查广告组普通关键词，补齐 bulk 创建响应缺失的平台 ID。

func (c *Client) resolveASAAdGroupCountryIDs(ctx context.Context, accountInfo string, countries []string) ([]string, error) {
	if len(countries) == 0 {
		return countries, nil
	}
	resolved := make([]string, len(countries))
	missingCodes := make(map[string]struct{})
	for index, country := range countries {
		country = strings.TrimSpace(country)
		if _, err := strconv.ParseInt(country, 10, 64); err == nil && country != "" {
			resolved[index] = country
			continue
		}
		code := strings.ToUpper(country)
		resolved[index] = code
		if code != "" {
			missingCodes[code] = struct{}{}
		}
	}
	if len(missingCodes) == 0 {
		return resolved, nil
	}

	path := "search/geo?supplySource=" + consts.AppleAdsPlatformGeoSupplySourceAppStore +
		"&entity=" + consts.AppleAdsPlatformGeoEntityCountry + "&query=*&pageSize=1000"
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("查询 Apple Ads Geo 国家列表失败: %w", err)
	}
	var response struct {
		Result []struct {
			ID            string `json:"id"`
			CountryRegion string `json:"countryOrRegion"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads Geo 国家列表失败: %w", err)
	}
	idByCode := make(map[string]string, len(response.Result))
	for _, item := range response.Result {
		code := strings.ToUpper(strings.TrimSpace(item.CountryRegion))
		id := strings.TrimSpace(item.ID)
		if code != "" && id != "" {
			idByCode[code] = id
		}
	}
	for index, country := range resolved {
		if _, err := strconv.ParseInt(country, 10, 64); err == nil {
			continue
		}
		id, ok := idByCode[country]
		if !ok {
			return nil, &adapter.AdPlatformError{
				Code:       "INVALID_PARAM",
				Message:    fmt.Sprintf("Apple Ads 不支持的广告组定向国家: %s", countries[index]),
				Platform:   network,
				RawMessage: "Geo country ID not found",
			}
		}
		resolved[index] = id
	}
	return resolved, nil
}

func (c *Client) setAdGroupStatus(ctx context.Context, accountInfo string, adGroupId string, status asasdk.AdGroupStatus) error {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	updatePayload := map[string]any{
		"status": status,
	}
	if b, marshalErr := json.Marshal(updatePayload); marshalErr == nil {
		logger.Infof("[ASA] setAdGroupStatus request payload campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
	} else {
		logger.Warnf("[ASA] setAdGroupStatus payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}

	var updateResp map[string]any
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid), updatePayload, &updateResp); err != nil {
		return wrapErr(fmt.Sprintf("set ad group status to %s failed", status), err)
	}
	return nil
}

func (c *Client) setAdStatus(ctx context.Context, accountInfo string, adId string, status string) error {
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		return invalidParam("invalid adId (expected campaignId:adGroupId:adId): "+adId, nil)
	}
	if strings.EqualFold(status, "ENABLED") {
		if err := c.ensureAdSlotAvailable(ctx, accountInfo, cid, agid, aid); err != nil {
			return err
		}
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	payload := map[string]any{"status": status}
	return c.doJSONPlatform(ctx, accountInfo, http.MethodPut, path, payload, nil)
}

func (c *Client) setCampaignStatus(ctx context.Context, accountInfo string, campaignId string, status asasdk.CampaignStatus) error {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	update := &asasdk.CampaignUpdate{Status: &status}
	updateReq := &asasdk.UpdateCampaignRequest{Campaign: update}
	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(updateReq); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] setCampaignStatus request payload marshal failed campaignId=%d status=%s err=%v", cid, status, marshalErr)
		rawPayload = map[string]any{"campaign": map[string]any{"status": string(status)}}
	}
	if campaignObj, ok := rawPayload["campaign"].(map[string]any); ok {
		if v, exists := campaignObj["locInvoiceDetails"]; exists {
			if m, ok := v.(map[string]any); ok && len(m) == 0 {
				delete(campaignObj, "locInvoiceDetails")
			}
		}
	}
	if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
		logger.Infof("[ASA] setCampaignStatus request payload campaignId=%d status=%s body=%s", cid, status, string(b))
	} else {
		logger.Warnf("[ASA] setCampaignStatus request payload marshal failed campaignId=%d status=%s err=%v", cid, status, marshalErr)
	}
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf("campaigns/%d", cid), rawPayload, nil); err != nil {
		return wrapErr(fmt.Sprintf("set campaign status to %s failed", status), err)
	}
	return nil
}

// DeleteCampaign 通过 Apple Ads Platform API 软删除广告系列（DELETE /v1/campaigns/{id}）。
// 本次调整：此前 ASA 不支持真删除而返回 ErrNotSupported（上层降级为暂停归档）；现改用 Platform API
// 的删除接口，广告系列被标记 deleted=true 并级联其广告组、关键词和广告，从查询结果中排除。
// 复用纯包 doJSONPlatform 统一链路：X-AP-Context 为 adAccountId（账户级操作，符合官方文档）。

func (c *Client) setKeywordStatus(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string, status string) error {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：单条启停改用 Platform API V1 关键词详情更新接口，仅提交允许修改的 status 字段，移除旧 bulk 请求的只读字段和额外查询。
	payload := map[string]any{
		"status": normalizeASAPlatformAdStatus(status),
	}
	if b, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] setKeywordStatus request payload campaignId=%d adGroupId=%d keywordId=%d status=%s body=%s", cid, agid, kid, status, string(b))
	} else {
		logger.Warnf("[ASA] setKeywordStatus request payload marshal failed campaignId=%d adGroupId=%d keywordId=%d status=%s err=%v", cid, agid, kid, status, marshalErr)
	}
	return c.doJSONPlatform(ctx, accountInfo, http.MethodPut, fmt.Sprintf(consts.AppleAdsPlatformKeywordDetailPathFormat, kid), payload, nil)
}

func (c *Client) setNegativeKeywordStatus(ctx context.Context, accountInfo string, campaignId string, adGroupId string, keywordId string, status string) error {
	_, err := c.UpdateNegativeKeyword(ctx, accountInfo, campaignId, adGroupId, keywordId, adapter.UpdateKeywordReq{Status: &status})
	return err
}

// UpdateKeywordStatuses 使用 Apple Ads targetingkeywords bulk 接口一次更新同一广告组的多条普通关键词状态。
// 本次调整：批量启停先通过一次列表请求取得各关键词的最新修改时间，再一次性提交状态，避免逐条 GET/PUT。
