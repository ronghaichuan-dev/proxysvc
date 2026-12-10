package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// --- 状态常量 ---
const (
	StatusActive  = "ACTIVE"  // 活跃
	StatusPaused  = "PAUSED"  // 暂停
	StatusDeleted = "DELETED" // 已删除
)

// --- 列表查询选项与结果 ---

// ListOptions 列表查询选项
type ListOptions struct {
	Page                        int                // 页码
	PageSize                    int                // 每页数量
	Status                      string             // 状态筛选: ACTIVE / PAUSED / ALL
	AppId                       string             // 应用ID，仅支持按应用筛选的平台会下推至第三方接口
	CountriesOrRegions          []string           // 投放国家/地区，仅支持按地区生成报表的平台使用
	ImpressionShareCountries    []string           // Apple 市场份额报告的完整国家范围，允许主搜索词按单国家查询而共用一份报告
	StartDate                   string             // 报表开始日期 YYYY-MM-DD
	EndDate                     string             // 报表结束日期 YYYY-MM-DD
	SkipImpressionShare         bool               // 是否跳过 Apple 搜索词市场份额和排名报表
	WaitForImpressionShare      bool               // 是否等待 Apple 市场份额自定义报表完成
	IncludeAdGroupReportingMeta bool               // 是否补充广告组报表汇总指标
	RawRequestRecorder          RawRequestRecorder // 可选的第三方原始请求记录回调
}

// RawRequestRecord 描述广告平台一次请求及其响应原文，用于排查报表接口和数据落库问题。
type RawRequestRecord struct {
	RequestType     string
	Method          string
	URL             string
	RequestBody     []byte
	ResponseStatus  int
	ResponseHeaders map[string][]string
	ResponseBody    []byte
	Error           string
	StartDate       string
	EndDate         string
	CountryOrRegion string
}

// RawRequestRecorder 接收一次广告平台原始请求记录；回调失败不应影响平台请求本身。
type RawRequestRecorder func(ctx context.Context, record RawRequestRecord)

// ListResult 分页列表结果
type ListResult[T any] struct {
	Items []*T // 数据列表
	Total int  // 总数
}

// TikTokApp TikTok 广告账户下的平台应用
type TikTokApp struct {
	AppId   string `json:"app_id"`
	AppName string `json:"app_name"`
}

// AppleAdAccountOption 描述 Apple Ads Platform API ACL 返回的可访问广告账户。
type AppleAdAccountOption struct {
	Id           string   `json:"id"`
	Name         string   `json:"name"`
	OrgId        string   `json:"org_id"`
	Roles        []string `json:"roles,omitempty"`
	Currency     string   `json:"currency,omitempty"`
	Timezone     string   `json:"timezone,omitempty"`
	PaymentModel string   `json:"payment_model,omitempty"`
}

// AppleAdAccountLister 是 Apple Ads 账号发现能力，供账号管理页面同步广告账户 ID。
type AppleAdAccountLister interface {
	ListAppleAdAccounts(ctx context.Context, accountInfo string, companyId int) ([]*AppleAdAccountOption, error)
}

// AppleAdsAdAccountPaymentModelResolver 是 Apple Ads 广告账户付款模式查询能力，供账号管理页面同步账号信息时读取付款模式。
// 付款模式由组织继承到广告账户，直接读取 ad-accounts/{id} 可避免 orgs/{orgId} 在代投放场景返回 403。
type AppleAdsAdAccountPaymentModelResolver interface {
	GetAdAccountPaymentModel(ctx context.Context, accountInfo string, companyId int, adAccountId string) (string, error)
}

// AppleAdsSharedBudget 描述 Apple Ads Platform API 返回的预算订单选项。
// 本次新增：供广告系列弹窗在选择预算订单结算时展示可分配的预算订单，并自动携带发票明细。
type AppleAdsSharedBudget struct {
	Id            int64          `json:"id"`
	Name          string         `json:"name"`
	Amount        string         `json:"amount"`
	Currency      string         `json:"currency"`
	StartTime     string         `json:"start_time"`
	EndTime       string         `json:"end_time"`
	SystemStatus  string         `json:"system_status"`
	InvoiceDetail map[string]any `json:"invoice_detail,omitempty"`
}

