package appleclient

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// getAppleAdAccountDetail 通过 Platform API 查询指定广告账户详情，补齐 ACL 不返回的时区和币种信息。
// 本函数为 asa.getAppleAdAccountDetail 的纯包迁移版本，只走注入的 HTTP 执行器，不含缓存/数据库。
func (c *Client) getAppleAdAccountDetail(ctx context.Context, accountInfo string, adAccountID string) (*adapter.AppleAdAccountOption, error) {
	adAccountID = strings.TrimSpace(adAccountID)
	if adAccountID == "" {
		return nil, errors.New("Apple 广告账户 ID 为空")
	}
	creds, err := ParseCredentials(accountInfo)
	if err != nil {
		return nil, err
	}
	// 详情接口是广告账户范围接口，显式固定上下文，避免凭证未配置或多个账户时自动解析失败。
	detailCreds := *creds
	detailCreds.AdAccountID = adAccountID
	path := platformURL(consts.AppleAdsAdAccountPath + "/" + adAccountID)
	executor, err := c.factory.NewClient(ctx, &detailCreds, path)
	if err != nil {
		return nil, err
	}
	resp, err := executor.Do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, platformError("获取 Apple Ads 广告账户详情失败", resp)
	}
	var payload struct {
		Result struct {
			ID           int64  `json:"id"`
			Name         string `json:"name"`
			OrgID        int64  `json:"orgId"`
			Currency     string `json:"currency"`
			Timezone     string `json:"timezone"`
			PaymentModel string `json:"paymentModel"`
		} `json:"result"`
	}
	if err := jsonUnmarshal(resp.Body, &payload); err != nil {
		return nil, wrapErr("解析 Apple Ads 广告账户详情失败", err)
	}
	if payload.Result.ID <= 0 {
		return nil, errors.New("Apple Ads 广告账户详情缺少 ID adAccountId=" + adAccountID)
	}
	return &adapter.AppleAdAccountOption{
		Id:           strconv.FormatInt(payload.Result.ID, 10),
		Name:         strings.TrimSpace(payload.Result.Name),
		OrgId:        strconv.FormatInt(payload.Result.OrgID, 10),
		Currency:     strings.TrimSpace(payload.Result.Currency),
		Timezone:     strings.TrimSpace(payload.Result.Timezone),
		PaymentModel: strings.ToUpper(strings.TrimSpace(payload.Result.PaymentModel)),
	}, nil
}

// ListAppleAdAccounts 通过 Platform API ACL 查询当前凭证可访问的 Apple 广告账户。
// 本函数为 asa.ListAppleAdAccounts 的纯包迁移版本，返回结果与中心一致。
func (c *Client) ListAppleAdAccounts(ctx context.Context, accountInfo string, _ int) ([]*adapter.AppleAdAccountOption, error) {
	path := platformURL("acls")
	executor, _, err := c.newExecutor(ctx, accountInfo, path)
	if err != nil {
		return nil, err
	}
	resp, err := executor.Do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, platformError("获取 Apple Ads 广告账户列表失败", resp)
	}
	var payload struct {
		Result struct {
			ACLs []struct {
				AdAccount struct {
					ID       int64  `json:"id"`
					Name     string `json:"name"`
					OrgID    int64  `json:"orgId"`
					Currency string `json:"currency"`
					Timezone string `json:"timezone"`
				} `json:"adAccount"`
				Roles []string `json:"roles"`
			} `json:"acls"`
		} `json:"result"`
	}
	if err := jsonUnmarshal(resp.Body, &payload); err != nil {
		return nil, wrapErr("解析 Apple Ads 广告账户列表失败", err)
	}
	accounts := make([]*adapter.AppleAdAccountOption, 0, len(payload.Result.ACLs))
	for _, item := range payload.Result.ACLs {
		if item.AdAccount.ID <= 0 {
			continue
		}
		accounts = append(accounts, &adapter.AppleAdAccountOption{
			Id:       strconv.FormatInt(item.AdAccount.ID, 10),
			Name:     strings.TrimSpace(item.AdAccount.Name),
			OrgId:    strconv.FormatInt(item.AdAccount.OrgID, 10),
			Roles:    append([]string(nil), item.Roles...),
			Currency: strings.TrimSpace(item.AdAccount.Currency),
			Timezone: strings.TrimSpace(item.AdAccount.Timezone),
		})
	}
	return accounts, nil
}

