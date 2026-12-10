package consts

// Apple RPC 契约常量集中定义在此处，供 api/v1/apple 契约包与中心/代理两侧共同引用。
// 常量保持无类型字符串，可直接赋值给 apple.Method 类型字段，无需额外转换。
// 本文件只定义常量，不定义函数，避免 consts 包产生业务依赖。
const (
	// --- Apple Ads Platform V1: 核心 AdPlatformAdapter ---
	MethodListCampaigns  = "v1.ListCampaigns"
	MethodGetCampaign    = "v1.GetCampaign"
	MethodCreateCampaign = "v1.CreateCampaign"
	MethodUpdateCampaign = "v1.UpdateCampaign"
	MethodPauseCampaign  = "v1.PauseCampaign"
	MethodResumeCampaign = "v1.ResumeCampaign"
	MethodDeleteCampaign = "v1.DeleteCampaign"

	MethodListAdGroups  = "v1.ListAdGroups"
	MethodGetAdGroup    = "v1.GetAdGroup"
	MethodCreateAdGroup = "v1.CreateAdGroup"
	MethodUpdateAdGroup = "v1.UpdateAdGroup"
	MethodPauseAdGroup  = "v1.PauseAdGroup"
	MethodResumeAdGroup = "v1.ResumeAdGroup"
	MethodDeleteAdGroup = "v1.DeleteAdGroup"

	MethodListAds  = "v1.ListAds"
	MethodGetAd    = "v1.GetAd"
	MethodCreateAd = "v1.CreateAd"
	MethodUpdateAd = "v1.UpdateAd"
	MethodPauseAd  = "v1.PauseAd"
	MethodResumeAd = "v1.ResumeAd"
	MethodDeleteAd = "v1.DeleteAd"

	MethodListKeywords  = "v1.ListKeywords"
	MethodGetKeyword    = "v1.GetKeyword"
	MethodCreateKeyword = "v1.CreateKeyword"
	MethodUpdateKeyword = "v1.UpdateKeyword"
	MethodPauseKeyword  = "v1.PauseKeyword"
	MethodResumeKeyword = "v1.ResumeKeyword"
	MethodDeleteKeyword = "v1.DeleteKeyword"

	MethodFetchCostData = "v1.FetchCostData"

	// --- Apple Ads Platform V1: 可选能力 ---
	MethodListAppleAdAccounts      = "v1.ListAppleAdAccounts"
	MethodGetAdAccountPaymentModel = "v1.GetAdAccountPaymentModel"
	MethodListSharedBudgets        = "v1.ListSharedBudgets"
	MethodResolveOrganizationTZ    = "v1.ResolveOrganizationTimezone"
	MethodCreateKeywords           = "v1.CreateKeywords"
	MethodCreateNegativeKeywords   = "v1.CreateNegativeKeywords"
	MethodCreateAppleCreative      = "v1.CreateAppleCreative"
	MethodFindAppleCreative        = "v1.FindAppleCreative"
	MethodUpdateKeywordStatuses    = "v1.UpdateKeywordStatuses"
	MethodUpdateKeywordBids        = "v1.UpdateKeywordBids"
	MethodUpdateNegativeKeyword    = "v1.UpdateNegativeKeyword"
	MethodPauseNegativeKeyword     = "v1.PauseNegativeKeyword"
	MethodResumeNegativeKeyword    = "v1.ResumeNegativeKeyword"
	MethodDeleteNegativeKeyword    = "v1.DeleteNegativeKeyword"
	MethodListCampaignNegativeKwds = "v1.ListCampaignNegativeKeywords"
	MethodFetchCostDataWithRaw     = "v1.FetchCostDataWithRaw"
	MethodFetchCampaignChartData   = "v1.FetchCampaignChartData"
	MethodListSearchTerms          = "v1.ListSearchTerms"
	MethodListCampaignSearchTerms  = "v1.ListCampaignSearchTerms"

	// --- AdServices 归因 ---
	MethodGetAttributionInfo = "ads.GetAttributionInfo"

	// --- App Store Server (StoreKit) 订阅状态 ---
	MethodGetAllSubscriptionStatuses = "storekit.GetAllSubscriptionStatuses"

	// --- App Store Connect 自定产品页面 ---
	MethodListAppleCustomProductPages = "asc.ListAppleCustomProductPages"

	// --- App Store Connect 应用历史版本 ---
	MethodListAppStoreVersions = "asc.ListAppStoreVersions"

	// --- 管理面: proxy-svc 提供广告账户凭证的 CRUD, admin 服务调用 ---
	// PutAccount 把完整凭证写入 agent 本地存储(配置期, admin 调用)。
	MethodPutAccount = "admin.PutAccount"
	// GetAccount 读取凭证的非敏感摘要(不回传私钥)。
	MethodGetAccount = "admin.GetAccount"
	// DeleteAccount 删除本地凭证。
	MethodDeleteAccount = "admin.DeleteAccount"
	// ListAccounts 列出本地已配置的账号标识。
	MethodListAccounts = "admin.ListAccounts"
	// PutAgentKey 把 admin 生成的 HMAC keyId/secret 写入物理机本地密钥文件。
	// 不走 yaml：密钥只在生成时明文下发一次，由运维在本机写入。
	MethodPutAgentKey = "admin.PutAgentKey"
)

// AccountRef.Purpose 区分三类 Apple 私钥，agent 按 (companyId, accountId, purpose) 加载，禁止复用同一把钥匙。
const (
	PurposeAppleAds        = "apple_ads"
	PurposeAppStoreConnect = "app_store_connect"
	PurposeStoreKit        = "storekit"
)

// 错误码与 adapter.AdPlatformError.Code 保持一致，便于跨进程透传语义。
const (
	ErrAuthExpired  = "AUTH_EXPIRED"
	ErrNotFound     = "NOT_FOUND"
	ErrInvalidParam = "INVALID_PARAM"
	ErrNotSupported = "NOT_SUPPORTED"
	ErrInternal     = "INTERNAL"
	// ErrUnauthorized 是 agent 入口鉴权失败（签名缺失/非法/重放）的拒绝码。
	ErrUnauthorized = "UNAUTHORIZED"

	// ErrCompanyMismatch 是 agent 入口发现 companyId 与本机不符时的拒绝码。
	ErrCompanyMismatch = "COMPANY_MISMATCH"
)