// AppleAdsSharedBudgetLister 是 Apple Ads 预算订单查询能力，供广告系列创建/编辑弹窗选择预算订单。
type AppleAdsSharedBudgetLister interface {
	ListSharedBudgets(ctx context.Context, accountInfo string, companyId int, adAccountId string) ([]*AppleAdsSharedBudget, error)
}

// --- AdPlatformAdapter Interface ---
type AdPlatformAdapter interface {
	// Campaigns
	ListCampaigns(ctx context.Context, accountInfo string, companyId int, opts ListOptions) (*ListResult[Campaign], error)
	GetCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) (*Campaign, error)
	CreateCampaign(ctx context.Context, accountInfo string, companyId int, req CreateCampaignReq) (*Campaign, error)
	UpdateCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string, req UpdateCampaignReq) (*Campaign, error)
	PauseCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) error
	ResumeCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) error
	DeleteCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) error

	// AdGroups
	ListAdGroups(ctx context.Context, accountInfo string, companyId int, campaignId string, opts ListOptions) (*ListResult[AdGroup], error)
	GetAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) (*AdGroup, error)
	CreateAdGroup(ctx context.Context, accountInfo string, companyId int, campaignId string, req CreateAdGroupReq) (*AdGroup, error)
	UpdateAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string, req UpdateAdGroupReq) (*AdGroup, error)
	PauseAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) error
	ResumeAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) error
	DeleteAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) error

	// Ads
	ListAds(ctx context.Context, accountInfo string, companyId int, adGroupId string, opts ListOptions) (*ListResult[Ad], error)
	GetAd(ctx context.Context, accountInfo string, companyId int, adId string) (*Ad, error)
	CreateAd(ctx context.Context, accountInfo string, companyId int, adGroupId string, req CreateAdReq) (*Ad, error)
	UpdateAd(ctx context.Context, accountInfo string, companyId int, adId string, req UpdateAdReq) (*Ad, error)
	PauseAd(ctx context.Context, accountInfo string, companyId int, adId string) error
	ResumeAd(ctx context.Context, accountInfo string, companyId int, adId string) error
	DeleteAd(ctx context.Context, accountInfo string, companyId int, adId string) error

	// Keywords
	ListKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, opts ListOptions) (*ListResult[Keyword], error)
	GetKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) (*Keyword, error)
	CreateKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, req CreateKeywordReq) (*Keyword, error)
	UpdateKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string, req UpdateKeywordReq) (*Keyword, error)
	PauseKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error
	ResumeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error
	DeleteKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error

	// Cost data
	FetchCostData(ctx context.Context, accountInfo string, companyId int, startDate, endDate, timezone string, opts CostFetchOptions) ([]*CostRecord, error)
}

// BatchKeywordCreator 是平台批量创建普通关键词的可选能力，未实现的平台继续使用 CreateKeyword 逐条创建。
type BatchKeywordCreator interface {
	CreateKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, reqs []CreateKeywordReq) ([]*Keyword, error)
}

// BatchNegativeKeywordCreator 是平台批量创建否定关键词的可选能力，避免将一次批量设置拆成多次单条请求。
type BatchNegativeKeywordCreator interface {
	CreateNegativeKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, reqs []CreateKeywordReq) ([]*Keyword, error)
}

// AppleCreative 描述 Apple Ads 创建 Creative 后返回的创意信息。
type AppleCreative struct {
	CreativeId    int64          `json:"creative_id"`
	AdamId        int64          `json:"adam_id"`
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	ProductPageId string         `json:"product_page_id,omitempty"`
	State         string         `json:"state,omitempty"`
	RawData       map[string]any `json:"raw_data,omitempty"`
}

// AppleCreativeCreator 是 Apple Ads 创建默认产品页面或自定产品页面 Creative 的可选能力。
type AppleCreativeCreator interface {
	CreateAppleCreative(ctx context.Context, accountInfo string, companyId int, adamId string, name string, creativeType string, productPageId string) (*AppleCreative, error)
}

