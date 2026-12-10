package asa

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// asaPlatformTransport 将仍使用旧 SDK 请求形状的调用转换为 Apple Ads Platform API 1.0 请求。
// 本次迁移保留适配器内部既有业务模型，集中完成路径、请求体和响应体兼容转换，避免在每个业务方法中重复改写。
type asaPlatformTransport struct {
	next http.RoundTripper
}

// RoundTrip 将旧 SDK 发出的 v5 地址转换为 Platform API 1.0，并把新响应转换为旧 SDK 可解析的结构。
func (t *asaPlatformTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("Apple Ads 请求为空")
	}
	body, err := readASARequestBody(req)
	if err != nil {
		return nil, err
	}
	originalPath := legacyASAPath(req.URL.Path)
	platformPath, platformQuery, platformBody, err := rewriteASAPlatformRequest(req.Method, originalPath, req.URL.RawQuery, body)
	if err != nil {
		return nil, err
	}
	cloned := req.Clone(req.Context())
	cloned.URL = cloneASAURL(req.URL)
	cloned.URL.Scheme = "https"
	cloned.URL.Host = "api.ads.apple.com"
	cloned.URL.Path = "/v1/" + strings.TrimLeft(platformPath, "/")
	cloned.URL.RawPath = ""
	cloned.URL.RawQuery = platformQuery
	// 本次调整：Platform V1 的 query 和 bulk 资源统一使用 POST，兼容旧 SDK 发出的 GET/PUT 请求。
	cloned.Method = asaPlatformRequestMethod(req.Method, platformPath)
	cloned.Body = io.NopCloser(bytes.NewReader(platformBody))
	cloned.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(platformBody)), nil }
	cloned.ContentLength = int64(len(platformBody))
	cloned.Header = req.Header.Clone()
	if len(platformBody) > 0 {
		cloned.Header.Set("Content-Type", "application/json")
	} else {
		cloned.Header.Del("Content-Length")
	}
	response, err := t.next.RoundTrip(cloned)
	if err != nil {
		return nil, err
	}
	responseBody, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	responseBody = rewriteASAPlatformResponse(originalPath, req.Method, responseBody)
	response.Body = io.NopCloser(bytes.NewReader(responseBody))
	response.ContentLength = int64(len(responseBody))
	response.Header.Set("Content-Length", strconv.Itoa(len(responseBody)))
	return response, nil
}

// asaPlatformRequestMethod 将旧 SDK 对 query 和 bulk 资源发出的 GET/PUT 转换为 Platform V1 要求的 POST。
func asaPlatformRequestMethod(method, path string) string {
	path = strings.TrimRight(path, "/")
	if method == http.MethodGet && strings.HasSuffix(path, "/query") {
		return http.MethodPost
	}
	if strings.Contains(path, "/bulk-") {
		return http.MethodPost
	}
	return method
}

// readASARequestBody 读取请求体并保证后续调用仍可重复读取。
func readASARequestBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return body, nil
}

// cloneASAURL 复制 URL，避免修改 SDK 复用的原始请求对象。
func cloneASAURL(source *url.URL) *url.URL {
	if source == nil {
		return &url.URL{}
	}
	clone := *source
	return &clone
}

// legacyASAPath 从旧 SDK URL 或适配器相对路径中提取不带版本前缀的资源路径。
func legacyASAPath(path string) string {
	path = strings.TrimLeft(strings.TrimSpace(path), "/")
	path = strings.TrimPrefix(path, "api/v5/")
	path = strings.TrimPrefix(path, "v1/")
	return path
}