// GetAdAccountPaymentModel 通过广告账户详情查询付款模式。
// orgs/{orgId} 在代投放场景可能返回 403，故改读广告账户详情。
func (c *Client) GetAdAccountPaymentModel(ctx context.Context, accountInfo string, _ int, adAccountID string) (string, error) {
	detail, err := c.getAppleAdAccountDetail(ctx, accountInfo, adAccountID)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(strings.TrimSpace(detail.PaymentModel)), nil
}

// ListSharedBudgets 查询当前广告账号可分配的预算订单，仅返回未删除且 ACTIVE 的订单。
// 本函数为 asa.ListSharedBudgets 的纯包迁移版本，保留分页与过滤逻辑。
func (c *Client) ListSharedBudgets(ctx context.Context, accountInfo string, _ int, adAccountID string) ([]*adapter.AppleAdsSharedBudget, error) {
	filters := []map[string]any{
		{"field": "deleted", "operator": "EQUALS", "value": false},
		{"field": "systemStatus", "operator": "EQUALS", "value": consts.AppleAdsSharedBudgetStatusActive},
	}
	if parsedID, err := strconv.ParseInt(strings.TrimSpace(adAccountID), 10, 64); err == nil && parsedID > 0 {
		filters = append(filters, map[string]any{"field": "adAccountIds", "operator": "EQUALS", "value": []int64{parsedID}})
	}
	items := make([]*adapter.AppleAdsSharedBudget, 0)
	for page := 0; page < consts.AppleAdsSharedBudgetsMaxPages; page++ {
		body := map[string]any{
			"filters": filters,
			"sorting": []map[string]any{{"field": "name", "order": "ASC"}},
			"pagination": map[string]any{
				"offset":          page * consts.AppleAdsSharedBudgetsPageSize,
				"pageSize":        consts.AppleAdsSharedBudgetsPageSize,
				"fetchTotalCount": true,
			},
		}
		var resp struct {
			Result     []map[string]any `json:"result"`
			Pagination struct {
				TotalCount int64 `json:"totalCount"`
			} `json:"pagination"`
		}
		if err := c.doJSON(ctx, accountInfo, http.MethodPost, consts.AppleAdsSharedBudgetsQueryPath, body, &resp); err != nil {
			return nil, wrapErr("ListSharedBudgets failed", err)
		}
		for _, raw := range resp.Result {
			items = append(items, mapSharedBudget(raw))
		}
		if len(resp.Result) < consts.AppleAdsSharedBudgetsPageSize {
			break
		}
		if resp.Pagination.TotalCount > 0 && int64((page+1)*consts.AppleAdsSharedBudgetsPageSize) >= resp.Pagination.TotalCount {
			break
		}
	}
	return items, nil
}

// mapSharedBudget 把 Platform API 返回的预算订单对象转换为适配器选项。
func mapSharedBudget(raw map[string]any) *adapter.AppleAdsSharedBudget {
	item := &adapter.AppleAdsSharedBudget{
		Id:           gconvInt64(raw["id"]),
		Name:         gconvString(raw["name"]),
		StartTime:    gconvString(raw["startTime"]),
		EndTime:      gconvString(raw["endTime"]),
		SystemStatus: gconvString(raw["systemStatus"]),
	}
	if value, ok := raw["value"].(map[string]any); ok {
		item.Amount = gconvString(value["amount"])
		item.Currency = gconvString(value["currency"])
	}
	if detail, ok := raw["invoiceDetail"].(map[string]any); ok {
		item.InvoiceDetail = cloneMap(detail)
	}
	return item
}