// AppleCreativeFinder 是 Apple Ads 查询已有 Creative 的可选能力，用于跨请求恢复部分成功的创建流程。
type AppleCreativeFinder interface {
	FindAppleCreative(ctx context.Context, accountInfo string, companyId int, adamId string, creativeType string, productPageId string) (*AppleCreative, error)
}

// KeywordStatusUpdate 描述一次关键词状态变更，平台适配器可将同一广告组的多条变更合并提交。
type KeywordStatusUpdate struct {
	KeywordId string `json:"keyword_id"` // 平台关键词ID
	Status    string `json:"status"`     // ACTIVE / PAUSED
}

// BatchKeywordStatusUpdater 是平台批量更新普通关键词状态的可选能力，未实现的平台继续逐条更新。
type BatchKeywordStatusUpdater interface {
	UpdateKeywordStatuses(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, updates []KeywordStatusUpdate) error
}

// KeywordBidUpdate 描述一次普通关键词出价变更，平台适配器可将同一广告组的多条变更合并提交。
type KeywordBidUpdate struct {
	KeywordId string `json:"keyword_id"` // 平台关键词ID
	BidAmount int64  `json:"bid_amount"` // 出价金额(分)
}

// BatchKeywordBidUpdater 是平台批量更新普通关键词出价的可选能力，未实现的平台不应调用批量接口。
type BatchKeywordBidUpdater interface {
	UpdateKeywordBids(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, updates []KeywordBidUpdate) error
}

// NegativeKeywordUpdater 是平台对否定关键词独立生命周期的可选能力。
// Apple Ads 的否定关键词不是 targeting keyword，不能复用普通关键词接口。
type NegativeKeywordUpdater interface {
	UpdateNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string, req UpdateKeywordReq) (*Keyword, error)
	PauseNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error
	ResumeNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error
	DeleteNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error
}

type CampaignNegativeKeywordLister interface {
	ListCampaignNegativeKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, opts ListOptions) (*ListResult[Keyword], error)
}

// --- 统一模型 ---

// Campaign 广告系列统一模型
type Campaign struct {
	PlatformId                  string   `json:"platform_id"`
	AppId                       string   `json:"app_id"`                         // 应用ID（ASA 为 AdamID）
	CountriesOrRegions          []string `json:"countries_or_regions"`           // 投放国家/地区代码
	SupplySources               []string `json:"supply_sources"`                 // 广告位置代码（ASA 使用）
	Name                        string   `json:"name"`                           // 广告系列名称
	Status                      string   `json:"status"`                         // 状态: ACTIVE / PAUSED / DELETED
	BudgetAmount                int64    `json:"budget_amount"`                  // 总预算金额(分)
	DailyBudgetAmount           int64    `json:"daily_budget_amount"`            // 日预算金额(分)
	BudgetType                  string   `json:"budget_type"`                    // 预算类型: DAILY(日预算) / LIFETIME(总预算)
	AvgCpmAmount                int64    `json:"avg_cpm_amount"`                 // 平均每千次展示付费(分)
	AvgCpmCurrency              string   `json:"avg_cpm_currency"`               // 平均每千次展示付费币种
	StartDate                   string   `json:"start_date"`                     // 开始日期 YYYY-MM-DD
	EndDate                     string   `json:"end_date"`                       // 结束日期 YYYY-MM-DD
	BiddingStrategy             string   `json:"bidding_strategy"`               // 广告系列出价策略
	TargetCpaAmount             int64    `json:"target_cpa_amount"`              // 目标每次转化费用(分)
	Network                     string   `json:"network"`                        // 广告平台标识: asa / facebook / google / tiktok
	RawData                     []byte   `json:"raw_data"`                       // 平台特有的原始数据
	NegativeKeywordCreateFailed bool     `json:"negative_keyword_create_failed"` // 广告系列已创建但否定关键词创建失败
}

