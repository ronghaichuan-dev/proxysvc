package apple

import "encoding/json"

// Payload 是统一的参数载体。因为 Apple 适配器的参数组合很多( id + req + opts + batch ),
// 用单一结构承载可避免为 50+ 方法各定义一个 DTO; 只填当前方法需要的字段。
// 注意: 函数字段(如 ListOptions.RawRequestRecorder)不能 JSON 序列化, remote 侧必须置 nil,
// 并通过 Request 的 RawRecords 回传机制处理。
type Payload struct {
	// 通用资源 ID
	CampaignId  string `json:"campaign_id,omitempty"`
	AdGroupId   string `json:"ad_group_id,omitempty"`
	AdId        string `json:"ad_id,omitempty"`
	KeywordId   string `json:"keyword_id,omitempty"`
	AdAccountId string `json:"ad_account_id,omitempty"`
	AdamId      string `json:"adam_id,omitempty"`

	// Creative 相关
	Name          string `json:"name,omitempty"`
	CreativeType  string `json:"creative_type,omitempty"`
	ProductPageId string `json:"product_page_id,omitempty"`

	// 报表时间范围与时区
	StartDate string `json:"start_date,omitempty"`
	EndDate   string `json:"end_date,omitempty"`
	Timezone  string `json:"timezone,omitempty"`

	// AdServices 归因 token
	Token string `json:"token,omitempty"`

	// StoreKit 订阅状态。BundleId 是非敏感标识，由中心从 apps 表解析后传给 agent，
	// agent 本地凭证文件里不一定保存 bundle_id（原实现从中心 apps 表读取）。
	AppId         string `json:"app_id,omitempty"`
	BundleId      string `json:"bundle_id,omitempty"`
	TransactionId string `json:"transaction_id,omitempty"`
	Environment   string `json:"environment,omitempty"`

	// Req 是 Create/Update 请求结构体的 JSON(含 Extra map[string]any)。
	Req json.RawMessage `json:"req,omitempty"`
	// Opts 是 ListOptions/CostFetchOptions/CampaignChartFetchOptions 的 JSON(已剥离回调)。
	Opts json.RawMessage `json:"opts,omitempty"`
	// Reqs 是批量创建关键词的请求数组 JSON。
	Reqs json.RawMessage `json:"reqs,omitempty"`
	// Updates 是批量状态/出价更新的数组 JSON。
	Updates json.RawMessage `json:"updates,omitempty"`

	// AdAccountACL 是中心已获取的 Apple Ads 广告账户列表, 仅供时区解析复用,
	// 避免物理机再请求一次 /v1/acls。只含 ID/名称/组织/币种/时区等非敏感字段。
	AdAccountACL json.RawMessage `json:"ad_account_acl,omitempty"`

	// RecordRaw 指示 agent 记录第三方原始请求并随响应回传,
	// 用于 remote 侧回放 RawRequestRecorder 回调。
	RecordRaw bool `json:"record_raw,omitempty"`

	// AccountInfo 仅用于配置期凭证 CRUD(PutAccount): admin → proxy-svc 写入本地凭证。
	// 运行期所有方法一律为空, 中心只发 AccountRef。这是私钥唯一允许跨网的字段。
	AccountInfo string `json:"account_info,omitempty"`
	// CredentialConfigured 是 PutAccount 的回应标志。
	CredentialConfigured bool `json:"credential_configured,omitempty"`

	// KeyId/Secret 仅用于配置期 PutAgentKey：admin 生成的鉴权密钥在本机写入。
	KeyId  string `json:"key_id,omitempty"`
	Secret string `json:"secret,omitempty"`
}

// AttributionResult 是 GetAttributionInfo 的双返回值传输结构。
// Info 用 RawMessage 承载, 由 remote 侧解码为 api.AppleAttributionInfoResponse。
type AttributionResult struct {
	Info json.RawMessage `json:"info"`
	Raw  string          `json:"raw"`
}