// validateTimezone 校验 Apple 返回的时区是可用于 Go 日期计算的 IANA 时区。
func validateTimezone(timezone string) error {
	timezone = strings.TrimSpace(timezone)
	if timezone == "" {
		return errors.New("Apple组织时区为空")
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return errors.New("Apple组织时区无效 timezone=" + timezone + ": " + err.Error())
	}
	return nil
}

// ResolveOrganizationTimezone 纯包版本：查询 Apple 组织实际时区。
// 直查广告账户详情/ACL，不依赖任何第三方缓存。
func (c *Client) ResolveOrganizationTimezone(ctx context.Context, accountInfo string, companyID int) (string, error) {
	return c.resolveOrganizationTimezone(ctx, accountInfo, companyID, nil)
}

// ResolveOrganizationTimezoneWithACL 与 ResolveOrganizationTimezone 行为一致，但直接复用调用方
// 已获取的 ACL 结果，不再重复请求 /v1/acls。accounts 为空时仍回退到本机查询。
func (c *Client) ResolveOrganizationTimezoneWithACL(ctx context.Context, accountInfo string, companyID int, accounts []*adapter.AppleAdAccountOption) (string, error) {
	return c.resolveOrganizationTimezone(ctx, accountInfo, companyID, accounts)
}

func (c *Client) resolveOrganizationTimezone(ctx context.Context, accountInfo string, companyID int, accounts []*adapter.AppleAdAccountOption) (string, error) {
	creds, err := ParseCredentials(accountInfo)
	if err != nil {
		return "", err
	}
	orgID := strings.TrimSpace(creds.OrgID)
	if orgID == "" {
		return "", &adapter.AdPlatformError{
			Code:     "INVALID_ACCOUNT_INFO",
			Message:  "Apple账号缺少组织ID，无法获取组织时区",
			Platform: network,
		}
	}
	// account_info 显式配置了合法 org_timezone 时直接返回，不查询 Apple。
	if configured := strings.TrimSpace(creds.OrgTimezone); configured != "" && validateTimezone(configured) == nil {
		return configured, nil
	}
	// 配置了 ad_account_id 时优先读广告账户详情，避免 ACL 不含时区字段。
	if adAccountID := strings.TrimSpace(creds.AdAccountID); adAccountID != "" {
		if detail, detailErr := c.getAppleAdAccountDetail(ctx, accountInfo, adAccountID); detailErr == nil && detail != nil {
			if tz := strings.TrimSpace(detail.Timezone); validateTimezone(tz) == nil {
				return tz, nil
			}
		} else {
			loggerWarn(detailErr)
		}
	}
	// 主请求已拿到 ACL 时直接复用，避免同一账号同步流程重复请求 /v1/acls。
	if len(accounts) == 0 {
		accounts, err = c.ListAppleAdAccounts(ctx, accountInfo, companyID)
		if err != nil {
			return "", errors.New("获取 Apple 组织ACL失败 orgId=" + orgID + ": " + err.Error())
		}
	}
	for _, account := range accounts {
		if account == nil || (strings.TrimSpace(account.OrgId) != orgID && strings.TrimSpace(account.Id) != strings.TrimSpace(creds.AdAccountID)) {
			continue
		}
		tz := strings.TrimSpace(account.Timezone)
		if validateTimezone(tz) == nil {
			return tz, nil
		}
		if detail, detailErr := c.getAppleAdAccountDetail(ctx, accountInfo, account.Id); detailErr == nil && detail != nil {
			if tz = strings.TrimSpace(detail.Timezone); validateTimezone(tz) == nil {
				return tz, nil
			}
		}
	}
	return "", errors.New("Apple组织时区响应无效 orgId=" + orgID)
}