// rewriteASAPlatformRequest 将旧 Campaign Management API 路径和请求体转换为 Platform API 1.0。
func rewriteASAPlatformRequest(method, path, rawQuery string, body []byte) (string, string, []byte, error) {
	path = legacyASAPath(path)
	if question := strings.Index(path, "?"); question >= 0 {
		if rawQuery == "" {
			rawQuery = path[question+1:]
		}
		path = path[:question]
	}
	payload, err := decodeASAJSONObject(body)
	if err != nil {
		return "", "", nil, err
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return path, rawQuery, body, nil
	}
	newPath := path
	newPayload := payload
	switch {
	case path == "acls":
		newPath = "acls"
	case path == "campaigns/find":
		newPath = "campaigns/query"
		newPayload = legacyASASelectorToQuery(payload)
	case path == "ads/find":
		newPath = "ads/query"
		newPayload = legacyASASelectorToQuery(payload)
	case strings.HasPrefix(path, "reports/"):
		newPath, newPayload = legacyASAReportRequest(path, payload)
	case path == "campaigns":
		newPayload = legacyASACampaignToPlatform(payload)
	case len(parts) == 2 && parts[0] == "campaigns":
		newPath = "campaigns/" + parts[1]
		if method == http.MethodPut {
			newPayload = legacyASACampaignUpdateToPlatform(payload)
		}
	case len(parts) == 3 && parts[0] == "campaigns" && parts[2] == "adgroups" && method == http.MethodPost:
		newPath = "adgroups"
		newPayload = legacyASAAdGroupToPlatform(payload, parts[1])
	case len(parts) == 3 && parts[0] == "campaigns" && parts[2] == "adgroups" && method == http.MethodGet:
		newPath = "adgroups/query"
		newPayload = map[string]any{"filters": []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": parts[1]}}, "pagination": map[string]any{"offset": queryInt(rawQuery, "offset"), "pageSize": queryIntDefault(rawQuery, "limit", 100), "fetchTotalCount": true}}
	case len(parts) == 4 && parts[0] == "campaigns" && parts[2] == "adgroups":
		newPath = "adgroups/" + parts[3]
		if method == http.MethodPut {
			newPayload = legacyASAAdGroupUpdateToPlatform(payload)
		}
	case len(parts) == 5 && parts[0] == "campaigns" && parts[2] == "adgroups" && parts[4] == "ads" && method == http.MethodPost:
		newPath = "ads"
		newPayload = legacyASAAdToPlatform(payload, parts[3])
	case len(parts) == 5 && parts[0] == "campaigns" && parts[2] == "adgroups" && parts[4] == "ads" && method == http.MethodGet:
		newPath = "ads/query"
		newPayload = map[string]any{"filters": []any{map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": parts[3]}}, "pagination": map[string]any{"offset": queryInt(rawQuery, "offset"), "pageSize": queryIntDefault(rawQuery, "limit", 100), "fetchTotalCount": true}}
	case len(parts) == 6 && parts[0] == "campaigns" && parts[2] == "adgroups" && parts[4] == "ads":
		newPath = "ads/" + parts[5]
		if method == http.MethodPut {
			newPayload = legacyASAAdUpdateToPlatform(payload)
		}
	case len(parts) >= 3 && parts[0] == "campaigns" && parts[2] == "adgroups" && strings.Contains(path, "/targetingkeywords"):
		newPath, newPayload = legacyASATargetingKeywordRequest(method, parts, payload, rawQuery)
	case len(parts) >= 2 && parts[0] == "campaigns" && strings.Contains(path, "/negativekeywords"):
		newPath, newPayload = legacyASANegativeKeywordRequest(method, parts, payload)
	case path == "creatives" && method == http.MethodPost:
		newPath = "creatives"
		newPayload = legacyASACreativeToPlatform(payload)
	case path == "creatives" && method == http.MethodGet:
		newPath = "creatives/query"
		newPayload = legacyASAQueryFromURL(rawQuery)
	default:
		if strings.HasPrefix(path, "campaigns/") && method == http.MethodGet && len(parts) == 3 && parts[2] == "adgroups" {
			newPath = "adgroups/query"
			newPayload = map[string]any{"filters": []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": parts[1]}}, "pagination": map[string]any{"offset": queryInt(rawQuery, "offset"), "pageSize": queryIntDefault(rawQuery, "limit", 100), "fetchTotalCount": true}}
		}
	}
	if newPayload == nil {
		return newPath, rawQuery, nil, nil
	}
	encoded, err := json.Marshal(newPayload)
	if err != nil {
		return "", "", nil, err
	}
	return newPath, rawQueryForPlatform(newPath, rawQuery), encoded, nil
}

// rewriteASAPlatformResponse 将 Platform API 响应转换为现有 ASA 适配器使用的 data/reportingDataResponse 结构。
func rewriteASAPlatformResponse(path, method string, body []byte) []byte {
	root, err := decodeASAJSONObject(body)
	if err != nil || root == nil {
		return body
	}
	if _, hasError := root["error"]; hasError {
		return body
	}
	result, hasResult := root["result"]
	if !hasResult {
		return body
	}
	if path == "acls" {
		return marshalASALegacyACLResponse(root)
	}
	if strings.HasPrefix(path, "insights/apps/") || path == consts.AppleAdsPlatformImpressionShareQueryPath {
		return body
	}
	// 本次修复：Geo 查询返回 Platform 原始 result 数组，不能套用广告资源列表的兼容转换。
	if strings.HasPrefix(path, "search/geo") {
		return body
	}
	// 本次新增：预算订单查询是 Platform V1 原生结构，result 数组不能套用旧列表响应转换，否则发票明细等字段会丢失。
	if path == consts.AppleAdsSharedBudgetsQueryPath {
		return body
	}
	if strings.HasPrefix(path, "reports/") {
		// 本次调整：按原始报表层级传递响应转换上下文，确保 Platform V1 的 metadata.id 能恢复为对应层级 ID。
		return marshalASALegacyReportResponse(root, legacyASAReportLevel(path))
	}
	if _, ok := result.([]any); ok {
		return marshalASALegacyBulkResponse(result)
	}
	// 本次修复：campaigns/{id}/adgroups 的 POST 是创建请求，不能按查询列表转换，否则会丢失返回对象的广告组 ID。
	isAdGroupCreateResponse := method == http.MethodPost && strings.HasSuffix(strings.TrimRight(path, "/"), "/adgroups")
	if (isASAQueryPath(path) && !isAdGroupCreateResponse) || (method == http.MethodGet && strings.HasSuffix(path, "/ads")) || (path == "creatives" && method == http.MethodGet) {
		return marshalASALegacyListResponse(result)
	}
	return marshalASALegacySingleResponse(result)
}

// decodeASAJSONObject 解码 JSON 对象；空请求体保持 nil。
func decodeASAJSONObject(body []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err == nil {
		return payload, nil
	}
	var list []any
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	return map[string]any{"data": list}, nil
}

// legacyASASelectorToQuery 转换 campaigns/find、ads/find 的 selector 结构。
func legacyASASelectorToQuery(payload map[string]any) map[string]any {
	query := map[string]any{"pagination": map[string]any{"offset": 0, "pageSize": 100}}
	if payload == nil {
		return query
	}
	if conditions, ok := payload["conditions"].([]any); ok {
		query["filters"] = legacyASAConditionsToFilters(conditions)
	}
	if pagination, ok := payload["pagination"].(map[string]any); ok {
		query["pagination"] = map[string]any{"offset": gconvInt(pagination["offset"]), "pageSize": gconvIntDefault(pagination["limit"], 100)}
	}
	if orderBy, ok := payload["orderBy"].([]any); ok {
		query["sorting"] = legacyASASortingToPlatform(orderBy)
	}
	return query
}

// legacyASAConditionsToFilters 转换旧 selector 条件为 Platform API filters。
func legacyASAConditionsToFilters(conditions []any) []any {
	filters := make([]any, 0, len(conditions))
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		values, _ := condition["values"].([]any)
		field := fmt.Sprint(condition["field"])
		if field == "adamId" {
			// 迁移兼容：Platform API 将 App Store 应用筛选字段统一为 promotedObjectId。
			field = "promotedObjectId"
		}
		filter := map[string]any{"field": field, "operator": condition["operator"]}
		if len(values) == 1 {
			filter["value"] = values[0]
		} else {
			filter["value"] = values
		}
		filters = append(filters, filter)
	}
	return filters
}

// legacyASASortingToPlatform 转换旧排序枚举为 ASC/DESC。
func legacyASASortingToPlatform(orderBy []any) []any {
	result := make([]any, 0, len(orderBy))
	for _, raw := range orderBy {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		order := "ASC"
		if strings.Contains(strings.ToUpper(fmt.Sprint(item["sortOrder"])), "DESC") {
			order = "DESC"
		}
		result = append(result, map[string]any{"field": item["field"], "order": order})
	}
	return result
}

// legacyASAReportLevel 根据旧报表路径识别 Platform 报表层级，供请求和响应转换复用。
func legacyASAReportLevel(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 4 && parts[3] == "adgroups" {
		if len(parts) >= 6 && parts[5] == "keywords" {
			return "keywords"
		}
		if len(parts) >= 6 && parts[5] == "searchterms" {
			return "searchterms"
		}
		return "adgroups"
	}
	if len(parts) >= 4 && parts[3] == "keywords" {
		return "keywords"
	}
	if len(parts) >= 4 && parts[3] == "searchterms" {
		return "searchterms"
	}
	if len(parts) >= 4 && parts[3] == "ads" {
		return "ads"
	}
	return "campaigns"
}

// legacyASAReportRequest 转换旧报表路径和 ReportingRequest。
func legacyASAReportRequest(path string, payload map[string]any) (string, map[string]any) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	// 本次调整：请求和响应共用报表层级识别，避免迁移后的字段映射依赖重复的路径判断。
	level := legacyASAReportLevel(path)
	result := legacyASAReportingPayloadToPlatform(payload)
	filters, _ := result["filters"].([]any)
	if len(parts) >= 3 && parts[2] != "" {
		filters = append(filters, map[string]any{"field": "campaignId", "operator": "EQUALS", "value": parts[2]})
		if len(parts) >= 5 && parts[3] == "adgroups" {
			filters = append(filters, map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": parts[4]})
		}
	}
	result["filters"] = filters
	return "reports/apps/" + level + "/query", result
}

// legacyASAReportingPayloadToPlatform 转换报表时间范围、筛选、排序和分页。
func legacyASAReportingPayloadToPlatform(payload map[string]any) map[string]any {
	result := map[string]any{"timeRange": map[string]any{"timeZone": "UTC", "granularity": "DAILY"}, "pagination": map[string]any{"offset": 0, "pageSize": 100}}
	if payload == nil {
		return result
	}
	timeRange := result["timeRange"].(map[string]any)
	timeRange["start"] = payload["startTime"]
	timeRange["end"] = payload["endTime"]
	if value := strings.TrimSpace(fmt.Sprint(payload["timeZone"])); value != "" && value != "<nil>" {
		timeRange["timeZone"] = value
	}
	if value := strings.TrimSpace(fmt.Sprint(payload["granularity"])); value != "" && value != "<nil>" {
		timeRange["granularity"] = value
	}
	if groupBy, ok := payload["groupBy"].([]any); ok {
		result["groupBy"] = groupBy
	}
	selector, _ := payload["selector"].(map[string]any)
	if selector != nil {
		if conditions, ok := selector["conditions"].([]any); ok {
			result["filters"] = legacyASAConditionsToFilters(conditions)
		}
		// Platform 报表不接受旧 selector 的 countryOrRegion 等排序字段；结果顺序不影响指标映射，因此不透传旧排序。
		if pagination, ok := selector["pagination"].(map[string]any); ok {
			result["pagination"] = map[string]any{"offset": gconvInt(pagination["offset"]), "pageSize": gconvIntDefault(pagination["limit"], 100)}
		}
	}
	return result
}

// legacyASACampaignToPlatform 转换 Campaign Management API 的广告系列创建体。
func legacyASACampaignToPlatform(payload map[string]any) map[string]any {
	result := cloneASAMap(payload)
	delete(result, "id")
	delete(result, "orgId")
	delete(result, "modificationTime")
	if adamID := result["adamId"]; adamID != nil {
		// 本次修复：JSON 解码后的大整数 App ID 不能使用 fmt.Sprint，避免 float64 被格式化为科学计数法。
		result[consts.AppleAdsPlatformFieldPromotedObjectID] = asaPlatformIDString(adamID)
		result[consts.AppleAdsPlatformFieldPromotedObjectType] = consts.AppleAdsPlatformObjectTypeAppStoreApp
		delete(result, "adamId")
	}
	if countries, ok := result["countriesOrRegions"]; ok {
		result["targeting"] = mergeASAPlatformTargeting(result["targeting"], "countryOrRegion", countries)
		delete(result, "countriesOrRegions")
	}
	if sources, ok := result["supplySources"]; ok {
		targeting := mergeASAPlatformTargeting(result["targeting"], "supplyPlacement", legacyASASupplyPlacementsToPlatform(sources))
		targeting = mergeASAPlatformTargeting(targeting, "supplySource", []any{"APPSTORE"})
		result["targeting"] = targeting
		delete(result, "supplySources")
	}
	if daily, ok := result["dailyBudgetAmount"]; ok {
		// 迁移兼容：V1 的 dailyBudget 要求使用 value 包裹 Money。
		result["dailyBudget"] = map[string]any{"value": legacyASAMoneyValue(daily)}
		delete(result, "dailyBudgetAmount")
	}
	if budget, ok := result["budgetAmount"]; ok {
		result["dailyBudget"] = map[string]any{"value": legacyASAMoneyValue(budget)}
		delete(result, "budgetAmount")
	}
	if strategy, ok := result["biddingStrategy"]; ok {
		bidStrategy := map[string]any{
			"bidStrategyType": strategy,
			"bidStrategyGoal": consts.AppleAdsBiddingGoalTap,
		}
		if strings.EqualFold(fmt.Sprint(strategy), consts.AppleAdsBiddingStrategyMaxConversions) {
			// 迁移兼容：V1 MAX_CONVERSIONS 必须使用 INSTALL 目标，并将旧 targetCpa 映射为 bid。
			bidStrategy["bidStrategyGoal"] = consts.AppleAdsBiddingGoalInstall
		}
		if targetCpa, exists := result["targetCpa"]; exists {
			if targetCpa != nil {
				bidStrategy["bid"] = legacyASAMoneyValue(targetCpa)
			}
			delete(result, "targetCpa")
		}
		result["bidStrategy"] = bidStrategy
		delete(result, "biddingStrategy")
	}
	return result
}

// asaPlatformIDString 将 Platform API 的数字 ID 格式化为十进制字符串，避免大整数使用科学计数法。
func asaPlatformIDString(value any) string {
	switch typed := value.(type) {
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case json.Number:
		return strings.TrimSpace(typed.String())
	default:
		return strings.TrimSpace(fmt.Sprint(value))
	}
}

// legacyASACampaignUpdateToPlatform 解包旧 campaign 更新体并转换字段名称。
func legacyASACampaignUpdateToPlatform(payload map[string]any) map[string]any {
	if campaign, ok := payload["campaign"].(map[string]any); ok {
		return legacyASACampaignToPlatform(campaign)
	}
	return legacyASACampaignToPlatform(payload)
}

// legacyASAAdGroupToPlatform 转换广告组创建体，并补充父广告系列 ID。
func legacyASAAdGroupToPlatform(payload map[string]any, campaignID string) map[string]any {
	result := cloneASAMap(payload)
	result["campaignId"] = gconvInt64(campaignID)
	delete(result, "campaignID")
	delete(result, "id")
	delete(result, "orgId")
	delete(result, "modificationTime")
	if pricingModel, ok := result["pricingModel"]; ok && strings.EqualFold(strings.TrimSpace(fmt.Sprint(pricingModel)), consts.AppleAdsPricingModelCPC) {
		// 本次修复：Platform API 使用 CPT 表示 TAPS 计费，旧 SDK 的 CPC 仅作为内部兼容值。
		result["pricingModel"] = consts.AppleAdsPlatformPricingModelCPT
	}
	delete(result, "cpaGoal")
	if bid, ok := result["defaultBidAmount"]; ok {
		bidStrategyType := consts.AppleAdsBiddingStrategyManualCPT
		bidStrategyGoal := consts.AppleAdsBiddingGoalTap
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(result["pricingModel"])), consts.AppleAdsPricingModelCPM) {
			bidStrategyType = consts.AppleAdsBiddingStrategyManualCPM
			bidStrategyGoal = consts.AppleAdsBiddingGoalImpression
		}
		result["bidStrategy"] = map[string]any{"bidStrategyType": bidStrategyType, "bidStrategyGoal": bidStrategyGoal, "bid": bid}
		delete(result, "defaultBidAmount")
	}
	if dimensions, ok := result["targetDimensions"]; ok {
		result["targeting"] = legacyASATargetingToPlatform(dimensions)
		delete(result, "targetDimensions")
	}
	if dimensions, ok := result["targetingDimensions"]; ok {
		// 本次修复：创建请求也可能携带旧 SDK 的 targetingDimensions，统一转换为 Platform API 的 targeting 字段。
		result["targeting"] = legacyASATargetingToPlatform(dimensions)
		delete(result, "targetingDimensions")
	}
	return result
}

// legacyASAAdGroupUpdateToPlatform 转换广告组更新体。
func legacyASAAdGroupUpdateToPlatform(payload map[string]any) map[string]any {
	result := cloneASAMap(payload)
	// 本次修复：Platform API 使用 cpaCap 接收旧 SDK 的 cpaGoal；此前直接删除会导致 Apple Ads 后台不更新每次转化费用上限。
	if cpaGoal, exists := result[consts.AppleAdsRawFieldCpaGoal]; exists {
		if cpaGoal == nil {
			result[consts.AppleAdsPlatformFieldCpaCap] = nil
		} else {
			// Platform API 的 CPACap 使用 value 包裹 Money，直接发送 amount 会返回 REQUEST_UNRECOGNIZED_PROPERTY。
			result[consts.AppleAdsPlatformFieldCpaCap] = map[string]any{"value": legacyASAMoneyValue(cpaGoal)}
		}
		delete(result, consts.AppleAdsRawFieldCpaGoal)
	}
	if dimensions, ok := result["targetingDimensions"]; ok {
		// 迁移兼容：旧 TargetDimensions 的 age/included 结构需要转换为 V1 的 minAge/maxAge/include 结构。
		result["targeting"] = legacyASATargetingToPlatform(dimensions)
		delete(result, "targetingDimensions")
	}
	if bid, ok := result["defaultBidAmount"]; ok {
		result["bidStrategy"] = map[string]any{"bidStrategyType": consts.AppleAdsBiddingStrategyManualCPT, "bidStrategyGoal": consts.AppleAdsBiddingGoalTap, "bid": bid}
		delete(result, "defaultBidAmount")
	}
	return result
}

// legacyASATargetingToPlatform 将旧广告组定向结构转换为 Platform V1 的 targeting 结构。
func legacyASATargetingToPlatform(raw any) map[string]any {
	source, _ := raw.(map[string]any)
	result := make(map[string]any, len(source))
	for _, dimension := range []string{"country", "gender", "deviceClass", "adminArea", "locality"} {
		if value, exists := source[dimension]; exists {
			result[dimension] = legacyASATargetingData(value)
		}
	}
	if value, exists := source["appDownloaders"]; exists {
		result["appDownloader"] = legacyASATargetingData(value)
	}
	if value, exists := source["appDownloader"]; exists {
		result["appDownloader"] = legacyASATargetingData(value)
	}
	if value, exists := source["daypart"]; exists {
		daypart, _ := value.(map[string]any)
		if userTime, ok := daypart["userTime"]; ok {
			result["daypart"] = legacyASAUserTimeToPlatform(userTime)
		} else {
			result["daypart"] = legacyASATargetingData(value)
		}
	}
	if age, exists := source["age"]; exists {
		ageMap, _ := age.(map[string]any)
		included, _ := ageMap["included"].([]any)
		if len(included) == 0 {
			result["minAge"] = map[string]any{}
			result["maxAge"] = map[string]any{}
		} else if first, ok := included[0].(map[string]any); ok {
			result["minAge"] = legacyASAAgeBound(first["minAge"])
			result["maxAge"] = legacyASAAgeBound(first["maxAge"])
		}
	}
	return result
}

// legacyASATargetingData 转换旧 targeting dimension 的 included/excluded 字段为 Platform include/exclude。
func legacyASATargetingData(raw any) map[string]any {
	source, _ := raw.(map[string]any)
	result := make(map[string]any, 2)
	if value, exists := source["included"]; exists {
		result["include"] = value
	} else if value, exists := source["include"]; exists {
		result["include"] = value
	}
	if value, exists := source["excluded"]; exists {
		result["exclude"] = value
	} else if value, exists := source["exclude"]; exists {
		result["exclude"] = value
	}
	return result
}

// legacyASAUserTimeToPlatform 将旧 daypart.userTime.included 数字数组转换为 Platform 字符串数组。
func legacyASAUserTimeToPlatform(raw any) map[string]any {
	value, _ := raw.(map[string]any)
	included, _ := value["included"].([]any)
	if len(included) == 0 {
		return map[string]any{}
	}
	result := make([]string, 0, len(included))
	for _, item := range included {
		result = append(result, fmt.Sprint(item))
	}
	return map[string]any{"include": result}
}

// legacyASAAgeBound 将旧年龄边界转换为 Platform TargetingData。
func legacyASAAgeBound(raw any) map[string]any {
	if raw == nil {
		return map[string]any{}
	}
	return map[string]any{"include": []string{fmt.Sprint(raw)}}
}

// legacyASAAdToPlatform 转换广告创建体并补充广告组 ID。
func legacyASAAdToPlatform(payload map[string]any, adGroupID string) map[string]any {
	result := cloneASAMap(payload)
	result["adGroupId"] = gconvInt64(adGroupID)
	if creative, ok := result["creativeId"]; ok {
		result["creativeId"] = gconvInt64(creative)
	}
	return result
}

// legacyASAAdUpdateToPlatform 保留 Platform API 支持的广告更新字段。
func legacyASAAdUpdateToPlatform(payload map[string]any) map[string]any {
	result := cloneASAMap(payload)
	// 本次修复：Platform API 创建后仅允许更新广告名称和状态，creativeId 为只读关联字段。
	delete(result, "creativeId")
	return result
}

// legacyASACreativeToPlatform 转换旧 Creative 字段为 Platform API 创意模型。
func legacyASACreativeToPlatform(payload map[string]any) map[string]any {
	result := cloneASAMap(payload)
	if value, ok := result["type"]; ok {
		result["creativeType"] = value
		delete(result, "type")
	}
	adamID := result["adamId"]
	productPageID := result["productPageId"]
	result["creativeSpec"] = map[string]any{}
	destination := map[string]any{"destinationType": "APP_STORE_PRODUCT_PAGE", "parameters": map[string]any{"adamId": asaPlatformIDString(adamID)}}
	if productPageID != nil && strings.TrimSpace(fmt.Sprint(productPageID)) != "" {
		destination["parameters"].(map[string]any)["productPageId"] = productPageID
	}
	result["destination"] = destination
	delete(result, "adamId")
	delete(result, "productPageId")
	return result
}

// legacyASATargetingKeywordRequest 转换普通关键词查询、创建、更新和删除请求。
func legacyASATargetingKeywordRequest(method string, parts []string, payload map[string]any, rawQuery string) (string, map[string]any) {
	// 本次调整：旧 SDK 的查询路径带有结尾斜杠，先移除空路径段并透传分页参数，避免被误判为 keywords/ 详情路径并请求到失效 HTML 地址。
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	adGroupID := parts[3]
	if strings.HasSuffix(parts[len(parts)-1], "bulk") {
		items := make([]any, 0)
		if list, ok := payload["items"].([]any); ok {
			items = list
		} else if payload != nil {
			if raw, ok := payload["data"].([]any); ok {
				items = raw
			} else if list, ok := payload["keywords"].([]any); ok {
				items = list
			} else {
				items = []any{payload}
			}
		}
		converted := make([]any, 0, len(items))
		for index, item := range items {
			data, _ := item.(map[string]any)
			if wrapper, ok := data["data"].(map[string]any); ok {
				data = wrapper
			}
			data = legacyASAKeywordToPlatform(data, adGroupID)
			converted = append(converted, map[string]any{"correlationId": index, "data": data})
		}
		if method == http.MethodPut {
			return "keywords/bulk-update", map[string]any{"items": converted, "allowPartialSuccess": true}
		}
		return "keywords/bulk-create", map[string]any{"items": converted, "allowPartialSuccess": true}
	}
	if len(parts) >= 6 {
		return "keywords/" + parts[5], legacyASAKeywordToPlatform(payload, adGroupID)
	}
	return "keywords/query", map[string]any{"filters": []any{map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": adGroupID}}, "pagination": map[string]any{"offset": queryInt(rawQuery, "offset"), "pageSize": queryIntDefault(rawQuery, "limit", 100), "fetchTotalCount": true}}
}

// legacyASANegativeKeywordRequest 转换否定关键词请求。
func legacyASANegativeKeywordRequest(method string, parts []string, payload map[string]any) (string, map[string]any) {
	// 本次修复：旧 SDK 的列表查询路径带结尾斜杠，先移除空路径段，避免被误判为单条关键词详情路径。
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	adGroupID := ""
	if len(parts) >= 4 && parts[2] == "adgroups" {
		adGroupID = parts[3]
	}
	filters := []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": parts[1]}}
	if adGroupID != "" {
		filters = append(filters, map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": adGroupID})
	}
	if strings.HasSuffix(parts[len(parts)-1], "bulk") || strings.HasSuffix(parts[len(parts)-1], "delete/bulk") {
		items := make([]any, 0)
		if list, ok := payload["items"].([]any); ok {
			items = list
		} else if payload != nil {
			if list, ok := payload["data"].([]any); ok {
				items = list
			} else if list, ok := payload["keywords"].([]any); ok {
				items = list
			} else {
				items = []any{payload}
			}
		}
		converted := make([]any, 0, len(items))
		for index, item := range items {
			data, _ := item.(map[string]any)
			if len(data) == 0 {
				data = map[string]any{"id": item}
			}
			data = legacyASAKeywordToPlatform(data, adGroupID)
			// 本次迁移兼容：Platform V1 广告系列级否定关键词创建要求在 data 中显式传 campaignId，广告组级创建仅传 adGroupId。
			if method == http.MethodPost && !strings.Contains(strings.Join(parts, "/"), "/delete/") && adGroupID == "" {
				data["campaignId"] = gconvInt64(parts[1])
			}
			if adGroupID != "" {
				data["adGroupId"] = gconvInt64(adGroupID)
			}
			converted = append(converted, map[string]any{"correlationId": index, "data": data})
		}
		if method == http.MethodPost && strings.Contains(strings.Join(parts, "/"), "/delete/") {
			return "negative-keywords/bulk-delete", map[string]any{"items": converted, "allowPartialSuccess": true}
		}
		if method == http.MethodPut {
			return "negative-keywords/bulk-update", map[string]any{"items": converted, "allowPartialSuccess": true}
		}
		return "negative-keywords/bulk-create", map[string]any{"items": converted, "allowPartialSuccess": true}
	}
	if len(parts) >= 4 && parts[len(parts)-1] != "negativekeywords" && parts[len(parts)-1] != "find" {
		return "negative-keywords/" + parts[len(parts)-1], legacyASAKeywordToPlatform(payload, adGroupID)
	}
	return "negative-keywords/query", map[string]any{"filters": filters, "pagination": map[string]any{"offset": 0, "pageSize": 100, "fetchTotalCount": true}}
}

// legacyASAKeywordToPlatform 转换关键词和否定关键词单项数据。
func legacyASAKeywordToPlatform(payload map[string]any, adGroupID string) map[string]any {
	result := cloneASAMap(payload)
	if adGroupID != "" {
		result["adGroupId"] = gconvInt64(adGroupID)
	}
	if bid, ok := result["bidAmount"]; ok {
		result["bid"] = bid
		delete(result, "bidAmount")
	}
	if match, ok := result["matchType"].(string); ok {
		result["matchType"] = strings.ToUpper(match)
	}
	if status, exists := result["status"]; exists {
		// 本次迁移兼容：旧适配器使用 ACTIVE，Platform V1 关键词和否定关键词使用 ENABLED。
		switch strings.ToUpper(strings.TrimSpace(fmt.Sprint(status))) {
		case adapter.StatusActive:
			result["status"] = consts.AppleAdsStatusEnabled
		case adapter.StatusPaused:
			result["status"] = consts.AppleAdsStatusPaused
		}
	}
	return result
}

// marshalASALegacyACLResponse 将 Platform ACL 结果转换为旧 SDK ACL 结构。
func marshalASALegacyACLResponse(root map[string]any) []byte {
	result, _ := root["result"].(map[string]any)
	items, _ := result["acls"].([]any)
	data := make([]any, 0, len(items))
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		account, _ := item["adAccount"].(map[string]any)
		data = append(data, map[string]any{"orgId": account["orgId"], "orgName": account["name"], "currency": account["currency"], "timeZone": account["timezone"], "roleNames": item["roles"]})
	}
	return mustMarshalASA(map[string]any{"data": data})
}

// marshalASALegacyListResponse 将 Platform query 结果转换为旧 data/pagination 结构。
func marshalASALegacyListResponse(result any) []byte {
	container, _ := result.(map[string]any)
	rows, _ := container["rows"].([]any)
	data := make([]any, 0, len(rows))
	for _, row := range rows {
		data = append(data, legacyASAEntityFromPlatform(row))
	}
	return mustMarshalASA(map[string]any{"data": data, "pagination": legacyASAPagination(container["pagination"])})
}

// marshalASALegacySingleResponse 将 Platform 单资源结果转换为旧 data 结构。
func marshalASALegacySingleResponse(result any) []byte {
	if container, ok := result.(map[string]any); ok {
		if _, ok := container["rows"].([]any); ok {
			return marshalASALegacyListResponse(container)
		}
		if items, ok := container["result"].([]any); ok {
			return mustMarshalASA(map[string]any{"data": items})
		}
	}
	return mustMarshalASA(map[string]any{"data": legacyASAEntityFromPlatform(result)})
}

// marshalASALegacyBulkResponse 将 Platform bulk result 数组转换为旧 data 数组。
func marshalASALegacyBulkResponse(result any) []byte {
	items, _ := result.([]any)
	data := make([]any, 0, len(items))
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if value, ok := item["data"]; ok {
			data = append(data, legacyASAEntityFromPlatform(value))
			continue
		}
		// 本次迁移兼容：Platform V1 bulk 响应使用 result 承载创建或更新后的实体，旧 SDK 需要直接的 data 数组。
		if value, ok := item["result"]; ok {
			data = append(data, legacyASAEntityFromPlatform(value))
			continue
		}
		data = append(data, legacyASAEntityFromPlatform(item))
	}
	return mustMarshalASA(map[string]any{"data": data})
}

// marshalASALegacyReportResponse 将 Platform 报表结果转换为旧 reportingDataResponse。
func marshalASALegacyReportResponse(root map[string]any, reportLevel string) []byte {
	// 本次调整：接收报表层级，供广告系列和广告组响应补齐 Platform V1 的 metadata.id。
	result, _ := root["result"].(map[string]any)
	rows, _ := result["rows"].([]any)
	legacyRows := make([]any, 0, len(rows))
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		legacyRows = append(legacyRows, legacyASAReportRow(row, reportLevel))
	}
	return mustMarshalASA(map[string]any{"data": map[string]any{"reportingDataResponse": map[string]any{"row": legacyRows}}, "pagination": legacyASAPagination(result["pagination"])})
}

// legacyASAReportRow 将 Platform 报表行映射成旧 SDK row/total/granularity 字段。
func legacyASAReportRow(row map[string]any, reportLevel string) map[string]any {
	metadata, _ := row["metadata"].(map[string]any)
	legacyMetadata := legacyASAEntityFromPlatform(metadata)
	if metadata != nil {
		// 本次迁移兼容：Platform V1 按报表层级使用 metadata.id 表示实体 ID，旧 SDK 结构需要映射到对应字段。
		if reportLevel == "campaigns" && gconvInt64(legacyMetadata["campaignId"]) <= 0 {
			if campaignID := gconvInt64(metadata["id"]); campaignID > 0 {
				legacyMetadata["campaignId"] = campaignID
			}
		}
		if reportLevel == "adgroups" && gconvInt64(legacyMetadata["adGroupID"]) <= 0 {
			if adGroupID := gconvInt64(metadata["id"]); adGroupID > 0 {
				legacyMetadata["adGroupID"] = adGroupID
			}
		}
		promotedObjectID := firstASAString(metadata, "promotedObjectId", "adamId")
		if promotedObjectID == "" {
			if app, ok := metadata["app"].(map[string]any); ok {
				promotedObjectID = firstASAString(app, "adamId", "id")
			}
		}
		if promotedObjectID != "" {
			legacyMetadata["app"] = map[string]any{"adamId": promotedObjectID}
		}
		// 本次修复：Platform 搜索词报表直接返回 searchTermText，触发关键词则嵌套在 keyword 对象中；兼容层需展开后再交给旧 SDK 解析，避免把有效字段覆盖为空值。
		if value, exists := firstASAReportMetadataValue(metadata, "searchTermText", "searchTerm"); exists {
			legacyMetadata["searchTermText"] = value
		}
		if keyword, ok := metadata["keyword"].(map[string]any); ok {
			if value, exists := firstASAReportMetadataValue(keyword, "text", "keyword"); exists {
				legacyMetadata["keyword"] = value
			} else {
				legacyMetadata["keyword"] = ""
			}
			if value, exists := firstASAReportMetadataValue(keyword, "id"); exists {
				legacyMetadata["keywordId"] = value
			}
			if value, exists := firstASAReportMetadataValue(keyword, "status"); exists {
				legacyMetadata["keywordStatus"] = value
			}
			if value, exists := firstASAReportMetadataValue(keyword, "displayStatus"); exists {
				legacyMetadata["keywordDisplayStatus"] = value
			}
			if value, exists := firstASAReportMetadataValue(keyword, "matchType"); exists {
				legacyMetadata["matchType"] = value
			}
			if value, exists := firstASAReportMetadataValue(keyword, "bid"); exists {
				legacyMetadata["bidAmount"] = value
			}
			if adGroup, ok := keyword["adGroup"].(map[string]any); ok {
				if value, exists := firstASAReportMetadataValue(adGroup, "name"); exists {
					legacyMetadata["adGroupName"] = value
				}
			}
		} else {
			if value, exists := firstASAReportMetadataValue(metadata, "text", "keyword"); exists {
				legacyMetadata["keyword"] = value
			}
			if value, exists := firstASAReportMetadataValue(metadata, "keywordId", "keywordID", "id"); exists {
				legacyMetadata["keywordId"] = value
			}
		}
		if adGroupID, exists := metadata["adGroupId"]; exists && gconvInt64(adGroupID) > 0 {
			legacyMetadata["adGroupID"] = gconvInt64(adGroupID)
		}
		legacyMetadata["searchTermSource"] = metadata["searchTermSource"]
	}
	legacy := map[string]any{"metadata": legacyMetadata}
	if total, ok := row["totalMetrics"].(map[string]any); ok {
		legacy["total"] = legacyASAMetric(total, "")
	}
	if metrics, ok := row["granularMetrics"].([]any); ok {
		granularity := make([]any, 0, len(metrics))
		for _, metric := range metrics {
			granularity = append(granularity, legacyASAMetric(metric, ""))
		}
		legacy["granularity"] = granularity
	}
	return legacy
}

// firstASAReportMetadataValue 返回报表元数据中第一个非空字段，兼容 Platform 与旧报表字段命名。
func firstASAReportMetadataValue(metadata map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		value, exists := metadata[key]
		if !exists || value == nil {
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			continue
		}
		return value, true
	}
	return nil, false
}

