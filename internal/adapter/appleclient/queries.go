package appleclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// ListCampaigns 通过 Platform API 直连查询广告系列列表。
func (c *Client) ListCampaigns(ctx context.Context, accountInfo string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Campaign], error) {
	pageSize := consts.AppleAdsCampaignListDefaultPageSize
	if opts.PageSize > 0 {
		pageSize = opts.PageSize
	}
	offset := 0
	if opts.Page > 1 {
		offset = (opts.Page - 1) * pageSize
	}

	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsCampaignsFindPath, asaCampaignListSelector(opts, pageSize, offset), nil)
	if err != nil {
		return nil, wrapErr("ListCampaigns failed", err)
	}
	var rawResponse asaCampaignListRawResponse
	if err := json.Unmarshal(rawBody, &rawResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列列表响应失败: %w", err)
	}

	items := make([]*adapter.Campaign, 0, len(rawResponse.Campaigns))
	for _, rawCampaign := range rawResponse.Campaigns {
		mapped, err := mapCampaignFromRaw(rawCampaign)
		if err != nil {
			return nil, wrapErr("ListCampaigns failed", err)
		}
		if opts.Status != "" && opts.Status != consts.AppleAdsListStatusAll {
			if mapped.Status != opts.Status {
				continue
			}
		}
		items = append(items, mapped)
	}

	total := len(items)
	if rawResponse.Pagination != nil {
		total = int(rawResponse.Pagination.TotalResults)
	}
	return &adapter.ListResult[adapter.Campaign]{Items: items, Total: total}, nil
}

// GetCampaign 查询单个广告系列。
func (c *Client) GetCampaign(ctx context.Context, accountInfo, campaignId string) (*adapter.Campaign, error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, invalidParam("invalid campaignId: "+campaignId, err)
	}
	raw, err := c.getASACampaignRaw(ctx, accountInfo, cid)
	if err != nil {
		return nil, wrapErr("GetCampaign failed", err)
	}
	if len(raw) == 0 {
		return nil, notFound("campaign " + campaignId + " not found")
	}
	mapped, err := mapCampaignFromRaw(raw)
	if err != nil {
		return nil, wrapErr("GetCampaign failed", err)
	}
	return mapped, nil
}

// getASACampaignRaw 查询单个广告系列原始 JSON。
func (c *Client) getASACampaignRaw(ctx context.Context, accountInfo string, campaignID int64) (json.RawMessage, error) {
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodGet, fmt.Sprintf("campaigns/%d", campaignID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var campaign asasdk.Campaign
	if err := json.Unmarshal(response.Data, &campaign); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列详情失败: %w", err)
	}
	if campaign.ID <= 0 {
		return nil, nil
	}
	return response.Data, nil
}

// ListAdGroups 查询广告组列表，包含报表千展费用增强。
func (c *Client) ListAdGroups(ctx context.Context, accountInfo, campaignId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.AdGroup], error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, invalidParam("invalid campaignId", err)
	}

	pageSize := int32(100)
	if opts.PageSize > 0 {
		pageSize = int32(opts.PageSize)
	}
	offset := int32(0)
	if opts.Page > 1 {
		offset = int32((opts.Page - 1) * int(pageSize))
	}
	payload := map[string]any{
		"filters": []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(cid, 10)}},
		"pagination": map[string]any{
			"offset":          offset,
			"pageSize":        pageSize,
			"fetchTotalCount": true,
		},
	}
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformAdGroupsQueryPath, payload, nil)
	if err != nil {
		return nil, wrapErr("ListAdGroups failed", err)
	}
	var rawResponse struct {
		AdGroups   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(rawBody, &rawResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告组列表响应失败: %w", err)
	}

	items := make([]*adapter.AdGroup, 0, len(rawResponse.AdGroups))
	// 迭代4：中心同步依赖 IncludeAdGroupReportingMeta 千展费用增强，走纯包报表查询补齐 avgCPM。
	var reportingMeta map[string]*asaAdGroupReportingMeta
	if opts.IncludeAdGroupReportingMeta {
		reportingMeta = c.fetchAdGroupReportingMetaForList(ctx, accountInfo, cid)
	}
	for _, rawAdGroup := range rawResponse.AdGroups {
		var ag asasdk.AdGroup
		if err := json.Unmarshal(rawAdGroup, &ag); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 广告组响应失败: %w", err)
		}
		if opts.Status != "" && opts.Status != consts.AppleAdsListStatusAll {
			if mapped := asaAdGroupStatusToAdapter(ag.Status); mapped != opts.Status {
				continue
			}
		}
		items = append(items, mapAdGroupWithReportingMeta(&ag, reportingMeta[fmt.Sprintf("%d", ag.ID)]))
	}

	total := len(items)
	if rawResponse.Pagination != nil {
		total = int(rawResponse.Pagination.TotalResults)
	}
	return &adapter.ListResult[adapter.AdGroup]{Items: items, Total: total}, nil
}

