package consts

const (
	// ASAAdCostReportConcurrencyLimit 限制单进程内 Apple Ads 花费报表层级任务的并发数，避免多账号同步时瞬时请求过多。
	ASAAdCostReportConcurrencyLimit = 4
	// ASAAdCostReportRetryAttempts 限制 Apple Ads 花费报表响应体读取被截断时的最大重试次数。
	ASAAdCostReportRetryAttempts = 3
	// ASAAdCostReportRetryBaseSeconds 设置 Apple Ads 花费报表短暂读取失败的退避起始时间。
	ASAAdCostReportRetryBaseSeconds = 1
	// AdCostSyncTaskTimeoutMinutes 保留旧常量兼容已有引用；同步超时已下沉到单账户粒度。
	AppleAdsOrgTimezoneCacheKeyPrefix = "ads:apple:org-timezone:"
	AppleAdsOrgTimezoneCacheTTLHours  = 24
	// AdSyncRequestTimeoutSeconds 是广告花费和搜索词同步向广告平台发起单次请求的超时时间（2分钟）。
	AdSyncRequestTimeoutSeconds = 120
)

const (
	AdCostReportPathReports = "reports"

	// AppleAdsPlatformAPIBaseURL 是 Apple Ads Platform API 1.0 的正式请求地址。
	AppleAdsPlatformAPIBaseURL = "https://api.ads.apple.com/v1/"
	// AppleSearchAdsAudience 是 Apple Ads OAuth client_secret 的 JWT audience。
	AppleSearchAdsAudience = "https://appleid.apple.com"
	// AppleSearchAdsTokenURL 是 Apple Ads OAuth 换取 access_token 的地址。
	AppleSearchAdsTokenURL = "https://appleid.apple.com/auth/oauth2/token"
	// AppleSearchAdsScope 是 Apple Ads OAuth 申请的权限范围。
	AppleSearchAdsScope = "searchadsorg"
	// AppleAdsOrgPath 是 Apple Ads Platform API 查询组织信息的相对路径。
	// 注意：orgs/{orgId} 对 API 调用者所属组织有权限限制，代投放场景可能返回 403；付款模式改从广告账户详情读取。
	// AppleAdsAdAccountPath 是 Apple Ads Platform API 查询广告账户详情的相对路径。
	AppleAdsAdAccountPath = "ad-accounts"
	// AppleAdsAccountInfoKeyPaymentModel 是 Apple 账号信息中付款模式字段名。
	// AppleAdsAccountInfoKeyAdAccountID 是 Apple 账号信息中广告账户 ID 字段名。
	// AppleAdsPaymentModelLOC 是授信额度付款模式，只有该模式的组织才支持预算订单。
	// AppleAdsSharedBudgetsQueryPath 是 Apple Ads Platform API 查询预算订单的相对路径。
	AppleAdsSharedBudgetsQueryPath = "shared-budgets/query"
	// AppleAdsSharedBudgetStatusActive 是可分配给广告系列的预算订单状态。
	AppleAdsSharedBudgetStatusActive = "ACTIVE"
	// AppleAdsSharedBudgetsPageSize 是预算订单查询的单页条数。
	AppleAdsSharedBudgetsPageSize = 100
	// AppleAdsSharedBudgetsMaxPages 限制预算订单查询的最大页数，避免平台数据异常导致过量请求。
	AppleAdsSharedBudgetsMaxPages = 20
	// AppleAdsExtraKeySettlementType 是广告系列创建/编辑请求中结算方式的扩展字段名。
	AppleAdsExtraKeySettlementType = "settlement_type"
	// AppleAdsExtraKeySharedBudgetID 是广告系列创建/编辑请求中预算订单 ID 的扩展字段名。
	AppleAdsExtraKeySharedBudgetID = "shared_budget_id"
	// AppleAdsExtraKeyInvoiceDetail 是广告系列创建/编辑请求中发票明细的扩展字段名。
	AppleAdsExtraKeyInvoiceDetail = "invoice_detail"
	// AppleAdsSettlementTypeBudgetOrder 表示使用预算订单结算。
	AppleAdsSettlementTypeBudgetOrder = "BUDGET_ORDER"
	// AppleAdsSettlementTypeStandardBilling 表示使用标准账单结算。
	AppleAdsSettlementTypeStandardBilling = "STANDARD_BILLING"
)

const (
	AdCostTimezoneUTC  = "UTC"
	AdCostTimezoneORTZ = "ORTZ"
)