// legacyASAMetric 映射 Platform 指标字段到旧报表字段名称。
func legacyASAMetric(raw any, fallbackDate string) map[string]any {
	metric, _ := raw.(map[string]any)
	result := cloneASAMap(metric)
	if result["date"] == nil {
		result["date"] = fallbackDate
	}
	if result["avgCpm"] != nil && result["avgCPM"] == nil {
		result["avgCPM"] = result["avgCpm"]
	}
	// 本次迁移兼容：Platform V1 报表使用 cpm 表示平均千展费用，旧 SDK 结构需要 avgCPM。
	if result["cpm"] != nil && result["avgCPM"] == nil {
		result["avgCPM"] = result["cpm"]
	}
	if result["avgCpt"] != nil && result["avgCPT"] == nil {
		result["avgCPT"] = result["avgCpt"]
	}
	// 本次修复：Platform API 1.0 使用 cpt 表示平均每次点击成本，旧 SDK 解析字段为 avgCPT；补齐字段映射避免同步后的 avg_cpt 被解析为 0。
	if result["cpt"] != nil && result["avgCPT"] == nil {
		result["avgCPT"] = result["cpt"]
	}
	if result["totalAvgCpi"] != nil && result["totalAvgCPI"] == nil {
		result["totalAvgCPI"] = result["totalAvgCpi"]
	}
	if result["tapInstallCpi"] != nil && result["tapInstallCPI"] == nil {
		result["tapInstallCPI"] = result["tapInstallCpi"]
	}
	return result
}