// GetAdGroup 查询单个广告组。
func (c *Client) GetAdGroup(ctx context.Context, accountInfo, adGroupId string) (*adapter.AdGroup, error) {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, invalidParam(err.Error(), err)
	}
	resp, err := c.getASAAdGroup(ctx, accountInfo, agid)
	if err != nil {
		return nil, wrapErr("GetAdGroup failed", err)
	}
	if resp == nil {
		return nil, notFound("ad group " + adGroupId + " not found")
	}
	if resp.CampaignID <= 0 {
		resp.CampaignID = cid
	}
	return mapAdGroup(resp), nil
}

// getASAAdGroup 查询单个广告组原始 SDK 对象。
func (c *Client) getASAAdGroup(ctx context.Context, accountInfo string, adGroupID int64) (*asasdk.AdGroup, error) {
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodGet, fmt.Sprintf("adgroups/%d", adGroupID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告组详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var adGroup asasdk.AdGroup
	if err := json.Unmarshal(response.Data, &adGroup); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告组详情失败: %w", err)
	}
	if adGroup.ID <= 0 {
		return nil, nil
	}
	return &adGroup, nil
}

// ListAds 查询广告列表。
func (c *Client) ListAds(ctx context.Context, accountInfo, adGroupId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Ad], error) {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, invalidParam(err.Error(), err)
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads", cid, agid)
	if opts.PageSize > 0 {
		offset := 0
		if opts.Page > 1 {
			offset = (opts.Page - 1) * opts.PageSize
		}
		path = fmt.Sprintf("%s?limit=%d&offset=%d", path, opts.PageSize, offset)
	}
	var resp struct {
		Data       []asaAdRecord `json:"data"`
		Pagination struct {
			TotalResults int `json:"totalResults"`
		} `json:"pagination"`
	}
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	items := make([]*adapter.Ad, 0, len(resp.Data))
	for _, row := range resp.Data {
		m := mapAsaAd(row)
		if opts.Status != "" && opts.Status != consts.AppleAdsListStatusAll && m.Status != opts.Status {
			continue
		}
		items = append(items, m)
	}
	total := len(items)
	if resp.Pagination.TotalResults > 0 {
		total = resp.Pagination.TotalResults
	}
	return &adapter.ListResult[adapter.Ad]{Items: items, Total: total}, nil
}

// GetAd 查询单个广告。物理机拿到的 adId 均为复合格式；非复合 ID 直接返回 INVALID_PARAM。
func (c *Client) GetAd(ctx context.Context, accountInfo, adId string) (*adapter.Ad, error) {
	cid, agid, aid, ok := parseAdCompositeId(adId)
	if !ok {
		return nil, invalidParam("invalid adId (expected campaignId:adGroupId:adId): "+adId, nil)
	}
	var resp struct {
		Data asaAdRecord `json:"data"`
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	if err := c.doJSONPlatform(ctx, accountInfo, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return mapAsaAd(resp.Data), nil
}

// ListKeywords 查询普通关键词和广告组否定关键词。
func (c *Client) ListKeywords(ctx context.Context, accountInfo, campaignId, adGroupId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Keyword], error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, invalidParam("invalid adGroupId", err)
	}
	limit := int32(opts.PageSize)
	if limit <= 0 {
		limit = 100
	}
	offset := int32(0)
	if opts.Page > 1 && opts.PageSize > 0 {
		offset = int32((opts.Page - 1) * opts.PageSize)
	}
	pagination := map[string]any{"offset": offset, "pageSize": limit, "fetchTotalCount": true}
	keywordQuery := map[string]any{
		"filters":    []any{map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": strconv.FormatInt(agid, 10)}},
		"pagination": pagination,
	}
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformKeywordsQueryPath, keywordQuery, nil)
	if err != nil {
		return nil, wrapErr("ListKeywords failed", err)
	}
	var rawResponse struct {
		Keywords   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(rawBody, &rawResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 关键词列表响应失败: %w", err)
	}
	items := make([]*adapter.Keyword, 0)
	for _, rawKeyword := range rawResponse.Keywords {
		var k asasdk.Keyword
		if err := json.Unmarshal(rawKeyword, &k); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 关键词响应失败: %w", err)
		}
		if it := mapAsaKeyword(&k, cid); it != nil {
			if opts.Status != "" && opts.Status != consts.AppleAdsListStatusAll && !strings.EqualFold(it.Status, opts.Status) {
				continue
			}
			items = append(items, it)
		}
	}
	total := len(items)
	if rawResponse.Pagination != nil {
		total = int(rawResponse.Pagination.TotalResults)
	}
	negativeQuery := map[string]any{
		"filters": []any{
			map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(cid, 10)},
			map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": strconv.FormatInt(agid, 10)},
		},
		"pagination": pagination,
	}
	negativeBody, _, negativeErr := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformNegativeKeywordsQueryPath, negativeQuery, nil)
	if negativeErr != nil {
		return nil, wrapErr("ListNegativeKeywords failed", negativeErr)
	}
	var negativeResponse struct {
		Keywords   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(negativeBody, &negativeResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词列表响应失败: %w", err)
	}
	for _, rawKeyword := range negativeResponse.Keywords {
		var k asasdk.NegativeKeyword
		if err := json.Unmarshal(rawKeyword, &k); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 否定关键词响应失败: %w", err)
		}
		if it := mapAsaNegativeKeyword(&k, cid, agid); it != nil {
			if opts.Status == "" || opts.Status == consts.AppleAdsListStatusAll || strings.EqualFold(it.Status, opts.Status) {
				items = append(items, it)
			}
		}
	}
	if negativeResponse.Pagination != nil {
		total += int(negativeResponse.Pagination.TotalResults)
	}
	return &adapter.ListResult[adapter.Keyword]{Items: items, Total: total}, nil
}