// AdGroup 广告组统一模型
type AdGroup struct {
	PlatformId      string         `json:"platform_id"`       // 平台侧广告组ID
	CampaignId      string         `json:"campaign_id"`       // 所属广告系列ID
	Name            string         `json:"name"`              // 广告组名称
	Status          string         `json:"status"`            // 状态: ACTIVE / PAUSED / DELETED
	BidAmount       int64          `json:"bid_amount"`        // 出价金额(分)
	BidType         string         `json:"bid_type"`          // 出价类型: CPC / CPM / CPA
	AvgCpmAmount    int64          `json:"avg_cpm_amount"`    // 平均每千次展示付费(分)
	AvgCpmCurrency  string         `json:"avg_cpm_currency"`  // 平均每千次展示付费币种
	TargetCpaAmount int64          `json:"target_cpa_amount"` // 每次转化费用上限(分)
	TargetCountry   []string       `json:"target_country"`    // 目标国家/地区列表
	Network         string         `json:"network"`           // 广告平台标识
	RawData         map[string]any `json:"raw_data"`          // 平台特有的原始数据
}

// Ad 广告统一模型
type Ad struct {
	PlatformId   string         `json:"platform_id"`   // 平台侧广告ID
	AdGroupId    string         `json:"ad_group_id"`   // 所属广告组ID
	Name         string         `json:"name"`          // 广告名称
	Status       string         `json:"status"`        // 状态: ACTIVE / PAUSED / DELETED
	CreativeId   int64          `json:"creative_id"`   // 素材ID（如 ASA creativeId）
	CreativeType string         `json:"creative_type"` // 素材类型: IMAGE / VIDEO / TEXT
	Network      string         `json:"network"`       // 广告平台标识
	RawData      map[string]any `json:"raw_data"`      // 平台特有的原始数据
}

// Keyword 关键词统一模型
type Keyword struct {
	PlatformId string         `json:"platform_id"` // 平台侧关键词ID
	CampaignId string         `json:"campaign_id"` // 所属广告系列ID
	AdGroupId  string         `json:"ad_group_id"` // 所属广告组ID
	Text       string         `json:"text"`        // 关键词文本
	MatchType  string         `json:"match_type"`  // EXACT / BROAD
	BidAmount  int64          `json:"bid_amount"`  // 出价金额(分)
	Status     string         `json:"status"`      // 状态: ACTIVE / PAUSED / DELETED
	Negative   bool           `json:"negative"`    // 是否否定关键词
	Network    string         `json:"network"`     // 广告平台标识
	RawData    map[string]any `json:"raw_data"`    // 平台特有的原始数据
}

// SearchTerm 搜索词统一模型（只读）
type SearchTerm struct {
	PlatformId                string         `json:"platform_id"`                  // 平台侧搜索词唯一键（可组合）
	CampaignId                string         `json:"campaign_id"`                  // 所属广告系列ID
	AdGroupId                 string         `json:"ad_group_id"`                  // 所属广告组ID
	ReportDate                string         `json:"report_date"`                  // 指标统计日期 YYYY-MM-DD
	Text                      string         `json:"text"`                         // 搜索词
	Source                    string         `json:"source"`                       // AUTO / TARGETED
	MatchedKeyword            string         `json:"matched_keyword"`              // 触发关键词
	MatchedKeywordId          string         `json:"matched_keyword_id"`           // 触发关键词平台ID
	MatchedKeywordStatus      string         `json:"matched_keyword_status"`       // 触发关键词状态
	MatchedKeywordBidAmount   int64          `json:"matched_keyword_bid_amount"`   // 触发关键词出价(分)
	MatchedKeywordBidCurrency string         `json:"matched_keyword_bid_currency"` // 触发关键词出价币种
	MatchType                 string         `json:"match_type"`                   // EXACT / BROAD / AUTO
	AdGroupName               string         `json:"adgroup_name"`                 // 所属广告组名称
	CountryOrRegion           string         `json:"country_or_region"`            // 投放国家/地区代码
	SearchPopularity          int            `json:"search_popularity"`            // 搜索热度（1-5）
	Impressions               int64          `json:"impressions"`                  // 展示
	Taps                      int64          `json:"taps"`                         // 点击
	Installs                  int64          `json:"installs"`                     // 安装
	SpendAmount               int64          `json:"spend_amount"`                 // 花费(分)
	Currency                  string         `json:"currency"`                     // 币种
	ImpressionShare           string         `json:"impression_share"`             // 市场份额报告原始值
	ReportDownloadURL         string         `json:"report_download_url"`          // Apple 市场份额自定义报告下载链接
	Rank                      string         `json:"rank"`                         // 搜索词市场份额排名
	Network                   string         `json:"network"`                      // 广告平台标识
	RawData                   map[string]any `json:"raw_data"`                     // 平台特有的原始数据
}