// legacyASAEntityFromPlatform 映射 Platform 实体字段为旧 SDK 字段，保留未知字段以兼容原始数据记录。
func legacyASAEntityFromPlatform(raw any) map[string]any {
	entity, _ := raw.(map[string]any)
	result := cloneASAMap(entity)
	if creativeType := strings.TrimSpace(fmt.Sprint(entity["creativeType"])); creativeType != "" && creativeType != "<nil>" {
		// 本次修复：Platform Creative 使用 creativeType，旧 SDK Creative DTO 使用 type。
		result["type"] = creativeType
	}
	if destination, ok := entity["destination"].(map[string]any); ok {
		if parameters, ok := destination["parameters"].(map[string]any); ok {
			if adamID := parameters["adamId"]; adamID != nil {
				result["adamId"] = gconvInt64(adamID)
			}
			if productPageID := parameters["productPageId"]; productPageID != nil {
				result["productPageId"] = strings.TrimSpace(fmt.Sprint(productPageID))
			}
		}
	}
	if systemStatus := strings.TrimSpace(fmt.Sprint(entity["systemStatus"])); systemStatus != "" && systemStatus != "<nil>" {
		result["state"] = systemStatus
	}
	if id := entity["promotedObjectId"]; id != nil {
		result["adamId"] = gconvInt64(id)
	}
	if id := entity["campaignId"]; id != nil {
		result["campaignId"] = gconvInt64(id)
	}
	if id := entity["adGroupId"]; id != nil {
		result["adGroupId"] = gconvInt64(id)
	}
	if id := entity["adAccountId"]; id != nil {
		result["orgId"] = gconvInt64(id)
	}
	if targeting, ok := entity["targeting"].(map[string]any); ok {
		if country, ok := targeting["countryOrRegion"].(map[string]any); ok {
			result["countriesOrRegions"] = country["include"]
		}
		if placement, ok := targeting["supplyPlacement"].(map[string]any); ok {
			result["supplySources"] = platformASASupplyPlacementsToLegacy(placement["include"])
		}
		if entity["campaignId"] != nil || entity["adGroupId"] != nil {
			result["targetDimensions"] = platformASATargetingToLegacy(targeting)
		}
	}
	if daily := entity["dailyBudget"]; daily != nil {
		// 迁移兼容：Platform V1 的 dailyBudget 使用 value 包裹 Money，旧模型直接读取 dailyBudgetAmount。
		result["dailyBudgetAmount"] = legacyASAMoneyValue(daily)
	}
	if bid := entity["bid"]; bid != nil {
		result["defaultBidAmount"] = bid
	}
	if bidStrategy, ok := entity["bidStrategy"].(map[string]any); ok {
		if bid := bidStrategy["bid"]; bid != nil {
			result["defaultBidAmount"] = bid
		}
		result["biddingStrategy"] = bidStrategy["bidStrategyType"]
		if targetCpa := bidStrategy["targetCpa"]; targetCpa != nil {
			result["targetCpa"] = legacyASAMoneyValue(targetCpa)
		}
	}
	if targetCpa := entity["targetCpa"]; targetCpa != nil {
		result["targetCpa"] = legacyASAMoneyValue(targetCpa)
	}
	// 本次修复：Platform API 的广告组 CPA 上限字段为 cpaCap，恢复为旧 SDK 的 cpaGoal 后才能参与实体同步和列表展示。
	if cpaCap := entity[consts.AppleAdsPlatformFieldCpaCap]; cpaCap != nil {
		result[consts.AppleAdsRawFieldCpaGoal] = legacyASAMoneyValue(cpaCap)
	}
	if _, exists := result["adChannelType"]; !exists {
		if adChannelType := legacyASAAdChannelType(result); adChannelType != "" {
			result["adChannelType"] = adChannelType
		}
	}
	if result["text"] != nil && result["keyword"] == nil {
		result["keyword"] = result["text"]
	}
	if bid := entity["bid"]; bid != nil && result["bidAmount"] == nil {
		result["bidAmount"] = bid
	}
	return result
}

