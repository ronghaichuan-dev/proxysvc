package apple

import "encoding/json"

// Request 是中心 -> agent 的统一请求信封。
// Payload 为 JSON 序列化的调用参数, 具体类型由 Method 决定。
type Request struct {
	Method string `json:"method"`
	// CompanyId 必填且必须等于目标 agent 本机的 COMPANY_ID; agent 入口强校验。
	CompanyId int `json:"company_id"`
	// IdempotencyKey 用于写操作去重, 断线重连重放不会重复创建广告实体。读操作可留空。
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// AccountRef 是非敏感账号标识, 中心只传此字段, agent 按它从本地凭证存储加载凭证。
	AccountRef *AccountRef `json:"account_ref,omitempty"`
	// Payload 是方法参数结构体的 JSON 表示。
	Payload json.RawMessage `json:"payload,omitempty"`
}

// AccountRef 只含非敏感标识, 供 agent 按 LocalKey 从本地 CredentialStore 加载凭证。
// 中心永不持有 private_key; 三类 Apple 私钥按 Purpose 分开存储, 禁止复用同一把钥匙。
type AccountRef struct {
	AccountId   int64  `json:"account_id,omitempty"`    // 中心账号主键(如可用)
	OrgId       string `json:"org_id,omitempty"`        // Apple 组织ID
	AdAccountId string `json:"ad_account_id,omitempty"` // Platform API 广告账户ID
	KeyId       string `json:"key_id,omitempty"`        // Apple 密钥ID(非敏感)
	TeamId      string `json:"team_id,omitempty"`       // 团队ID(非敏感)
	ClientId    string `json:"client_id,omitempty"`     // 客户端ID(非敏感)
	// Purpose 区分 Apple Ads / App Store Connect / StoreKit 三类私钥。
	Purpose string `json:"purpose,omitempty"`
}

// CredentialSummary 是 GetAccount 返回的非敏感摘要, 绝不含 private_key。
type CredentialSummary struct {
	Ref        *AccountRef `json:"ref,omitempty"`
	Configured bool        `json:"configured"`
	UpdatedAt  string      `json:"updated_at,omitempty"`
}

// Response 是 agent -> 中心的统一响应信封。
type Response struct {
	// Code 非空表示业务错误; 为空表示成功。
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
	Platform   string `json:"platform,omitempty"`
	RawCode    string `json:"raw_code,omitempty"`
	RawMessage string `json:"raw_message,omitempty"`
	// Payload 为成功结果的 JSON; 无返回值方法(如 Pause)留空。
	Payload json.RawMessage `json:"payload,omitempty"`
	// RawRecords 回传适配器记录的第三方原始请求, 供 remote 侧回放 RawRequestRecorder 回调。
	RawRecords []RawRecord `json:"raw_records,omitempty"`
}

// RawRecord 是 adapter.RawRequestRecord 的传输镜像, 避免在契约包引入 adapter 依赖。
// 字段与 adapter.RawRequestRecord 一一对应, remote 侧做显式转换。
type RawRecord struct {
	RequestType     string              `json:"request_type"`
	Method          string              `json:"method"`
	URL             string              `json:"url"`
	RequestBody     []byte              `json:"request_body,omitempty"`
	ResponseStatus  int                 `json:"response_status"`
	ResponseHeaders map[string][]string `json:"response_headers,omitempty"`
	ResponseBody    []byte              `json:"response_body,omitempty"`
	Error           string              `json:"error,omitempty"`
	StartDate       string              `json:"start_date,omitempty"`
	EndDate         string              `json:"end_date,omitempty"`
	CountryOrRegion string              `json:"country_or_region,omitempty"`
}
