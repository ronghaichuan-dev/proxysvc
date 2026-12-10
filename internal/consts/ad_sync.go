package consts

const (
	// AppleAdsPlatformAdGroupsQueryPath 是 Platform API 1.0 广告组查询接口。
	AppleAdsPlatformAdGroupsQueryPath = "adgroups/query"
	// AppleAdsPlatformKeywordsQueryPath 是 Platform API 1.0 普通关键词查询接口。
	AppleAdsPlatformKeywordsQueryPath = "keywords/query"
	// AppleAdsPlatformNegativeKeywordsQueryPath 是 Platform API 1.0 否定关键词查询接口。
	AppleAdsPlatformNegativeKeywordsQueryPath = "negative-keywords/query"
	// AppleAdsPlatformKeywordDetailPathFormat 是 Platform API 1.0 普通关键词详情接口路径模板。
	AppleAdsPlatformKeywordDetailPathFormat = "keywords/%d"
	// AppleAdsPlatformNegativeKeywordDetailPathFormat 是 Platform API 1.0 否定关键词详情接口路径模板。
	AppleAdsPlatformNegativeKeywordDetailPathFormat = "negative-keywords/%d"
	// AppleAdsPlatformImpressionShareQueryPath 是 Platform API 1.0 同步市场份额查询接口。
	AppleAdsPlatformImpressionShareQueryPath = "insights/apps/impression-share/query"
	// AppleAdsAdGroupSearchTermReportPathFormat 是 Apple Ads v5 广告组级搜索词报告路径。
	AppleAdsAdGroupSearchTermReportPathFormat = "reports/campaigns/%d/adgroups/%d/searchterms"
	// AppleAdsCampaignSearchTermReportPathFormat 是 Apple Ads v5 广告系列级搜索词报告路径。
	AppleAdsCampaignSearchTermReportPathFormat = "reports/campaigns/%d/searchterms"
	// AppleAdsSearchTermSourceTargeted 是 Apple 搜索词报表中已投放关键词来源。
	AppleAdsSearchTermSourceTargeted = "TARGETED"
	// AppleAdsSearchTermLowVolumeLabel 是 Apple 对无法披露具体搜索词的低量搜索词展示文案。
	AppleAdsSearchTermLowVolumeLabel = "Low volume terms"
)