// platformASATargetingToLegacy 将 Platform V1 广告组定向结构转换为旧 SDK 的 TargetDimensions JSON。
func platformASATargetingToLegacy(targeting map[string]any) map[string]any {
	result := make(map[string]any, len(targeting))
	for _, dimension := range []string{"country", "gender", "deviceClass", "adminArea", "locality"} {
		if value, exists := targeting[dimension]; exists {
			result[dimension] = platformASATargetingDataToLegacy(value)
		}
	}
	if value, exists := targeting["appDownloader"]; exists {
		result["appDownloaders"] = platformASATargetingDataToLegacy(value)
	}
	if value, exists := targeting["daypart"]; exists {
		result["daypart"] = map[string]any{"userTime": platformASADaypartToLegacy(value)}
	}
	minAge, minExists := targeting["minAge"]
	maxAge, maxExists := targeting["maxAge"]
	if minExists || maxExists {
		age := map[string]any{}
		included := map[string]any{}
		if values := platformASATargetingIncludes(minAge); len(values) > 0 {
			included["minAge"] = gconvInt(values[0])
		}
		if values := platformASATargetingIncludes(maxAge); len(values) > 0 {
			included["maxAge"] = gconvInt(values[0])
		}
		if len(included) > 0 {
			age["included"] = []any{included}
		} else {
			age["included"] = []any{}
		}
		result["age"] = age
	}
	return result
}