// CostFetchOptions 广告花费拉取选项
type CostFetchOptions struct {
	AppId                    string   `json:"app_id"`                     // 应用ID
	AccountId                int64    `json:"account_id"`                 // 广告账号ID，用于按账号过滤本地广告实体
	ReportLevel              string   `json:"report_level"`               // 只拉取指定报表粒度
	CampaignId               string   `json:"campaign_id"`                // 按平台广告系列ID筛选
	CampaignIDs              []string `json:"campaign_ids,omitempty"`     // 按 app 过滤的本地广告系列ID集合，由中心查库后传入；proxy-svc 不查库
	AdGroupId                string   `json:"adgroup_id"`                 // 按平台广告组ID筛选
	DisableReportConcurrency bool     `json:"disable_report_concurrency"` // 禁止 Apple Ads 三层花费报表并发执行
}

// CostRecord 广告花费记录
type CostRecord struct {
	AppId           string            `json:"app_id"`           // 应用ID；Apple账号级花费报表用于还原记录归属应用
	Date            string            `json:"date"`             // 日期 YYYY-MM-DD
	CampaignId      string            `json:"campaign_id"`      // 广告系列ID
	AdGroupId       string            `json:"adgroup_id"`       // 广告组ID
	AdId            string            `json:"ad_id"`            // 广告ID
	KeywordId       string            `json:"keyword_id"`       // 关键词ID
	Country         string            `json:"country"`          // 国家代码
	Impressions     int64             `json:"impressions"`      // 展示数
	Clicks          int64             `json:"clicks"`           // 点击数
	InstallCount    int64             `json:"install_count"`    // 广告平台安装数，ASA 为 totalInstalls
	AvgCpt          int64             `json:"avg_cpt"`          // 平均每次点击成本(原始币种分)，ASA 为 avgCPT
	AvgCpi          int64             `json:"avg_cpi"`          // 平均每次安装成本(原始币种分)，ASA 为 totalAvgCPI
	TapInstallRate  float64           `json:"tap_install_rate"` // 点击转化率，ASA 为 tapInstallRate
	Cost            int64             `json:"cost"`             // 花费(分)
	Currency        string            `json:"currency"`         // 货币代码
	ReportLevel     string            `json:"report_level"`     // 成本报表粒度: campaign/adgroup/ad/keyword
	PlatformMetrics map[string]string `json:"platform_metrics"` // 平台扩展指标，保留 TikTok 等平台的转化和素材指标
}

// CostReport 花费报告接口响应及其解析后的明细。
// Records 用于写入广告花费明细，RawJSON 用于保存平台接口原始响应。
type CostReport struct {
	ReportKey string          `json:"report_key"` // 报告接口及分页标识
	AppId     string          `json:"app_id"`     // 报告所属应用；账号级 Apple 报告按应用拆分后填写
	RawJSON   json.RawMessage `json:"raw_json"`   // 平台接口返回的原始 JSON
	Records   []*CostRecord   `json:"records"`    // 从原始响应解析出的明细
}

// CostDataRawFetcher 可选的原始花费报告获取能力。
// 未实现该接口的旧适配器仍可通过 FetchCostData 提供明细同步能力。
type CostDataRawFetcher interface {
	FetchCostDataWithRaw(ctx context.Context, accountInfo string, companyId int, startDate, endDate, timezone string, opts CostFetchOptions) ([]*CostReport, error)
}

// CampaignChartFetchOptions 广告系列图表按粒度和拆分维度拉取 Apple Ads 原始指标的选项。
type CampaignChartFetchOptions struct {
	CampaignId  string `json:"campaign_id"`
	Dimension   string `json:"dimension"`
	Granularity string `json:"granularity"`
}

