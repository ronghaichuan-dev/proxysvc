// Package contract 提供 Apple RPC 契约信封的构造、编解码与校验函数。
// 数据结构只定义在 api/v1/apple（请求/响应结构体），本包负责围绕这些结构体的行为。
package contract

import (
	"encoding/json"
	"fmt"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
)

// Marshal 把任意参数结构编码为 JSON。
func Marshal(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("contract: marshal payload: %w", err)
	}
	return b, nil
}

// Unmarshal 把 JSON 解码到目标结构；空输入直接返回 nil，保持旧行为。
func Unmarshal(raw json.RawMessage, out any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("contract: unmarshal payload: %w", err)
	}
	return nil
}

// NewRequest 构造请求信封并编码 payload。
// 运行期请求只带 AccountRef，绝不携带凭证；仅配置期 PutAccount 允许 AccountInfo 跨网写入。
func NewRequest(method Method, companyId int, ref *appleapi.AccountRef, payload *appleapi.Payload, idempotencyKey string) (*appleapi.Request, error) {
	raw, err := Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &appleapi.Request{
		Method:         string(method),
		CompanyId:      companyId,
		IdempotencyKey: idempotencyKey,
		AccountRef:     ref,
		Payload:        raw,
	}, nil
}

// DecodePayload 从请求信封解出统一参数载体。
func DecodePayload(req *appleapi.Request) (*appleapi.Payload, error) {
	var p appleapi.Payload
	if err := Unmarshal(req.Payload, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// OK 构造成功响应。
func OK(payload json.RawMessage) *appleapi.Response {
	return &appleapi.Response{Payload: payload}
}

// Fail 从错误构造失败响应。
func Fail(code, message, platform, rawCode, rawMessage string) *appleapi.Response {
	return &appleapi.Response{
		Code:       code,
		Message:    message,
		Platform:   platform,
		RawCode:    rawCode,
		RawMessage: rawMessage,
	}
}

// ValidateCompany 校验请求 companyId 必须等于本机固定值，不等则直接拒绝。
func ValidateCompany(req *appleapi.Request, localCompanyId int) *appleapi.Response {
	if req.CompanyId <= 0 || req.CompanyId != localCompanyId {
		return Fail(consts.ErrCompanyMismatch,
			fmt.Sprintf("company mismatch: request=%d local=%d", req.CompanyId, localCompanyId),
			"apple", "", "")
	}
	return nil
}

// LocalKey 生成 agent 本地凭证存储的键：companyId + purpose + 账号标识。
// StoreKit/ASC 私钥属于开发者账号，键第三段用 AccountId；Apple Ads 用 AdAccountId/OrgId。
func LocalKey(ref *appleapi.AccountRef, companyId int) string {
	if ref == nil {
		return ""
	}
	if ref.Purpose == consts.PurposeStoreKit || ref.Purpose == consts.PurposeAppStoreConnect {
		if ref.AccountId <= 0 {
			return ""
		}
		return fmt.Sprintf("%d|%s|%d", companyId, ref.Purpose, ref.AccountId)
	}
	id := ref.AdAccountId
	if id == "" {
		id = ref.OrgId
	}
	return fmt.Sprintf("%d|%s|%s", companyId, ref.Purpose, id)
}

// AllowsInlineCredentialFallback 判断账号发现类方法是否允许凭证加载失败时退回内联凭证。
func AllowsInlineCredentialFallback(method Method) bool {
	switch method {
	case consts.MethodListAppleAdAccounts, consts.MethodGetAdAccountPaymentModel, consts.MethodListSharedBudgets:
		return true
	default:
		return false
	}
}