// platformASATargetingDataToLegacy 将 Platform include/exclude 数组改回旧模型字段名。
func platformASATargetingDataToLegacy(raw any) map[string]any {
	source, _ := raw.(map[string]any)
	result := make(map[string]any, 2)
	if value, exists := source["include"]; exists {
		result["included"] = value
	}
	if value, exists := source["exclude"]; exists {
		result["excluded"] = value
	}
	return result
}

// platformASATargetingIncludes 读取 Platform TargetingData 的 include 数组。
func platformASATargetingIncludes(raw any) []any {
	source, _ := raw.(map[string]any)
	values, _ := source["include"].([]any)
	return values
}

// platformASADaypartToLegacy 将 Platform daypart 字符串数组恢复为旧模型的数字 userTime 数组。
func platformASADaypartToLegacy(raw any) map[string]any {
	values := platformASATargetingIncludes(raw)
	included := make([]int, 0, len(values))
	for _, value := range values {
		included = append(included, gconvInt(value))
	}
	return map[string]any{"included": included}
}

// legacyASAMoneyValue 解包 Platform V1 的 Money value 包装，兼容旧版直接 Money 结构。
func legacyASAMoneyValue(raw any) any {
	value, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	if wrapped, exists := value["value"]; exists {
		return wrapped
	}
	return raw
}

