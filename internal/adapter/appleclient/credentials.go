// Package appleclient 是 Apple Ads 请求的纯 HTTP 客户端层，
// 只依赖 adapter / consts / logger 等无第三方组件依赖的基础包。
// 调用方注入 HTTPClientFactory，proxy-svc 注入直连实现，
// 从而让物理机二进制在编译期不链接中心的数据访问代码。
package appleclient

import (
	"encoding/json"

	"proxy-svc/internal/adapter"
)

// network 是 Apple Ads 在统一错误里的平台标识，与中心 asa 适配器的取值保持一致。
const network = "apple"

// Credentials 是 Apple Ads 账号凭证（对应中心 asaCredentials）。
// 私钥只在调用方内存与本机凭证文件中流转，本包不做任何持久化。
type Credentials struct {
	OrgID       string `json:"org_id"`
	AdAccountID string `json:"ad_account_id"`
	KeyID       string `json:"key_id"`
	TeamID      string `json:"team_id"`
	ClientID    string `json:"client_id"`
	Currency    string `json:"currency"`
	PrivateKey  string `json:"private_key"`
	CompanyID   int    `json:"company_id"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	OrgTimezone string `json:"org_timezone"`
}

// ParseCredentials 解析账号凭证 JSON。
// 本函数为新增的纯包实现，错误码与文案与中心 asa.parseCredentials 保持一致，保证委托后调用方无感。
func ParseCredentials(accountInfo string) (*Credentials, error) {
	var creds Credentials
	if err := json.Unmarshal([]byte(accountInfo), &creds); err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "AUTH_EXPIRED",
			Message:    "failed to parse accountInfo credentials",
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	return &creds, nil
}