// CampaignChartRecord 广告系列图表的一条平台原始指标记录，StatTime 统一使用 UTC 格式。
type CampaignChartRecord struct {
	CampaignId       string  `json:"campaign_id"`
	AdGroupId        string  `json:"adgroup_id"`
	StatTime         string  `json:"stat_time"`
	DimensionValue   string  `json:"dimension_value"`
	Impressions      int64   `json:"impressions"`
	Clicks           int64   `json:"clicks"`
	InstallCount     int64   `json:"install_count"`
	TapInstalls      int64   `json:"tap_installs"`
	ViewInstalls     int64   `json:"view_installs"`
	TapPreOrders     int64   `json:"tap_preorders_placed"`
	ViewPreOrders    int64   `json:"view_preorders_placed"`
	TotalPreOrders   int64   `json:"total_preorders_placed"`
	AvgCpm           int64   `json:"avg_cpm"`
	AvgCpt           int64   `json:"avg_cpt"`
	AvgCpi           int64   `json:"avg_cpi"`
	TapInstallCpi    int64   `json:"tap_install_cpi"`
	TotalInstallRate float64 `json:"total_install_rate"`
	TapInstallRate   float64 `json:"tap_install_rate"`
	Cost             int64   `json:"cost"`
	Currency         string  `json:"currency"`
}

// CampaignChartDataFetcher 广告平台可选的图表报表拉取能力。
type CampaignChartDataFetcher interface {
	FetchCampaignChartData(ctx context.Context, accountInfo string, companyId int, startDate, endDate, timezone string, opts CampaignChartFetchOptions) ([]*CampaignChartRecord, error)
}

// TikTokAudience TikTok 广告受众统一数据模型。
type TikTokAudience struct {
	AudienceId   string         `json:"audience_id"`
	Name         string         `json:"name"`
	AudienceType string         `json:"audience_type"`
	Status       string         `json:"status"`
	Size         int64          `json:"size"`
	RawData      map[string]any `json:"raw_data"`
}

// TikTokAudienceManager TikTok 受众管理可选能力。
type TikTokAudienceManager interface {
	ListTikTokAudiences(ctx context.Context, accountInfo string, companyId int, page, pageSize int) (*ListResult[TikTokAudience], error)
	CreateTikTokAudience(ctx context.Context, accountInfo string, companyId int, name, audienceType string, extra map[string]any) (*TikTokAudience, error)
	DeleteTikTokAudience(ctx context.Context, accountInfo string, companyId int, audienceID string) error
	ApplyTikTokAudience(ctx context.Context, accountInfo string, companyId int, audienceID string, adGroupIDs []string, include bool, disconnect bool) error
}

// --- 请求结构体 ---

// CreateCampaignReq 创建广告系列请求
type CreateCampaignReq struct {
	Name         string         `json:"name"`          // 广告系列名称
	AppId        string         `json:"app_id"`        // 应用ID（ASA 为 AdamID）
	BudgetAmount int64          `json:"budget_amount"` // 预算金额(分)
	BudgetType   string         `json:"budget_type"`   // 预算类型: DAILY / LIFETIME
	StartDate    string         `json:"start_date"`    // 开始日期 YYYY-MM-DD
	EndDate      string         `json:"end_date"`      // 结束日期 YYYY-MM-DD
	Extra        map[string]any `json:"extra"`         // 平台特有参数
}

// UpdateCampaignReq 更新广告系列请求（nil 表示不更新）
type UpdateCampaignReq struct {
	Name         *string        `json:"name"`          // 广告系列名称
	BudgetAmount *int64         `json:"budget_amount"` // 预算金额(分)
	BudgetType   *string        `json:"budget_type"`   // 预算类型: DAILY / LIFETIME
	EndDate      *string        `json:"end_date"`      // 结束日期 YYYY-MM-DD
	Currency     string         `json:"currency"`      // 已有广告系列的实际币种，缺省时由账号配置回退
	Extra        map[string]any `json:"extra"`         // 平台特有参数
}