// legacyASAAdChannelType 根据 Platform V1 的广告位置恢复旧模型的 SEARCH/DISPLAY 广告类型。
func legacyASAAdChannelType(entity map[string]any) string {
	if value := strings.ToUpper(strings.TrimSpace(fmt.Sprint(entity["adChannelType"]))); value == "SEARCH" || value == "DISPLAY" {
		return value
	}
	sources, _ := entity["supplySources"].([]any)
	if len(sources) == 0 {
		if values, ok := entity["supplySources"].([]string); ok {
			for _, value := range values {
				sources = append(sources, value)
			}
		}
	}
	if len(sources) == 0 {
		return ""
	}
	if len(sources) == 1 && strings.EqualFold(fmt.Sprint(sources[0]), consts.AppleAdsSupplySourceSearchResults) {
		return consts.AppleAdsAdChannelSearch
	}
	return consts.AppleAdsAdChannelDisplay
}

// legacyASAPagination 转换 Platform 分页字段。
func legacyASAPagination(raw any) map[string]any {
	pagination, _ := raw.(map[string]any)
	return map[string]any{"totalResults": gconvInt(pagination["totalCount"]), "offset": gconvInt(pagination["offset"]), "limit": gconvIntDefault(pagination["pageSize"], 100)}
}

// isASAQueryPath 判断旧路径是否对应 Platform query 响应。
func isASAQueryPath(path string) bool {
	return path == "campaigns/find" || path == "ads/find" || path == consts.AppleAdsPlatformAdGroupsQueryPath || path == consts.AppleAdsPlatformKeywordsQueryPath || path == consts.AppleAdsPlatformNegativeKeywordsQueryPath || path == "ads/query" || strings.Contains(path, "/find") || (strings.Contains(path, "/adgroups") && !strings.HasSuffix(path, "/ads")) || strings.Contains(path, "targetingkeywords") || strings.Contains(path, "negativekeywords") || strings.Contains(path, "creatives?")
}