const (
	ASAKeywordReportNoKeywordMessage               = "CAMPAIGN DOES NOT CONTAIN KEYWORD"
	ASASearchTermReportNoSearchTermMessage         = "CAMPAIGN DOES NOT CONTAIN SEARCHTERM"
	ASAReportDataNotFoundMessage                   = "DATA_NOT_FOUND"
	ASAImpressionShareReportInvalidConditionInput  = "INVALID_CONDITION_INPUT"
	ASAImpressionShareReportInvalidCountryCodeText = "INVALID COUNTRY CODE PROVIDED IN SELECTOR VALUES"
	ASACostReportFieldCampaignID                   = "campaignId"
	ASACostCampaignNotFoundCode                    = "CAMPAIGN_NOT_FOUND"
	ASACostCampaignNotFoundMessage                 = "未找到应用%s对应的Apple广告系列"
	ASAReportFieldCountryOrRegion                  = "countryOrRegion"
	ASAReportFieldImpressions                      = "impressions"
	ASAReportFieldAdamID                           = "adamId"
	ASAImpressionShareReportGranularityDaily       = "DAILY"
	ASAImpressionShareReportConditionOperatorIn    = "IN"
	ASAImpressionShareRateLimitCode                = "RATE_LIMIT"
	ASAImpressionShareTooManyRequestsCode          = "TOO_MANY_REQUESTS"
	ASAImpressionShareRateLimitHeader              = "X-Rate-Limit"
	ASAImpressionShareRateLimitLimitHeader         = "Ratelimit-Limit"
	ASAImpressionShareRateLimitRemainingHeader     = "Ratelimit-Remaining"
	ASAImpressionShareRateLimitResetHeader         = "Ratelimit-Reset"
	ASAImpressionShareRetryAfterHeader             = "Retry-After"
	ASAImpressionShareCacheKeyPrefix               = "ads:asa:impression-share:"
	ASAImpressionShareCreateThrottleKeyPrefix      = "ads:asa:impression-share:create-throttle:"
	ASAImpressionShareReportCacheHours             = 24
	ASAImpressionShareCreateQuotaMinResetSeconds   = 12 * 60 * 60
	ASAImpressionShareCreateRetryBaseSeconds       = 5
	ASAImpressionShareCreateRetryMaxWaitSeconds    = 30
	ASAImpressionShareReportRetryAttempts          = 3
	ASAImpressionShareReportDateRangeDays          = 30
	ASAImpressionShareCreateQuotaExceededMessage   = "Apple 市场份额自定义报告已达到 24 小时创建上限"
	// Apple Custom Reports 列表接口的 limit 最大值为 50。
	ASAImpressionShareReportListPageSize            = 50
	ASAImpressionShareReportDownloadURLEmptyMessage = "Apple市场份额自定义报告未返回下载链接"
	ASAImpressionShareCSVSearchTermColumn           = "搜索词"
	ASAImpressionShareCSVCountryColumn              = "国家或地区"
	ASAImpressionShareCSVCountryLocalizedFallback   = "国家/地区"
	ASAImpressionShareCSVPopularityColumn           = "搜索热度(15)"
	ASAImpressionShareCSVPopularityFallback         = "searchpopularity"
	ASAImpressionShareCSVShareColumn                = "展示次数份额"
	ASAImpressionShareCSVRankColumn                 = "排名"
	ASAImpressionShareCSVSearchTermFallback         = "searchterm"
	ASAImpressionShareCSVCountryFallback            = "countryorregion"
	ASAImpressionShareCSVLowShareFallback           = "lowimpressionshare"
	ASAImpressionShareCSVHighShareFallback          = "highimpressionshare"
	ASAImpressionShareCSVRankFallback               = "rank"
	ASAImpressionShareCSVRankOne                    = "ONE"
	ASAImpressionShareCSVRankTwo                    = "TWO"
	ASAImpressionShareCSVRankThree                  = "THREE"
	ASAImpressionShareCSVRankFour                   = "FOUR"
	ASAImpressionShareCSVRankFive                   = "FIVE"
	ASAImpressionShareCSVRankGreaterThanFive        = "GREATER_THAN_FIVE"
	ASAImpressionShareCSVRankGreaterThanFiveCompact = "GREATERTHANFIVE"
	AppleAdsAdChannelSearch                         = "SEARCH"
	AppleAdsAdChannelDisplay                        = "DISPLAY"
	AppleAdsBillingEventTaps                        = "TAPS"
	AppleAdsBillingEventImpressions                 = "IMPRESSIONS"
	AppleAdsSupplySourceSearchResults               = "APPSTORE_SEARCH_RESULTS"
	AppleAdsSupplySourceSearchTab                   = "APPSTORE_SEARCH_TAB"
	AppleAdsSupplySourceProductPagesBrowse          = "APPSTORE_PRODUCT_PAGES_BROWSE"
	AppleAdsPlatformSupplyPlacementProductPages     = "APPSTORE_PRODUCT_PAGES"
	AppleAdsPlatformGeoSupplySourceAppStore         = "APPSTORE"
	AppleAdsPlatformGeoEntityCountry                = "Country"
	AppleAdsSupplySourceTodayTab                    = "APPSTORE_TODAY_TAB"
	AppleAdsBiddingStrategyManualCPT                = "MANUAL_CPT"
	AppleAdsBiddingStrategyManualCPM                = "MANUAL_CPM"
	AppleAdsBiddingStrategyMaxConversions           = "MAX_CONVERSIONS"
	AppleAdsBiddingGoalTap                          = "TAP"
	AppleAdsBiddingGoalImpression                   = "IMPRESSION"
	AppleAdsBiddingGoalInstall                      = "INSTALL"
	AppleAdsPricingModelCPC                         = "CPC"
	AppleAdsPricingModelCPM                         = "CPM"
	AppleAdsPlatformPricingModelCPT                 = "CPT"
	AppleAdsStatusEnabled                           = "ENABLED"
	AppleAdsStatusPaused                            = "PAUSED"
	AppleAdsCampaignDisplayStatusDeleted            = "DELETED"
	AppleAdsCampaignServingStateReasonDeletedByUser = "DELETED_BY_USER"
	AppleAdsCreativeTypeDefaultProductPage          = "DEFAULT_PRODUCT_PAGE"
	AppleAdsCreativeTypeCustomProductPage           = "CUSTOM_PRODUCT_PAGE"
	AppleAdsProductPageAssetTypeScreenshot          = "screenshot"
	AppleAdsProductPageAssetTypePreview             = "preview"
	AppleAdsCampaignSelectorFieldAdamID             = "adamId"
	AppleAdsCampaignSelectorFieldID                 = "id"
	AppleAdsCampaignSelectorFieldStatus             = "status"
	AppleAdsCampaignsFindPath                       = "campaigns/find"
	AppleAdsCampaignsDeletePathFormat               = "campaigns/%d"
	AppleAdsRawFieldStartTime                       = "startTime"
	AppleAdsRawFieldEndTime                         = "endTime"
	AppleAdsRawFieldBiddingStrategy                 = "biddingStrategy"
	AppleAdsRawFieldTargetCpa                       = "targetCpa"
	AppleAdsRawFieldCpaGoal                         = "cpaGoal"
	AppleAdsPlatformFieldCpaCap                     = "cpaCap"
	AppleAdsRawFieldAutomatedKeywordsRequired       = "automatedKeywordsRequired"
	AppleAdsRawFieldAdChannelType                   = "adChannelType"
	AppleAdsRawFieldModificationTime                = "modificationTime"
	AppleAdsPlatformFieldPromotedObjectID           = "promotedObjectId"
	AppleAdsPlatformFieldPromotedObjectType         = "promotedObjectType"
	AppleAdsPlatformObjectTypeAppStoreApp           = "APPSTORE_APP"
	AppleAdsTargetingKeywordsBulkPath               = "campaigns/%d/adgroups/%d/targetingkeywords/bulk"
	AppleAdsListStatusAll                           = "ALL"
	AppleAdsCampaignListDefaultPageSize             = 100
	AppleAdsAutomatedAdGroupStartDelayMinutes       = 5
	AppleAdsExtraKeyBiddingStrategy                 = "bidding_strategy"
	AppleAdsExtraKeyStartDate                       = "start_date"
	AppleAdsExtraKeyEndDate                         = "end_date"
	AppleAdsCampaignDateTimeLayout                  = "2006-01-02T15:04:05.000"
	AppleAdsExtraKeyMaxConversionsBidding           = "max_conversions_bidding"
	AppleAdsExtraKeyTargetCpaAmount                 = "target_cpa_amount"
	AppleAdsExtraKeyNegativeKeywords                = "negative_keywords"
	AppleAdsExtraKeyNegativeKeywordItems            = "negative_keyword_items"
	AppleAdsExtraKeyNegativeKeywordMatchType        = "negative_keyword_match_type"
	AppleAdsNegativeKeywordKeySeparator             = "\x00"
	AppleAdsAdGroupEntityIDSeparator                = ":"
	AppleAdsExtraKeyStatus                          = "status"
	AppleAdsExtraKeyAudienceUserType                = "audience_user_type"
	AppleAdsAudienceUserTypeAll                     = "ALL_USERS"
	AppleAdsAudienceUserTypeNew                     = "NEW_USERS"
	AppleAdsAudienceUserTypeOtherApps               = "OTHER_APP_USERS"
	AppleAdsAudienceUserTypeReturning               = "RETURNING_USERS"
	AppleAdsNegativeKeywordMatchTypeExact           = "EXACT"
	AppleAdsNegativeKeywordMatchTypeBroad           = "BROAD"

	AdsSyncCampaignPageSize                   = 200
	AdsSyncKeywordPageSize                    = 500
	AdsSearchTermSyncPageSize                 = 1000
	AdsSearchTermSyncContextKey               = "ads_search_term_sync"
	AdsSearchTermRawRequestTypeSearchTerms    = "search_terms"
	AdsSearchTermRawRequestTypeReportList     = "impression_share_report_list"
	AdsSearchTermRawRequestTypeReportCreate   = "impression_share_report_create"
	AdsSearchTermRawRequestTypeReportDetail   = "impression_share_report_detail"
	AdsSearchTermRawRequestTypeReportDownload = "impression_share_report_download"
	AdsSearchTermRowIDSeparator               = "\x00"
)