// CreateAdGroupReq 创建广告组请求
type CreateAdGroupReq struct {
	Name            string         `json:"name"`              // 广告组名称
	BidAmount       int64          `json:"bid_amount"`        // 出价金额(分)
	BidType         string         `json:"bid_type"`          // 出价类型: CPC / CPM / CPA
	TargetCpaAmount int64          `json:"target_cpa_amount"` // 每次转化费用上限(分)
	TargetCountry   []string       `json:"target_country"`    // 目标国家/地区列表
	Extra           map[string]any `json:"extra"`             // 平台特有参数
}

// UpdateAdGroupReq 更新广告组请求（nil 表示不更新）
type UpdateAdGroupReq struct {
	Name            *string        `json:"name"`              // 广告组名称
	BidAmount       *int64         `json:"bid_amount"`        // 出价金额(分)
	BidType         *string        `json:"bid_type"`          // 出价类型: CPC / CPM / CPA
	TargetCpaAmount *int64         `json:"target_cpa_amount"` // 每次转化费用上限(分)
	TargetCountry   []string       `json:"target_country"`    // 目标国家/地区列表
	Extra           map[string]any `json:"extra"`             // 平台特有参数
}

// CreateAdReq 创建广告请求
type CreateAdReq struct {
	Name         string         `json:"name"`          // 广告名称
	CreativeId   int64          `json:"creative_id"`   // 素材ID（如 ASA creativeId）
	Status       string         `json:"status"`        // 状态
	CreativeType string         `json:"creative_type"` // 素材类型: IMAGE / VIDEO / TEXT
	Extra        map[string]any `json:"extra"`         // 平台特有参数
}

// UpdateAdReq 更新广告请求（nil 表示不更新）
type UpdateAdReq struct {
	Name  *string        `json:"name"`  // 广告名称
	Extra map[string]any `json:"extra"` // 平台特有参数
}

// CreateKeywordReq 创建关键词请求
type CreateKeywordReq struct {
	Text      string         `json:"text"`       // 关键词文本
	MatchType string         `json:"match_type"` // EXACT / BROAD
	BidAmount int64          `json:"bid_amount"` // 出价金额(分)
	Status    string         `json:"status"`     // ACTIVE / PAUSED
	Negative  bool           `json:"negative"`   // 是否否定关键词
	Extra     map[string]any `json:"extra"`      // 平台特有参数
}

// UpdateKeywordReq 更新关键词请求（nil 表示不更新）
type UpdateKeywordReq struct {
	Text      *string        `json:"text"`       // 关键词文本
	MatchType *string        `json:"match_type"` // EXACT / BROAD
	BidAmount *int64         `json:"bid_amount"` // 出价金额(分)
	Status    *string        `json:"status"`     // ACTIVE / PAUSED
	Extra     map[string]any `json:"extra"`      // 平台特有参数
}

// --- 错误类型 ---

// ErrNotSupported 平台不支持该操作
var ErrNotSupported = errors.New("operation not supported by this platform")

// AdPlatformError 广告平台错误
type AdPlatformError struct {
	Code       string // 错误码: RATE_LIMIT / AUTH_EXPIRED / NOT_FOUND / INVALID_PARAM / PLATFORM_ERROR
	Message    string // 错误描述
	Platform   string // 平台标识: asa / facebook / google / tiktok
	RawCode    string // 平台原始错误码
	RawMessage string // 平台原始错误信息
}

func (e *AdPlatformError) Error() string {
	return fmt.Sprintf("[%s] %s: %s (raw: %s %s)", e.Platform, e.Code, e.Message, e.RawCode, e.RawMessage)
}

// --- Registry ---
// NetworkMap maps system_account.account_type to network identifier
// Existing: 1=AppStore, 2=Google Play, 3=TikTok(store), 4=ASA, 5=Facebook
// New: 6=Google Ads, 7=TikTok Ads
var NetworkMap = map[int]string{
	1: "apple",
	2: "facebook",
	3: "google",
	4: "tiktok",
}

// 本次清理：移除中心服务遗留的适配器注册表变量，独立 proxy-svc 只通过
// NewDispatcher 注入单一 ASA 适配器，不再需要按平台名注册/查找。