// mergeASAPlatformTargeting 合并一个 targeting 维度。
func mergeASAPlatformTargeting(raw any, field string, values any) map[string]any {
	targeting, _ := raw.(map[string]any)
	if targeting == nil {
		targeting = map[string]any{}
	}
	list := values
	if value, ok := values.([]any); ok {
		list = value
	}
	targeting[field] = map[string]any{"include": list}
	return targeting
}

// legacyASASupplyPlacementsToPlatform 将旧 SDK 的产品页广告位置值转换为 Platform API V1 枚举。
func legacyASASupplyPlacementsToPlatform(raw any) []string {
	values := make([]string, 0)
	switch typed := raw.(type) {
	case []string:
		for _, value := range typed {
			values = append(values, mapASASupplyPlacementToPlatform(value))
		}
	case []any:
		for _, value := range typed {
			values = append(values, mapASASupplyPlacementToPlatform(fmt.Sprint(value)))
		}
	case string:
		for _, value := range strings.Split(typed, ",") {
			values = append(values, mapASASupplyPlacementToPlatform(value))
		}
	}
	return values
}

// platformASASupplyPlacementsToLegacy 将 Platform API V1 产品页广告位置恢复为旧 SDK 枚举。
func platformASASupplyPlacementsToLegacy(raw any) []string {
	values := make([]string, 0)
	switch typed := raw.(type) {
	case []string:
		for _, value := range typed {
			values = append(values, mapASupplyPlacementToLegacy(value))
		}
	case []any:
		for _, value := range typed {
			values = append(values, mapASupplyPlacementToLegacy(fmt.Sprint(value)))
		}
	}
	return values
}

// mapASASupplyPlacementToPlatform 映射单个旧 SDK 广告位置到 Platform API V1。
func mapASASupplyPlacementToPlatform(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, consts.AppleAdsSupplySourceProductPagesBrowse) {
		return consts.AppleAdsPlatformSupplyPlacementProductPages
	}
	return value
}

// mapASupplyPlacementToLegacy 映射单个 Platform API V1 广告位置到旧 SDK 兼容值。
func mapASupplyPlacementToLegacy(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, consts.AppleAdsPlatformSupplyPlacementProductPages) {
		return consts.AppleAdsSupplySourceProductPagesBrowse
	}
	return value
}

// cloneASAMap 复制 map，避免转换时修改原始请求。
func cloneASAMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	result := make(map[string]any, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

// rawQueryForPlatform 保留非分页查询参数，Platform 查询主要使用请求体分页。
func rawQueryForPlatform(path, rawQuery string) string {
	// Geo Search 是 Platform API V1 保留 query 参数的 GET 接口；其他迁移后的查询统一使用 JSON 请求体。
	if strings.HasPrefix(strings.TrimLeft(strings.TrimSpace(path), "/"), "search/geo") {
		return rawQuery
	}
	return ""
}

// legacyASAQueryFromURL 从旧 creatives 分页参数构造 Platform query。
func legacyASAQueryFromURL(rawQuery string) map[string]any {
	return map[string]any{"pagination": map[string]any{"offset": queryInt(rawQuery, "offset"), "pageSize": queryIntDefault(rawQuery, "limit", 100), "fetchTotalCount": true}}
}

// queryInt 读取查询参数整数。
func queryInt(rawQuery, key string) int {
	value, _ := url.ParseQuery(rawQuery)
	parsed, _ := strconv.Atoi(value.Get(key))
	return parsed
}

// queryIntDefault 读取带默认值的查询参数整数。
func queryIntDefault(rawQuery, key string, fallback int) int {
	value := queryInt(rawQuery, key)
	if value <= 0 {
		return fallback
	}
	return value
}

// gconvInt 将 JSON 数值安全转换为 int。
func gconvInt(value any) int {
	return int(gconvInt64(value))
}

// gconvIntDefault 将 JSON 数值转换为 int 并提供默认值。
func gconvIntDefault(value any, fallback int) int {
	result := gconvInt(value)
	if result <= 0 {
		return fallback
	}
	return result
}

// gconvInt64 将 JSON 数值安全转换为 int64。
func gconvInt64(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case float64:
		return int64(typed)
	case json.Number:
		result, _ := typed.Int64()
		return result
	case string:
		result, _ := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return result
	default:
		return 0
	}
}

// mustMarshalASA 序列化转换结果；转换结果仅包含可序列化 JSON 值，失败时返回空对象。
func mustMarshalASA(value any) []byte {
	body, err := json.Marshal(value)
	if err != nil {
		return []byte(`{}`)
	}
	return body
}

// addASAPlatformAdAccountID 为需要在请求体声明广告账户的 Platform 创建接口补充显式账户 ID。
func addASAPlatformAdAccountID(path, method, accountInfo string, body []byte) []byte {
	if path != "campaigns" || method != http.MethodPost || len(body) == 0 {
		return body
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return body
	}
	if _, exists := payload["adAccountId"]; exists {
		return body
	}
	var credentials struct {
		AdAccountID string `json:"ad_account_id"`
	}
	if err := json.Unmarshal([]byte(accountInfo), &credentials); err != nil || strings.TrimSpace(credentials.AdAccountID) == "" {
		return body
	}
	adAccountID, err := strconv.ParseInt(strings.TrimSpace(credentials.AdAccountID), 10, 64)
	if err != nil || adAccountID <= 0 {
		return body
	}
	// 本次修复：Platform API 的 adAccountId 类型为 int64，不能以旧账号配置中的字符串提交。
	payload["adAccountId"] = adAccountID
	return mustMarshalASA(payload)
}

// asaPlatformURL 将相对路径拼接为 Platform API 1.0 地址。
func asaPlatformURL(path string) string {
	return consts.AppleAdsPlatformAPIBaseURL + strings.TrimLeft(path, "/")
}