// Apple Ads 只读查询重试配置：用于 adgroups/query 等列表接口遇到短暂平台错误时的有限重试。
const (
	// ASAReadRequestRetryAttempts 限制 Apple Ads 只读查询遇到临时网络错误时的最大尝试次数（含首次请求）。
	ASAReadRequestRetryAttempts = 3
	// ASAReadRequestRetryBaseSeconds 设置 Apple Ads 只读查询重试的指数退避起始秒数。
	ASAReadRequestRetryBaseSeconds = 2
	// ASAReadRequestRetryMaxWaitSeconds 限制 Apple Ads 只读查询单次重试等待时间，避免任务长时间阻塞。
	ASAReadRequestRetryMaxWaitSeconds = 15
	// ASAReadRequestRetryAfterHeader 是 Apple Ads 临时错误响应中声明重试等待时间的响应头。
	ASAReadRequestRetryAfterHeader = "Retry-After"
)

// Apple Ads token 请求重试配置：用于 429/503 的有限重试，避免认证端短暂过载直接导致花费同步失败。
const (
	// ASATokenRequestRetryAttempts 是 token 请求遇到 503/429 时的最大尝试次数（含首次）。
	ASATokenRequestRetryAttempts = 3
	// ASATokenRequestRetryBaseSeconds 是缺失 Retry-After 时的指数退避基数（秒）。
	ASATokenRequestRetryBaseSeconds = 2
	// ASATokenRequestRetryMaxWaitSeconds 是单次重试等待时间的上限（秒）。
	ASATokenRequestRetryMaxWaitSeconds = 30
	// ASATokenRetryAfterHeader 是限流响应中声明重试等待时间的响应头。
	ASATokenRetryAfterHeader = "Retry-After"
)