// ListCampaignNegativeKeywords 查询广告系列级否定关键词。
func (c *Client) ListCampaignNegativeKeywords(ctx context.Context, accountInfo, campaignId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Keyword], error) {
	cid, err := strconv.ParseInt(strings.TrimSpace(campaignId), 10, 64)
	if err != nil {
		return nil, invalidParam("invalid campaignId", err)
	}
	limit := int32(opts.PageSize)
	if limit <= 0 {
		limit = 100
	}
	offset := int32(0)
	if opts.Page > 1 {
		offset = int32((opts.Page - 1) * int(limit))
	}
	query := map[string]any{
		"filters": []any{
			map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(cid, 10)},
			map[string]any{"field": "adGroupId", "operator": "IS_NULL"},
		},
		"pagination": map[string]any{"offset": offset, "pageSize": limit, "fetchTotalCount": true},
	}
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodPost, consts.AppleAdsPlatformNegativeKeywordsQueryPath, query, nil)
	if err != nil {
		return nil, wrapErr("ListCampaignNegativeKeywords failed", err)
	}
	var response struct {
		Keywords   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列否定关键词响应失败: %w", err)
	}
	items := make([]*adapter.Keyword, 0, len(response.Keywords))
	for _, rawKeyword := range response.Keywords {
		var keyword asasdk.NegativeKeyword
		if err := json.Unmarshal(rawKeyword, &keyword); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 广告系列否定关键词失败: %w", err)
		}
		if mapped := mapAsaNegativeKeyword(&keyword, cid, 0); mapped != nil {
			if opts.Status == "" || opts.Status == consts.AppleAdsListStatusAll || strings.EqualFold(mapped.Status, opts.Status) {
				items = append(items, mapped)
			}
		}
	}
	total := len(items)
	if response.Pagination != nil {
		total = int(response.Pagination.TotalResults)
	}
	return &adapter.ListResult[adapter.Keyword]{Items: items, Total: total}, nil
}

// GetKeyword 查询单个关键词。
func (c *Client) GetKeyword(ctx context.Context, accountInfo, campaignId, adGroupId, keywordId string) (*adapter.Keyword, error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, invalidParam("invalid adGroupId", err)
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, invalidParam("invalid keywordId", err)
	}
	keyword, err := c.getASAKeyword(ctx, accountInfo, kid)
	if err != nil {
		return nil, wrapErr("GetKeyword failed", err)
	}
	if keyword == nil {
		return nil, notFound("keyword not found")
	}
	if keyword.AdGroupID <= 0 {
		keyword.AdGroupID = agid
	}
	return mapAsaKeyword(keyword, cid), nil
}

// getASAKeyword 查询单个关键词原始 SDK 对象。
func (c *Client) getASAKeyword(ctx context.Context, accountInfo string, keywordID int64) (*asasdk.Keyword, error) {
	rawBody, _, err := c.doJSONRaw(ctx, accountInfo, http.MethodGet, fmt.Sprintf(consts.AppleAdsPlatformKeywordDetailPathFormat, keywordID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 关键词详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var keyword asasdk.Keyword
	if err := json.Unmarshal(response.Data, &keyword); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 关键词详情失败: %w", err)
	}
	if keyword.ID <= 0 {
		return nil, nil
	}
	return &keyword, nil
}

// invalidParam 构造参数错误。
func invalidParam(message string, err error) *adapter.AdPlatformError {
	out := &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: message, Platform: network}
	if err != nil {
		out.RawMessage = err.Error()
	}
	return out
}

// notFound 构造未找到错误。
func notFound(message string) *adapter.AdPlatformError {
	return &adapter.AdPlatformError{Code: "NOT_FOUND", Message: message, Platform: network}
}
