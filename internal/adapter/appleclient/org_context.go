package appleclient

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// orgContextKey 是包内私有的 context 键，用于标记单次 Apple Ads 请求使用组织级上下文。
// 官方规则：预算订单属于组织级资源，创建广告系列携带 sharedBudgets 时必须省略
// X-AP-Context（账户级上下文会返回 403 FORBIDDEN "User does not have required permissions"）。
type orgContextKey struct{}

// withAppleAdsOrgContext 返回一个携带"组织级上下文"标记的新 context。
// 仅用于单次请求，不修改原 context，避免污染同一 context 上的其他调用。
func withAppleAdsOrgContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, orgContextKey{}, true)
}

// isAppleAdsOrgContext 判断 context 是否被标记为组织级上下文请求。
func isAppleAdsOrgContext(ctx context.Context) bool {
	flag, _ := ctx.Value(orgContextKey{}).(bool)
	return flag
}

// requestNeedsAppleAdsOrgContext 判断请求是否为"携带预算订单分配的广告系列创建"。
// 条件：POST + campaigns 路径（Platform V1 归一化后）+ 请求体含非空 sharedBudgets 数组。
// 只有这一类请求需要组织级上下文，其余接口继续使用账户级 X-AP-Context。
func requestNeedsAppleAdsOrgContext(method, path string, body []byte) bool {
	if method != http.MethodPost || strings.TrimRight(path, "/") != "campaigns" || len(body) == 0 {
		return false
	}
	var payload struct {
		SharedBudgets []any `json:"sharedBudgets"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	return len(payload.SharedBudgets) > 0
}
