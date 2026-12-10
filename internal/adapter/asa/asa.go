package asa

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	asasdk "github.com/Midnight-cahq/apple-search-ads-go/asa"
	"github.com/gogf/gf/v2/util/gconv"
	"golang.org/x/sync/singleflight"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/logic/httpclient"
	"proxy-svc/internal/util"
	"proxy-svc/internal/util/logger"
)

const network = consts.AccountTypeApple

var asaImpressionShareReportGroup singleflight.Group
var asaOrganizationTimezoneGroup singleflight.Group
var asaSearchTermRequestMutexes sync.Map

type asaImpressionShareReportMetricsCacheEntry struct {
	Metrics   asaImpressionShareReportMetrics
	ExpiresAt time.Time
}

var asaImpressionShareReportMetricsCache sync.Map

// asaOrganizationTimezoneCache 是进程内组织时区缓存，避免重复查询 Apple；proxy-svc 无第三方缓存依赖。
var asaOrganizationTimezoneCache sync.Map

// asaOrganizationTimezoneCacheEntry 是带过期时间的进程内时区缓存项。
type asaOrganizationTimezoneCacheEntry struct {
	Timezone  string
	ExpiresAt time.Time
}

// getASAOrganizationTimezoneCache 读取未过期的进程内时区缓存。
func getASAOrganizationTimezoneCache(key string) (string, bool) {
	value, ok := asaOrganizationTimezoneCache.Load(key)
	if !ok {
		return "", false
	}
	entry, ok := value.(asaOrganizationTimezoneCacheEntry)
	if !ok || time.Now().After(entry.ExpiresAt) {
		asaOrganizationTimezoneCache.Delete(key)
		return "", false
	}
	return entry.Timezone, true
}

// putASAOrganizationTimezoneCache 写入进程内时区缓存。
func putASAOrganizationTimezoneCache(key, timezone string) {
	if strings.TrimSpace(timezone) == "" {
		return
	}
	asaOrganizationTimezoneCache.Store(key, asaOrganizationTimezoneCacheEntry{
		Timezone:  timezone,
		ExpiresAt: time.Now().Add(time.Duration(consts.AppleAdsOrgTimezoneCacheTTLHours) * time.Hour),
	})
}

var asaAdCostReportSlots = make(chan struct{}, consts.ASAAdCostReportConcurrencyLimit)

// Adapter implements adapter.AdPlatformAdapter for Apple Search Ads.
type Adapter struct{}

// New returns a new ASA Adapter.
func New() *Adapter {
	return &Adapter{}
}

// asaCredentials ASA账号凭证信息，从 accountInfo JSON 解析
type asaCredentials struct {
	OrgId       string `json:"org_id"`        // 组织ID
	AdAccountId string `json:"ad_account_id"` // Platform API 广告账户ID
	KeyId       string `json:"key_id"`        // 密钥ID
	TeamId      string `json:"team_id"`       // 团队ID
	ClientId    string `json:"client_id"`     // 客户端ID
	Currency    string `json:"currency"`      // 组织币种，如 RMB/USD
	PrivateKey  string `json:"private_key"`   // 私钥内容
	CompanyId   int    `json:"company_id"`    // 主体ID
	Username    string `json:"username"`      // 代理用户名
	Password    string `json:"password"`      // 代理密码
	OrgTimezone string `json:"org_timezone"`  // 组织时区(IANA)，账号配置优先使用，留空时再查询 Apple
}

type T2 struct {
	AdamId             int64       `json:"adamId"`
	AdChannelType      string      `json:"adChannelType"`
	BillingEvent       string      `json:"billingEvent"`
	BudgetAmount       interface{} `json:"budgetAmount"`
	CountriesOrRegions []string    `json:"countriesOrRegions"`
	DailyBudgetAmount  struct {
		Amount   string `json:"amount"`
		Currency string `json:"currency"`
	} `json:"dailyBudgetAmount"`
	DisplayStatus       string   `json:"displayStatus"`
	EndTime             string   `json:"endTime"`
	Id                  int      `json:"id"`
	ModificationTime    string   `json:"modificationTime"`
	Name                string   `json:"name"`
	OrgId               int      `json:"orgId"`
	PaymentModel        string   `json:"paymentModel"`
	ServingStateReasons []string `json:"servingStateReasons"`
	ServingStatus       string   `json:"servingStatus"`
	StartTime           string   `json:"startTime"`
	Status              string   `json:"status"`
	SupplySources       []string `json:"supplySources"`
}

// asaAdGroupReportingMeta 保存 ASA 广告组报表返回的汇总千展费用。
type asaAdGroupReportingMeta struct {
	AvgCpmAmount   int64
	AvgCpmCurrency string
}

// asaCampaignListRawResponse 兼容解析 Apple Ads 广告系列列表原始响应，保留 SDK 尚未定义的出价字段。
type asaCampaignListRawResponse struct {
	Campaigns  []json.RawMessage  `json:"data"`
	Pagination *asasdk.PageDetail `json:"pagination"`
}

type asaSearchTermReportMoney struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

type asaSearchTermReportMetric struct {
	Date          string                    `json:"date"`
	Impressions   int64                     `json:"impressions"`
	Taps          int64                     `json:"taps"`
	TotalInstalls int64                     `json:"totalInstalls"`
	LocalSpend    *asaSearchTermReportMoney `json:"localSpend"`
}

type asaSearchTermReportRow struct {
	Metadata struct {
		AdGroupID            int64                     `json:"adGroupId"`
		AdGroupName          string                    `json:"adGroupName"`
		Keyword              string                    `json:"keyword"`
		KeywordID            int64                     `json:"keywordId"`
		KeywordStatus        string                    `json:"keywordStatus"`
		KeywordDisplayStatus string                    `json:"keywordDisplayStatus"`
		MatchType            string                    `json:"matchType"`
		BidAmount            *asaSearchTermReportMoney `json:"bidAmount"`
		SearchTermText       *string                   `json:"searchTermText"`
		SearchTermSource     string                    `json:"searchTermSource"`
	} `json:"metadata"`
	Total       asaSearchTermReportMetric   `json:"total"`
	Granularity []asaSearchTermReportMetric `json:"granularity"`
}

type asaSearchTermReportResponse struct {
	Data struct {
		ReportingDataResponse struct {
			Rows []asaSearchTermReportRow `json:"row"`
		} `json:"reportingDataResponse"`
	} `json:"data"`
}

type asaCampaignChartReportResponse struct {
	Data struct {
		ReportingDataResponse struct {
			Rows []asaCampaignChartReportRow `json:"row"`
		} `json:"reportingDataResponse"`
	} `json:"data"`
}

type asaCampaignChartReportRow struct {
	Other       bool           `json:"other"`
	Metadata    map[string]any `json:"metadata"`
	Granularity []struct {
		Date             string                 `json:"date"`
		Impressions      int64                  `json:"impressions"`
		Taps             int64                  `json:"taps"`
		TotalInstalls    int64                  `json:"totalInstalls"`
		TapInstalls      int64                  `json:"tapInstalls"`
		ViewInstalls     int64                  `json:"viewInstalls"`
		TapPreOrders     int64                  `json:"tapPreOrdersPlaced"`
		ViewPreOrders    int64                  `json:"viewPreOrdersPlaced"`
		TotalPreOrders   int64                  `json:"totalPreOrdersPlaced"`
		TotalInstallRate float64                `json:"totalInstallRate"`
		TapInstallRate   float64                `json:"tapInstallRate"`
		LocalSpend       *asaCampaignChartMoney `json:"localSpend"`
		AvgCPM           *asaCampaignChartMoney `json:"avgCPM"`
		AvgCPT           *asaCampaignChartMoney `json:"avgCPT"`
		TotalAvgCPI      *asaCampaignChartMoney `json:"totalAvgCPI"`
		TapInstallCPI    *asaCampaignChartMoney `json:"tapInstallCPI"`
	} `json:"granularity"`
}

type asaCampaignChartMoney struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

type asaImpressionShareReport struct {
	ID           int64                            `json:"id"`
	Name         string                           `json:"name"`
	StartTime    string                           `json:"startTime"`
	EndTime      string                           `json:"endTime"`
	Granularity  string                           `json:"granularity"`
	DownloadURI  string                           `json:"downloadUri"`
	Dimensions   []string                         `json:"dimensions"`
	Metrics      []string                         `json:"metrics"`
	Selector     asaImpressionShareReportSelector `json:"selector"`
	State        string                           `json:"state"`
	CreationTime string                           `json:"creationTime"`
	ModifiedTime string                           `json:"modificationTime"`
	DateRange    string                           `json:"dateRange"`
}

type asaImpressionShareReportSelector struct {
	Conditions []asaImpressionShareReportCondition `json:"conditions"`
}

type asaImpressionShareReportCondition struct {
	Field    string   `json:"field"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

type asaImpressionShareMetric struct {
	ImpressionShare     string
	SearchPopularity    int
	HasSearchPopularity bool
	Rank                int
	HasRank             bool
}

// normalizeASAImpressionShareCountries 规范化市场份额报告国家集合，确保不同调用顺序复用同一份报告。
func normalizeASAImpressionShareCountries(countries []string) []string {
	seen := make(map[string]struct{}, len(countries))
	result := make([]string, 0, len(countries))
	for _, country := range countries {
		country = strings.ToUpper(strings.TrimSpace(country))
		if country == "" {
			continue
		}
		if _, exists := seen[country]; exists {
			continue
		}
		seen[country] = struct{}{}
		result = append(result, country)
	}
	sort.Strings(result)
	return result
}

// containsASAImpressionShareCountry 判断国家集合中是否包含指定国家，统一处理大小写和空白字符。
func containsASAImpressionShareCountry(countries []string, target string) bool {
	target = strings.ToUpper(strings.TrimSpace(target))
	if target == "" {
		return false
	}
	for _, country := range countries {
		if strings.EqualFold(strings.TrimSpace(country), target) {
			return true
		}
	}
	return false
}

// removeASAImpressionShareCountries 从国家范围中移除指定的无效国家。
func removeASAImpressionShareCountries(countries, excluded []string) []string {
	excludedSet := make(map[string]struct{}, len(excluded))
	for _, country := range normalizeASAImpressionShareCountries(excluded) {
		excludedSet[country] = struct{}{}
	}
	result := make([]string, 0, len(countries))
	for _, country := range normalizeASAImpressionShareCountries(countries) {
		if _, excluded := excludedSet[country]; !excluded {
			result = append(result, country)
		}
	}
	return result
}

// asaImpressionShareMetricKey 生成市场份额指标键，支持日期、国家和搜索词三级精确关联。
func asaImpressionShareMetricKey(reportDate, country, termKey string) string {
	parts := make([]string, 0, 3)
	if reportDate != "" {
		parts = append(parts, reportDate)
	}
	if country != "" {
		parts = append(parts, country)
	}
	parts = append(parts, termKey)
	return strings.Join(parts, consts.AdsSearchTermRowIDSeparator)
}

type asaImpressionShareReportMetrics struct {
	Metrics           map[string]asaImpressionShareMetric
	ReportDownloadURL string
	Skipped           bool // 因国家不支持或额度耗尽而跳过市场份额补齐
}

func (a *Adapter) parseCredentials(accountInfo string) (*asaCredentials, error) {
	var creds asaCredentials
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

// newClient parses the accountInfo JSON, creates a token config, and returns an ASA client.
func (a *Adapter) newClient(ctx context.Context, accountInfo string, companyId int) (*asasdk.Client, error) {
	creds, err := a.parseCredentials(accountInfo)
	if err != nil {
		return nil, err
	}

	httpClient, err := a.newAsaHTTPClient(ctx, companyId, creds)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "AUTH_EXPIRED",
			Message:    "failed to create ASA HTTP client",
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	standardClient := httpClient.Client()
	standardClient.Transport = &asaPlatformTransport{next: standardClient.Transport}
	return asasdk.NewClient(standardClient), nil
}

func (a *Adapter) newAsaHTTPClient(ctx context.Context, companyID int, creds *asaCredentials, arg ...string) (*httpclient.HTTPClient, error) {
	var path string
	if len(arg) > 0 {
		path = arg[0]
	}
	marshal, _ := json.Marshal(creds)
	return runtimeHTTPClient(ctx, companyID, httpclient.ClientOptions{
		RequestTimeout: time.Duration(consts.AdSyncRequestTimeoutSeconds) * time.Second,
		Path:           path,
		AccountInfo:    string(marshal),
		AppleSearchAdsAuth: &httpclient.AppleSearchAdsAuthConfig{
			CompanyID:      companyID,
			OrgID:          creds.OrgId,
			AdAccountID:    creds.AdAccountId,
			KeyID:          creds.KeyId,
			TeamID:         creds.TeamId,
			ClientID:       creds.ClientId,
			PrivateKeyPEM:  creds.PrivateKey,
			TokenLifetime:  20 * time.Minute,
			RequestTimeout: time.Duration(consts.AdSyncRequestTimeoutSeconds) * time.Second,
		},
	})
}

func (a *Adapter) newAuthedHTTPClient(ctx context.Context, accountInfo string, companyId int, arg ...string) (*httpclient.HTTPClient, *asaCredentials, error) {
	creds, err := a.parseCredentials(accountInfo)
	if err != nil {
		return nil, nil, err
	}
	httpClient, err := a.newAsaHTTPClient(ctx, companyId, creds, arg...)
	if err != nil {
		return nil, nil, &adapter.AdPlatformError{
			Code:       "AUTH_EXPIRED",
			Message:    "failed to create ASA HTTP client",
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	return httpClient, creds, nil
}

// appleOrgTimezoneFlightKey 生成组织时区查询的进程内 singleflight 键。
// 必须包含 companyID：代投放(agency)场景下不同公司账号可能共用同一 Apple orgID，
// 若仅用 orgID 作键会把不同公司账号的请求合并到首个进入者的闭包中，导致使用首个账号的
// companyID 发出请求，违反"账号必须走其绑定公司"的约束。
func appleOrgTimezoneFlightKey(orgID string, companyID int) string {
	return fmt.Sprintf("%s|%d", strings.TrimSpace(orgID), companyID)
}

// ResolveOrganizationTimezone 查询 Apple 组织实际时区并缓存结果，供 ORTZ 报表的日期边界计算使用。
// 本次调整：定时任务不再把 ORTZ 当作 UTC 计算，而是从 Apple ACL 获取组织时区；缓存不可用时仍继续请求 Apple，避免缓存故障阻断同步。
func (a *Adapter) ResolveOrganizationTimezone(ctx context.Context, accountInfo string, companyID int) (string, error) {
	return a.resolveOrganizationTimezone(ctx, accountInfo, companyID, nil)
}

// ResolveOrganizationTimezoneWithACL 与 ResolveOrganizationTimezone 行为一致，但复用调用方已获取的
// ACL 结果，避免同一账号同步流程重复请求 /v1/acls。accounts 为空时仍回退到自行查询。
func (a *Adapter) ResolveOrganizationTimezoneWithACL(ctx context.Context, accountInfo string, companyID int, accounts []*adapter.AppleAdAccountOption) (string, error) {
	return a.resolveOrganizationTimezone(ctx, accountInfo, companyID, accounts)
}

func (a *Adapter) resolveOrganizationTimezone(ctx context.Context, accountInfo string, companyID int, accounts []*adapter.AppleAdAccountOption) (string, error) {
	creds, err := a.parseCredentials(accountInfo)
	if err != nil {
		return "", err
	}
	orgID := strings.TrimSpace(creds.OrgId)
	if orgID == "" {
		return "", &adapter.AdPlatformError{
			Code:     "INVALID_ACCOUNT_INFO",
			Message:  "Apple账号缺少组织ID，无法获取组织时区",
			Platform: network,
		}
	}

	// 本次调整：账号 account_info 中显式配置了合法 org_timezone 时直接返回，不再读取缓存或调用 Apple 接口。
	// 配置值不写入缓存：避免污染同一 orgID 下未配置该字段的其他账号，且配置值每次从账号记录读取成本极低。
	if configured := strings.TrimSpace(creds.OrgTimezone); configured != "" {
		if validateASAOrganizationTimezone(configured) == nil {
			return configured, nil
		}
		logger.Warnf("[ASA] account_info 中的 org_timezone 配置无效，将回退查询 Apple orgId=%s timezone=%s", orgID, configured)
	}

	// 进程内缓存键用 orgID+companyID 复合键，代投放场景下不同公司账号共用同一 orgID 时不跨公司复用。
	cacheKey := consts.AppleAdsOrgTimezoneCacheKeyPrefix + appleOrgTimezoneFlightKey(orgID, companyID)
	if timezone, ok := getASAOrganizationTimezoneCache(cacheKey); ok {
		return timezone, nil
	}

	// 本次调整：singleflight 键改为 orgID+companyID 复合键，避免代投放场景下共用 orgID 的不同公司账号
	// 被合并到同一闭包、误用首个账号的 companyID 发起时区查询。
	value, err, _ := asaOrganizationTimezoneGroup.Do(appleOrgTimezoneFlightKey(orgID, companyID), func() (interface{}, error) {
		if timezone, ok := getASAOrganizationTimezoneCache(cacheKey); ok {
			return timezone, nil
		}
		cacheTimezone := func(timezone string) (interface{}, error) {
			if err := validateASAOrganizationTimezone(timezone); err != nil {
				return "", err
			}
			putASAOrganizationTimezoneCache(cacheKey, timezone)
			return timezone, nil
		}

		// 改动说明：旧 SDK 的 ACL 地址仍可能落到已下线的 v5 域名，返回 HTML 404；改用 Platform API /v1/acls，避免时区同步被旧路径阻断。
		// 本次调整：已配置 ad_account_id 时优先读取广告账户详情，避免 ACL 缺少 orgId 导致组织时区无法匹配。
		if adAccountID := strings.TrimSpace(creds.AdAccountId); adAccountID != "" {
			detail, detailErr := a.getAppleAdAccountDetail(ctx, accountInfo, companyID, adAccountID)
			if detailErr == nil && detail != nil {
				if timezone, timezoneErr := cacheTimezone(strings.TrimSpace(detail.Timezone)); timezoneErr == nil {
					return timezone, nil
				}
			} else {
				logger.Warnf("[ASA] 通过广告账户详情获取组织时区失败 orgId=%s adAccountId=%s err=%v，将回退 ACL", orgID, adAccountID, detailErr)
			}
		}
		// 主请求已拿到 ACL 时直接复用，避免同一账号同步流程重复请求 /v1/acls。
		acl := accounts
		if len(acl) == 0 {
			var requestErr error
			acl, requestErr = a.ListAppleAdAccounts(ctx, accountInfo, companyID)
			if requestErr != nil {
				return "", fmt.Errorf("获取 Apple 组织ACL失败 orgId=%s: %w", orgID, requestErr)
			}
		}
		var matchedAccount *adapter.AppleAdAccountOption
		for _, account := range acl {
			if account == nil || (strings.TrimSpace(account.OrgId) != orgID && strings.TrimSpace(account.Id) != strings.TrimSpace(creds.AdAccountId)) {
				continue
			}
			if matchedAccount == nil || strings.TrimSpace(creds.AdAccountId) == strings.TrimSpace(account.Id) {
				matchedAccount = account
			}
		}
		if matchedAccount == nil {
			return "", fmt.Errorf("Apple ACL未返回组织时区 orgId=%s", orgID)
		}
		timezone := strings.TrimSpace(matchedAccount.Timezone)
		if err := validateASAOrganizationTimezone(timezone); err != nil {
			// Platform ACL 只返回广告账户 ID、名称和组织信息；时区需通过广告账户详情接口补齐。
			detail, detailErr := a.getAppleAdAccountDetail(ctx, accountInfo, companyID, matchedAccount.Id)
			if detailErr != nil {
				return "", fmt.Errorf("获取 Apple 广告账户时区失败 adAccountId=%s: %w", matchedAccount.Id, detailErr)
			}
			timezone = strings.TrimSpace(detail.Timezone)
			if err := validateASAOrganizationTimezone(timezone); err != nil {
				return "", err
			}
		}
		return cacheTimezone(timezone)
	})
	if err != nil {
		return "", err
	}
	timezone, ok := value.(string)
	if !ok || strings.TrimSpace(timezone) == "" {
		return "", fmt.Errorf("Apple组织时区响应无效 orgId=%s", orgID)
	}
	return timezone, nil
}

// getAppleAdAccountDetail 通过 Platform API 查询指定广告账户详情，补齐 ACL 不返回的时区和币种信息。
func (a *Adapter) getAppleAdAccountDetail(ctx context.Context, accountInfo string, companyID int, adAccountID string) (*adapter.AppleAdAccountOption, error) {
	adAccountID = strings.TrimSpace(adAccountID)
	if adAccountID == "" {
		return nil, fmt.Errorf("Apple 广告账户 ID 为空")
	}
	creds, err := a.parseCredentials(accountInfo)
	if err != nil {
		return nil, err
	}
	// 详情接口是广告账户范围接口，显式固定上下文，避免凭证未配置或存在多个账户时自动解析失败。
	detailCreds := *creds
	detailCreds.AdAccountId = adAccountID
	path := asaPlatformURL("ad-accounts/" + adAccountID)
	httpClient, err := a.newAsaHTTPClient(ctx, companyID, &detailCreds, path)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(ctx, httpclient.Request{Method: http.MethodGet, URL: path})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "获取 Apple Ads 广告账户详情失败",
			Platform:   network,
			RawCode:    strconv.Itoa(resp.StatusCode),
			RawMessage: string(resp.Body),
		}
	}
	var payload struct {
		Result struct {
			Id           int64  `json:"id"`
			Name         string `json:"name"`
			OrgId        int64  `json:"orgId"`
			Currency     string `json:"currency"`
			Timezone     string `json:"timezone"`
			PaymentModel string `json:"paymentModel"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告账户详情失败: %w", err)
	}
	if payload.Result.Id <= 0 {
		return nil, fmt.Errorf("Apple Ads 广告账户详情缺少 ID adAccountId=%s", adAccountID)
	}
	return &adapter.AppleAdAccountOption{
		Id:           strconv.FormatInt(payload.Result.Id, 10),
		Name:         strings.TrimSpace(payload.Result.Name),
		OrgId:        strconv.FormatInt(payload.Result.OrgId, 10),
		Currency:     strings.TrimSpace(payload.Result.Currency),
		Timezone:     strings.TrimSpace(payload.Result.Timezone),
		PaymentModel: strings.ToUpper(strings.TrimSpace(payload.Result.PaymentModel)),
	}, nil
}

// ListAppleAdAccounts 通过 Platform API ACL 查询当前凭证可访问的 Apple 广告账户，供账号配置页面选择 ad_account_id。
func (a *Adapter) ListAppleAdAccounts(ctx context.Context, accountInfo string, companyId int) ([]*adapter.AppleAdAccountOption, error) {
	path := asaPlatformURL("acls")
	httpClient, _, err := a.newAuthedHTTPClient(ctx, accountInfo, companyId, path)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(ctx, httpclient.Request{Method: http.MethodGet, URL: path})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "获取 Apple Ads 广告账户列表失败",
			Platform:   network,
			RawCode:    strconv.Itoa(resp.StatusCode),
			RawMessage: string(resp.Body),
		}
	}
	var payload struct {
		Result struct {
			ACLs []struct {
				AdAccount struct {
					Id       int64  `json:"id"`
					Name     string `json:"name"`
					OrgId    int64  `json:"orgId"`
					Currency string `json:"currency"`
					Timezone string `json:"timezone"`
				} `json:"adAccount"`
				Roles []string `json:"roles"`
			} `json:"acls"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告账户列表失败: %w", err)
	}
	accounts := make([]*adapter.AppleAdAccountOption, 0, len(payload.Result.ACLs))
	for _, item := range payload.Result.ACLs {
		if item.AdAccount.Id <= 0 {
			continue
		}
		accounts = append(accounts, &adapter.AppleAdAccountOption{
			Id:       strconv.FormatInt(item.AdAccount.Id, 10),
			Name:     strings.TrimSpace(item.AdAccount.Name),
			OrgId:    strconv.FormatInt(item.AdAccount.OrgId, 10),
			Roles:    append([]string(nil), item.Roles...),
			Currency: strings.TrimSpace(item.AdAccount.Currency),
			Timezone: strings.TrimSpace(item.AdAccount.Timezone),
		})
	}
	return accounts, nil
}

// GetAdAccountPaymentModel 通过 Platform API GET /v1/ad-accounts/{id} 查询广告账户付款模式。
// paymentModel 从组织继承到广告账户；orgs/{orgId} 在代投放场景可能返回 403，因此改读广告账户详情。
func (a *Adapter) GetAdAccountPaymentModel(ctx context.Context, accountInfo string, companyId int, adAccountId string) (string, error) {
	detail, err := a.getAppleAdAccountDetail(ctx, accountInfo, companyId, adAccountId)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(strings.TrimSpace(detail.PaymentModel)), nil
}

// ListSharedBudgets 查询当前广告账号可分配的预算订单（Platform V1 POST /v1/shared-budgets/query）。
// 本次新增：仅返回未删除且处于 ACTIVE 状态的预算订单，发票明细随选项一并返回供创建广告系列时自动带入。
func (a *Adapter) ListSharedBudgets(ctx context.Context, accountInfo string, companyId int, adAccountId string) ([]*adapter.AppleAdsSharedBudget, error) {
	filters := []map[string]any{
		{"field": "deleted", "operator": "EQUALS", "value": false},
		{"field": "systemStatus", "operator": "EQUALS", "value": consts.AppleAdsSharedBudgetStatusActive},
	}
	if parsedID, err := strconv.ParseInt(strings.TrimSpace(adAccountId), 10, 64); err == nil && parsedID > 0 {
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
		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsSharedBudgetsQueryPath, body, &resp); err != nil {
			return nil, wrapErr("ListSharedBudgets failed", err)
		}
		for _, raw := range resp.Result {
			items = append(items, mapASASharedBudget(raw))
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

// mapASASharedBudget 将 Platform API 返回的预算订单对象转换为适配器选项。
func mapASASharedBudget(raw map[string]any) *adapter.AppleAdsSharedBudget {
	item := &adapter.AppleAdsSharedBudget{
		Id:           gconvInt64(raw["id"]),
		Name:         gconv.String(raw["name"]),
		StartTime:    gconv.String(raw["startTime"]),
		EndTime:      gconv.String(raw["endTime"]),
		SystemStatus: gconv.String(raw["systemStatus"]),
	}
	if value, ok := raw["value"].(map[string]any); ok {
		item.Amount = gconv.String(value["amount"])
		item.Currency = gconv.String(value["currency"])
	}
	if detail, ok := raw["invoiceDetail"].(map[string]any); ok {
		item.InvoiceDetail = cloneASAMap(detail)
	}
	return item
}

// validateASAOrganizationTimezone 校验 Apple 返回的组织时区是可用于 Go 日期计算的 IANA 时区。
func validateASAOrganizationTimezone(timezone string) error {
	timezone = strings.TrimSpace(timezone)
	if timezone == "" {
		return errors.New("Apple组织时区为空")
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return fmt.Errorf("Apple组织时区无效 timezone=%s: %w", timezone, err)
	}
	return nil
}

// doJSON 执行 Apple Ads JSON 请求并沿用统一错误映射，普通调用无需读取响应头。
func (a *Adapter) doJSON(ctx context.Context, accountInfo string, companyId int, method string, path string, reqBody any, out any) error {
	_, _, err := a.doJSONRaw(ctx, accountInfo, companyId, method, path, reqBody, out)
	return err
}

// doJSONRaw 执行 Apple Ads JSON 请求并返回响应体、响应头，供限流调用读取平台配额信息；默认不写入原始请求记录。
func (a *Adapter) doJSONRaw(ctx context.Context, accountInfo string, companyId int, method string, path string, reqBody any, out any) ([]byte, http.Header, error) {
	return a.doJSONRawWithRecorder(ctx, accountInfo, companyId, method, path, reqBody, out, "", nil)
}

// doJSONRawWithRecorder 执行 Apple Ads 请求并可选记录请求、响应原文；搜索词同步链路按账号串行节流并有限重试临时错误。
// 本次调整：成功 HTTP 状态也检查响应体中的 error，兼容 Apple 以 200 返回 TOO_MANY_REQUESTS 的情况；搜索词同步的搜索词和 Custom Report 请求统一复用账号级节流；花费报表和只读 query 请求的临时错误均按有限次数重试。
func (a *Adapter) doJSONRawWithRecorder(ctx context.Context, accountInfo string, companyId int, method string, path string, reqBody any, out any, requestType string, recorder adapter.RawRequestRecorder) ([]byte, http.Header, error) {
	if !shouldThrottleASASearchTermRequest(ctx, requestType) {
		return a.doJSONRawWithTransientRetry(ctx, accountInfo, companyId, method, path, reqBody, out, requestType, recorder)
	}
	requestMutex := asaSearchTermRequestMutexFor(accountInfo, companyId)
	requestMutex.Lock()
	defer requestMutex.Unlock()

	maxAttempts := 1
	if requestType != consts.AdsSearchTermRawRequestTypeReportCreate {
		maxAttempts = consts.ASAImpressionShareReportRetryAttempts
	}
	if isASAReadOnlyQueryPath(path) {
		maxAttempts = consts.ASAReadRequestRetryAttempts
	}
	var responseBody []byte
	var responseHeader http.Header
	var requestErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		responseBody, responseHeader, requestErr = a.doJSONRawWithRecorderOnce(ctx, accountInfo, companyId, method, path, reqBody, out, requestType, recorder)
		if requestErr == nil {
			return responseBody, responseHeader, requestErr
		}
		if isASAImpressionShareRateLimitError(requestErr) && attempt < maxAttempts-1 {
			delay := asaImpressionShareRetryDelay(responseHeader, attempt, time.Now())
			if isASAReadOnlyQueryPath(path) {
				delay = asaReadRequestRetryDelay(responseHeader, attempt, time.Now())
			}
			logger.Warnf("[ASA] search term report rate limited attempt=%d retryAfter=%s requestType=%s path=%s err=%v", attempt+1, delay, requestType, path, requestErr)
			if waitErr := waitForASAImpressionShareDuration(ctx, delay); waitErr != nil {
				return nil, responseHeader, waitErr
			}
			continue
		}
		if isASAReadOnlyQueryPath(path) && isASAReadRequestRetryable(path, requestErr) && attempt < maxAttempts-1 {
			delay := asaReadRequestRetryDelay(responseHeader, attempt, time.Now())
			logger.Warnf("[ASA] Apple Ads 只读 query 请求临时失败，准备重试 attempt=%d/%d retryAfter=%s path=%s err=%v", attempt+1, maxAttempts, delay, path, requestErr)
			if waitErr := waitForASAImpressionShareDuration(ctx, delay); waitErr != nil {
				return nil, responseHeader, waitErr
			}
			continue
		}
		if !isASAAdCostReportReadRetryable(path, requestErr) || attempt >= consts.ASAAdCostReportRetryAttempts-1 {
			return responseBody, responseHeader, requestErr
		}
		delay := asaAdCostReportRetryDelay(attempt)
		logger.Warnf("[ASA] Apple Ads 花费报表读取失败，准备重试 attempt=%d retryAfter=%s path=%s err=%v", attempt+1, delay, path, requestErr)
		if waitErr := waitForASAImpressionShareDuration(ctx, delay); waitErr != nil {
			return nil, responseHeader, waitErr
		}
	}
	return responseBody, responseHeader, requestErr
}

// doJSONRawWithTransientRetry 对 Apple Ads 只读报表和 query 请求的临时网络错误进行有限重试，避免一次性平台抖动扩散为同步任务失败。
// 本次调整：将 adgroups/query 等只读 query 纳入重试范围，并保留写请求不重试的行为。
func (a *Adapter) doJSONRawWithTransientRetry(ctx context.Context, accountInfo string, companyId int, method string, path string, reqBody any, out any, requestType string, recorder adapter.RawRequestRecorder) ([]byte, http.Header, error) {
	maxAttempts := 1
	if isASAAdCostReportPath(path) {
		maxAttempts = consts.ASAAdCostReportRetryAttempts
	} else if isASAReadOnlyQueryPath(path) {
		maxAttempts = consts.ASAReadRequestRetryAttempts
	}
	var responseBody []byte
	var responseHeader http.Header
	var requestErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		responseBody, responseHeader, requestErr = a.doJSONRawWithRecorderOnce(ctx, accountInfo, companyId, method, path, reqBody, out, requestType, recorder)
		if requestErr == nil || !isASAReadRequestRetryable(path, requestErr) || attempt >= maxAttempts-1 {
			return responseBody, responseHeader, requestErr
		}
		delay := asaReadRequestRetryDelay(responseHeader, attempt, time.Now())
		if isASAAdCostReportReadRetryable(path, requestErr) && errors.Is(requestErr, io.ErrUnexpectedEOF) {
			delay = asaAdCostReportRetryDelay(attempt)
		}
		logger.Warnf("[ASA] Apple Ads 只读请求临时失败，准备重试 attempt=%d/%d retryAfter=%s path=%s err=%v", attempt+1, maxAttempts, delay, path, requestErr)
		if waitErr := waitForASAImpressionShareDuration(ctx, delay); waitErr != nil {
			return nil, responseHeader, waitErr
		}
	}
	return responseBody, responseHeader, requestErr
}

// isASAAdCostReportPath 判断请求是否属于只读广告花费报表路径，避免对写操作启用自动重试。
// 本次调整：统一使用规范化路径判断，兼容版本前缀、查询参数和尾部斜杠。
func isASAAdCostReportPath(path string) bool {
	trimmedPath := normalizeASAReadRequestPath(path)
	return trimmedPath == consts.AdCostReportPathReports || strings.HasPrefix(trimmedPath, consts.AdCostReportPathReports+"/")
}

// isASAReadOnlyQueryPath 判断请求是否为 Apple Ads Platform 的只读查询资源，包含广告组列表等 query 接口。
func isASAReadOnlyQueryPath(path string) bool {
	trimmedPath := normalizeASAReadRequestPath(path)
	return trimmedPath == "acls" || strings.HasSuffix(trimmedPath, "/query") || strings.HasSuffix(trimmedPath, "/find")
}

// normalizeASAReadRequestPath 规范化 Apple Ads 请求路径，去除版本前缀、查询参数和尾部斜杠。
func normalizeASAReadRequestPath(path string) string {
	trimmedPath := legacyASAPath(path)
	if queryIndex := strings.Index(trimmedPath, "?"); queryIndex >= 0 {
		trimmedPath = trimmedPath[:queryIndex]
	}
	return strings.TrimRight(trimmedPath, "/")
}

// isASAReadRequestRetryable 判断 Apple Ads 只读请求是否因临时错误适合有限重试。
func isASAReadRequestRetryable(path string, err error) bool {
	if err == nil || (!isASAReadOnlyQueryPath(path) && !isASAAdCostReportPath(path)) {
		return false
	}
	return isASATransientReadError(err)
}

// isASATransientReadError 判断错误是否属于只读请求可恢复的网络或平台临时错误。
func isASATransientReadError(err error) bool {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && networkErr.Timeout() {
		return true
	}
	var platformErr *adapter.AdPlatformError
	if !errors.As(err, &platformErr) {
		return false
	}
	if platformErr.Code == consts.ASAImpressionShareRateLimitCode || strings.EqualFold(platformErr.Code, consts.ASAImpressionShareTooManyRequestsCode) {
		return true
	}
	statusCode, parseErr := strconv.Atoi(strings.TrimSpace(platformErr.RawCode))
	if parseErr != nil {
		return false
	}
	switch statusCode {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// isASAAdCostReportReadRetryable 判断 Apple Ads 花费报表是否因临时响应错误而适合重试。
// 本次调整：由仅识别响应体截断扩展为同时识别可恢复的临时 HTTP 状态和网络超时。
func isASAAdCostReportReadRetryable(path string, err error) bool {
	return isASAAdCostReportPath(path) && isASATransientReadError(err)
}

// asaAdCostReportRetryDelay 按短暂网络错误次数计算有限指数退避时间。
func asaAdCostReportRetryDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	seconds := consts.ASAAdCostReportRetryBaseSeconds << attempt
	return time.Duration(seconds) * time.Second
}

// asaReadRequestRetryDelay 计算 Apple Ads 只读请求的重试等待时间，优先使用 Retry-After 并限制最大等待时长。
func asaReadRequestRetryDelay(header http.Header, attempt int, now time.Time) time.Duration {
	maxWait := time.Duration(consts.ASAReadRequestRetryMaxWaitSeconds) * time.Second
	if value := strings.TrimSpace(header.Get(consts.ASAReadRequestRetryAfterHeader)); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
			wait := time.Duration(seconds) * time.Second
			if wait > maxWait {
				return maxWait
			}
			return wait
		}
		if retryAt, err := http.ParseTime(value); err == nil && retryAt.After(now) {
			wait := retryAt.Sub(now)
			if wait > maxWait {
				return maxWait
			}
			return wait
		}
	}
	if attempt < 0 {
		attempt = 0
	}
	seconds := consts.ASAReadRequestRetryBaseSeconds
	for index := 0; index < attempt && seconds < consts.ASAReadRequestRetryMaxWaitSeconds; index++ {
		if seconds > consts.ASAReadRequestRetryMaxWaitSeconds/2 {
			seconds = consts.ASAReadRequestRetryMaxWaitSeconds
			break
		}
		seconds *= 2
	}
	return time.Duration(seconds) * time.Second
}

// doJSONRawWithRecorderOnce 执行一次 Apple Ads 请求并可选记录请求、响应原文，不包含账号级节流和重试。
func (a *Adapter) doJSONRawWithRecorderOnce(ctx context.Context, accountInfo string, companyId int, method string, path string, reqBody any, out any, requestType string, recorder adapter.RawRequestRecorder) ([]byte, http.Header, error) {
	var requestBody []byte
	fullURL := asaPlatformURL(path)
	record := func(status int, header http.Header, responseBody []byte, requestErr error) {
		if recorder == nil {
			return
		}
		var errorMessage string
		if requestErr != nil {
			errorMessage = requestErr.Error()
		}
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{
			RequestType:     requestType,
			Method:          method,
			URL:             fullURL,
			RequestBody:     append([]byte(nil), requestBody...),
			ResponseStatus:  status,
			ResponseHeaders: cloneASAResponseHeaders(header),
			ResponseBody:    append([]byte(nil), responseBody...),
			Error:           errorMessage,
		})
	}

	if reqBody != nil {
		var err error
		requestBody, err = json.Marshal(reqBody)
		if err != nil {
			recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: requestType, Method: method, URL: fullURL, Error: err.Error()})
			return nil, nil, err
		}
	}
	platformPath, platformQuery, platformBody, rewriteErr := rewriteASAPlatformRequest(method, path, "", requestBody)
	if rewriteErr != nil {
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: requestType, Method: method, URL: asaPlatformURL(path), RequestBody: requestBody, Error: rewriteErr.Error()})
		return nil, nil, rewriteErr
	}
	requestBody = platformBody
	requestBody = addASAPlatformAdAccountID(platformPath, method, accountInfo, requestBody)
	// 本次调整：直连 Platform V1 的请求也统一应用 query/bulk 方法转换，避免旧 PUT 继续请求已下线的层级路径。
	requestMethod := asaPlatformRequestMethod(method, platformPath)
	fullURL = asaPlatformURL(platformPath)
	if platformQuery != "" {
		fullURL += "?" + platformQuery
	}
	httpClient, _, err := a.newAuthedHTTPClient(ctx, accountInfo, companyId, path)
	if err != nil {
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: requestType, Method: requestMethod, URL: fullURL, RequestBody: requestBody, Error: err.Error()})
		return nil, nil, err
	}
	var bodyReader io.Reader
	if len(requestBody) > 0 {
		bodyReader = bytes.NewReader(requestBody)
	}
	headers := make(http.Header)
	if reqBody != nil {
		headers.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(ctx, httpclient.Request{
		Method:  requestMethod,
		URL:     fullURL,
		Body:    bodyReader,
		Headers: headers,
	})
	if err != nil {
		// 本次调整：保留 io.ErrUnexpectedEOF 的可识别链路，供只读花费报表按有限次数重试。
		if errors.Is(err, io.ErrUnexpectedEOF) {
			err = fmt.Errorf("Apple Ads 响应体读取被截断: %w", err)
		}
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: requestType, Method: requestMethod, URL: fullURL, RequestBody: requestBody, Error: err.Error()})
		return nil, nil, err
	}
	respBytes := resp.Body
	if resp.StatusCode >= http.StatusBadRequest {
		errorCode := "PLATFORM_ERROR"
		if resp.StatusCode == http.StatusTooManyRequests {
			errorCode = consts.ASAImpressionShareRateLimitCode
		}
		platformErr := &adapter.AdPlatformError{
			Code:       errorCode,
			Message:    fmt.Sprintf("ASA API %s %s failed", requestMethod, path),
			Platform:   network,
			RawCode:    strconv.Itoa(resp.StatusCode),
			RawMessage: string(respBytes),
		}
		record(resp.StatusCode, resp.Header, respBytes, platformErr)
		return nil, resp.Header, platformErr
	}
	// 本次迁移：Platform API 1.0 返回 result 包装，内部业务仍复用旧适配器 DTO；这里统一转换为兼容结构。
	responsePath := legacyASAPath(path)
	if queryIndex := strings.Index(responsePath, "?"); queryIndex >= 0 {
		responsePath = responsePath[:queryIndex]
	}
	respBytes = rewriteASAPlatformResponse(responsePath, method, respBytes)
	if responseErr := parseASAResponseError(respBytes, fmt.Sprintf("ASA API %s %s failed", requestMethod, path)); responseErr != nil {
		record(resp.StatusCode, resp.Header, respBytes, responseErr)
		return nil, resp.Header, responseErr
	}
	if recorder != nil {
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: requestType, Method: requestMethod, URL: fullURL, RequestBody: requestBody, ResponseStatus: resp.StatusCode, ResponseHeaders: cloneASAResponseHeaders(resp.Header), ResponseBody: append([]byte(nil), respBytes...)})
	}
	if out != nil && len(respBytes) > 0 {
		_ = json.Unmarshal(respBytes, out)
	}
	return respBytes, resp.Header, nil
}

// asaCampaignManagementAPIURL 保留历史函数名，统一拼接 Apple Ads Platform API 1.0 请求地址。
func asaCampaignManagementAPIURL(path string) string {
	return asaPlatformURL(path)
}

// parseASAResponseError 解析 Apple Ads 成功 HTTP 响应中携带的业务错误，避免丢失限流错误码和消息。
func parseASAResponseError(responseBody []byte, defaultMessage string) error {
	if len(responseBody) == 0 {
		return nil
	}
	var envelope struct {
		Error *asasdk.ErrorResponseBody `json:"error"`
	}
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		return nil
	}
	return wrapAsaResponseError(defaultMessage, envelope.Error)
}

// recordASARequest 调用原始请求记录回调并隔离记录异常，避免审计落库影响 Apple 请求结果。
func recordASARequest(ctx context.Context, recorder adapter.RawRequestRecorder, record adapter.RawRequestRecord) {
	if recorder == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Errorf("[ASA] save raw search term request record panic: %v", recovered)
		}
	}()
	recorder(ctx, record)
}

// cloneASAResponseHeaders 复制响应头，避免 HTTP 客户端复用底层 map 导致原始记录内容变化。
func cloneASAResponseHeaders(header http.Header) map[string][]string {
	if header == nil {
		return nil
	}
	result := make(map[string][]string, len(header))
	for key, values := range header {
		result[key] = append([]string(nil), values...)
	}
	return result
}

// shouldThrottleASASearchTermRequest 判断请求是否属于搜索词同步中的 Apple 报表请求，需要启用账号级节流。
func shouldThrottleASASearchTermRequest(ctx context.Context, requestType string) bool {
	if ctx == nil || ctx.Value(consts.AdsSearchTermSyncContextKey) != true {
		return false
	}
	switch requestType {
	case consts.AdsSearchTermRawRequestTypeSearchTerms,
		consts.AdsSearchTermRawRequestTypeReportList,
		consts.AdsSearchTermRawRequestTypeReportCreate,
		consts.AdsSearchTermRawRequestTypeReportDetail:
		return true
	default:
		return false
	}
}

// asaSearchTermRequestMutexFor 返回指定 Apple 凭证的进程内请求锁，避免同一账号并发访问报表接口。
// proxy-svc 单机部署，进程内互斥锁即可保证同一账号的报表请求串行。
func asaSearchTermRequestMutexFor(accountInfo string, companyID int) *sync.Mutex {
	key := asaImpressionShareCreateThrottleKey(accountInfo, companyID)
	mutex, _ := asaSearchTermRequestMutexes.LoadOrStore(key, &sync.Mutex{})
	return mutex.(*sync.Mutex)
}

type asaAdRecord struct {
	Id                  int64    `json:"id"`
	CampaignId          int64    `json:"campaignId"`
	AdGroupId           int64    `json:"adGroupId"`
	CreativeId          int64    `json:"creativeId"`
	Name                string   `json:"name"`
	CreativeType        string   `json:"creativeType"`
	Status              string   `json:"status"`
	Deleted             bool     `json:"deleted"`
	ServingStatus       string   `json:"servingStatus"`
	ServingStateReasons []string `json:"servingStateReasons"`
}

// asaCreativeRecord 保存 Apple Ads Creative 接口返回的核心字段。
type asaCreativeRecord struct {
	Id            int64  `json:"id"`
	AdamId        int64  `json:"adamId"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	ProductPageId string `json:"productPageId"`
	State         string `json:"state"`
}

func mapAsaAd(ad asaAdRecord) *adapter.Ad {
	mappedStatus := adapter.StatusPaused
	switch strings.ToUpper(ad.Status) {
	case "ENABLED":
		mappedStatus = adapter.StatusActive
	case "PAUSED":
		mappedStatus = adapter.StatusPaused
	case "DELETED":
		mappedStatus = adapter.StatusDeleted
	}
	if ad.Deleted {
		mappedStatus = adapter.StatusDeleted
	}
	return &adapter.Ad{
		PlatformId:   fmt.Sprintf("%d:%d:%d", ad.CampaignId, ad.AdGroupId, ad.Id),
		AdGroupId:    fmt.Sprintf("%d:%d", ad.CampaignId, ad.AdGroupId),
		Name:         ad.Name,
		Status:       mappedStatus,
		CreativeId:   ad.CreativeId,
		CreativeType: ad.CreativeType,
		Network:      network,
		RawData: map[string]any{
			"campaign_id":           ad.CampaignId,
			"adgroup_id":            ad.AdGroupId,
			"creative_id":           ad.CreativeId,
			"creative_type":         ad.CreativeType,
			"status":                ad.Status,
			"deleted":               ad.Deleted,
			"serving_status":        ad.ServingStatus,
			"serving_state_reasons": ad.ServingStateReasons,
		},
	}
}

func parseAdCompositeId(adId string) (campaignId int64, adGroupId int64, realAdId int64, ok bool) {
	parts := strings.Split(adId, ":")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	cid, err1 := strconv.ParseInt(parts[0], 10, 64)
	agid, err2 := strconv.ParseInt(parts[1], 10, 64)
	aid, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, false
	}
	return cid, agid, aid, true
}

func parseExtraInt64(extra map[string]any, key string) int64 {
	if extra == nil {
		return 0
	}
	v, ok := extra[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case int:
		return int64(t)
	case int64:
		return t
	case float64:
		return int64(t)
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return i
	}
	return 0
}

func parseCampaignDateTime(value string) (time.Time, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t, true
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// applyASACampaignUpdateDateFields 将广告系列排期转换为 Apple Ads 要求的 UTC 字段并写入更新请求。
func applyASACampaignUpdateDateFields(campaign map[string]any, extra map[string]any, endDate *string) error {
	if campaign == nil {
		return nil
	}
	if startTime, err := parseExtraDateTime(extra, consts.AppleAdsExtraKeyStartDate); err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	} else if startTime != nil {
		campaign[consts.AppleAdsRawFieldStartTime] = startTime.UTC().Format(consts.AppleAdsCampaignDateTimeLayout)
	}
	if endDate == nil {
		return nil
	}
	rawEndDate := strings.TrimSpace(*endDate)
	if rawEndDate == "" {
		// 结束日期为空表示恢复为不设结束时间，沿 Platform API 的可选字段语义发送 null。
		campaign[consts.AppleAdsRawFieldEndTime] = nil
		return nil
	}
	parsedEndDate, ok := parseCampaignDateTime(rawEndDate)
	if !ok {
		err := fmt.Errorf("invalid datetime %q for key %s", rawEndDate, consts.AppleAdsExtraKeyEndDate)
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	campaign[consts.AppleAdsRawFieldEndTime] = parsedEndDate.UTC().Format(consts.AppleAdsCampaignDateTimeLayout)
	return nil
}

// normalizeAsaSupplySources 按 ASA 广告类型过滤并补齐兼容的广告位置。
func normalizeAsaSupplySources(adChannelType string, sources []asasdk.CampaignSupplySource) []asasdk.CampaignSupplySource {
	const (
		supplyProductPagesBrowse = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceProductPagesBrowse)
		supplySearchResults      = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchResults)
		supplySearchTab          = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchTab)
		supplyTodayTab           = asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceTodayTab)
	)
	channel := strings.ToUpper(strings.TrimSpace(adChannelType))
	if len(sources) == 0 {
		if channel == "DISPLAY" {
			return []asasdk.CampaignSupplySource{
				supplyTodayTab,
			}
		}
		return []asasdk.CampaignSupplySource{
			asasdk.CampaignSupplySourceAppstoreSearchResults,
		}
	}

	allowedByChannel := map[string]map[asasdk.CampaignSupplySource]bool{
		"SEARCH": {
			asasdk.CampaignSupplySourceAppstoreSearchResults: true,
		},
		"DISPLAY": {
			supplyProductPagesBrowse: true,
			// 本次调整：Search Tab 属于 DISPLAY，防止向 Apple 提交不兼容的 SEARCH 组合。
			supplySearchTab: true,
			supplyTodayTab:  true,
		},
	}

	allowed, ok := allowedByChannel[channel]
	if !ok {
		return sources
	}

	filtered := make([]asasdk.CampaignSupplySource, 0, len(sources))
	seen := make(map[asasdk.CampaignSupplySource]bool, len(sources))
	for _, s := range sources {
		if !allowed[s] || seen[s] {
			continue
		}
		seen[s] = true
		filtered = append(filtered, s)
	}
	if len(filtered) > 0 {
		return filtered
	}
	// fallback by channel when all requested sources are incompatible
	if channel == "DISPLAY" {
		return []asasdk.CampaignSupplySource{
			supplyTodayTab,
		}
	}
	return []asasdk.CampaignSupplySource{
		supplySearchResults,
	}
}

// validateAsaSupplySources 校验 ASA 广告类型和广告位置组合，避免向平台发送无效请求。
func validateAsaSupplySources(adChannelType string, sources []asasdk.CampaignSupplySource) error {
	channel := strings.ToUpper(strings.TrimSpace(adChannelType))
	if channel != "SEARCH" && channel != "DISPLAY" {
		return nil
	}
	allowed := map[string]map[asasdk.CampaignSupplySource]bool{
		"SEARCH": {
			asasdk.CampaignSupplySourceAppstoreSearchResults: true,
		},
		"DISPLAY": {
			asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceProductPagesBrowse): true,
			// 本次调整：Search Tab 仅允许在 DISPLAY 广告类型下使用。
			asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceSearchTab): true,
			asasdk.CampaignSupplySource(consts.AppleAdsSupplySourceTodayTab):  true,
		},
	}
	for _, source := range sources {
		if !allowed[channel][source] {
			return fmt.Errorf("ASA %s 广告渠道不支持广告位置 %s", channel, source)
		}
	}
	return nil
}

// containsAsaSupplySource 判断 ASA 广告位置列表是否包含指定位置。
func containsAsaSupplySource(sources []asasdk.CampaignSupplySource, target string) bool {
	for _, source := range sources {
		if strings.EqualFold(string(source), target) {
			return true
		}
	}
	return false
}

// resolveASACampaignBillingEvent 解析 ASA 创建请求的计费方式：优先使用显式值，否则产品页面浏览按展示计费，其余位置按点击计费。
// Apple Platform API 将 billingEvent 设为创建必填字段，缺失会返回 REQUIRED_VALUE_FIELD，因此必须兜底。
func resolveASACampaignBillingEvent(extra map[string]any, supplySources []asasdk.CampaignSupplySource) string {
	if billingEvent := strings.ToUpper(strings.TrimSpace(gconv.String(extra["billing_event"]))); billingEvent != "" {
		return billingEvent
	}
	if containsAsaSupplySource(supplySources, consts.AppleAdsSupplySourceProductPagesBrowse) {
		return consts.AppleAdsBillingEventImpressions
	}
	return consts.AppleAdsBillingEventTaps
}

func campaignNegativeKeywords(extra map[string]any) []*asasdk.NegativeKeyword {
	if extra == nil {
		return nil
	}
	if rawItems, ok := extra[consts.AppleAdsExtraKeyNegativeKeywordItems]; ok {
		var items []struct {
			Keyword   string `json:"keyword"`
			MatchType string `json:"match_type"`
		}
		if raw, err := json.Marshal(rawItems); err == nil && json.Unmarshal(raw, &items) == nil {
			result := make([]*asasdk.NegativeKeyword, 0, len(items))
			for _, item := range items {
				keyword := strings.TrimSpace(item.Keyword)
				if keyword == "" {
					continue
				}
				matchType := strings.ToUpper(strings.TrimSpace(item.MatchType))
				if matchType != consts.AppleAdsNegativeKeywordMatchTypeExact && matchType != consts.AppleAdsNegativeKeywordMatchTypeBroad {
					matchType = consts.AppleAdsNegativeKeywordMatchTypeBroad
				}
				result = append(result, &asasdk.NegativeKeyword{
					Text:      keyword,
					MatchType: asasdk.KeywordMatchType(matchType),
				})
			}
			return result
		}
	}
	negativeKeywords, _ := extra[consts.AppleAdsExtraKeyNegativeKeywords].(string)
	result := make([]*asasdk.NegativeKeyword, 0)
	for _, raw := range strings.FieldsFunc(negativeKeywords, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		keyword := strings.TrimSpace(raw)
		if keyword == "" {
			continue
		}
		result = append(result, &asasdk.NegativeKeyword{
			Text:      keyword,
			MatchType: asaNegativeMatchType(extra),
		})
	}
	return result
}

// diffCampaignNegativeKeywords 对比平台侧和提交的广告系列否定关键词，仅返回需要删除和新增的记录，避免全量重建保留关键词。
func diffCampaignNegativeKeywords(existing []*asasdk.NegativeKeyword, desired []*asasdk.NegativeKeyword) ([]int64, []*asasdk.NegativeKeyword) {
	desiredCounts := make(map[string]int, len(desired))
	for _, keyword := range desired {
		if keyword == nil || strings.TrimSpace(keyword.Text) == "" {
			continue
		}
		desiredCounts[normalizeKeywordText(keyword.Text)+consts.AppleAdsNegativeKeywordKeySeparator+normalizeAsaMatchType(string(keyword.MatchType))]++
	}

	deleteIDs := make([]int64, 0)
	for _, keyword := range existing {
		if keyword == nil || keyword.Deleted || strings.TrimSpace(keyword.Text) == "" {
			continue
		}
		key := normalizeKeywordText(keyword.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(string(keyword.MatchType))
		if desiredCounts[key] > 0 {
			desiredCounts[key]--
			continue
		}
		if keyword.ID > 0 {
			deleteIDs = append(deleteIDs, keyword.ID)
		}
	}

	existingCounts := make(map[string]int, len(existing))
	for _, keyword := range existing {
		if keyword == nil || keyword.Deleted || strings.TrimSpace(keyword.Text) == "" {
			continue
		}
		existingCounts[normalizeKeywordText(keyword.Text)+consts.AppleAdsNegativeKeywordKeySeparator+normalizeAsaMatchType(string(keyword.MatchType))]++
	}
	createKeywords := make([]*asasdk.NegativeKeyword, 0)
	for _, keyword := range desired {
		if keyword == nil || strings.TrimSpace(keyword.Text) == "" {
			continue
		}
		key := normalizeKeywordText(keyword.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(string(keyword.MatchType))
		if existingCounts[key] > 0 {
			existingCounts[key]--
			continue
		}
		createKeywords = append(createKeywords, keyword)
	}
	return deleteIDs, createKeywords
}

func extractCampaignIDFromCreateResponse(resp map[string]any) int64 {
	if resp == nil {
		return 0
	}
	// Common ASA envelope: {"data": {"id": ...}}
	if data, ok := resp["data"].(map[string]any); ok {
		if id := gconv.Int64(data["id"]); id > 0 {
			return id
		}
	}
	// Fallback if payload shape differs.
	if campaign, ok := resp["campaign"].(map[string]any); ok {
		if id := gconv.Int64(campaign["id"]); id > 0 {
			return id
		}
	}
	return 0
}

func extractAdGroupIDFromCreateResponse(resp map[string]any) int64 {
	if resp == nil {
		return 0
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if id := gconv.Int64(data["id"]); id > 0 {
			return id
		}
	}
	if adGroup, ok := resp["adGroup"].(map[string]any); ok {
		if id := gconv.Int64(adGroup["id"]); id > 0 {
			return id
		}
	}
	if id := gconv.Int64(resp["id"]); id > 0 {
		return id
	}
	return 0
}

func (a *Adapter) resolveAdContext(ctx context.Context, accountInfo string, companyId int, adId string) (campaignId int64, adGroupId int64, realAdId int64, err error) {
	aid, parseErr := strconv.ParseInt(adId, 10, 64)
	if parseErr != nil {
		return 0, 0, 0, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid ad id: %s", adId),
			Platform:   network,
			RawMessage: parseErr.Error(),
		}
	}
	var resp struct {
		Data []asaAdRecord `json:"data"`
	}
	req := map[string]any{
		"conditions": []map[string]any{{
			"field":    "id",
			"operator": "EQUALS",
			"values":   []string{strconv.FormatInt(aid, 10)},
		}},
		"pagination": map[string]any{"offset": 0, "limit": 1},
	}
	if err = a.doJSON(ctx, accountInfo, companyId, http.MethodPost, "ads/find", req, &resp); err != nil {
		return 0, 0, 0, err
	}
	if len(resp.Data) == 0 {
		return 0, 0, 0, &adapter.AdPlatformError{
			Code:     "NOT_FOUND",
			Message:  fmt.Sprintf("ad %s not found", adId),
			Platform: network,
		}
	}
	row := resp.Data[0]
	return row.CampaignId, row.AdGroupId, row.Id, nil
}

// wrapErr wraps a raw SDK error into an AdPlatformError.
func wrapErr(msg string, err error) error {
	return &adapter.AdPlatformError{
		Code:       "PLATFORM_ERROR",
		Message:    msg,
		Platform:   network,
		RawMessage: err.Error(),
	}
}

func wrapAsaResponseError(defaultMessage string, errBody *asasdk.ErrorResponseBody) error {
	if errBody == nil || len(errBody.Errors) == 0 {
		return nil
	}
	first := errBody.Errors[0]
	code := strings.TrimSpace(string(first.MessageCode))
	if code == "" {
		code = "PLATFORM_ERROR"
	}
	message := strings.TrimSpace(first.Message)
	if message == "" {
		message = defaultMessage
	}
	rawObj, _ := json.Marshal(errBody)
	rawMessage := string(rawObj)
	if strings.TrimSpace(first.Field) != "" {
		rawMessage = fmt.Sprintf("field=%s, %s", strings.TrimSpace(first.Field), rawMessage)
	}
	return &adapter.AdPlatformError{
		Code:       code,
		Message:    message,
		Platform:   network,
		RawMessage: rawMessage,
	}
}

// shouldRetryCreateCampaignWithoutStartTime 判断创建请求是否应移除开始时间后重试。
func shouldRetryCreateCampaignWithoutStartTime(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	// 本次调整：广告系列开始时间过期时仍保留原有的移除字段重试兼容逻辑。
	return strings.Contains(msg, "INVALID_FORMAT") || strings.Contains(msg, "TIME_IN_PAST")
}

// shouldRetryCreateAdGroupWithFutureStartTime 判断广告组是否因开始时间缺失或过期而需要使用未来时间重试。
func shouldRetryCreateAdGroupWithFutureStartTime(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToUpper(err.Error())
	return strings.Contains(message, "TIME_IN_PAST") || strings.Contains(message, "START_TIME_IS_REQUIRED")
}

// automatedAdGroupStartTime 计算自动搜索匹配广告组的有效开始时间，不能早于广告系列开始时间或当前时间缓冲。
func automatedAdGroupStartTime(campaignStart time.Time, now time.Time) time.Time {
	startTime := now.UTC().Add(time.Duration(consts.AppleAdsAutomatedAdGroupStartDelayMinutes) * time.Minute)
	if campaignStart.UTC().After(startTime) {
		startTime = campaignStart.UTC()
	}
	return startTime.Truncate(time.Second)
}

// retryAdGroupStartTime 根据原始请求开始时间生成不早于当前时间缓冲的重试开始时间。
func retryAdGroupStartTime(rawStartTime any, now time.Time) string {
	campaignStart := time.Time{}
	if value, ok := rawStartTime.(string); ok {
		if parsed, valid := parseCampaignDateTime(value); valid {
			campaignStart = parsed
		}
	}
	return automatedAdGroupStartTime(campaignStart, now).Format("2006-01-02T15:04:05.000")
}

// configureMaxConversionsAutomatedAdGroupPayload 按 Apple Ads 自动广告组规范补齐必填标记并移除手动出价字段。
func configureMaxConversionsAutomatedAdGroupPayload(rawPayload map[string]any, maxConversionsBidding bool, automatedKeywords bool) {
	if !maxConversionsBidding {
		return
	}
	delete(rawPayload, "defaultBidAmount")
	delete(rawPayload, "cpaGoal")
	if automatedKeywords {
		// Apple 官方自动广告组示例要求该字段，且不携带手动开始、结束时间或出价字段。
		rawPayload[consts.AppleAdsRawFieldAutomatedKeywordsRequired] = true
		delete(rawPayload, "startTime")
		delete(rawPayload, "endTime")
	}
}

func shouldRetryUpdateAdGroupWithoutStartTime(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	return strings.Contains(msg, "START_TIME_CANNOT_BE_MODIFIED") ||
		(strings.Contains(msg, "CANNOT CHANGE") && strings.Contains(msg, "START TIME"))
}

func cloneMap(input map[string]any) map[string]any {
	if input == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(input))
	for k, v := range input {
		out[k] = v
	}
	return out
}

// overrideCampaignMoneyCurrency 统一广告系列请求中预算及目标 CPA 的币种，确保与 Apple Ads 组织币种一致。
func overrideCampaignMoneyCurrency(payload map[string]any, currency string) bool {
	if payload == nil || currency == "" {
		return false
	}
	changed := false
	if v, ok := payload["dailyBudgetAmount"].(map[string]any); ok {
		if cur, exists := v["currency"]; !exists || strings.ToUpper(strings.TrimSpace(gconv.String(cur))) != currency {
			v["currency"] = currency
			changed = true
		}
	}
	if v, ok := payload["budgetAmount"].(map[string]any); ok {
		if cur, exists := v["currency"]; !exists || strings.ToUpper(strings.TrimSpace(gconv.String(cur))) != currency {
			v["currency"] = currency
			changed = true
		}
	}
	if v, ok := payload[consts.AppleAdsRawFieldTargetCpa].(map[string]any); ok {
		if cur, exists := v["currency"]; !exists || strings.ToUpper(strings.TrimSpace(gconv.String(cur))) != currency {
			v["currency"] = currency
			changed = true
		}
	}
	return changed
}

// --- Status helpers ---

func asaCampaignStatusToAdapter(s asasdk.CampaignStatus) string {
	switch s {
	case asasdk.CampaignStatusEnabled:
		return adapter.StatusActive
	case asasdk.CampaignStatusPaused:
		return adapter.StatusPaused
	default:
		return string(s)
	}
}

func asaAdGroupStatusToAdapter(s asasdk.AdGroupStatus) string {
	switch s {
	case asasdk.AdGroupStatusEnabled:
		return adapter.StatusActive
	case asasdk.AdGroupStatusPaused:
		return adapter.StatusPaused
	default:
		return string(s)
	}
}

// --- Money helpers ---

// moneyToCents converts an ASA Money amount string to int64 cents.
func moneyToCents(m *asasdk.Money) int64 {
	if m == nil {
		return 0
	}
	f, err := strconv.ParseFloat(m.Amount, 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(f * 100))
}

// centsToMoney converts int64 cents to an ASA Money value.
func centsToMoney(cents int64, currency string) *asasdk.Money {
	amount := strconv.FormatFloat(float64(cents)/100.0, 'f', 2, 64)
	return &asasdk.Money{Amount: amount, Currency: currency}
}

// buildCampaignBiddingPayload 根据出价策略生成 Apple Ads 广告系列出价请求体；切回手动策略时显式提交 targetCpa:null，满足 ASA 清除目标 CPA 的接口约束。
func buildCampaignBiddingPayload(accountInfo string, extra map[string]any) map[string]any {
	strategy := strings.TrimSpace(gconv.String(extra[consts.AppleAdsExtraKeyBiddingStrategy]))
	if strategy == "" {
		return nil
	}
	campaign := map[string]any{
		"biddingStrategy": strategy,
	}
	if strings.EqualFold(strategy, consts.AppleAdsBiddingStrategyMaxConversions) {
		if targetCPA := parseExtraInt64(extra, consts.AppleAdsExtraKeyTargetCpaAmount); targetCPA > 0 {
			campaign[consts.AppleAdsRawFieldTargetCpa] = centsToMoney(targetCPA, resolveCurrency(accountInfo, extra))
		}
	} else if strings.EqualFold(strategy, consts.AppleAdsBiddingStrategyManualCPT) {
		// 本次调整：切换 MAX_CONVERSIONS 到 MANUAL_CPT 时必须显式清空目标 CPA，否则 ASA 会拒绝更新请求。
		campaign[consts.AppleAdsRawFieldTargetCpa] = nil
	}
	return map[string]any{"campaign": campaign}
}

// applyASACampaignCreateBiddingFields 将创建所需的出价策略字段写入旧 SDK 请求体，供 Platform API 迁移层转换。
func applyASACampaignCreateBiddingFields(accountInfo string, extra map[string]any, rawPayload map[string]any) {
	if rawPayload == nil {
		return
	}
	delete(rawPayload, consts.AppleAdsRawFieldTargetCpa)
	rawPayload[consts.AppleAdsRawFieldBiddingStrategy] = consts.AppleAdsBiddingStrategyManualCPT

	payload := buildCampaignBiddingPayload(accountInfo, extra)
	campaign, ok := payload["campaign"].(map[string]any)
	if !ok {
		return
	}
	if strategy := strings.TrimSpace(gconv.String(campaign[consts.AppleAdsRawFieldBiddingStrategy])); strategy != "" {
		rawPayload[consts.AppleAdsRawFieldBiddingStrategy] = strategy
	}
	if targetCpa, exists := campaign[consts.AppleAdsRawFieldTargetCpa]; exists {
		rawPayload[consts.AppleAdsRawFieldTargetCpa] = targetCpa
	}
}

func isMaxConversionsBiddingPayload(payload map[string]any) bool {
	campaign, ok := payload["campaign"].(map[string]any)
	return ok && strings.EqualFold(gconv.String(campaign["biddingStrategy"]), consts.AppleAdsBiddingStrategyMaxConversions)
}

func parseExtraBool(extra map[string]any, key string) (bool, bool) {
	if extra == nil {
		return false, false
	}
	v, ok := extra[key]
	if !ok || v == nil {
		return false, false
	}
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		s := strings.TrimSpace(strings.ToLower(t))
		if s == "true" || s == "1" {
			return true, true
		}
		if s == "false" || s == "0" {
			return false, true
		}
	}
	return false, false
}

func parseExtraStringSlice(extra map[string]any, keys ...string) []string {
	if extra == nil {
		return nil
	}
	for _, key := range keys {
		v, ok := extra[key]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			parts := strings.Split(t, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				s := strings.TrimSpace(p)
				if s != "" {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				return out
			}
		case []string:
			out := make([]string, 0, len(t))
			for _, p := range t {
				s := strings.TrimSpace(p)
				if s != "" {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				return out
			}
		case []any:
			out := make([]string, 0, len(t))
			for _, item := range t {
				if s, ok := item.(string); ok {
					s = strings.TrimSpace(s)
					if s != "" {
						out = append(out, s)
					}
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return nil
}

func parseExtraDateTime(extra map[string]any, keys ...string) (*asasdk.DateTime, error) {
	if extra == nil {
		return nil, nil
	}
	for _, key := range keys {
		raw, ok := extra[key]
		if !ok || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		if t, ok := parseCampaignDateTime(s); ok {
			return &asasdk.DateTime{Time: t.UTC()}, nil
		}
		return nil, fmt.Errorf("invalid datetime %q for key %s", s, key)
	}
	return nil, nil
}

// buildTargetDimensions 组装 Apple Ads 定向对象；更新时保留空维度兼容，创建时仅提交实际选择的字段。
func buildTargetDimensions(reqTargetCountries []string, extra map[string]any, includeEmptyUpdateDimensions bool) *asasdk.TargetDimensions {
	targetCountries := reqTargetCountries
	if len(targetCountries) == 0 {
		targetCountries = parseExtraStringSlice(extra, "target_country", "countries_or_regions")
	}
	deviceClasses := parseExtraStringSlice(extra, "device_class", "device_classes")
	genders := parseExtraStringSlice(extra, "gender", "genders")
	audienceUserType := strings.ToUpper(strings.TrimSpace(gconv.String(extra[consts.AppleAdsExtraKeyAudienceUserType])))
	audienceAppIDs := parseExtraStringSlice(extra, "audience_app_ids")
	// 本次调整：请求绑定后的年龄值可能为字符串、浮点或 json.Number，统一转换以保证年龄定向写入 Apple 请求。
	ageMin := gconv.Int(extra["age_min"])
	ageMax := gconv.Int(extra["age_max"])

	var td asasdk.TargetDimensions
	hasAny := false
	if len(targetCountries) > 0 {
		td.Country = &asasdk.CountryCriteria{Included: targetCountries}
		hasAny = true
	}
	if len(deviceClasses) > 0 {
		included := make([]asasdk.AdGroupDeviceClass, 0, len(deviceClasses))
		for _, dc := range deviceClasses {
			switch strings.ToUpper(strings.TrimSpace(dc)) {
			case "IPHONE":
				included = append(included, asasdk.AdGroupDeviceClassIphone)
			case "IPAD":
				included = append(included, asasdk.AdGroupDeviceClassIpad)
			}
		}
		if len(included) > 0 {
			td.DeviceClass = &asasdk.DeviceClassCriteria{Included: included}
			hasAny = true
		}
	}
	if len(genders) > 0 {
		included := make([]asasdk.AdGroupGender, 0, len(genders))
		for _, g := range genders {
			switch strings.ToUpper(strings.TrimSpace(g)) {
			case "F", "FEMALE":
				included = append(included, asasdk.AdGroupGenderFemale)
			case "M", "MALE":
				included = append(included, asasdk.AdGroupGenderMale)
			}
		}
		if len(included) > 0 {
			td.Gender = &asasdk.GenderCriteria{Included: included}
			hasAny = true
		}
	}
	if ageMin > 0 || ageMax > 0 {
		td.Age = &asasdk.AgeCriteria{
			Included: []*asasdk.AgeRange{{
				MinAge: int32(ageMin),
				MaxAge: int32(ageMax),
			}},
		}
		hasAny = true
	}
	if audienceUserType != "" && audienceUserType != consts.AppleAdsAudienceUserTypeAll && len(audienceAppIDs) > 0 {
		criteria := &asasdk.AppDownloaderCriteria{}
		switch audienceUserType {
		case consts.AppleAdsAudienceUserTypeNew:
			criteria.Excluded = audienceAppIDs
		case consts.AppleAdsAudienceUserTypeOtherApps, consts.AppleAdsAudienceUserTypeReturning:
			criteria.Included = audienceAppIDs
		}
		if len(criteria.Included) > 0 || len(criteria.Excluded) > 0 {
			td.AppDownloaders = criteria
			hasAny = true
		}
	}
	if !hasAny {
		return nil
	}
	if includeEmptyUpdateDimensions {
		// 本次调整：ASA 更新广告组时，即使未限制年龄、行政区和城市，也要求携带这三个空对象。
		if td.Age == nil {
			td.Age = &asasdk.AgeCriteria{}
		}
		td.AdminArea = &asasdk.AdminAreaCriteria{}
		td.Locality = &asasdk.LocalityCriteria{}
	}
	return &td
}

// resolveASAAdGroupCountryIDs 将前端传入的 ISO 国家码解析为 Platform API V1 广告组定向所需的 Geo country ID。
func (a *Adapter) resolveASAAdGroupCountryIDs(ctx context.Context, accountInfo string, companyId int, countries []string) ([]string, error) {
	if len(countries) == 0 {
		return countries, nil
	}
	resolved := make([]string, len(countries))
	missingCodes := make(map[string]struct{})
	for index, country := range countries {
		country = strings.TrimSpace(country)
		if _, err := strconv.ParseInt(country, 10, 64); err == nil && country != "" {
			resolved[index] = country
			continue
		}
		code := strings.ToUpper(country)
		resolved[index] = code
		if code != "" {
			missingCodes[code] = struct{}{}
		}
	}
	if len(missingCodes) == 0 {
		return resolved, nil
	}

	path := "search/geo?supplySource=" + consts.AppleAdsPlatformGeoSupplySourceAppStore +
		"&entity=" + consts.AppleAdsPlatformGeoEntityCountry + "&query=*&pageSize=1000"
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("查询 Apple Ads Geo 国家列表失败: %w", err)
	}
	var response struct {
		Result []struct {
			ID            string `json:"id"`
			CountryRegion string `json:"countryOrRegion"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads Geo 国家列表失败: %w", err)
	}
	idByCode := make(map[string]string, len(response.Result))
	for _, item := range response.Result {
		code := strings.ToUpper(strings.TrimSpace(item.CountryRegion))
		id := strings.TrimSpace(item.ID)
		if code != "" && id != "" {
			idByCode[code] = id
		}
	}
	for index, country := range resolved {
		if _, err := strconv.ParseInt(country, 10, 64); err == nil {
			continue
		}
		id, ok := idByCode[country]
		if !ok {
			return nil, &adapter.AdPlatformError{
				Code:       "INVALID_PARAM",
				Message:    fmt.Sprintf("Apple Ads 不支持的广告组定向国家: %s", countries[index]),
				Platform:   network,
				RawMessage: "Geo country ID not found",
			}
		}
		resolved[index] = id
	}
	return resolved, nil
}

func asaTargetDimensionStrings(td *asasdk.TargetDimensions, kind string) []string {
	if td == nil {
		return []string{}
	}
	if kind == "device" && td.DeviceClass != nil {
		result := make([]string, 0, len(td.DeviceClass.Included))
		for _, value := range td.DeviceClass.Included {
			result = append(result, string(value))
		}
		return result
	}
	if kind == "gender" && td.Gender != nil {
		result := make([]string, 0, len(td.Gender.Included))
		for _, value := range td.Gender.Included {
			result = append(result, string(value))
		}
		return result
	}
	return []string{}
}

func asaTargetDimensionAge(td *asasdk.TargetDimensions, min bool) int {
	if td == nil || td.Age == nil || len(td.Age.Included) == 0 || td.Age.Included[0] == nil {
		return 0
	}
	if min {
		return int(td.Age.Included[0].MinAge)
	}
	return int(td.Age.Included[0].MaxAge)
}

// defaultCurrency fallback when no currency is known.
const defaultCurrency = "RMB"

func normalizeAsaCurrencyCode(currency string) string {
	code := strings.ToUpper(strings.TrimSpace(currency))
	switch code {
	case "", "RMB":
		return "RMB"
	case "CNY":
		// ASA org currency code for Chinese Yuan is RMB.
		return "RMB"
	default:
		return util.NormalizeCurrencyCode(code)
	}
}

func resolveCurrency(accountInfo string, extra map[string]any) string {
	// For ASA, organization currency must match exactly in payload.
	// Always prefer configured org currency from account credentials.
	if creds, err := (&Adapter{}).parseCredentials(accountInfo); err == nil {
		if c := strings.ToUpper(strings.TrimSpace(creds.Currency)); c != "" {
			return normalizeAsaCurrencyCode(c)
		}
	}

	// Fallback to request currency if credentials are missing.
	if v, ok := extra["currency"].(string); ok {
		if c := strings.ToUpper(strings.TrimSpace(v)); c != "" {
			return normalizeAsaCurrencyCode(c)
		}
	}
	return normalizeAsaCurrencyCode(defaultCurrency)
}

// resolveCampaignUpdateCurrency 优先使用本地广告系列原始数据中的实际币种，缺失时回退广告账号配置。
func resolveCampaignUpdateCurrency(accountInfo, entityCurrency string, extra map[string]any) string {
	if currency := strings.TrimSpace(entityCurrency); currency != "" {
		return normalizeAsaCurrencyCode(currency)
	}
	return resolveCurrency(accountInfo, extra)
}

func campaignCurrency(c *asasdk.Campaign) string {
	if c == nil {
		return ""
	}
	if c.DailyBudgetAmount != nil {
		if cur := strings.ToUpper(strings.TrimSpace(c.DailyBudgetAmount.Currency)); cur != "" {
			return cur
		}
	}
	if c.BudgetAmount != nil {
		if cur := strings.ToUpper(strings.TrimSpace(c.BudgetAmount.Currency)); cur != "" {
			return cur
		}
	}
	return ""
}

// --- Campaign mapping ---

// mapCampaign 将 ASA 广告系列转换为统一适配器模型，并保留广告位置等平台字段供同步落库；
// 本次修复：Apple 可能在 status=PAUSED 时通过 deleted、displayStatus 或 servingStateReasons 标记已移除，统一映射为 DELETED，避免本地继续显示暂停。
// 千展费用不再从 Apple 报表接口获取，列表按花费/展示数现场计算，故此处不再携带 AvgCpm。
func mapCampaign(c *asasdk.Campaign) *adapter.Campaign {
	startDate := ""
	if !c.StartTime.IsZero() {
		// 保留完整 UTC 挂钟时间（与广告组口径一致），供列表/编辑按组织时区换算展示；截断成日期会导致时间丢失。
		startDate = c.StartTime.Format("2006-01-02 15:04:05")
	}
	endDate := ""
	if c.EndTime != nil && !c.EndTime.IsZero() {
		endDate = c.EndTime.Format("2006-01-02 15:04:05")
	}

	// 分离总预算和日预算
	budgetAmount := moneyToCents(c.BudgetAmount)
	dailyBudgetAmount := int64(0)
	budgetType := "LIFETIME"
	if c.DailyBudgetAmount != nil {
		dailyBudgetAmount = moneyToCents(c.DailyBudgetAmount)
		budgetType = "DAILY"
	}
	marshal, _ := json.Marshal(c)
	appID := ""
	if c.AdamID > 0 {
		appID = strconv.FormatInt(c.AdamID, 10)
	}

	status := asaCampaignStatusToAdapter(c.Status)
	if asaCampaignIsDeleted(c) {
		status = adapter.StatusDeleted
	}

	return &adapter.Campaign{
		PlatformId:         fmt.Sprintf("%d", c.ID),
		AppId:              appID,
		CountriesOrRegions: append([]string(nil), c.CountriesOrRegions...),
		SupplySources:      asaSupplySourceStrings(c.SupplySources),
		Name:               c.Name,
		Status:             status,
		BudgetAmount:       budgetAmount,
		DailyBudgetAmount:  dailyBudgetAmount,
		BudgetType:         budgetType,
		StartDate:          startDate,
		EndDate:            endDate,
		Network:            network,
		RawData:            marshal,
	}
}

// asaCampaignIsDeleted 判断 Apple 广告系列是否已被平台移除，兼容 Platform API 返回的多种删除标记。
func asaCampaignIsDeleted(c *asasdk.Campaign) bool {
	if c == nil {
		return false
	}
	if c.Deleted || strings.EqualFold(strings.TrimSpace(string(c.DisplayStatus)), consts.AppleAdsCampaignDisplayStatusDeleted) {
		return true
	}
	for _, reason := range c.ServingStateReasons {
		if strings.EqualFold(strings.TrimSpace(string(reason)), consts.AppleAdsCampaignServingStateReasonDeletedByUser) {
			return true
		}
	}
	return false
}

// asaSupplySourceStrings 将 ASA SDK 的广告位置枚举转换为统一适配器模型，供实体同步直接落库。
func asaSupplySourceStrings(sources []asasdk.CampaignSupplySource) []string {
	result := make([]string, 0, len(sources))
	for _, source := range sources {
		if value := strings.TrimSpace(string(source)); value != "" {
			result = append(result, value)
		}
	}
	return result
}

// mapCampaignFromRaw 从 Apple Platform V1 返回的广告系列原始 JSON 生成统一模型。
// 详情接口（GET campaigns/{id}）与列表接口（POST campaigns/find）返回同一 Campaign 资源，
// 共用此函数可保证状态、RawData 和出价字段在两条链路完全一致，供创建与同步落库复用。
func mapCampaignFromRaw(raw json.RawMessage) (*adapter.Campaign, error) {
	var campaign asasdk.Campaign
	if err := json.Unmarshal(raw, &campaign); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列数据失败: %w", err)
	}
	mapped := mapCampaign(&campaign)
	mapped.RawData = append([]byte(nil), raw...)
	mapped.BiddingStrategy, mapped.TargetCpaAmount = asaCampaignBiddingSettings(raw)
	return mapped, nil
}

// --- AdGroup mapping ---

// mapAdGroup 将 ASA 广告组转换为统一模型，报表指标由列表查询单独补充。
func mapAdGroup(ag *asasdk.AdGroup) *adapter.AdGroup {
	return mapAdGroupWithReportingMeta(ag, nil)
}

// mapAdGroupWithReportingMeta 将 ASA 广告组及广告组报表千展费用转换为统一模型。
func mapAdGroupWithReportingMeta(ag *asasdk.AdGroup, meta *asaAdGroupReportingMeta) *adapter.AdGroup {
	bidAmount := moneyToCents(ag.DefaultBidAmount)
	bidType := "CPC"
	switch ag.PricingModel {
	case asasdk.AdGroupPricingModelCPM:
		bidType = "CPM"
	}
	targetCpaAmount := int64(0)
	if ag.CpaGoal != nil {
		targetCpaAmount = moneyToCents(ag.CpaGoal)
	}
	targetCountries := make([]string, 0)
	if ag.TargetDimensions != nil && ag.TargetDimensions.Country != nil {
		targetCountries = append(targetCountries, ag.TargetDimensions.Country.Included...)
	}
	startDate := ""
	if !ag.StartTime.IsZero() {
		startDate = ag.StartTime.Format("2006-01-02 15:04:05")
	}
	endDate := ""
	if !ag.EndTime.IsZero() {
		endDate = ag.EndTime.Format("2006-01-02 15:04:05")
	}

	avgCpmAmount := int64(0)
	avgCpmCurrency := ""
	if meta != nil {
		avgCpmAmount = meta.AvgCpmAmount
		avgCpmCurrency = meta.AvgCpmCurrency
	}

	return &adapter.AdGroup{
		PlatformId:      fmt.Sprintf("%d:%d", ag.CampaignID, ag.ID),
		CampaignId:      fmt.Sprintf("%d", ag.CampaignID),
		Name:            ag.Name,
		Status:          asaAdGroupStatusToAdapter(ag.Status),
		BidAmount:       bidAmount,
		BidType:         bidType,
		AvgCpmAmount:    avgCpmAmount,
		AvgCpmCurrency:  avgCpmCurrency,
		TargetCpaAmount: targetCpaAmount,
		TargetCountry:   targetCountries,
		Network:         network,
		RawData: map[string]any{
			"display_status":            ag.DisplayStatus,
			"serving_status":            ag.ServingStatus,
			"serving_state_reasons":     ag.ServingStateReasons,
			"deleted":                   ag.Deleted,
			"pricing_model":             ag.PricingModel,
			"target_cpa_amount":         targetCpaAmount,
			"automated_keywords_opt_in": ag.AutomatedKeywordsOptIn,
			"targeting_dimensions":      ag.TargetDimensions,
			"device_classes":            asaTargetDimensionStrings(ag.TargetDimensions, "device"),
			"genders":                   asaTargetDimensionStrings(ag.TargetDimensions, "gender"),
			"age_min":                   asaTargetDimensionAge(ag.TargetDimensions, true),
			"age_max":                   asaTargetDimensionAge(ag.TargetDimensions, false),
			"start_time":                ag.StartTime,
			"end_time":                  ag.EndTime,
			"start_date":                startDate,
			"end_date":                  endDate,
		},
	}
}

// parseAdGroupId 解析“广告系列平台ID:广告组平台ID”复合标识。
// 本次调整：统一使用常量维护复合标识分隔符，确保否定关键词落库值与平台请求解析规则一致。
func parseAdGroupId(adGroupId string) (int64, int64, error) {
	parts := strings.SplitN(adGroupId, consts.AppleAdsAdGroupEntityIDSeparator, 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid adGroupId format (expected campaignId:adGroupId): %s", adGroupId)
	}
	cid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid campaignId in adGroupId %q: %w", adGroupId, err)
	}
	agid, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid adGroupId in %q: %w", adGroupId, err)
	}
	return cid, agid, nil
}

// ============================================================
// Campaign CRUD
// ============================================================

// ListCampaigns 使用 Apple Ads campaigns/find 按应用 ID、状态和分页条件查询广告系列，保留出价策略和目标 CPA 原始字段供同步任务更新。
func (a *Adapter) ListCampaigns(ctx context.Context, accountInfo string, companyId int, opts adapter.ListOptions) (*adapter.ListResult[adapter.Campaign], error) {
	pageSize := consts.AppleAdsCampaignListDefaultPageSize
	if opts.PageSize > 0 {
		pageSize = opts.PageSize
	}
	offset := 0
	if opts.Page > 1 {
		offset = (opts.Page - 1) * pageSize
	}

	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsCampaignsFindPath, asaCampaignListSelector(opts, pageSize, offset), nil)
	if err != nil {
		return nil, wrapErr("ListCampaigns failed", err)
	}
	var rawResponse asaCampaignListRawResponse
	if err := json.Unmarshal(rawBody, &rawResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列列表响应失败: %w", err)
	}

	items := make([]*adapter.Campaign, 0, len(rawResponse.Campaigns))
	for _, rawCampaign := range rawResponse.Campaigns {
		mapped, err := mapCampaignFromRaw(rawCampaign)
		if err != nil {
			return nil, wrapErr("ListCampaigns failed", err)
		}
		// Filter by status if requested
		if opts.Status != "" && opts.Status != consts.AppleAdsListStatusAll {
			if mapped.Status != opts.Status {
				continue
			}
		}
		items = append(items, mapped)
	}

	total := len(items)
	if rawResponse.Pagination != nil {
		total = int(rawResponse.Pagination.TotalResults)
	}

	return &adapter.ListResult[adapter.Campaign]{Items: items, Total: total}, nil
}

// asaCampaignBiddingSettings 从 Apple Ads 原始广告系列数据提取出价策略和目标每次转化费用，并将金额转换为分。
// 本次调整：Platform V1 的 MAX_CONVERSIONS 响应可能只返回 defaultBidAmount，缺少旧 API 的 targetCpa；自动出价场景回退读取 defaultBidAmount。
func asaCampaignBiddingSettings(raw []byte) (string, int64) {
	var campaign struct {
		BiddingStrategy  string        `json:"biddingStrategy"`
		TargetCpa        *asasdk.Money `json:"targetCpa"`
		DefaultBidAmount *asasdk.Money `json:"defaultBidAmount"`
	}
	if err := json.Unmarshal(raw, &campaign); err != nil {
		return "", 0
	}
	strategy := strings.TrimSpace(campaign.BiddingStrategy)
	targetCpaAmount := moneyToCents(campaign.TargetCpa)
	if targetCpaAmount == 0 && strings.EqualFold(strategy, consts.AppleAdsBiddingStrategyMaxConversions) {
		targetCpaAmount = moneyToCents(campaign.DefaultBidAmount)
	}
	return strategy, targetCpaAmount
}

// asaCampaignListSelector 根据列表选项生成 Apple Ads 广告系列的 adamId、状态查询条件，并固定按 ID 排序保障分页结果稳定。
func asaCampaignListSelector(opts adapter.ListOptions, pageSize int, offset int) *asasdk.Selector {
	selector := &asasdk.Selector{
		OrderBy: []*asasdk.Sorting{{
			Field:     consts.AppleAdsCampaignSelectorFieldID,
			SortOrder: asasdk.SortingOrderAscending,
		}},
		Pagination: &asasdk.Pagination{
			Limit:  uint32(pageSize),
			Offset: uint32(offset),
		},
	}

	if appID := strings.TrimSpace(opts.AppId); appID != "" {
		selector.Conditions = append(selector.Conditions, &asasdk.Condition{
			Field:    consts.AppleAdsCampaignSelectorFieldAdamID,
			Operator: asasdk.ConditionOperatorEquals,
			Values:   []string{appID},
		})
	}

	switch opts.Status {
	case adapter.StatusActive:
		selector.Conditions = append(selector.Conditions, &asasdk.Condition{
			Field:    consts.AppleAdsCampaignSelectorFieldStatus,
			Operator: asasdk.ConditionOperatorEquals,
			Values:   []string{consts.AppleAdsStatusEnabled},
		})
	case adapter.StatusPaused:
		selector.Conditions = append(selector.Conditions, &asasdk.Condition{
			Field:    consts.AppleAdsCampaignSelectorFieldStatus,
			Operator: asasdk.ConditionOperatorEquals,
			Values:   []string{consts.AppleAdsStatusPaused},
		})
	}
	return selector
}

// GetCampaign 通过 Apple Ads Platform V1 查询单个广告系列并转换为统一模型。
func (a *Adapter) GetCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) (*adapter.Campaign, error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	raw, err := a.getASACampaignRaw(ctx, accountInfo, companyId, cid)
	if err != nil {
		return nil, wrapErr("GetCampaign failed", err)
	}
	if len(raw) == 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "NOT_FOUND",
			Message:  fmt.Sprintf("campaign %s not found", campaignId),
			Platform: network,
		}
	}
	mapped, err := mapCampaignFromRaw(raw)
	if err != nil {
		return nil, wrapErr("GetCampaign failed", err)
	}
	return mapped, nil
}

// getASACampaignRaw 通过 Platform API V1 查询单个广告系列并返回原始 JSON。
// 详情接口的 data 与列表接口的 data[] 使用同一 Campaign 资源定义，保留原文可让两条链路共用同一映射逻辑。
func (a *Adapter) getASACampaignRaw(ctx context.Context, accountInfo string, companyId int, campaignID int64) (json.RawMessage, error) {
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodGet, fmt.Sprintf("campaigns/%d", campaignID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var campaign asasdk.Campaign
	if err := json.Unmarshal(response.Data, &campaign); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列详情失败: %w", err)
	}
	if campaign.ID <= 0 {
		return nil, nil
	}
	return response.Data, nil
}

// asaCampaignListReportDateRange 返回报表查询的近 30 天 UTC 日期范围；传入广告系列时以最晚的系列开始日收窄起点。
// 广告系列 avgCPM 报表请求移除后，仅广告组报表（传 nil）使用此函数。
func asaCampaignListReportDateRange(campaigns []*asasdk.Campaign) (time.Time, time.Time) {
	now := time.Now().UTC()
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -29)
	for _, campaign := range campaigns {
		if campaign == nil || campaign.StartTime.IsZero() {
			continue
		}
		campaignStart := campaign.StartTime.Time.UTC()
		campaignStart = time.Date(campaignStart.Year(), campaignStart.Month(), campaignStart.Day(), 0, 0, 0, 0, time.UTC)
		if campaignStart.After(start) && !campaignStart.After(end) {
			start = campaignStart
		}
	}
	return start, end
}

// sanitizeASACampaignCreatePayload 清理 ASA 创建广告系列时 SDK 序列化出的只读字段。
func sanitizeASACampaignCreatePayload(rawPayload map[string]any) {
	// 本次修复：adChannelType 仅用于响应和本地广告位置校验，Apple Ads 创建接口不接受该字段。
	delete(rawPayload, consts.AppleAdsRawFieldAdChannelType)
	delete(rawPayload, consts.AppleAdsRawFieldModificationTime)
}

// applyASACampaignCreateSettlementFields 在创建广告系列时把预算订单分配或标准账单发票明细写入 Platform V1 请求体。
// Apple 将 campaign 级 invoiceDetail 视为标准账单，与预算订单（sharedBudgets，错误详情中记为 budgets[0]）互斥：
// 选择预算订单时只提交 sharedBudgets，不能携带预算订单自带的 invoiceDetail，否则创建会返回
// VALIDATION_ERROR: INVOICE_DETAILS_AND_BUDGET_ORDER_CANNOT_BE_SET。发票明细仍在本地扩展字段保留供回显。
// 编辑请求不调用此函数：预算订单属于 Apple Ads 组织级资源，PUT /v1/campaigns/{id} 携带
// sharedBudgets/invoiceDetail 时会返回 403 FORBIDDEN “User does not have required permissions”，
// 因此编辑时只同步其他广告系列字段，结算信息仅保留在本地扩展字段。
func applyASACampaignCreateSettlementFields(extra map[string]any, payload map[string]any) {
	settlementType := strings.ToUpper(strings.TrimSpace(gconv.String(extra[consts.AppleAdsExtraKeySettlementType])))
	if settlementType == consts.AppleAdsSettlementTypeBudgetOrder {
		// 防御性清理：避免上游把预算订单自带的发票明细带入创建请求，触发 Apple 互斥校验。
		delete(payload, "invoiceDetail")
		if budgetID := gconvInt64(extra[consts.AppleAdsExtraKeySharedBudgetID]); budgetID > 0 {
			payload["sharedBudgets"] = []map[string]any{{"budgetId": budgetID}}
		}
		return
	}
	if settlementType == consts.AppleAdsSettlementTypeStandardBilling {
		delete(payload, "sharedBudgets")
		if detail := buildASAInvoiceDetail(extra[consts.AppleAdsExtraKeyInvoiceDetail]); len(detail) > 0 {
			payload["invoiceDetail"] = detail
		}
	}
}

// hasASACampaignSettlementExtra 判断编辑请求是否携带结算字段，仅用于记录“未同步 Apple”的告警。
func hasASACampaignSettlementExtra(extra map[string]any) bool {
	if extra == nil {
		return false
	}
	for _, key := range []string{consts.AppleAdsExtraKeySettlementType, consts.AppleAdsExtraKeySharedBudgetID, consts.AppleAdsExtraKeyInvoiceDetail} {
		if _, exists := extra[key]; exists {
			return true
		}
	}
	return false
}

// buildASAInvoiceDetail 从预算订单携带的发票明细中筛选出平台创建广告系列支持的字段。
func buildASAInvoiceDetail(value any) map[string]any {
	raw, ok := value.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	keys := []string{"name", "orderNumber", "clientName", "primaryBuyerName", "primaryBuyerEmail", "billingEmail"}
	detail := make(map[string]any, len(keys))
	for _, key := range keys {
		if text, ok := raw[key].(string); ok {
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				detail[key] = trimmed
			}
		}
	}
	return detail
}

func (a *Adapter) CreateCampaign(ctx context.Context, accountInfo string, companyId int, req adapter.CreateCampaignReq) (*adapter.Campaign, error) {
	currency := resolveCurrency(accountInfo, req.Extra)
	campaign := &asasdk.Campaign{
		Name: req.Name,
	}

	// 处理预算类型
	switch req.BudgetType {
	case "DAILY":
		// 日预算优先使用 DailyBudgetAmount,如果为0则使用 BudgetAmount
		if req.Extra != nil {
			if dailyAmt := parseExtraInt64(req.Extra, "daily_budget_amount"); dailyAmt > 0 {
				campaign.DailyBudgetAmount = centsToMoney(dailyAmt, currency)
			} else if req.BudgetAmount > 0 {
				campaign.DailyBudgetAmount = centsToMoney(req.BudgetAmount, currency)
			}
		} else if req.BudgetAmount > 0 {
			campaign.DailyBudgetAmount = centsToMoney(req.BudgetAmount, currency)
		}
	default:
		// 总预算
		if req.BudgetAmount > 0 {
			campaign.BudgetAmount = centsToMoney(req.BudgetAmount, currency)
		}
	}

	if t, ok := parseCampaignDateTime(req.StartDate); ok {
		campaign.StartTime = asasdk.DateTime{Time: t}
	}
	if t, ok := parseCampaignDateTime(req.EndDate); ok {
		campaign.EndTime = &asasdk.DateTime{Time: t}
	}

	// Supply sources from extra
	if ss, ok := req.Extra["supply_sources"]; ok {
		switch vv := ss.(type) {
		case []string:
			for _, s := range vv {
				s = strings.TrimSpace(s)
				if s != "" {
					campaign.SupplySources = append(campaign.SupplySources, asasdk.CampaignSupplySource(s))
				}
			}
		case []any:
			for _, it := range vv {
				if s, ok := it.(string); ok {
					s = strings.TrimSpace(s)
					if s != "" {
						campaign.SupplySources = append(campaign.SupplySources, asasdk.CampaignSupplySource(s))
					}
				}
			}
		case string:
			for _, s := range strings.Split(vv, ",") {
				s = strings.TrimSpace(s)
				if s != "" {
					campaign.SupplySources = append(campaign.SupplySources, asasdk.CampaignSupplySource(s))
				}
			}
		}
	}
	if len(campaign.SupplySources) == 0 {
		campaign.SupplySources = []asasdk.CampaignSupplySource{asasdk.CampaignSupplySourceAppstoreSearchResults}
	}

	// adamId from req.app_id (preferred), fallback to extra.adam_id
	if req.AppId != "" {
		if adamId, err := strconv.ParseInt(req.AppId, 10, 64); err == nil {
			campaign.AdamID = adamId
		}
	} else if v, ok := req.Extra["adam_id"]; ok {
		switch adamId := v.(type) {
		case float64:
			campaign.AdamID = int64(adamId)
		case int64:
			campaign.AdamID = adamId
		case string:
			if parsed, err := strconv.ParseInt(adamId, 10, 64); err == nil {
				campaign.AdamID = parsed
			}
		}
	}

	// Countries or regions
	if countries, ok := req.Extra["countries_or_regions"]; ok {
		switch vv := countries.(type) {
		case []string:
			for _, c := range vv {
				c = strings.TrimSpace(c)
				if c != "" {
					campaign.CountriesOrRegions = append(campaign.CountriesOrRegions, c)
				}
			}
		case []any:
			for _, it := range vv {
				if c, ok := it.(string); ok {
					c = strings.TrimSpace(c)
					if c != "" {
						campaign.CountriesOrRegions = append(campaign.CountriesOrRegions, c)
					}
				}
			}
		case string:
			for _, c := range strings.Split(vv, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					campaign.CountriesOrRegions = append(campaign.CountriesOrRegions, c)
				}
			}
		}
	}

	// ad channel type
	if adChannelType, ok := req.Extra["ad_channel_type"].(string); ok && adChannelType != "" {
		campaign.AdChannelType = asasdk.CampaignAdChannelType(adChannelType)
	}
	if err := validateAsaSupplySources(string(campaign.AdChannelType), campaign.SupplySources); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network}
	}
	campaign.SupplySources = normalizeAsaSupplySources(string(campaign.AdChannelType), campaign.SupplySources)

	// billing event：Platform API 要求必填，缺省时按广告位置兜底，避免创建请求缺少 billingEvent。
	campaign.BillingEvent = resolveASACampaignBillingEvent(req.Extra, campaign.SupplySources)
	if status := normalizeASAPlatformAdStatus(gconv.String(req.Extra[consts.AppleAdsExtraKeyStatus])); status != "" {
		campaign.Status = asasdk.CampaignStatus(status)
	}
	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(campaign); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] CreateCampaign request payload marshal failed err=%v", marshalErr)
	}
	// 清理 SDK 生成的创建接口不支持字段，避免读取模型字段被原样提交到 ASA。
	sanitizeASACampaignCreatePayload(rawPayload)
	// 本次修复：Platform API 创建广告系列要求首个请求携带出价策略，缺省时按原有行为使用 MANUAL_CPT。
	applyASACampaignCreateBiddingFields(accountInfo, req.Extra, rawPayload)
	// LOC 账号选择预算订单结算时只附加 sharedBudgets（发票明细与预算订单互斥）；日预算仍为平台必填项，继续保留。
	applyASACampaignCreateSettlementFields(req.Extra, rawPayload)
	if v, ok := rawPayload["budgetAmount"]; ok && v == nil {
		delete(rawPayload, "budgetAmount")
	}
	if v, ok := rawPayload["dailyBudgetAmount"]; ok && v == nil {
		delete(rawPayload, "dailyBudgetAmount")
	}
	if v, ok := rawPayload["startTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "startTime")
	}
	if v, ok := rawPayload["endTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "endTime")
	}
	// Use ASA-friendly datetime layout with millisecond precision.
	if t, ok := parseCampaignDateTime(req.StartDate); !ok {
		delete(rawPayload, "startTime")
	} else {
		rawPayload["startTime"] = t.Format("2006-01-02T15:04:05.000")
	}
	if t, ok := parseCampaignDateTime(req.EndDate); !ok {
		delete(rawPayload, "endTime")
	} else {
		rawPayload["endTime"] = t.Format("2006-01-02T15:04:05.000")
	}
	if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
		logger.Infof("[ASA] CreateCampaign request payload body=%s", string(b))
	} else {
		logger.Warnf("[ASA] CreateCampaign request payload marshal failed err=%v", marshalErr)
	}

	var createResp map[string]any
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, "campaigns", rawPayload, &createResp); err != nil {
		if shouldRetryCreateCampaignWithoutStartTime(err) {
			retryPayloads := make([]struct {
				label   string
				payload map[string]any
			}, 0, 3)
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				noStartTime := cloneMap(rawPayload)
				delete(noStartTime, "startTime")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without startTime", payload: noStartTime})
			}
			if _, hasSupplySources := rawPayload["supplySources"]; hasSupplySources {
				noSupplySources := cloneMap(rawPayload)
				delete(noSupplySources, "supplySources")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without supplySources", payload: noSupplySources})
			}
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				if _, hasSupplySources := rawPayload["supplySources"]; hasSupplySources {
					lightPayload := cloneMap(rawPayload)
					delete(lightPayload, "startTime")
					delete(lightPayload, "supplySources")
					retryPayloads = append(retryPayloads, struct {
						label   string
						payload map[string]any
					}{label: "without startTime and supplySources", payload: lightPayload})
				}
			}
			for _, retry := range retryPayloads {
				if b, marshalErr := json.Marshal(retry.payload); marshalErr == nil {
					logger.Warnf("[ASA] CreateCampaign retry %s due to INVALID_FORMAT payload=%s", retry.label, string(b))
				}
				createResp = map[string]any{}
				if retryErr := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, "campaigns", retry.payload, &createResp); retryErr == nil {
					goto created
				}
			}
		}
		return nil, wrapErr("CreateCampaign failed", err)
	}
created:
	campaignID := extractCampaignIDFromCreateResponse(createResp)
	if campaignID <= 0 {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "CreateCampaign response missing campaign id",
			Platform:   network,
			RawMessage: gconv.String(createResp),
		}
	}
	// 本次修复：创建成功后的详情回读统一复用 Platform API V1 链路，避免旧 SDK 解析非 JSON 响应失败。
	// 与列表同步共用原始 JSON 映射逻辑，确保创建后落库的状态和 raw_data 与后续同步一致。
	rawResp, err := a.getASACampaignRaw(ctx, accountInfo, companyId, campaignID)
	if err != nil {
		return nil, wrapErr("GetCampaign after CreateCampaign failed", err)
	}
	if len(rawResp) == 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "PLATFORM_ERROR",
			Message:  "GetCampaign after CreateCampaign returned nil campaign",
			Platform: network,
		}
	}
	var resp asasdk.Campaign
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		return nil, wrapErr("GetCampaign after CreateCampaign failed", err)
	}

	// bidding strategy: MANUAL_CPT (default) / MAX_CONVERSIONS
	if payload := buildCampaignBiddingPayload(accountInfo, req.Extra); payload != nil {
		biddingCurrency := currency
		if currentCurrency := campaignCurrency(&resp); currentCurrency != "" {
			biddingCurrency = currentCurrency
		}
		// 本次调整：目标 CPA 必须使用当前广告系列实际币种，避免账号配置币种已变更时被 Apple Ads 以组织币种不一致拒绝。
		if campaignObj, ok := payload["campaign"].(map[string]any); ok {
			_ = overrideCampaignMoneyCurrency(campaignObj, biddingCurrency)
		}
		if b, marshalErr := json.Marshal(payload); marshalErr == nil {
			logger.Infof("[ASA] CreateCampaign biddingStrategy payload campaignId=%d body=%s", resp.ID, string(b))
		}
		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf("campaigns/%d", resp.ID), payload, nil); err != nil {
			return nil, wrapErr("UpdateCampaign bidding strategy failed", err)
		}
		if isMaxConversionsBiddingPayload(payload) {
			if err := a.ensureAutomatedAdGroup(ctx, accountInfo, companyId, resp.ID); err != nil {
				return nil, wrapErr("Create MAX_CONVERSIONS automated ad group failed", err)
			}
		}
	}
	createdCampaign, err := mapCampaignFromRaw(rawResp)
	if err != nil {
		return nil, wrapErr("MapCampaign after CreateCampaign failed", err)
	}
	return createdCampaign, nil
}

// buildASACampaignUpdatePayload 组装 Platform V1 更新广告系列的请求体。
// 编辑请求不附带 sharedBudgets/invoiceDetail：预算订单属于 Apple Ads 组织级资源，
// PUT /v1/campaigns/{id} 携带这些字段时会返回 403 FORBIDDEN
// "User does not have required permissions"，导致名称、预算、排期等普通更新一并失败。
func buildASACampaignUpdatePayload(currency string, req adapter.UpdateCampaignReq) (map[string]any, error) {
	update := &asasdk.CampaignUpdate{}
	if req.Name != nil {
		update.Name = *req.Name
	}

	// ASA 不接受 0 预算；前端未填写时可能回传 0，这里忽略避免 400。
	if req.BudgetAmount != nil || req.BudgetType != nil {
		budgetType := ""
		if req.BudgetType != nil {
			budgetType = *req.BudgetType
		}
		if req.BudgetAmount != nil && *req.BudgetAmount > 0 {
			if budgetType == "DAILY" {
				update.DailyBudgetAmount = centsToMoney(*req.BudgetAmount, currency)
			} else {
				update.BudgetAmount = centsToMoney(*req.BudgetAmount, currency)
			}
		}
	}

	if v, ok := req.Extra["daily_budget_amount"]; ok {
		switch vv := v.(type) {
		case float64:
			if vv > 0 {
				update.DailyBudgetAmount = centsToMoney(int64(vv), currency)
			}
		case int64:
			if vv > 0 {
				update.DailyBudgetAmount = centsToMoney(vv, currency)
			}
		case int:
			if vv > 0 {
				update.DailyBudgetAmount = centsToMoney(int64(vv), currency)
			}
		}
	}
	if countries, ok := req.Extra["countries_or_regions"]; ok {
		switch vv := countries.(type) {
		case []string:
			for _, c := range vv {
				c = strings.TrimSpace(c)
				if c != "" {
					update.CountriesOrRegions = append(update.CountriesOrRegions, c)
				}
			}
		case []any:
			for _, it := range vv {
				if c, ok := it.(string); ok {
					c = strings.TrimSpace(c)
					if c != "" {
						update.CountriesOrRegions = append(update.CountriesOrRegions, c)
					}
				}
			}
		case string:
			for _, c := range strings.Split(vv, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					update.CountriesOrRegions = append(update.CountriesOrRegions, c)
				}
			}
		}
	}

	updateReq := &asasdk.UpdateCampaignRequest{Campaign: update}
	// 清理 SDK 序列化出的空 locInvoiceDetails，避免 Platform V1 拒绝不支持的空对象。
	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(updateReq); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] buildASACampaignUpdatePayload marshal failed err=%v", marshalErr)
		rawPayload = map[string]any{"campaign": map[string]any{}}
	}
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok {
		return rawPayload, nil
	}
	_ = overrideCampaignMoneyCurrency(campaignObj, currency)
	if v, exists := campaignObj["locInvoiceDetails"]; exists {
		if m, ok := v.(map[string]any); ok && len(m) == 0 {
			delete(campaignObj, "locInvoiceDetails")
		}
	}
	// SDK 的 CampaignUpdate 未声明排期字段，手动补充 startTime/endTime。
	if err := applyASACampaignUpdateDateFields(campaignObj, req.Extra, req.EndDate); err != nil {
		return nil, err
	}
	// 显式清理：即使 SDK 或其他兼容层写入了预算订单字段，也不允许随编辑请求提交给 Apple。
	delete(campaignObj, "sharedBudgets")
	delete(campaignObj, "invoiceDetail")
	return rawPayload, nil
}

// mergeASACampaignBiddingIntoUpdatePayload 将出价策略和目标 CPA 合并进同一次广告系列更新请求体。
// Platform V1 的 CampaignUpdate 同时支持基础字段和 bidStrategy，合并后不再为出价字段单独发一次 PUT。
// 金额币种按实际广告系列币种覆盖，避免账号配置币种与平台币种不一致时被 Apple Ads 拒绝。
func mergeASACampaignBiddingIntoUpdatePayload(rawPayload map[string]any, accountInfo string, currency string, extra map[string]any) map[string]any {
	biddingPayload := buildCampaignBiddingPayload(accountInfo, extra)
	campaignObj, ok := rawPayload["campaign"].(map[string]any)
	if !ok || biddingPayload == nil {
		return biddingPayload
	}
	biddingObj, ok := biddingPayload["campaign"].(map[string]any)
	if !ok {
		return biddingPayload
	}
	// buildCampaignBiddingPayload 生成的目标 CPA 是 SDK Money 指针；先转成普通 map，
	// 才能复用 overrideCampaignMoneyCurrency 按实际广告系列币种覆盖金额。
	normalizedBidding := biddingObj
	if b, marshalErr := json.Marshal(biddingObj); marshalErr == nil {
		converted := map[string]any{}
		if unmarshalErr := json.Unmarshal(b, &converted); unmarshalErr == nil {
			normalizedBidding = converted
		}
	}
	for key, value := range normalizedBidding {
		campaignObj[key] = value
	}
	overrideCampaignMoneyCurrency(campaignObj, currency)
	return biddingPayload
}

// UpdateCampaign 更新广告系列：基础字段与出价策略合并为一次 Platform V1 PUT，
// 所有平台变更后只回读一次详情，保证本地落库数据与 Apple Ads 后台一致。
func (a *Adapter) UpdateCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string, req adapter.UpdateCampaignReq) (*adapter.Campaign, error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	// 币种已由控制器从本地广告系列原始数据传入，缺失时回退账号配置，避免更新前额外查询 Apple Ads。
	currency := resolveCampaignUpdateCurrency(accountInfo, req.Currency, req.Extra)

	rawPayload, err := buildASACampaignUpdatePayload(currency, req)
	if err != nil {
		return nil, err
	}
	biddingPayload := mergeASACampaignBiddingIntoUpdatePayload(rawPayload, accountInfo, currency, req.Extra)
	if hasASACampaignSettlementExtra(req.Extra) {
		logger.Warnf("[ASA] UpdateCampaign skips budget order settlement fields campaignId=%d; Apple Ads PUT campaigns/{id} requires organization-level permission for sharedBudgets/invoiceDetail", cid)
	}
	// Platform V1 一次 PUT 同时更新基础字段和出价策略；若合并后仍为空，则只回读当前广告系列。
	if campaignObj, ok := rawPayload["campaign"].(map[string]any); ok && len(campaignObj) > 0 {
		if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
			logger.Infof("[ASA] UpdateCampaign request payload campaignId=%d body=%s", cid, string(b))
		} else {
			logger.Warnf("[ASA] UpdateCampaign request payload marshal failed campaignId=%d err=%v", cid, marshalErr)
		}
		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf("campaigns/%d", cid), rawPayload, nil); err != nil {
			return nil, wrapErr("UpdateCampaign failed", err)
		}
	}
	// MAX_CONVERSIONS 必须在出价策略生效后确认自动广告组存在；该步骤不改动广告系列本身，合并后仍保留。
	if isMaxConversionsBiddingPayload(biddingPayload) {
		if err := a.ensureAutomatedAdGroup(ctx, accountInfo, companyId, cid); err != nil {
			return nil, wrapErr("Ensure MAX_CONVERSIONS automated ad group failed", err)
		}
	}
	// 所有平台变更完成后只回读一次详情，供控制器落库并展示平台最新状态、排期与出价配置。
	rawResp, err := a.getASACampaignRaw(ctx, accountInfo, companyId, cid)
	if err != nil {
		return nil, wrapErr("GetCampaign after UpdateCampaign failed", err)
	}
	if len(rawResp) == 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "PLATFORM_ERROR",
			Message:  "GetCampaign after UpdateCampaign returned nil campaign",
			Platform: network,
		}
	}

	mapped, err := mapCampaignFromRaw(rawResp)
	if err != nil {
		return nil, wrapErr("MapCampaign after UpdateCampaign failed", err)
	}
	return mapped, nil
}

func (a *Adapter) PauseCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) error {
	return a.setCampaignStatus(ctx, accountInfo, companyId, campaignId, asasdk.CampaignStatusPaused)
}

func (a *Adapter) ResumeCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) error {
	return a.setCampaignStatus(ctx, accountInfo, companyId, campaignId, asasdk.CampaignStatusEnabled)
}

func (a *Adapter) setCampaignStatus(ctx context.Context, accountInfo string, companyId int, campaignId string, status asasdk.CampaignStatus) error {

	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	update := &asasdk.CampaignUpdate{Status: &status}
	updateReq := &asasdk.UpdateCampaignRequest{Campaign: update}
	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(updateReq); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] setCampaignStatus request payload marshal failed campaignId=%d status=%s err=%v", cid, status, marshalErr)
		rawPayload = map[string]any{"campaign": map[string]any{"status": string(status)}}
	}
	if campaignObj, ok := rawPayload["campaign"].(map[string]any); ok {
		if v, exists := campaignObj["locInvoiceDetails"]; exists {
			if m, ok := v.(map[string]any); ok && len(m) == 0 {
				delete(campaignObj, "locInvoiceDetails")
			}
		}
	}
	if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
		logger.Infof("[ASA] setCampaignStatus request payload campaignId=%d status=%s body=%s", cid, status, string(b))
	} else {
		logger.Warnf("[ASA] setCampaignStatus request payload marshal failed campaignId=%d status=%s err=%v", cid, status, marshalErr)
	}
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf("campaigns/%d", cid), rawPayload, nil); err != nil {
		return wrapErr(fmt.Sprintf("set campaign status to %s failed", status), err)
	}
	return nil
}

// DeleteCampaign 通过 Apple Ads Platform API 软删除广告系列（DELETE /v1/campaigns/{id}）。
// 本次调整：此前 ASA 不支持真删除而返回 ErrNotSupported（上层降级为暂停归档）；现改用 Platform API
// 的删除接口，广告系列被标记 deleted=true 并级联其广告组、关键词和广告，从查询结果中排除。
// 复用 doJSON 统一链路：X-AP-Context 仍为 adAccountId（账户级操作，符合官方文档），companyId 由账号归属公司透传以保证代理隔离。
func (a *Adapter) DeleteCampaign(ctx context.Context, accountInfo string, companyId int, campaignId string) error {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}
	path := fmt.Sprintf(consts.AppleAdsCampaignsDeletePathFormat, cid)
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodDelete, path, nil, nil); err != nil {
		return wrapErr("delete campaign failed", err)
	}
	return nil
}

// ============================================================
// AdGroup CRUD
// ============================================================

// ListAdGroups 查询 ASA 广告组列表，并按选项补充广告组报表汇总指标。
// 本次调整：列表请求改用 Platform API adgroups/query 的统一 JSON 链路，避免旧 SDK 仍访问 v5 地址并将 HTML 错误页交给 JSON 解析器。
func (a *Adapter) ListAdGroups(ctx context.Context, accountInfo string, companyId int, campaignId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.AdGroup], error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	pageSize := int32(100)
	if opts.PageSize > 0 {
		pageSize = int32(opts.PageSize)
	}
	offset := int32(0)
	if opts.Page > 1 {
		offset = int32((opts.Page - 1) * int(pageSize))
	}

	payload := map[string]any{
		"filters": []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(cid, 10)}},
		"pagination": map[string]any{
			"offset":          offset,
			"pageSize":        pageSize,
			"fetchTotalCount": true,
		},
	}
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformAdGroupsQueryPath, payload, nil)
	if err != nil {
		return nil, wrapErr("ListAdGroups failed", err)
	}
	var rawResponse struct {
		AdGroups   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(rawBody, &rawResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告组列表响应失败: %w", err)
	}

	items := make([]*adapter.AdGroup, 0, len(rawResponse.AdGroups))
	reportingMeta := make(map[string]*asaAdGroupReportingMeta)
	if opts.IncludeAdGroupReportingMeta {
		reportingMeta = a.fetchAdGroupReportingMetaForList(ctx, accountInfo, companyId, cid)
	}
	for _, rawAdGroup := range rawResponse.AdGroups {
		var ag asasdk.AdGroup
		if err := json.Unmarshal(rawAdGroup, &ag); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 广告组响应失败: %w", err)
		}
		if opts.Status != "" && opts.Status != "ALL" {
			mapped := asaAdGroupStatusToAdapter(ag.Status)
			if mapped != opts.Status {
				continue
			}
		}
		items = append(items, mapAdGroupWithReportingMeta(&ag, reportingMeta[fmt.Sprintf("%d", ag.ID)]))
	}

	total := len(items)
	if rawResponse.Pagination != nil {
		total = int(rawResponse.Pagination.TotalResults)
	}

	return &adapter.ListResult[adapter.AdGroup]{Items: items, Total: total}, nil
}

// fetchAdGroupReportingMetaForList 查询 ASA 广告组报表汇总，并提取 row.total.avgCPM 供实体详情保存。
func (a *Adapter) fetchAdGroupReportingMetaForList(ctx context.Context, accountInfo string, companyId int, campaignID int64) map[string]*asaAdGroupReportingMeta {
	meta := make(map[string]*asaAdGroupReportingMeta)
	startDate, endDate := asaCampaignListReportDateRange(nil)
	const limit uint32 = 1000
	path := fmt.Sprintf("reports/campaigns/%d/adgroups", campaignID)
	for offset := uint32(0); ; offset += limit {
		req := &asasdk.ReportingRequest{
			StartTime:                  asasdk.Date{Time: startDate},
			EndTime:                    asasdk.Date{Time: endDate},
			Granularity:                asasdk.ReportingRequestGranularityTypeDaily,
			TimeZone:                   asasdk.ReportingRequestTimeZoneUTC,
			ReturnGrandTotals:          false,
			ReturnRecordsWithNoMetrics: false,
			ReturnRowTotals:            true,
			Selector: &asasdk.Selector{
				OrderBy: []*asasdk.Sorting{{
					Field:     consts.ASAReportFieldImpressions,
					SortOrder: asasdk.SortingOrderDescending,
				}},
				Pagination: &asasdk.Pagination{Limit: limit, Offset: offset},
			},
		}

		var resp asasdk.ReportingResponseBody
		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, path, req, &resp); err != nil {
			if isAsaReportDataNotFoundError(err) {
				return meta
			}
			logger.Warnf("[ASA] fetch adgroup avgCPM failed campaignId=%d err=%v", campaignID, err)
			return meta
		}
		rows := asaReportRows(&resp)
		for adGroupID, rowMeta := range asaAdGroupReportingMetaFromRows(rows) {
			meta[adGroupID] = rowMeta
		}
		if asaReportPageDone(&resp, offset, limit, len(rows)) {
			break
		}
	}
	return meta
}

// asaAdGroupReportingMetaFromRows 从 ASA 广告组报表行的 total.avgCPM 提取广告组汇总指标。
func asaAdGroupReportingMetaFromRows(rows []asasdk.Row) map[string]*asaAdGroupReportingMeta {
	meta := make(map[string]*asaAdGroupReportingMeta)
	for _, row := range rows {
		if row.Metadata == nil || row.Metadata.AdGroupID <= 0 || row.Total == nil || row.Total.AvgCPM == nil {
			continue
		}
		meta[fmt.Sprintf("%d", row.Metadata.AdGroupID)] = &asaAdGroupReportingMeta{
			AvgCpmAmount:   moneyToCents(row.Total.AvgCPM),
			AvgCpmCurrency: strings.ToUpper(strings.TrimSpace(row.Total.AvgCPM.Currency)),
		}
	}
	return meta
}

// GetAdGroup 通过 Apple Ads Platform V1 查询单个广告组并转换为统一模型。
func (a *Adapter) GetAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) (*adapter.AdGroup, error) {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	resp, err := a.getASAAdGroup(ctx, accountInfo, companyId, agid)
	if err != nil {
		return nil, wrapErr("GetAdGroup failed", err)
	}
	if resp == nil {
		return nil, &adapter.AdPlatformError{
			Code:     "NOT_FOUND",
			Message:  fmt.Sprintf("ad group %s not found", adGroupId),
			Platform: network,
		}
	}

	if resp.CampaignID <= 0 {
		resp.CampaignID = cid
	}
	return mapAdGroup(resp), nil
}

// getASAAdGroup 通过 Platform API V1 查询单个广告组，避免更新后继续访问旧 SDK 的 v5 GET 地址。
func (a *Adapter) getASAAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupID int64) (*asasdk.AdGroup, error) {
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodGet, fmt.Sprintf("adgroups/%d", adGroupID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告组详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var adGroup asasdk.AdGroup
	if err := json.Unmarshal(response.Data, &adGroup); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告组详情失败: %w", err)
	}
	if adGroup.ID <= 0 {
		return nil, nil
	}
	return &adGroup, nil
}

func (a *Adapter) CreateAdGroup(ctx context.Context, accountInfo string, companyId int, campaignId string, req adapter.CreateAdGroupReq) (*adapter.AdGroup, error) {
	cid, err := strconv.ParseInt(campaignId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    fmt.Sprintf("invalid campaignId: %s", campaignId),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	currency := resolveCurrency(accountInfo, req.Extra)
	automatedKeywords, _ := parseExtraBool(req.Extra, "automated_keywords_opt_in")
	maxConversionsBidding, _ := parseExtraBool(req.Extra, consts.AppleAdsExtraKeyMaxConversionsBidding)
	if !maxConversionsBidding && !automatedKeywords && req.BidAmount <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 手动广告组出价必须大于0", Platform: network}
	}

	pricingModel := asasdk.AdGroupPricingModelCPC
	if !maxConversionsBidding {
		switch req.BidType {
		case "", consts.AppleAdsPricingModelCPC:
		case consts.AppleAdsPricingModelCPM:
			pricingModel = asasdk.AdGroupPricingModelCPM
		default:
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 广告组出价类型只支持 CPC 或 CPM", Platform: network}
		}
	}

	adGroup := &asasdk.AdGroup{
		Name:         req.Name,
		CampaignID:   cid,
		PricingModel: pricingModel,
		Status:       asasdk.AdGroupStatusEnabled,
	}
	if !maxConversionsBidding {
		adGroup.DefaultBidAmount = centsToMoney(req.BidAmount, currency)
	}
	adGroup.AutomatedKeywordsOptIn = automatedKeywords
	if startTime, err := parseExtraDateTime(req.Extra, "start_time", "start_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if startTime != nil {
		adGroup.StartTime = *startTime
	}
	if endTime, err := parseExtraDateTime(req.Extra, "end_time", "end_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if endTime != nil {
		adGroup.EndTime = *endTime
	}
	if td := buildTargetDimensions(req.TargetCountry, req.Extra, false); td != nil {
		if td.Country != nil && len(td.Country.Included) > 0 {
			countryIDs, resolveErr := a.resolveASAAdGroupCountryIDs(ctx, accountInfo, companyId, td.Country.Included)
			if resolveErr != nil {
				return nil, resolveErr
			}
			td.Country.Included = countryIDs
		}
		adGroup.TargetDimensions = td
	}

	if req.TargetCpaAmount > 0 {
		adGroup.CpaGoal = centsToMoney(req.TargetCpaAmount, currency)
	}

	rawPayload := map[string]any{}
	if b, marshalErr := json.Marshal(adGroup); marshalErr == nil {
		_ = json.Unmarshal(b, &rawPayload)
	} else {
		logger.Warnf("[ASA] CreateAdGroup request payload marshal failed campaignId=%d err=%v", cid, marshalErr)
	}
	// Normalize datetime text format to what ASA examples accept.
	if v, ok := rawPayload["startTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			rawPayload["startTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(rawPayload, "startTime")
		}
	}
	if v, ok := rawPayload["endTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			rawPayload["endTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(rawPayload, "endTime")
		}
	}
	// Endpoint already conveys campaign id in path; sending campaignID in body causes UNRECOGNIZED_PROPERTY.
	delete(rawPayload, "campaignID")
	delete(rawPayload, "id")
	delete(rawPayload, "orgId")
	// Remove readonly or SDK-default fields that are invalid/noisy for create requests.
	delete(rawPayload, "deleted")
	delete(rawPayload, "displayStatus")
	delete(rawPayload, "servingStatus")
	// 本次调整：最大化转化自动广告组使用 Apple 官方 automatedKeywordsRequired 请求字段。
	configureMaxConversionsAutomatedAdGroupPayload(rawPayload, maxConversionsBidding, automatedKeywords)
	// v5 endpoint uses targetingDimensions in payload.
	if td, ok := rawPayload["targetDimensions"]; ok {
		rawPayload["targetingDimensions"] = td
		delete(rawPayload, "targetDimensions")
	}
	if v, ok := rawPayload["modificationTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "modificationTime")
	}
	if v, ok := rawPayload["endTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(rawPayload, "endTime")
	}
	if b, marshalErr := json.Marshal(rawPayload); marshalErr == nil {
		logger.Infof("[ASA] CreateAdGroup request payload campaignId=%d body=%s", cid, string(b))
	}

	var createResp map[string]any
	lastErr := error(nil)
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups", cid), rawPayload, &createResp); err != nil {
		lastErr = err
		if shouldRetryCreateAdGroupWithFutureStartTime(err) {
			retryPayload := cloneMap(rawPayload)
			retryPayload["startTime"] = retryAdGroupStartTime(rawPayload["startTime"], time.Now())
			if b, marshalErr := json.Marshal(retryPayload); marshalErr == nil {
				logger.Warnf("[ASA] CreateAdGroup retry with future startTime campaignId=%d payload=%s", cid, string(b))
			}
			createResp = map[string]any{}
			if retryErr := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups", cid), retryPayload, &createResp); retryErr == nil {
				goto created
			} else {
				lastErr = retryErr
				logger.Warnf("[ASA] CreateAdGroup retry with future startTime failed campaignId=%d err=%v", cid, retryErr)
			}
		}
		if shouldRetryCreateCampaignWithoutStartTime(lastErr) {
			retryPayloads := make([]struct {
				label   string
				payload map[string]any
			}, 0, 3)
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				retryPayload := cloneMap(rawPayload)
				delete(retryPayload, "startTime")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without startTime", payload: retryPayload})
			}
			if _, hasStatus := rawPayload["status"]; hasStatus {
				retryPayload := cloneMap(rawPayload)
				delete(retryPayload, "status")
				retryPayloads = append(retryPayloads, struct {
					label   string
					payload map[string]any
				}{label: "without status", payload: retryPayload})
			}
			if _, hasStartTime := rawPayload["startTime"]; hasStartTime {
				if _, hasStatus := rawPayload["status"]; hasStatus {
					retryPayload := cloneMap(rawPayload)
					delete(retryPayload, "startTime")
					delete(retryPayload, "status")
					retryPayloads = append(retryPayloads, struct {
						label   string
						payload map[string]any
					}{label: "without startTime and status", payload: retryPayload})
				}
			}
			for _, retry := range retryPayloads {
				if b, marshalErr := json.Marshal(retry.payload); marshalErr == nil {
					logger.Warnf("[ASA] CreateAdGroup retry %s due to INVALID_FORMAT campaignId=%d payload=%s", retry.label, cid, string(b))
				}
				createResp = map[string]any{}
				if retryErr := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups", cid), retry.payload, &createResp); retryErr == nil {
					goto created
				} else {
					lastErr = retryErr
					logger.Warnf("[ASA] CreateAdGroup retry %s failed campaignId=%d err=%v", retry.label, cid, retryErr)
				}
			}
		}
		if lastErr == nil {
			lastErr = err
		}
		return nil, wrapErr("CreateAdGroup failed", lastErr)
	}
created:
	adGroupID := extractAdGroupIDFromCreateResponse(createResp)
	if adGroupID <= 0 {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "CreateAdGroup response missing adgroup id",
			Platform:   network,
			RawMessage: gconv.String(createResp),
		}
	}

	return a.GetAdGroup(ctx, accountInfo, companyId, fmt.Sprintf("%d:%d", cid, adGroupID))
}

// ensureAutomatedAdGroup 为最大化转化广告系列按 Apple 官方自动广告组请求补齐 Search Match 广告组。
func (a *Adapter) ensureAutomatedAdGroup(ctx context.Context, accountInfo string, companyId int, campaignID int64) error {
	result, err := a.ListAdGroups(ctx, accountInfo, companyId, strconv.FormatInt(campaignID, 10), adapter.ListOptions{Page: 1, PageSize: 100})
	if err != nil {
		return err
	}
	for _, item := range result.Items {
		if item != nil {
			automated, _ := parseExtraBool(item.RawData, "automated_keywords_opt_in")
			if automated {
				return nil
			}
		}
	}
	_, err = a.CreateAdGroup(ctx, accountInfo, companyId, strconv.FormatInt(campaignID, 10), adapter.CreateAdGroupReq{
		Name: "Automated Search Match",
		Extra: map[string]any{
			"automated_keywords_opt_in":                  true,
			consts.AppleAdsExtraKeyMaxConversionsBidding: true,
		},
	})
	return err
}

func (a *Adapter) UpdateAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string, req adapter.UpdateAdGroupReq) (*adapter.AdGroup, error) {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	currency := resolveCurrency(accountInfo, req.Extra)

	update := &asasdk.AdGroupUpdateRequest{}
	if v, ok := parseExtraBool(req.Extra, "automated_keywords_opt_in"); ok {
		update.AutomatedKeywordsOptIn = v
	}
	if startTime, err := parseExtraDateTime(req.Extra, "start_time", "start_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if startTime != nil {
		update.StartTime = *startTime
	}
	if endTime, err := parseExtraDateTime(req.Extra, "end_time", "end_date"); err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	} else if endTime != nil {
		update.EndTime = *endTime
	}
	if clear, _ := parseExtraBool(req.Extra, "targeting_dimensions_clear"); clear {
		update.TargetingDimensions = &asasdk.TargetDimensions{}
	} else if td := buildTargetDimensions(req.TargetCountry, req.Extra, true); td != nil {
		if td.Country != nil && len(td.Country.Included) > 0 {
			countryIDs, resolveErr := a.resolveASAAdGroupCountryIDs(ctx, accountInfo, companyId, td.Country.Included)
			if resolveErr != nil {
				return nil, resolveErr
			}
			td.Country.Included = countryIDs
		}
		update.TargetingDimensions = td
	}
	if req.Name != nil {
		update.Name = *req.Name
	}
	if req.BidAmount != nil {
		if *req.BidAmount <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 广告组出价必须大于0", Platform: network}
		}
		update.DefaultBidAmount = centsToMoney(*req.BidAmount, currency)
	}
	if req.TargetCpaAmount != nil && *req.TargetCpaAmount > 0 {
		update.CpaGoal = centsToMoney(*req.TargetCpaAmount, currency)
	}

	updatePayload := map[string]any{}
	if b, marshalErr := json.Marshal(update); marshalErr == nil {
		_ = json.Unmarshal(b, &updatePayload)
	} else {
		logger.Warnf("[ASA] UpdateAdGroup request payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}

	// SDK struct 没有 omitempty，nil 时会生成 targetingDimensions:null；ASA 可能返回 400。
	if v, ok := updatePayload["targetingDimensions"]; ok && v == nil {
		delete(updatePayload, "targetingDimensions")
	}
	if clear, _ := parseExtraBool(req.Extra, "targeting_dimensions_clear"); clear {
		// 本次调整：Apple Ads 清空受众时要求六个定向维度均存在，空对象不足以清除原有条件。
		updatePayload["targetingDimensions"] = map[string]any{
			"age":            map[string]any{},
			"gender":         map[string]any{},
			"deviceClass":    map[string]any{},
			"adminArea":      map[string]any{},
			"locality":       map[string]any{},
			"appDownloaders": map[string]any{},
		}
	}
	if req.BidAmount != nil && *req.BidAmount > 0 {
		bidStrategyType := consts.AppleAdsBiddingStrategyManualCPT
		bidStrategyGoal := consts.AppleAdsBiddingGoalTap
		if req.BidType != nil && strings.EqualFold(strings.TrimSpace(*req.BidType), consts.AppleAdsPricingModelCPM) {
			bidStrategyType = consts.AppleAdsBiddingStrategyManualCPM
			bidStrategyGoal = consts.AppleAdsBiddingGoalImpression
		}
		// 本次修复：广告组更新按当前提交的计费模型生成匹配的 V1 bidStrategy，避免 CPM 广告组被误发为 MANUAL_CPT。
		updatePayload["bidStrategy"] = map[string]any{
			"bidStrategyType": bidStrategyType,
			"bidStrategyGoal": bidStrategyGoal,
			"bid":             updatePayload["defaultBidAmount"],
		}
		delete(updatePayload, "defaultBidAmount")
	}
	// Normalize datetime text format to what ASA examples accept.
	if v, ok := updatePayload["startTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			updatePayload["startTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(updatePayload, "startTime")
		}
	}
	if _, ok := updatePayload["cpaGoal"]; !ok {
		updatePayload["cpaGoal"] = nil
	}
	if v, ok := updatePayload["endTime"].(string); ok {
		if t, parsed := parseCampaignDateTime(v); parsed {
			updatePayload["endTime"] = t.Format("2006-01-02T15:04:05.000")
		} else {
			delete(updatePayload, "endTime")
		}
	}
	if v, ok := updatePayload["startTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(updatePayload, "startTime")
	}
	if v, ok := updatePayload["endTime"].(string); ok && strings.HasPrefix(v, "0001-01-01") {
		delete(updatePayload, "endTime")
	}
	if b, marshalErr := json.Marshal(updatePayload); marshalErr == nil {
		logger.Infof("[ASA] UpdateAdGroup request payload campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
	}

	var updateResp map[string]any
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid), updatePayload, &updateResp); err != nil {
		if _, hasStartTime := updatePayload["startTime"]; hasStartTime && shouldRetryUpdateAdGroupWithoutStartTime(err) {
			retryPayload := cloneMap(updatePayload)
			delete(retryPayload, "startTime")
			if b, marshalErr := json.Marshal(retryPayload); marshalErr == nil {
				logger.Infof("[ASA] UpdateAdGroup retry without startTime campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
			}
			if retryErr := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid), retryPayload, &updateResp); retryErr == nil {
				goto updated
			} else {
				logger.Warnf("[ASA] UpdateAdGroup retry without startTime failed campaignId=%d adGroupId=%d err=%v", cid, agid, retryErr)
			}
		}
		logger.Errorf("[ASA] UpdateAdGroup request failed campaignId=%d adGroupId=%d err=%v", cid, agid, err)
		return nil, wrapErr("UpdateAdGroup failed", err)
	}
updated:
	if b, marshalErr := json.Marshal(updateResp); marshalErr == nil {
		logger.Infof("[ASA] UpdateAdGroup response payload campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
	}

	return a.GetAdGroup(ctx, accountInfo, companyId, fmt.Sprintf("%d:%d", cid, agid))
}

func (a *Adapter) PauseAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) error {
	return a.setAdGroupStatus(ctx, accountInfo, companyId, adGroupId, asasdk.AdGroupStatusPaused)
}

func (a *Adapter) ResumeAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) error {
	return a.setAdGroupStatus(ctx, accountInfo, companyId, adGroupId, asasdk.AdGroupStatusEnabled)
}

func (a *Adapter) setAdGroupStatus(ctx context.Context, accountInfo string, companyId int, adGroupId string, status asasdk.AdGroupStatus) error {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	updatePayload := map[string]any{
		"status": status,
	}
	if b, marshalErr := json.Marshal(updatePayload); marshalErr == nil {
		logger.Infof("[ASA] setAdGroupStatus request payload campaignId=%d adGroupId=%d body=%s", cid, agid, string(b))
	} else {
		logger.Warnf("[ASA] setAdGroupStatus payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}

	var updateResp map[string]any
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid), updatePayload, &updateResp); err != nil {
		return wrapErr(fmt.Sprintf("set ad group status to %s failed", status), err)
	}
	return nil
}

func (a *Adapter) DeleteAdGroup(ctx context.Context, accountInfo string, companyId int, adGroupId string) error {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	// 本次调整：与其他 ASA 写操作统一走 doJSON，由适配器直接拼接 Platform V1 地址并发起请求，
	// 不再依赖旧 SDK client + asaPlatformTransport 的路径改写。doJSON 内部会把
	// campaigns/{cid}/adgroups/{agid} 改写为官方 DELETE /v1/adgroups/{id}。
	path := fmt.Sprintf("campaigns/%d/adgroups/%d", cid, agid)
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodDelete, path, nil, nil); err != nil {
		return wrapErr("DeleteAdGroup failed", err)
	}
	return nil
}

// ============================================================
// Ad operations — not supported by ASA (uses Creative Sets)
// ============================================================

func (a *Adapter) ListAds(ctx context.Context, accountInfo string, companyId int, adGroupId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Ad], error) {
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: err.Error(), Platform: network, RawMessage: err.Error()}
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads", cid, agid)
	if opts.PageSize > 0 {
		offset := 0
		if opts.Page > 1 {
			offset = (opts.Page - 1) * opts.PageSize
		}
		path = fmt.Sprintf("%s?limit=%d&offset=%d", path, opts.PageSize, offset)
	}
	var resp struct {
		Data       []asaAdRecord `json:"data"`
		Pagination struct {
			TotalResults int `json:"totalResults"`
		} `json:"pagination"`
	}
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	items := make([]*adapter.Ad, 0, len(resp.Data))
	for _, row := range resp.Data {
		m := mapAsaAd(row)
		if opts.Status != "" && opts.Status != "ALL" && m.Status != opts.Status {
			continue
		}
		items = append(items, m)
	}
	total := len(items)
	if resp.Pagination.TotalResults > 0 {
		total = resp.Pagination.TotalResults
	}
	return &adapter.ListResult[adapter.Ad]{Items: items, Total: total}, nil
}

func (a *Adapter) GetAd(ctx context.Context, accountInfo string, companyId int, adId string) (*adapter.Ad, error) {
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		var err error
		cid, agid, aid, err = a.resolveAdContext(ctx, accountInfo, companyId, adId)
		if err != nil {
			return nil, err
		}
	}
	var resp struct {
		Data asaAdRecord `json:"data"`
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return mapAsaAd(resp.Data), nil
}

func (a *Adapter) CreateAd(ctx context.Context, accountInfo string, companyId int, adGroupId string, req adapter.CreateAdReq) (*adapter.Ad, error) {
	if req.CreativeId <= 0 {
		return nil, &adapter.AdPlatformError{
			Code:     "INVALID_PARAM",
			Message:  "creative_id is required for ASA adcreate",
			Platform: network,
		}
	}
	cid, agid, err := parseAdGroupId(adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{
			Code:       "INVALID_PARAM",
			Message:    err.Error(),
			Platform:   network,
			RawMessage: err.Error(),
		}
	}

	status := normalizeASAPlatformAdStatus(req.Status)
	if status == "" {
		status = consts.AppleAdsStatusEnabled
	}
	if status == consts.AppleAdsStatusEnabled {
		if err := a.ensureAdSlotAvailable(ctx, accountInfo, companyId, cid, agid, 0); err != nil {
			return nil, err
		}
	}
	payload := map[string]any{
		"creativeId": req.CreativeId,
		"name":       req.Name,
		"status":     status,
	}
	var parsed struct {
		Data         asaAdRecord `json:"data"`
		Id           int64       `json:"id"`
		CampaignId   int64       `json:"campaignId"`
		AdGroupId    int64       `json:"adGroupId"`
		CreativeId   int64       `json:"creativeId"`
		Name         string      `json:"name"`
		CreativeType string      `json:"creativeType"`
		Status       string      `json:"status"`
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads", cid, agid)
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, path, payload, &parsed); err != nil {
		return nil, err
	}
	row := parsed.Data
	if row.Id == 0 {
		row = asaAdRecord{
			Id:           parsed.Id,
			CampaignId:   parsed.CampaignId,
			AdGroupId:    parsed.AdGroupId,
			CreativeId:   parsed.CreativeId,
			Name:         parsed.Name,
			CreativeType: parsed.CreativeType,
			Status:       parsed.Status,
		}
	}
	if row.CampaignId == 0 {
		row.CampaignId = cid
	}
	if row.AdGroupId == 0 {
		row.AdGroupId = agid
	}
	return mapAsaAd(row), nil
}

// normalizeASAPlatformAdStatus 将适配器内部 ACTIVE/PAUSED 状态转换为 Platform API V1 的 ENABLED/PAUSED。
func normalizeASAPlatformAdStatus(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case adapter.StatusActive, consts.AppleAdsStatusEnabled:
		return consts.AppleAdsStatusEnabled
	case adapter.StatusPaused:
		return consts.AppleAdsStatusPaused
	default:
		return strings.TrimSpace(status)
	}
}

// mapAsaCreative 将 ASA Creative 原始记录转换为统一的 Creative 结构，并补齐创建接口可能缺失的字段。
func mapAsaCreative(row asaCreativeRecord, fallbackAdamID int64, fallbackType, fallbackProductPageID string) *adapter.AppleCreative {
	if row.AdamId == 0 {
		row.AdamId = fallbackAdamID
	}
	if row.Type == "" {
		row.Type = fallbackType
	}
	if row.ProductPageId == "" {
		row.ProductPageId = fallbackProductPageID
	}
	return &adapter.AppleCreative{
		CreativeId:    row.Id,
		AdamId:        row.AdamId,
		Name:          row.Name,
		Type:          row.Type,
		ProductPageId: row.ProductPageId,
		State:         row.State,
		RawData: map[string]any{
			"adam_id":         row.AdamId,
			"creative_id":     row.Id,
			"name":            row.Name,
			"type":            row.Type,
			"product_page_id": row.ProductPageId,
			"state":           row.State,
		},
	}
}

// FindAppleCreative 查询当前 Apple Ads 账号中与应用和产品页面匹配的已有 Creative，支持失败重试时复用平台资源。
func (a *Adapter) FindAppleCreative(ctx context.Context, accountInfo string, companyId int, adamId string, creativeType string, productPageId string) (*adapter.AppleCreative, error) {
	adamID, err := strconv.ParseInt(strings.TrimSpace(adamId), 10, 64)
	if err != nil || adamID <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 应用ID无效", Platform: network}
	}
	creativeType = strings.ToUpper(strings.TrimSpace(creativeType))
	productPageId = strings.TrimSpace(productPageId)
	pageSize := consts.AppleAdsCreativeListPageSize

	for offset := 0; ; offset += pageSize {
		var parsed struct {
			Data       []asaCreativeRecord `json:"data"`
			Pagination struct {
				TotalResults int `json:"totalResults"`
			} `json:"pagination"`
		}
		path := fmt.Sprintf("creatives?limit=%d&offset=%d", pageSize, offset)
		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodGet, path, nil, &parsed); err != nil {
			return nil, err
		}
		for _, row := range parsed.Data {
			if row.Id <= 0 || row.AdamId != adamID || !strings.EqualFold(strings.TrimSpace(row.Type), creativeType) {
				continue
			}
			if creativeType == consts.AppleAdsCreativeTypeCustomProductPage && strings.TrimSpace(row.ProductPageId) != productPageId {
				continue
			}
			return mapAsaCreative(row, adamID, creativeType, productPageId), nil
		}
		if len(parsed.Data) == 0 || parsed.Pagination.TotalResults <= offset+len(parsed.Data) || len(parsed.Data) < pageSize {
			return nil, nil
		}
	}
}

// CreateAppleCreative 创建 Apple Ads Creative，支持默认产品页面和 App Store Connect 自定产品页面。
func (a *Adapter) CreateAppleCreative(ctx context.Context, accountInfo string, companyId int, adamId string, name string, creativeType string, productPageId string) (*adapter.AppleCreative, error) {
	adamID, err := strconv.ParseInt(strings.TrimSpace(adamId), 10, 64)
	if err != nil || adamID <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 应用ID无效", Platform: network}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 创意名称不能为空", Platform: network}
	}

	creativeType = strings.ToUpper(strings.TrimSpace(creativeType))
	if creativeType != consts.AppleAdsCreativeTypeDefaultProductPage && creativeType != consts.AppleAdsCreativeTypeCustomProductPage {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 创意类型无效", Platform: network}
	}
	productPageId = strings.TrimSpace(productPageId)
	if creativeType == consts.AppleAdsCreativeTypeCustomProductPage && productPageId == "" {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 自定产品页面ID不能为空", Platform: network}
	}

	payload := map[string]any{
		"adamId": adamID,
		"name":   name,
		"type":   creativeType,
	}
	if creativeType == consts.AppleAdsCreativeTypeCustomProductPage {
		payload["productPageId"] = productPageId
	}
	var parsed struct {
		Data          asaCreativeRecord `json:"data"`
		Id            int64             `json:"id"`
		AdamId        int64             `json:"adamId"`
		Name          string            `json:"name"`
		Type          string            `json:"type"`
		ProductPageId string            `json:"productPageId"`
		State         string            `json:"state"`
	}
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, "creatives", payload, &parsed); err != nil {
		return nil, err
	}
	row := parsed.Data
	if row.Id == 0 {
		row = asaCreativeRecord{
			Id:            parsed.Id,
			AdamId:        parsed.AdamId,
			Name:          parsed.Name,
			Type:          parsed.Type,
			ProductPageId: parsed.ProductPageId,
			State:         parsed.State,
		}
	}
	if row.Id <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_RESPONSE", Message: "Apple Ads 创建 Creative 未返回创意ID", Platform: network}
	}
	if row.AdamId == 0 {
		row.AdamId = adamID
	}
	if row.Type == "" {
		row.Type = creativeType
	}
	if row.ProductPageId == "" {
		row.ProductPageId = productPageId
	}
	if row.Name == "" {
		row.Name = name
	}
	return mapAsaCreative(row, adamID, creativeType, productPageId), nil
}

func (a *Adapter) UpdateAd(ctx context.Context, accountInfo string, companyId int, adId string, req adapter.UpdateAdReq) (*adapter.Ad, error) {
	if creativeID := parseExtraInt64(req.Extra, "creative_id"); creativeID > 0 {
		// 本次修复：Platform API V1 创建后不允许更换 creativeId，避免平台拒绝后本地仍错误更新关联创意。
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 广告创建后不允许修改创意ID", Platform: network}
	}
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		var err error
		cid, agid, aid, err = a.resolveAdContext(ctx, accountInfo, companyId, adId)
		if err != nil {
			return nil, err
		}
	}
	payload := map[string]any{}
	if req.Name != nil {
		payload["name"] = *req.Name
	}
	if statusRaw, ok := req.Extra["status"].(string); ok && strings.TrimSpace(statusRaw) != "" {
		status := normalizeASAPlatformAdStatus(statusRaw)
		payload["status"] = status
		if status == consts.AppleAdsStatusEnabled {
			if err := a.ensureAdSlotAvailable(ctx, accountInfo, companyId, cid, agid, aid); err != nil {
				return nil, err
			}
		}
	}
	if len(payload) == 0 {
		return a.GetAd(ctx, accountInfo, companyId, adId)
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	var resp struct {
		Data asaAdRecord `json:"data"`
	}
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, path, payload, &resp); err != nil {
		return nil, err
	}
	return mapAsaAd(resp.Data), nil
}

func (a *Adapter) PauseAd(ctx context.Context, accountInfo string, companyId int, adId string) error {
	return a.setAdStatus(ctx, accountInfo, companyId, adId, "PAUSED")
}

func (a *Adapter) ResumeAd(ctx context.Context, accountInfo string, companyId int, adId string) error {
	return a.setAdStatus(ctx, accountInfo, companyId, adId, "ENABLED")
}

func (a *Adapter) DeleteAd(ctx context.Context, accountInfo string, companyId int, adId string) error {
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		var err error
		cid, agid, aid, err = a.resolveAdContext(ctx, accountInfo, companyId, adId)
		if err != nil {
			return err
		}
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	return a.doJSON(ctx, accountInfo, companyId, http.MethodDelete, path, nil, nil)
}

func (a *Adapter) setAdStatus(ctx context.Context, accountInfo string, companyId int, adId string, status string) error {
	var cid, agid, aid int64
	var ok bool
	if cid, agid, aid, ok = parseAdCompositeId(adId); !ok {
		var err error
		cid, agid, aid, err = a.resolveAdContext(ctx, accountInfo, companyId, adId)
		if err != nil {
			return err
		}
	}
	if strings.EqualFold(status, "ENABLED") {
		if err := a.ensureAdSlotAvailable(ctx, accountInfo, companyId, cid, agid, aid); err != nil {
			return err
		}
	}
	path := fmt.Sprintf("campaigns/%d/adgroups/%d/ads/%d", cid, agid, aid)
	payload := map[string]any{"status": status}
	return a.doJSON(ctx, accountInfo, companyId, http.MethodPut, path, payload, nil)
}

func (a *Adapter) ensureAdSlotAvailable(ctx context.Context, accountInfo string, companyId int, campaignID, adGroupID, currentAdID int64) error {
	result, err := a.ListAds(ctx, accountInfo, companyId, fmt.Sprintf("%d:%d", campaignID, adGroupID), adapter.ListOptions{Page: 1, PageSize: 100, Status: "ALL"})
	if err != nil {
		return err
	}
	for _, item := range result.Items {
		if item == nil || item.Status != adapter.StatusActive {
			continue
		}
		parts := strings.Split(item.PlatformId, ":")
		if len(parts) == 3 && parts[2] == strconv.FormatInt(currentAdID, 10) {
			continue
		}
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 每个广告组只能有一个启用中的广告", Platform: network}
	}
	return nil
}

// mapAsaKeyword 将 Apple Ads 普通关键词转换为统一适配器模型，并兼容 Platform V1 状态枚举。
func mapAsaKeyword(k *asasdk.Keyword, campaignID int64) *adapter.Keyword {
	if k == nil {
		return nil
	}
	match := strings.ToUpper(strings.TrimSpace(string(k.MatchType)))
	if strings.Contains(match, "BROAD") {
		match = "BROAD"
	} else if strings.Contains(match, "EXACT") {
		match = "EXACT"
	}
	status := strings.ToUpper(strings.TrimSpace(string(k.Status)))
	// 本次调整：Platform V1 返回 ENABLED，统一转换回适配器使用的 ACTIVE，避免列表和更新后的本地状态不一致。
	if status == consts.AppleAdsStatusEnabled {
		status = adapter.StatusActive
	} else if status == consts.AppleAdsStatusPaused {
		status = adapter.StatusPaused
	}
	return &adapter.Keyword{
		PlatformId: strconv.FormatInt(k.ID, 10),
		CampaignId: strconv.FormatInt(campaignID, 10),
		AdGroupId:  strconv.FormatInt(k.AdGroupID, 10),
		Text:       k.Text,
		MatchType:  match,
		BidAmount:  moneyToCents(&k.BidAmount),
		Status:     status,
		Negative:   false,
		Network:    network,
		RawData: map[string]any{
			"id":          k.ID,
			"ad_group_id": k.AdGroupID,
			"match_type":  string(k.MatchType),
			"deleted":     k.Deleted,
		},
	}
}

func mapAsaNegativeKeyword(k *asasdk.NegativeKeyword, campaignID int64, adGroupID int64) *adapter.Keyword {
	if k == nil {
		return nil
	}
	match := strings.ToUpper(strings.TrimSpace(string(k.MatchType)))
	if strings.Contains(match, "BROAD") {
		match = "BROAD"
	} else if strings.Contains(match, "EXACT") {
		match = "EXACT"
	}
	agid := k.AdGroupID
	if agid <= 0 {
		agid = adGroupID
	}
	status := strings.ToUpper(strings.TrimSpace(string(k.Status)))
	// 本次迁移兼容：Platform V1 返回 ENABLED，统一转换回适配器使用的 ACTIVE，保持本地状态和批量接口兼容。
	if status == consts.AppleAdsStatusEnabled {
		status = adapter.StatusActive
	} else if status == consts.AppleAdsStatusPaused {
		status = adapter.StatusPaused
	}
	return &adapter.Keyword{
		PlatformId: strconv.FormatInt(k.ID, 10),
		CampaignId: strconv.FormatInt(campaignID, 10),
		AdGroupId:  strconv.FormatInt(agid, 10),
		Text:       k.Text,
		MatchType:  match,
		BidAmount:  0,
		Status:     status,
		Negative:   true,
		Network:    network,
		RawData: map[string]any{
			"id":          k.ID,
			"ad_group_id": agid,
			"match_type":  string(k.MatchType),
			"deleted":     k.Deleted,
		},
	}
}

func normalizeKeywordText(text string) string {
	parts := strings.Fields(strings.ToLower(strings.TrimSpace(text)))
	return strings.Join(parts, " ")
}

func normalizeAsaMatchType(matchType string) string {
	match := strings.ToUpper(strings.TrimSpace(matchType))
	if strings.Contains(match, "BROAD") {
		return "BROAD"
	}
	return "EXACT"
}

// listASATargetingKeywords 通过 Platform API V1 查询广告组普通关键词，供 bulk 创建响应缺少实体字段时回查使用。
func (a *Adapter) listASATargetingKeywords(ctx context.Context, accountInfo string, companyId int, adGroupID int64) ([]*asasdk.Keyword, error) {
	query := map[string]any{
		"filters": []any{map[string]any{
			"field":    "adGroupId",
			"operator": "EQUALS",
			"value":    strconv.FormatInt(adGroupID, 10),
		}},
		"pagination": map[string]any{
			"offset":          0,
			"pageSize":        consts.AdsSearchTermSyncPageSize,
			"fetchTotalCount": true,
		},
	}
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformKeywordsQueryPath, query, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Keywords []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 普通关键词列表响应失败: %w", err)
	}
	keywords := make([]*asasdk.Keyword, 0, len(response.Keywords))
	for _, rawKeyword := range response.Keywords {
		var keyword asasdk.Keyword
		if err := json.Unmarshal(rawKeyword, &keyword); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 普通关键词失败: %w", err)
		}
		keywords = append(keywords, &keyword)
	}
	return keywords, nil
}

// findAdGroupTargetingKeywordsByText 按文本和匹配类型回查广告组普通关键词，补齐 bulk 创建响应缺失的平台 ID。
func (a *Adapter) findAdGroupTargetingKeywordsByText(ctx context.Context, accountInfo string, companyId int, campaignID, adGroupID int64, reqs []adapter.CreateKeywordReq) ([]*adapter.Keyword, error) {
	keywords, err := a.listASATargetingKeywords(ctx, accountInfo, companyId, adGroupID)
	if err != nil {
		return nil, wrapErr("lookup targeting keyword after create failed", err)
	}

	resultByKey := make(map[string][]*adapter.Keyword, len(keywords))
	for _, keyword := range keywords {
		mapped := mapAsaKeyword(keyword, campaignID)
		if mapped == nil || mapped.PlatformId == "0" {
			continue
		}
		if mapped.AdGroupId == "0" {
			mapped.AdGroupId = strconv.FormatInt(adGroupID, 10)
			if mapped.RawData != nil {
				mapped.RawData["ad_group_id"] = adGroupID
			}
		}
		key := normalizeKeywordText(mapped.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(mapped.MatchType)
		resultByKey[key] = append(resultByKey[key], mapped)
	}

	results := make([]*adapter.Keyword, 0, len(reqs))
	for _, req := range reqs {
		key := normalizeKeywordText(req.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(req.MatchType)
		matches := resultByKey[key]
		if len(matches) == 0 {
			return nil, &adapter.AdPlatformError{
				Code:       "PLATFORM_ERROR",
				Message:    "CreateKeywords response does not match request",
				Platform:   network,
				RawMessage: key,
			}
		}
		results = append(results, matches[len(matches)-1])
		resultByKey[key] = matches[:len(matches)-1]
	}
	return results, nil
}

// listASANegativeKeywords 通过 Platform API V1 查询指定范围的否定关键词，供创建后的平台ID回查复用。
func (a *Adapter) listASANegativeKeywords(ctx context.Context, accountInfo string, companyId int, campaignID, adGroupID int64) ([]*asasdk.NegativeKeyword, error) {
	filters := []any{map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(campaignID, 10)}}
	if adGroupID > 0 {
		filters = append(filters, map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": strconv.FormatInt(adGroupID, 10)})
	}
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformNegativeKeywordsQueryPath, map[string]any{
		"filters":    filters,
		"pagination": map[string]any{"offset": 0, "pageSize": 1000, "fetchTotalCount": true},
	}, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Keywords []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词列表响应失败: %w", err)
	}
	keywords := make([]*asasdk.NegativeKeyword, 0, len(response.Keywords))
	for _, rawKeyword := range response.Keywords {
		var keyword asasdk.NegativeKeyword
		if err := json.Unmarshal(rawKeyword, &keyword); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 否定关键词失败: %w", err)
		}
		keywords = append(keywords, &keyword)
	}
	return keywords, nil
}

// findAdGroupNegativeKeywordByText 按文本和匹配类型回查广告组级否定关键词，补齐创建响应缺失的平台 ID。
func (a *Adapter) findAdGroupNegativeKeywordByText(ctx context.Context, accountInfo string, companyId int, campaignID int64, adGroupID int64, keywordText string, matchType string) (*asasdk.NegativeKeyword, error) {
	keywords, err := a.listASANegativeKeywords(ctx, accountInfo, companyId, campaignID, adGroupID)
	if err != nil {
		return nil, wrapErr("lookup negative keyword after create failed", err)
	}

	targetText := normalizeKeywordText(keywordText)
	targetMatchType := normalizeAsaMatchType(matchType)
	var best *asasdk.NegativeKeyword
	for _, kw := range keywords {
		if kw == nil || kw.Deleted {
			continue
		}
		if normalizeKeywordText(kw.Text) != targetText {
			continue
		}
		if normalizeAsaMatchType(string(kw.MatchType)) != targetMatchType {
			continue
		}
		if best == nil || kw.ID > best.ID {
			best = kw
		}
	}
	return best, nil
}

// findCampaignNegativeKeywordByText 按文本和匹配类型回查广告系列级否定关键词，补齐创建响应缺失的平台 ID。
func (a *Adapter) findCampaignNegativeKeywordByText(ctx context.Context, accountInfo string, companyId int, campaignID int64, keywordText string, matchType string) (*asasdk.NegativeKeyword, error) {
	keywords, err := a.listASANegativeKeywords(ctx, accountInfo, companyId, campaignID, 0)
	if err != nil {
		return nil, wrapErr("lookup campaign negative keyword after create failed", err)
	}
	targetText := normalizeKeywordText(keywordText)
	targetMatchType := normalizeAsaMatchType(matchType)
	var best *asasdk.NegativeKeyword
	for _, kw := range keywords {
		if kw == nil || kw.Deleted || normalizeKeywordText(kw.Text) != targetText || normalizeAsaMatchType(string(kw.MatchType)) != targetMatchType {
			continue
		}
		if best == nil || kw.ID > best.ID {
			best = kw
		}
	}
	return best, nil
}

// resolveKeywordCampaignID 解析广告系列平台ID，供广告系列级否定关键词接口使用。
func resolveKeywordCampaignID(campaignID string) (int64, error) {
	cid, err := strconv.ParseInt(strings.TrimSpace(campaignID), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid campaignId: %w", err)
	}
	return cid, nil
}

func asaKeywordMatchType(v string) asasdk.KeywordMatchType {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "BROAD":
		return asasdk.KeywordMatchType("BROAD")
	default:
		return asasdk.KeywordMatchType("EXACT")
	}
}

func resolveKeywordCampaignAndAdGroupID(campaignId string, adGroupId string) (int64, int64, error) {
	if strings.Contains(adGroupId, ":") {
		cid, agid, err := parseAdGroupId(adGroupId)
		if err != nil {
			return 0, 0, err
		}
		return cid, agid, nil
	}
	cid, err := strconv.ParseInt(strings.TrimSpace(campaignId), 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid campaignId: %w", err)
	}
	agid, err := strconv.ParseInt(strings.TrimSpace(adGroupId), 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid adGroupId: %w", err)
	}
	return cid, agid, nil
}

// ListKeywords 查询普通关键词和广告组否定关键词；本次调整改用 Platform V1 keywords/query 和 negative-keywords/query，避免旧 SDK GET 链路返回 HTML。
func (a *Adapter) ListKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Keyword], error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	limit := int32(opts.PageSize)
	if limit <= 0 {
		limit = 100
	}
	offset := int32(0)
	if opts.Page > 1 && opts.PageSize > 0 {
		offset = int32((opts.Page - 1) * opts.PageSize)
	}
	pagination := map[string]any{"offset": offset, "pageSize": limit, "fetchTotalCount": true}
	keywordQuery := map[string]any{
		"filters":    []any{map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": strconv.FormatInt(agid, 10)}},
		"pagination": pagination,
	}
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformKeywordsQueryPath, keywordQuery, nil)
	if err != nil {
		return nil, wrapErr("ListKeywords failed", err)
	}
	var rawResponse struct {
		Keywords   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(rawBody, &rawResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 关键词列表响应失败: %w", err)
	}
	items := make([]*adapter.Keyword, 0)
	for _, rawKeyword := range rawResponse.Keywords {
		var k asasdk.Keyword
		if err := json.Unmarshal(rawKeyword, &k); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 关键词响应失败: %w", err)
		}
		if it := mapAsaKeyword(&k, cid); it != nil {
			if opts.Status != "" && opts.Status != "ALL" && !strings.EqualFold(it.Status, opts.Status) {
				continue
			}
			items = append(items, it)
		}
	}
	total := len(items)
	if rawResponse.Pagination != nil {
		total = int(rawResponse.Pagination.TotalResults)
	}
	negativeQuery := map[string]any{
		"filters": []any{
			map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(cid, 10)},
			map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": strconv.FormatInt(agid, 10)},
		},
		"pagination": pagination,
	}
	negativeBody, _, negativeErr := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformNegativeKeywordsQueryPath, negativeQuery, nil)
	if negativeErr != nil {
		return nil, wrapErr("ListNegativeKeywords failed", negativeErr)
	}
	var negativeResponse struct {
		Keywords   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(negativeBody, &negativeResponse); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词列表响应失败: %w", err)
	}
	for _, rawKeyword := range negativeResponse.Keywords {
		var k asasdk.NegativeKeyword
		if err := json.Unmarshal(rawKeyword, &k); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 否定关键词响应失败: %w", err)
		}
		if it := mapAsaNegativeKeyword(&k, cid, agid); it != nil {
			if opts.Status == "" || opts.Status == "ALL" || strings.EqualFold(it.Status, opts.Status) {
				items = append(items, it)
			}
		}
	}
	if negativeResponse.Pagination != nil {
		total += int(negativeResponse.Pagination.TotalResults)
	}
	return &adapter.ListResult[adapter.Keyword]{Items: items, Total: total}, nil
}

// ListCampaignNegativeKeywords 查询广告系列级否定关键词；本次调整改用 Platform V1 negative-keywords/query，避免旧 SDK 返回 HTML。
func (a *Adapter) ListCampaignNegativeKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.Keyword], error) {
	cid, err := strconv.ParseInt(strings.TrimSpace(campaignId), 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
	}
	limit := int32(opts.PageSize)
	if limit <= 0 {
		limit = 100
	}
	offset := int32(0)
	if opts.Page > 1 {
		offset = int32((opts.Page - 1) * int(limit))
	}
	query := map[string]any{
		// Platform V1 要求否定关键词查询显式提供 adGroupId 条件；IS_NULL 用于限定广告系列级否定词。
		"filters": []any{
			map[string]any{"field": "campaignId", "operator": "EQUALS", "value": strconv.FormatInt(cid, 10)},
			map[string]any{"field": "adGroupId", "operator": "IS_NULL"},
		},
		"pagination": map[string]any{"offset": offset, "pageSize": limit, "fetchTotalCount": true},
	}
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformNegativeKeywordsQueryPath, query, nil)
	if err != nil {
		return nil, wrapErr("ListCampaignNegativeKeywords failed", err)
	}
	var response struct {
		Keywords   []json.RawMessage  `json:"data"`
		Pagination *asasdk.PageDetail `json:"pagination"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 广告系列否定关键词响应失败: %w", err)
	}
	items := make([]*adapter.Keyword, 0, len(response.Keywords))
	for _, rawKeyword := range response.Keywords {
		var keyword asasdk.NegativeKeyword
		if err := json.Unmarshal(rawKeyword, &keyword); err != nil {
			return nil, fmt.Errorf("解析 Apple Ads 广告系列否定关键词失败: %w", err)
		}
		if mapped := mapAsaNegativeKeyword(&keyword, cid, 0); mapped != nil {
			if opts.Status == "" || opts.Status == "ALL" || strings.EqualFold(mapped.Status, opts.Status) {
				items = append(items, mapped)
			}
		}
	}
	total := len(items)
	if response.Pagination != nil {
		total = int(response.Pagination.TotalResults)
	}
	return &adapter.ListResult[adapter.Keyword]{Items: items, Total: total}, nil
}

// asaImpressionShareAccountScope 提取 Apple 凭证稳定标识，避免同一凭证因 accountInfo JSON 顺序或代理字段不同而重复创建报告。
func asaImpressionShareAccountScope(accountInfo string, companyID int) string {
	creds, err := (&Adapter{}).parseCredentials(accountInfo)
	fallback := strconv.Itoa(companyID) + "\x00" + accountInfo
	if err != nil {
		return fallback
	}
	// 本次调整：scope 加入 companyID，避免代投放场景下共用凭证的不同公司账号
	// 复用同一份市场份额缓存、限流额度与创建锁。
	identity := strings.Join([]string{strconv.Itoa(companyID), strings.TrimSpace(creds.OrgId), strings.TrimSpace(creds.AdAccountId), strings.TrimSpace(creds.KeyId), strings.TrimSpace(creds.TeamId), strings.TrimSpace(creds.ClientId)}, "\x00")
	if strings.Trim(identity, "\x00") == "" {
		return fallback
	}
	return identity
}

// buildASAImpressionShareCacheKey 按广告账号、应用、国家范围和统计周期复用 Apple 市场份额报表。
// 本次调整：账号和国家范围均使用稳定、规范化后的标识，避免同一报告因凭证字段顺序或国家顺序不同而重复创建。
func buildASAImpressionShareCacheKey(accountInfo string, companyID int, appID string, countries []string, startDate string, endDate string) string {
	accountDigest := sha256.Sum256([]byte(asaImpressionShareAccountScope(accountInfo, companyID)))
	normalizedCountries := normalizeASAImpressionShareCountries(countries)
	scope := strings.Join([]string{fmt.Sprintf("%x", accountDigest[:8]), strings.TrimSpace(appID), strings.Join(normalizedCountries, ","), strings.TrimSpace(startDate), strings.TrimSpace(endDate)}, ":")
	digest := sha256.Sum256([]byte(scope))
	return fmt.Sprintf("%s%x", consts.ASAImpressionShareCacheKeyPrefix, digest[:])
}

// normalizeASASearchTermKey 统一搜索词键，确保市场份额报表能与搜索词报表稳定关联。
func normalizeASASearchTermKey(value string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(value))), " ")
}

// parseASAImpressionShareRank 解析 Apple 返回的数字或 ONE~FIVE 枚举排名；GREATER_THAN_FIVE 使用 6 参与最佳排名汇总，并在展示时还原。
func parseASAImpressionShareRank(value string) (int, bool) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return 0, false
	}
	switch strings.ToUpper(raw) {
	case consts.ASAImpressionShareCSVRankOne:
		return 1, true
	case consts.ASAImpressionShareCSVRankTwo:
		return 2, true
	case consts.ASAImpressionShareCSVRankThree:
		return 3, true
	case consts.ASAImpressionShareCSVRankFour:
		return 4, true
	case consts.ASAImpressionShareCSVRankFive:
		return 5, true
	case consts.ASAImpressionShareCSVRankGreaterThanFive, consts.ASAImpressionShareCSVRankGreaterThanFiveCompact:
		return 6, true
	}
	if strings.HasPrefix(raw, ">") {
		return 6, true
	}
	rank, err := strconv.Atoi(raw)
	if err != nil || rank <= 0 {
		return 0, false
	}
	return rank, true
}

// formatASAImpressionShareRange 将 Apple 英文报告的 0~1 小数份额转换为百分比区间，并保留已有百分号格式。
func formatASAImpressionShareRange(lowShare, highShare string) string {
	lowShare = strings.TrimSpace(lowShare)
	highShare = strings.TrimSpace(highShare)
	if lowShare == "" && highShare == "" {
		return ""
	}
	if strings.Contains(lowShare, "%") || strings.Contains(highShare, "%") {
		return strings.Trim(strings.Join([]string{lowShare, highShare}, "-"), "-")
	}
	low, lowErr := strconv.ParseFloat(lowShare, 64)
	high, highErr := strconv.ParseFloat(highShare, 64)
	if lowErr == nil && highErr == nil && low >= 0 && high >= low && high <= 1 {
		return fmt.Sprintf("%.2f%%-%.2f%%", low*100, high*100)
	}
	return strings.Trim(strings.Join([]string{lowShare, highShare}, "-"), "-")
}

// parseASASearchPopularity 解析 Apple 市场份额报表中的搜索热度，只接受 1 到 5 的有效值。
func parseASASearchPopularity(value string) (int, bool) {
	popularity, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || popularity < 1 || popularity > 5 {
		return 0, false
	}
	return popularity, true
}

// mergeASAImpressionShareMetric 将相同搜索词的市场份额原始值、搜索热度和最佳排名合并。
func mergeASAImpressionShareMetric(target asaImpressionShareMetric, impressionShare string, searchPopularity int, hasSearchPopularity bool, rank int, hasRank bool) asaImpressionShareMetric {
	if target.ImpressionShare == "" {
		target.ImpressionShare = strings.TrimSpace(impressionShare)
	}
	if hasSearchPopularity && !target.HasSearchPopularity {
		target.SearchPopularity = searchPopularity
		target.HasSearchPopularity = true
	}
	if hasRank && (!target.HasRank || rank < target.Rank) {
		target.Rank = rank
		target.HasRank = true
	}
	return target
}

// formatASAImpressionShareRank 将跨国家汇总后的最佳市场份额排名转换为展示值。
func formatASAImpressionShareRank(metric asaImpressionShareMetric) string {
	rank := ""
	if metric.HasRank {
		if metric.Rank > 5 {
			rank = ">5"
		} else {
			rank = strconv.Itoa(metric.Rank)
		}
	}
	return rank
}

// downloadASAImpressionShareReportWithClient 使用指定的无 Apple Ads 鉴权客户端下载预签名报告，并记录响应原文。
func downloadASAImpressionShareReportWithClient(ctx context.Context, httpClient *httpclient.HTTPClient, downloadURI string, recorder adapter.RawRequestRecorder) ([]byte, error) {
	resp, err := httpClient.Do(ctx, httpclient.Request{Method: http.MethodGet, URL: downloadURI})
	if err != nil {
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: consts.AdsSearchTermRawRequestTypeReportDownload, Method: http.MethodGet, URL: downloadURI, Error: err.Error()})
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		downloadErr := fmt.Errorf("下载 Apple 市场份额报表失败: %d", resp.StatusCode)
		recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: consts.AdsSearchTermRawRequestTypeReportDownload, Method: http.MethodGet, URL: downloadURI, ResponseStatus: resp.StatusCode, ResponseHeaders: cloneASAResponseHeaders(resp.Header), ResponseBody: append([]byte(nil), resp.Body...), Error: downloadErr.Error()})
		return nil, downloadErr
	}
	recordASARequest(ctx, recorder, adapter.RawRequestRecord{RequestType: consts.AdsSearchTermRawRequestTypeReportDownload, Method: http.MethodGet, URL: downloadURI, ResponseStatus: resp.StatusCode, ResponseHeaders: cloneASAResponseHeaders(resp.Header), ResponseBody: append([]byte(nil), resp.Body...)})
	return resp.Body, nil
}

// parseASAImpressionShareReportCSV 按日期、国家和搜索词解析 Apple 市场份额 CSV；无日期时保留按搜索词兼容键。
// 本次调整：兼容英文下载报告的 searchPopularity、枚举 rank 和小数份额区间，并保留国家维度键，避免多国家共用报告时指标串行回填。
func parseASAImpressionShareReportCSV(content []byte) map[string]asaImpressionShareMetric {
	reader := csv.NewReader(bytes.NewReader(content))
	// Apple 报表元信息行与数据行的列数可能不同，允许可变列数后再定位真实表头。
	reader.FieldsPerRecord = -1
	header, reportStartDate, err := findASAImpressionShareCSVHeader(reader)
	if err != nil {
		return map[string]asaImpressionShareMetric{}
	}
	indexes := make(map[string]int, len(header))
	for index, column := range header {
		indexes[normalizeASAImpressionShareCSVColumn(column)] = index
	}
	searchTermIndex, hasSearchTerm := indexes[consts.ASAImpressionShareCSVSearchTermColumn]
	searchTermFallbackIndex, hasSearchTermFallback := indexes[consts.ASAImpressionShareCSVSearchTermFallback]
	if !hasSearchTerm {
		searchTermIndex, hasSearchTerm = searchTermFallbackIndex, hasSearchTermFallback
	}
	if !hasSearchTerm {
		return map[string]asaImpressionShareMetric{}
	}
	dateIndex, hasDateColumn := indexes["date"]
	if !hasDateColumn {
		dateIndex, hasDateColumn = indexes["日期"]
	}
	dayIndex, hasDayColumn := indexes["day"]
	if !hasDayColumn {
		dayIndex, hasDayColumn = indexes["天"]
	}
	countryIndex, hasCountryColumn := indexes[consts.ASAImpressionShareCSVCountryColumn]
	if !hasCountryColumn {
		countryIndex, hasCountryColumn = indexes[consts.ASAImpressionShareCSVCountryFallback]
	}
	if !hasCountryColumn {
		countryIndex, hasCountryColumn = indexes[consts.ASAImpressionShareCSVCountryLocalizedFallback]
	}
	shareIndex, hasShareColumn := indexes[consts.ASAImpressionShareCSVShareColumn]
	popularityIndex, hasPopularityColumn := indexes[consts.ASAImpressionShareCSVPopularityColumn]
	if !hasPopularityColumn {
		popularityIndex, hasPopularityColumn = indexes[consts.ASAImpressionShareCSVPopularityFallback]
	}
	lowShareFallbackIndex, hasLowShareFallback := indexes[consts.ASAImpressionShareCSVLowShareFallback]
	highShareFallbackIndex, hasHighShareFallback := indexes[consts.ASAImpressionShareCSVHighShareFallback]
	rankIndex, hasRankColumn := indexes[consts.ASAImpressionShareCSVRankColumn]
	rankFallbackIndex, hasRankFallback := indexes[consts.ASAImpressionShareCSVRankFallback]

	result := make(map[string]asaImpressionShareMetric)
	for {
		record, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			continue
		}
		searchTerm := asaImpressionShareCSVValue(record, searchTermIndex, hasSearchTerm)
		if searchTerm == "" {
			searchTerm = asaImpressionShareCSVValue(record, searchTermFallbackIndex, hasSearchTermFallback)
		}
		if searchTerm == "" {
			continue
		}
		reportDate := asaImpressionShareCSVValue(record, dateIndex, hasDateColumn)
		reportDate = firstASAImpressionShareReportDate(reportDate)
		if reportDate == "" && hasDayColumn && reportStartDate != "" {
			day, dayErr := strconv.Atoi(asaImpressionShareCSVValue(record, dayIndex, true))
			if dayErr == nil && day > 0 {
				if start, startErr := time.Parse(consts.DataBackfillDateFormat, reportStartDate); startErr == nil {
					reportDate = start.AddDate(0, 0, day-1).Format(consts.DataBackfillDateFormat)
				}
			}
		}
		reportCountry := strings.ToUpper(asaImpressionShareCSVValue(record, countryIndex, hasCountryColumn))
		impressionShare := asaImpressionShareCSVValue(record, shareIndex, hasShareColumn)
		lowShareFallback := asaImpressionShareCSVValue(record, lowShareFallbackIndex, hasLowShareFallback)
		highShareFallback := asaImpressionShareCSVValue(record, highShareFallbackIndex, hasHighShareFallback)
		if strings.TrimSpace(impressionShare) == "" {
			// 中文份额为空时，兼容英文报告的 0~1 小数低、高份额列，并保留旧百分号格式。
			impressionShare = formatASAImpressionShareRange(lowShareFallback, highShareFallback)
		}
		searchPopularity, hasSearchPopularity := parseASASearchPopularity(asaImpressionShareCSVValue(record, popularityIndex, hasPopularityColumn))
		rank, hasRank := 0, false
		rankValue := asaImpressionShareCSVValue(record, rankIndex, hasRankColumn)
		if rankValue == "" {
			rankValue = asaImpressionShareCSVValue(record, rankFallbackIndex, hasRankFallback)
		}
		rank, hasRank = parseASAImpressionShareRank(rankValue)
		termKey := normalizeASASearchTermKey(searchTerm)
		result[termKey] = mergeASAImpressionShareMetric(result[termKey], impressionShare, searchPopularity, hasSearchPopularity, rank, hasRank)
		if reportDate != "" {
			dateKey := asaImpressionShareMetricKey(reportDate, "", termKey)
			result[dateKey] = mergeASAImpressionShareMetric(result[dateKey], impressionShare, searchPopularity, hasSearchPopularity, rank, hasRank)
		}
		if reportCountry != "" {
			countryKey := asaImpressionShareMetricKey(reportDate, reportCountry, termKey)
			result[countryKey] = mergeASAImpressionShareMetric(result[countryKey], impressionShare, searchPopularity, hasSearchPopularity, rank, hasRank)
		}
	}
	return result
}

// hasASADatedImpressionShareMetrics 判断市场份额结果是否包含日期维度，避免无日期匹配时把其他日期指标错误复用。
func hasASADatedImpressionShareMetrics(metrics map[string]asaImpressionShareMetric) bool {
	for key := range metrics {
		parts := strings.SplitN(key, consts.AdsSearchTermRowIDSeparator, 2)
		if len(parts) == 2 {
			if _, err := time.Parse(consts.DataBackfillDateFormat, parts[0]); err == nil {
				return true
			}
		}
	}
	return false
}

// buildASAImpressionShareReportPayload 构造 Apple Custom Reports 请求体；该接口不接受 timeZone 字段，时区由平台报表定义处理。
// 本次调整：国家集合统一去重并排序，让同一应用和日期范围尽量复用同一份报告。
func buildASAImpressionShareReportPayload(name, startDate, endDate, appID string, countries []string) map[string]any {
	countries = normalizeASAImpressionShareCountries(countries)
	return map[string]any{
		"name":        name,
		"startTime":   startDate,
		"endTime":     endDate,
		"granularity": consts.ASAImpressionShareReportGranularityDaily,
		"selector": map[string]any{
			"conditions": []map[string]any{
				{"field": consts.ASAReportFieldCountryOrRegion, "operator": consts.ASAImpressionShareReportConditionOperatorIn, "values": countries},
				// Apple custom-reports 仅接受 IN 操作符筛选 Adam ID，单个应用也按单值数组传递。
				{"field": consts.ASAReportFieldAdamID, "operator": consts.ASAImpressionShareReportConditionOperatorIn, "values": []string{appID}},
			},
		},
	}
}

// asaImpressionShareReportMatches 判断已有报告是否与目标应用、国家、日期和粒度完全一致，避免复用错误范围的报告。
func asaImpressionShareReportMatches(report asaImpressionShareReport, appID string, countries []string, startDate string, endDate string) bool {
	if report.ID <= 0 || strings.TrimSpace(report.StartTime) != strings.TrimSpace(startDate) || strings.TrimSpace(report.EndTime) != strings.TrimSpace(endDate) || !strings.EqualFold(strings.TrimSpace(report.Granularity), consts.ASAImpressionShareReportGranularityDaily) {
		return false
	}
	hasAppID := false
	hasCountries := false
	for _, condition := range report.Selector.Conditions {
		if !strings.EqualFold(strings.TrimSpace(condition.Operator), consts.ASAImpressionShareReportConditionOperatorIn) {
			continue
		}
		switch strings.TrimSpace(condition.Field) {
		case consts.ASAReportFieldAdamID:
			hasAppID = equalASAImpressionShareStringSet(condition.Values, []string{appID})
		case consts.ASAReportFieldCountryOrRegion:
			hasCountries = equalASAImpressionShareStringSet(condition.Values, countries)
		}
	}
	return hasAppID && hasCountries
}

// asaImpressionShareCreateThrottleKey 按 Apple 凭证生成自定义报告创建节流键，避免泄露账号原始凭证。
// 本次调整：使用凭证稳定标识生成键，使同一账号的不同请求上下文共享创建节流。
func asaImpressionShareCreateThrottleKey(accountInfo string, companyID int) string {
	digest := sha256.Sum256([]byte(asaImpressionShareAccountScope(accountInfo, companyID)))
	return fmt.Sprintf("%s%x", consts.ASAImpressionShareCreateThrottleKeyPrefix, digest[:])
}

// filterASAImpressionShareUnsupportedCountries 归一化国家范围；不记忆历史无效国家，每次按给定范围尝试。
func filterASAImpressionShareUnsupportedCountries(_ context.Context, _ string, _ int, countries []string) ([]string, error) {
	return normalizeASAImpressionShareCountries(countries), nil
}

// extractASAUnsupportedImpressionShareCountries 从 Apple 无效国家错误中提取本次请求范围内的国家代码。
func extractASAUnsupportedImpressionShareCountries(err error, requestedCountries []string) []string {
	if !isASAUnsupportedImpressionShareCountryError(err) {
		return nil
	}
	message := err.Error()
	var platformErr *adapter.AdPlatformError
	if errors.As(err, &platformErr) && strings.TrimSpace(platformErr.Message) != "" {
		// 只读取 Apple 的 message 字段，避免把请求原文中的合法国家也误判为不支持。
		message = platformErr.Message
	}
	message = strings.ToUpper(message)
	tokens := make(map[string]struct{})
	for _, token := range strings.FieldsFunc(message, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		tokens[token] = struct{}{}
	}
	result := make([]string, 0, len(requestedCountries))
	for _, country := range normalizeASAImpressionShareCountries(requestedCountries) {
		if _, found := tokens[country]; found {
			result = append(result, country)
		}
	}
	return result
}

// isASAImpressionShareRateLimitError 判断 Apple 是否返回 HTTP 429 或响应体中的 TOO_MANY_REQUESTS 限流错误。
func isASAImpressionShareRateLimitError(err error) bool {
	var platformErr *adapter.AdPlatformError
	if !errors.As(err, &platformErr) {
		return false
	}
	return platformErr.Code == consts.ASAImpressionShareRateLimitCode || strings.EqualFold(platformErr.Code, consts.ASAImpressionShareTooManyRequestsCode)
}

// isASAImpressionShareCreateQuotaError 判断错误是否表示 Apple Custom Report 24 小时创建额度耗尽。
func isASAImpressionShareCreateQuotaError(err error) bool {
	return err != nil && strings.Contains(err.Error(), consts.ASAImpressionShareCreateQuotaExceededMessage)
}

// asaImpressionShareRateLimitSummary 兼容 Apple 新旧限流响应头，输出实际配额信息供诊断日志使用。
func asaImpressionShareRateLimitSummary(header http.Header) string {
	if value := strings.TrimSpace(header.Get(consts.ASAImpressionShareRateLimitHeader)); value != "" {
		return value
	}
	parts := make([]string, 0, 3)
	for _, name := range []string{consts.ASAImpressionShareRateLimitLimitHeader, consts.ASAImpressionShareRateLimitRemainingHeader, consts.ASAImpressionShareRateLimitResetHeader} {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			parts = append(parts, fmt.Sprintf("%s=%s", name, value))
		}
	}
	return strings.Join(parts, ";")
}

// isASAImpressionShareCreateQuotaResponse 判断错误响应是否指向 Custom Report 的长周期创建额度。
func isASAImpressionShareCreateQuotaResponse(err error, header http.Header) bool {
	// 本次调整：仅凭 TOO_MANY_REQUESTS 无法区分短时限流和 24 小时创建额度；没有长周期窗口证据时继续有限重试。
	if !isASAImpressionShareRateLimitError(err) {
		return false
	}
	resetSeconds, err := strconv.ParseInt(strings.TrimSpace(header.Get(consts.ASAImpressionShareRateLimitResetHeader)), 10, 64)
	return err == nil && resetSeconds >= consts.ASAImpressionShareCreateQuotaMinResetSeconds
}

// asaImpressionShareRetryDelay 解析 Retry-After；缺失或非法时使用有上限的指数退避。
func asaImpressionShareRetryDelay(header http.Header, attempt int, now time.Time) time.Duration {
	maxWait := time.Duration(consts.ASAImpressionShareCreateRetryMaxWaitSeconds) * time.Second
	if value := strings.TrimSpace(header.Get(consts.ASAImpressionShareRetryAfterHeader)); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
			wait := time.Duration(seconds) * time.Second
			if wait < maxWait {
				return wait
			}
			return maxWait
		}
		if retryAt, err := http.ParseTime(value); err == nil && retryAt.After(now) {
			wait := retryAt.Sub(now)
			if wait < maxWait {
				return wait
			}
			return maxWait
		}
	}
	seconds := consts.ASAImpressionShareCreateRetryBaseSeconds << attempt
	if seconds > consts.ASAImpressionShareCreateRetryMaxWaitSeconds {
		seconds = consts.ASAImpressionShareCreateRetryMaxWaitSeconds
	}
	return time.Duration(seconds) * time.Second
}

// waitForASAImpressionShareDuration 在等待限流恢复或缓存写入时响应任务取消。
func waitForASAImpressionShareDuration(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// fetchASAImpressionShareMetrics 获取或复用 Apple 异步市场份额报表，并返回下载链接；相同报告的并发调用复用同一次轮询和下载结果。
// 进程内 singleflight 避免并行广告组对同一 Custom Report 重复请求；单机部署无需跨实例协调。
// 本次调整：将原始请求记录回调传递到报告发现、轮询和下载阶段。
// 本次调整：创建报告前过滤当前凭证已确认不支持的国家，并按当前搜索词国家避免无效回填。
func (a *Adapter) fetchASAImpressionShareMetrics(ctx context.Context, accountInfo string, companyID int, appID string, targetCountry string, countries []string, startDate string, endDate string, waitForCompletion bool, recorder adapter.RawRequestRecorder) (asaImpressionShareReportMetrics, error) {
	if strings.TrimSpace(appID) == "" || len(countries) == 0 {
		return asaImpressionShareReportMetrics{Metrics: map[string]asaImpressionShareMetric{}}, nil
	}
	filteredCountries, filterErr := filterASAImpressionShareUnsupportedCountries(ctx, accountInfo, companyID, countries)
	if filterErr != nil {
		logger.Warnf("[ASA] custom report unsupported country cache unavailable err=%v", filterErr)
		filteredCountries = normalizeASAImpressionShareCountries(countries)
	}
	targetCountry = strings.ToUpper(strings.TrimSpace(targetCountry))
	if targetCountry != "" && !containsASAImpressionShareCountry(filteredCountries, targetCountry) {
		return asaImpressionShareReportMetrics{Metrics: map[string]asaImpressionShareMetric{}, Skipped: true}, nil
	}
	if len(filteredCountries) == 0 {
		return asaImpressionShareReportMetrics{Metrics: map[string]asaImpressionShareMetric{}, Skipped: true}, nil
	}
	// 本次调整：已完成报告的解析结果优先从进程缓存返回，避免同一同步任务的每个国家、分页和广告组重复请求详情并下载 CSV。
	cacheKey := buildASAImpressionShareCacheKey(accountInfo, companyID, appID, filteredCountries, startDate, endDate)
	if cachedMetrics, ok := getASAImpressionShareReportMetricsCache(cacheKey); ok {
		return cachedMetrics, nil
	}
	// singleflight 使用过滤后的国家范围，避免同一份有效报告因包含已知非法国家而拆成多个并发键。
	flightKey := cacheKey
	if !waitForCompletion {
		flightKey += ":no-wait"
	}
	result, err, _ := asaImpressionShareReportGroup.Do(flightKey, func() (any, error) {
		return a.fetchASAImpressionShareMetricsOnce(ctx, accountInfo, companyID, appID, targetCountry, filteredCountries, startDate, endDate, waitForCompletion, recorder)
	})
	if err != nil {
		return asaImpressionShareReportMetrics{}, err
	}
	metrics, ok := result.(asaImpressionShareReportMetrics)
	if !ok {
		return asaImpressionShareReportMetrics{}, fmt.Errorf("Apple 市场份额报告结果类型无效")
	}
	cacheASAImpressionShareReportMetrics(cacheKey, metrics)
	return metrics, nil
}

// getASAImpressionShareReportMetricsCache 读取已完成市场份额报告的解析结果，并清理过期缓存。
func getASAImpressionShareReportMetricsCache(cacheKey string) (asaImpressionShareReportMetrics, bool) {
	value, ok := asaImpressionShareReportMetricsCache.Load(cacheKey)
	if !ok {
		return asaImpressionShareReportMetrics{}, false
	}
	entry, ok := value.(asaImpressionShareReportMetricsCacheEntry)
	if !ok || time.Now().After(entry.ExpiresAt) {
		asaImpressionShareReportMetricsCache.Delete(cacheKey)
		return asaImpressionShareReportMetrics{}, false
	}
	return entry.Metrics, true
}

// cacheASAImpressionShareReportMetrics 缓存 Platform Insights 市场份额查询结果，不缓存跳过或空结果。
func cacheASAImpressionShareReportMetrics(cacheKey string, metrics asaImpressionShareReportMetrics) {
	if strings.TrimSpace(cacheKey) == "" || len(metrics.Metrics) == 0 || metrics.Skipped {
		return
	}
	cacheASAImpressionShareReportMetricsLocal(cacheKey, metrics)
}

// cacheASAImpressionShareReportMetricsLocal 缓存 Platform Insights 查询结果并清理过期项，避免重复访问 Apple 接口。
func cacheASAImpressionShareReportMetricsLocal(cacheKey string, metrics asaImpressionShareReportMetrics) {
	now := time.Now()
	// 缓存没有后台清理协程，写入新结果时顺带清理过期项，避免长期运行的进程持续积累历史报告指标。
	asaImpressionShareReportMetricsCache.Range(func(key, value any) bool {
		entry, ok := value.(asaImpressionShareReportMetricsCacheEntry)
		if !ok || now.After(entry.ExpiresAt) {
			asaImpressionShareReportMetricsCache.Delete(key)
		}
		return true
	})
	asaImpressionShareReportMetricsCache.Store(cacheKey, asaImpressionShareReportMetricsCacheEntry{
		Metrics:   metrics,
		ExpiresAt: now.Add(time.Duration(consts.ASAImpressionShareReportCacheHours) * time.Hour),
	})
}

// fetchASAImpressionShareMetricsOnce 执行单次 Platform API Insights 市场份额查询并记录实际平台交互。
// 本次调整：移除 Custom Reports 异步创建、轮询和 CSV 下载流程，改为同步查询结果。
func (a *Adapter) fetchASAImpressionShareMetricsOnce(ctx context.Context, accountInfo string, companyID int, appID string, targetCountry string, countries []string, startDate string, endDate string, waitForCompletion bool, recorder adapter.RawRequestRecorder) (asaImpressionShareReportMetrics, error) {
	// 本次迁移：Platform API 1.0 的 Insights 接口同步返回市场份额，不再创建、轮询或下载 Custom Reports。
	return a.fetchASAPlatformImpressionShareMetrics(ctx, accountInfo, companyID, appID, targetCountry, countries, startDate, endDate, recorder)
}

// fetchASAPlatformImpressionShareMetrics 通过 Platform API Insights 同步查询市场份额、排名和搜索热度。
func (a *Adapter) fetchASAPlatformImpressionShareMetrics(ctx context.Context, accountInfo string, companyID int, appID string, targetCountry string, countries []string, startDate string, endDate string, recorder adapter.RawRequestRecorder) (asaImpressionShareReportMetrics, error) {
	if strings.TrimSpace(appID) == "" || len(countries) == 0 {
		return asaImpressionShareReportMetrics{Metrics: map[string]asaImpressionShareMetric{}}, nil
	}
	payload := buildASAPlatformImpressionSharePayload(appID, countries, startDate, endDate)
	var response struct {
		Result struct {
			Rows []map[string]any `json:"rows"`
		} `json:"result"`
	}
	_, _, err := a.doJSONRawWithRecorder(ctx, accountInfo, companyID, http.MethodPost, consts.AppleAdsPlatformImpressionShareQueryPath, payload, &response, consts.AdsSearchTermRawRequestTypeReportDetail, recorder)
	if err != nil {
		return asaImpressionShareReportMetrics{}, err
	}
	return asaImpressionShareReportMetrics{Metrics: parseASAPlatformImpressionShareRows(response.Result.Rows, targetCountry, endDate)}, nil
}

// parseASAPlatformImpressionShareRows 解析 Platform Insights 扁平市场份额行，并兼容旧报表嵌套行结构。
func parseASAPlatformImpressionShareRows(rows []map[string]any, targetCountry, fallbackDate string) map[string]asaImpressionShareMetric {
	metrics := make(map[string]asaImpressionShareMetric)
	for _, row := range rows {
		term := firstASAString(row, "searchTerm")
		country := strings.ToUpper(firstASAString(row, "countryOrRegion", "countryCode"))
		if term != "" {
			if targetCountry != "" && !strings.EqualFold(country, strings.TrimSpace(targetCountry)) {
				continue
			}
			date := firstASAString(row, "day", "date")
			if date == "" {
				date = strings.TrimSpace(fallbackDate)
			}
			share := formatASAImpressionShareRange(fmt.Sprint(row["lowImpressionShare"]), fmt.Sprint(row["highImpressionShare"]))
			if share == "-" || share == "<nil>-<nil>" {
				share = ""
			}
			popularity, hasPopularity := parseASASearchPopularity(fmt.Sprint(row["searchPopularity1to5"]))
			rank, hasRank := parseASAImpressionShareRank(fmt.Sprint(row["rank"]))
			mergeASAPlatformImpressionShareMetric(metrics, date, country, term, share, popularity, hasPopularity, rank, hasRank)
			continue
		}

		// 兼容旧的 Custom Reports 行结构，便于历史原始响应重放和灰度期间的混合返回。
		metadata, _ := row["metadata"].(map[string]any)
		term = firstASAString(metadata, "searchTerm", "text", "keyword")
		if strings.TrimSpace(term) == "" {
			continue
		}
		country = strings.ToUpper(firstASAString(metadata, "countryOrRegion", "countryCode"))
		if targetCountry != "" && !strings.EqualFold(country, strings.TrimSpace(targetCountry)) {
			continue
		}
		granular, _ := row["granularMetrics"].([]any)
		if len(granular) == 0 {
			if total, ok := row["totalMetrics"].(map[string]any); ok {
				granular = []any{total}
			}
		}
		for _, rawMetric := range granular {
			metric, _ := rawMetric.(map[string]any)
			date := firstASAString(metric, "date", "day")
			if date == "" {
				date = strings.TrimSpace(fallbackDate)
			}
			share := formatASAImpressionShareRange(fmt.Sprint(metric["lowImpressionShare"]), fmt.Sprint(metric["highImpressionShare"]))
			if share == "-" || share == "<nil>-<nil>" {
				share = ""
			}
			popularity, _ := strconv.Atoi(strings.TrimSpace(fmt.Sprint(metric["searchPopularity1to5"])))
			rank, hasRank := parseASAImpressionShareRank(fmt.Sprint(metric["rank"]))
			value := asaImpressionShareMetric{ImpressionShare: share, SearchPopularity: popularity, HasSearchPopularity: popularity >= 1 && popularity <= 5, Rank: rank, HasRank: hasRank}
			mergeASAPlatformImpressionShareMetric(metrics, date, country, term, value.ImpressionShare, value.SearchPopularity, value.HasSearchPopularity, value.Rank, value.HasRank)
		}
	}
	return metrics
}

// mergeASAPlatformImpressionShareMetric 将单行市场份额指标写入日期、国家和搜索词兼容键。
func mergeASAPlatformImpressionShareMetric(metrics map[string]asaImpressionShareMetric, date, country, term, share string, popularity int, hasPopularity bool, rank int, hasRank bool) {
	termKey := normalizeASASearchTermKey(term)
	if termKey == "" {
		return
	}
	value := asaImpressionShareMetric{ImpressionShare: share, SearchPopularity: popularity, HasSearchPopularity: hasPopularity, Rank: rank, HasRank: hasRank}
	metrics[asaImpressionShareMetricKey(date, country, termKey)] = value
	metrics[asaImpressionShareMetricKey(date, "", termKey)] = value
	metrics[termKey] = mergeASAImpressionShareMetric(metrics[termKey], value.ImpressionShare, value.SearchPopularity, value.HasSearchPopularity, value.Rank, value.HasRank)
}

// buildASAPlatformImpressionSharePayload 构造 Platform Insights 市场份额查询请求体，避免携带该接口不支持的分页字段。
func buildASAPlatformImpressionSharePayload(appID string, countries []string, startDate string, endDate string) map[string]any {
	return map[string]any{
		"filters": []any{
			// Platform Insights 仅接受 promotedObjectId 的 IN 操作符，即使本次只查询一个应用也要传单值数组。
			map[string]any{"field": "promotedObjectId", "operator": "IN", "value": []string{strings.TrimSpace(appID)}},
			map[string]any{"field": "countryOrRegion", "operator": "IN", "value": normalizeASAImpressionShareCountries(countries)},
		},
		"timeRange": map[string]any{
			"start":       strings.TrimSpace(startDate),
			"end":         strings.TrimSpace(endDate),
			"timeZone":    "UTC",
			"granularity": consts.ASAImpressionShareReportGranularityDaily,
		},
		"options":    map[string]any{"impressionShareReportType": "ALL_SLOTS"},
		"pagination": map[string]any{"offset": 0, "pageSize": 10000},
	}
}

// firstASAString 返回 map 中第一个非空字符串字段。
func firstASAString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(fmt.Sprint(values[key])); value != "" && value != "<nil>" {
			return value
		}
	}
	return ""
}

// applyASAImpressionShareReportMetrics 将 Apple 市场份额指标和已完成报告下载链接写入本次搜索词结果。
// 本次调整：优先按日期、国家和搜索词匹配，避免多国家共用报告时把其他国家指标回填到当前行。
func applyASAImpressionShareReportMetrics(items []*adapter.SearchTerm, reportMetrics asaImpressionShareReportMetrics) {
	hasDatedMetrics := hasASADatedImpressionShareMetrics(reportMetrics.Metrics)
	for _, item := range items {
		if item == nil {
			continue
		}
		termKey := normalizeASASearchTermKey(item.Text)
		metric, exists := reportMetrics.Metrics[asaImpressionShareMetricKey(strings.TrimSpace(item.ReportDate), strings.ToUpper(strings.TrimSpace(item.CountryOrRegion)), termKey)]
		if !exists {
			metric, exists = reportMetrics.Metrics[asaImpressionShareMetricKey(strings.TrimSpace(item.ReportDate), "", termKey)]
		}
		if !exists && !hasDatedMetrics {
			// 无日期的旧格式报告继续按搜索词匹配；日期报告优先使用精确日报指标。
			metric = reportMetrics.Metrics[termKey]
		}
		item.Rank = formatASAImpressionShareRank(metric)
		if metric.ImpressionShare != "" {
			item.ImpressionShare = metric.ImpressionShare
		}
		if metric.HasSearchPopularity {
			item.SearchPopularity = metric.SearchPopularity
		}
		// 下载链接仅在报表已完成时存在，空值不能覆盖数据库已保存的历史链接。
		if reportMetrics.ReportDownloadURL != "" {
			item.ReportDownloadURL = reportMetrics.ReportDownloadURL
		}
	}
}

// resolveASASearchTermDateRange 解析搜索词报表日期；调用方未传日期时兼容使用最近30天。
func resolveASASearchTermDateRange(opts adapter.ListOptions) (string, string) {
	startDate := strings.TrimSpace(opts.StartDate)
	endDate := strings.TrimSpace(opts.EndDate)
	if _, err := time.Parse("2006-01-02", startDate); err == nil {
		if _, err = time.Parse("2006-01-02", endDate); err == nil {
			return startDate, endDate
		}
	}
	endAt := time.Now().UTC()
	// 本次调整：Apple 的日期范围两端均包含，最近 30 天应从今天往前推 29 天。
	return endAt.AddDate(0, 0, -(consts.ASAImpressionShareReportDateRangeDays - 1)).Format("2006-01-02"), endAt.Format("2006-01-02")
}

// hasASASearchTermDateRange 判断调用方是否传入完整的搜索词报表日期范围，以决定是否请求 DAILY 粒度。
func hasASASearchTermDateRange(startDate, endDate string) bool {
	start, startErr := time.Parse(consts.DataBackfillDateFormat, strings.TrimSpace(startDate))
	end, endErr := time.Parse(consts.DataBackfillDateFormat, strings.TrimSpace(endDate))
	return startErr == nil && endErr == nil && !end.Before(start)
}

// buildASASearchTermItems 将 Apple 搜索词报表行展开为按日报日期保存的统一搜索词模型。
func buildASASearchTermItems(row asaSearchTermReportRow, cid, agid int64, country, fallbackDate string) []*adapter.SearchTerm {
	source := strings.TrimSpace(row.Metadata.SearchTermSource)
	term := ""
	if row.Metadata.SearchTermText != nil {
		term = strings.TrimSpace(*row.Metadata.SearchTermText)
	}
	if term == "" {
		// 本次修复：Apple 对低量搜索词会隐藏 searchTermText，不能回填触发关键词；改用后台一致的低量搜索词展示文案。
		term = consts.AppleAdsSearchTermLowVolumeLabel
	}
	platformTerm := term
	if term == consts.AppleAdsSearchTermLowVolumeLabel && strings.TrimSpace(row.Metadata.Keyword) != "" {
		// 本次修复：低量搜索词展示文案相同，日报唯一标识改用触发关键词，避免不同关键词的日报互相覆盖。
		platformTerm = strings.TrimSpace(row.Metadata.Keyword)
	}

	metrics := row.Granularity
	if len(metrics) == 0 {
		// 未指定 DAILY 粒度时仅有 total，保留旧调用的结束日期兼容行为。
		metrics = []asaSearchTermReportMetric{row.Total}
	}
	matchType := strings.TrimSpace(row.Metadata.MatchType)
	keywordStatus := strings.TrimSpace(row.Metadata.KeywordStatus)
	if keywordStatus == "" {
		keywordStatus = strings.TrimSpace(row.Metadata.KeywordDisplayStatus)
	}
	items := make([]*adapter.SearchTerm, 0, len(metrics))
	for _, metric := range metrics {
		reportDate := strings.TrimSpace(metric.Date)
		if reportDate == "" {
			reportDate = fallbackDate
		}
		if _, err := time.Parse(consts.DataBackfillDateFormat, reportDate); err != nil {
			continue
		}
		spendAmount := int64(0)
		currency := defaultCurrency
		if metric.LocalSpend != nil {
			spendAmount = moneyToCents(&asasdk.Money{Amount: metric.LocalSpend.Amount, Currency: metric.LocalSpend.Currency})
			if strings.TrimSpace(metric.LocalSpend.Currency) != "" {
				currency = metric.LocalSpend.Currency
			}
		}
		bidAmount := int64(0)
		bidCurrency := ""
		if row.Metadata.BidAmount != nil {
			bidAmount = moneyToCents(&asasdk.Money{Amount: row.Metadata.BidAmount.Amount, Currency: row.Metadata.BidAmount.Currency})
			bidCurrency = row.Metadata.BidAmount.Currency
		}
		items = append(items, &adapter.SearchTerm{
			PlatformId:                fmt.Sprintf("%d:%d:%s:%s", cid, agid, source, platformTerm),
			CampaignId:                strconv.FormatInt(cid, 10),
			AdGroupId:                 strconv.FormatInt(agid, 10),
			ReportDate:                reportDate,
			Text:                      term,
			Source:                    source,
			MatchedKeyword:            strings.TrimSpace(row.Metadata.Keyword),
			MatchedKeywordId:          strconv.FormatInt(row.Metadata.KeywordID, 10),
			MatchedKeywordStatus:      keywordStatus,
			MatchedKeywordBidAmount:   bidAmount,
			MatchedKeywordBidCurrency: bidCurrency,
			MatchType:                 matchType,
			AdGroupName:               strings.TrimSpace(row.Metadata.AdGroupName),
			CountryOrRegion:           strings.TrimSpace(country),
			Impressions:               metric.Impressions,
			Taps:                      metric.Taps,
			Installs:                  metric.TotalInstalls,
			SpendAmount:               spendAmount,
			Currency:                  currency,
			Network:                   network,
			RawData:                   map[string]any{"metadata": row.Metadata, "total": row.Total, "granularity": metric},
		})
	}
	return items
}

// shouldFetchASAImpressionShare 判断是否需要为搜索词结果获取市场份额 Custom Report。
func shouldFetchASAImpressionShare(itemCount int, skipImpressionShare bool) bool {
	return itemCount > 0 && !skipImpressionShare
}

// ListSearchTerms 查询指定广告组的 ASA 搜索词报表，并补齐触发关键词及市场份额报表数据。
// 本次调整：保留原有广告组级接口行为，底层统一复用搜索词报表请求和日报展开逻辑。
func (a *Adapter) ListSearchTerms(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.SearchTerm], error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	return a.listASASearchTerms(ctx, accountInfo, companyId, cid, agid, opts, false)
}

// ListCampaignSearchTerms 查询广告系列级 ASA 搜索词报表，并按 Apple 返回的广告组归属展开搜索词数据。
// 本次新增：广告系列级报告用于补齐广告组级报告未覆盖的搜索词，结果继续写入现有搜索词缓存表。
func (a *Adapter) ListCampaignSearchTerms(ctx context.Context, accountInfo string, companyId int, campaignId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.SearchTerm], error) {
	cid, err := resolveKeywordCampaignID(campaignId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
	}
	return a.listASASearchTerms(ctx, accountInfo, companyId, cid, 0, opts, true)
}

// listASASearchTerms 统一请求 ASA 广告组级或广告系列级搜索词报表，并补齐市场份额指标。
// 本次新增：根据 campaignLevel 选择 Apple 两种搜索词报告路径，保持日报展开、分页、异常和市场份额处理一致。
func (a *Adapter) listASASearchTerms(ctx context.Context, accountInfo string, companyId int, cid, agid int64, opts adapter.ListOptions, campaignLevel bool) (*adapter.ListResult[adapter.SearchTerm], error) {
	var err error
	limit := opts.PageSize
	if limit <= 0 {
		limit = 100
	}
	offset := 0
	if opts.Page > 1 && opts.PageSize > 0 {
		offset = (opts.Page - 1) * opts.PageSize
	}

	startDate, endDate := resolveASASearchTermDateRange(opts)
	hasDailyGranularity := hasASASearchTermDateRange(opts.StartDate, opts.EndDate)
	rawRecorder := opts.RawRequestRecorder
	if rawRecorder != nil {
		country := searchTermCountry(opts.CountriesOrRegions)
		rawRecorder = func(recordCtx context.Context, record adapter.RawRequestRecord) {
			record.StartDate = startDate
			record.EndDate = endDate
			record.CountryOrRegion = country
			opts.RawRequestRecorder(recordCtx, record)
		}
	}
	payload := map[string]any{
		"startTime": startDate,
		"endTime":   endDate,
		// 本次调整：Apple Search Terms 报表仅支持组织时区 ORTZ；使用 UTC 会被平台以 INVALID_INPUT 拒绝。
		"timeZone":                   consts.AdCostTimezoneORTZ,
		"returnGrandTotals":          false,
		"returnRecordsWithNoMetrics": false,
		"returnRowTotals":            true,
		"selector": map[string]any{
			"orderBy": []map[string]any{
				{
					"field":     consts.ASAReportFieldImpressions,
					"sortOrder": "DESCENDING",
				},
			},
			"pagination": map[string]any{
				"limit":  limit,
				"offset": offset,
			},
		},
	}
	if hasDailyGranularity {
		// Apple 指定 DAILY 粒度时要求关闭行汇总和总汇总，日报指标从 row.granularity 读取。
		payload["granularity"] = consts.ASAImpressionShareReportGranularityDaily
		payload["returnRowTotals"] = false
		payload["returnGrandTotals"] = false
	}
	if len(opts.CountriesOrRegions) == 1 && strings.TrimSpace(opts.CountriesOrRegions[0]) != "" {
		payload["selector"].(map[string]any)["conditions"] = []map[string]any{{
			"field": consts.ASAReportFieldCountryOrRegion, "operator": "IN", "values": []string{strings.TrimSpace(opts.CountriesOrRegions[0])},
		}}
	}
	if b, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] ListSearchTerms request payload campaignId=%d adGroupId=%d campaignLevel=%t body=%s", cid, agid, campaignLevel, string(b))
	} else {
		logger.Warnf("[ASA] ListSearchTerms request payload marshal failed campaignId=%d adGroupId=%d campaignLevel=%t err=%v", cid, agid, campaignLevel, marshalErr)
	}
	path := asaSearchTermReportPath(cid, agid, campaignLevel)
	var resp asaSearchTermReportResponse
	if _, _, err = a.doJSONRawWithRecorder(
		ctx,
		accountInfo,
		companyId,
		http.MethodPost,
		path,
		payload,
		&resp,
		consts.AdsSearchTermRawRequestTypeSearchTerms,
		rawRecorder,
	); err != nil {
		// Apple 对 Today Tab 等不支持搜索词的广告系列返回 400，此场景等同于没有搜索词数据。
		if isAsaSearchTermReportNoSearchTermError(err) {
			logger.Warnf("[ASA] ListSearchTerms skip unsupported search term report campaignId=%d adGroupId=%d campaignLevel=%t", cid, agid, campaignLevel)
			return &adapter.ListResult[adapter.SearchTerm]{Items: []*adapter.SearchTerm{}, Total: 0}, nil
		}
		logger.Errorf("[ASA] ListSearchTerms response error campaignId=%d adGroupId=%d campaignLevel=%t err=%v", cid, agid, campaignLevel, err)
		if isASAImpressionShareRateLimitError(err) {
			// 本次调整：保留 Apple 限流错误码，避免通用包装丢失 TOO_MANY_REQUESTS，便于同步任务识别并记录真实原因。
			return nil, err
		}
		return nil, wrapErr("ListSearchTerms failed", err)
	}
	// 本次调整：输出 Apple Search Terms Report 原始响应，便于核对平台返回数据与缓存落库结果。
	if b, marshalErr := json.Marshal(resp); marshalErr == nil {
		logger.Infof("[ASA] ListSearchTerms response payload campaignId=%d adGroupId=%d campaignLevel=%t body=%s", cid, agid, campaignLevel, string(b))
	} else {
		logger.Warnf("[ASA] ListSearchTerms response payload marshal failed campaignId=%d adGroupId=%d campaignLevel=%t err=%v", cid, agid, campaignLevel, marshalErr)
	}
	items := make([]*adapter.SearchTerm, 0, len(resp.Data.ReportingDataResponse.Rows))
	for _, row := range resp.Data.ReportingDataResponse.Rows {
		rowAdGroupID := agid
		if campaignLevel {
			rowAdGroupID = row.Metadata.AdGroupID
			if rowAdGroupID <= 0 {
				continue
			}
		} else if row.Metadata.AdGroupID > 0 && row.Metadata.AdGroupID != agid {
			continue
		}
		items = append(items, buildASASearchTermItems(row, cid, rowAdGroupID, searchTermCountry(opts.CountriesOrRegions), endDate)...)
	}
	// 搜索词主报表为空时没有可关联的市场份额，避免创建并下载无数据的 Custom Report。
	if shouldFetchASAImpressionShare(len(items), opts.SkipImpressionShare) {
		impressionShareCountries := opts.ImpressionShareCountries
		if len(impressionShareCountries) == 0 {
			impressionShareCountries = opts.CountriesOrRegions
		}
		marketMetrics, marketMetricErr := a.fetchASAImpressionShareMetrics(ctx, accountInfo, companyId, opts.AppId, searchTermCountry(opts.CountriesOrRegions), impressionShareCountries, startDate, endDate, opts.WaitForImpressionShare, rawRecorder)
		if marketMetricErr != nil {
			logger.Warnf("[ASA] ListSearchTerms impression share report unavailable campaignId=%d adGroupId=%d campaignLevel=%t err=%v", cid, agid, campaignLevel, marketMetricErr)
			// 本次调整：Apple 不支持某个国家的 Custom Report 时仅跳过市场份额，保留已获取的搜索词日报并继续同步其他国家。
			if isASAUnsupportedImpressionShareCountryError(marketMetricErr) {
				logger.Warnf("[ASA] skip unsupported impression share country campaignId=%d adGroupId=%d campaignLevel=%t country=%s", cid, agid, campaignLevel, searchTermCountry(opts.CountriesOrRegions))
			} else if isASAImpressionShareCreateQuotaError(marketMetricErr) {
				// 本次调整：创建额度耗尽时停止继续请求 Custom Report，但保留主搜索词结果，待额度窗口恢复后补齐市场份额。
				logger.Warnf("[ASA] skip impression share because Apple custom report quota is exhausted campaignId=%d adGroupId=%d campaignLevel=%t", cid, agid, campaignLevel)
			} else if isASAImpressionShareRateLimitError(marketMetricErr) {
				// 本次调整：有限重试后仍被 Apple 短时限流时只跳过市场份额，避免主搜索词同步被第三方限流拖成失败。
				logger.Warnf("[ASA] skip impression share because Apple custom report remains rate limited campaignId=%d adGroupId=%d campaignLevel=%t", cid, agid, campaignLevel)
			} else {
				// 本次调整：除国家能力限制外，等待中的市场份额报表异常仍使同步失败，避免误记成功并落库空指标。
				if opts.WaitForImpressionShare {
					return nil, wrapErr("ListSearchTerms impression share report failed", marketMetricErr)
				}
			}
		} else {
			// 本次迁移：Platform Insights 结果同步返回，直接按指标结果回填搜索词，不再依赖下载链接。
			if shouldFailASAImpressionShareWithoutDownloadURL(opts.WaitForImpressionShare, marketMetrics) {
				return nil, fmt.Errorf(consts.ASAImpressionShareReportDownloadURLEmptyMessage)
			}
			applyASAImpressionShareReportMetrics(items, marketMetrics)
		}
	}

	return &adapter.ListResult[adapter.SearchTerm]{
		Items: items,
		Total: len(items),
	}, nil
}

// asaSearchTermReportPath 根据同步层级构造 Apple 搜索词报告路径，避免广告系列级请求误带广告组路径。
func asaSearchTermReportPath(campaignID, adGroupID int64, campaignLevel bool) string {
	if campaignLevel {
		return fmt.Sprintf(consts.AppleAdsCampaignSearchTermReportPathFormat, campaignID)
	}
	return fmt.Sprintf(consts.AppleAdsAdGroupSearchTermReportPathFormat, campaignID, adGroupID)
}

// shouldFailASAImpressionShareWithoutDownloadURL 兼容旧调用名；Platform Insights 同步查询不再要求下载链接。
// 本次调整：市场份额结果由同步接口直接返回，只有旧链路主动提供下载链接且没有指标时才保留失败判定。
func shouldFailASAImpressionShareWithoutDownloadURL(waitForCompletion bool, reportMetrics asaImpressionShareReportMetrics) bool {
	return waitForCompletion && !reportMetrics.Skipped && len(reportMetrics.Metrics) == 0 && strings.TrimSpace(reportMetrics.ReportDownloadURL) != ""
}

// searchTermCountry 返回单国家请求的国家代码，多国家查询保留为空避免错误归属。
func searchTermCountry(countries []string) string {
	if len(countries) != 1 {
		return ""
	}
	return strings.TrimSpace(countries[0])
}

// GetKeyword 查询 Apple Ads 普通关键词详情并返回统一关键词模型。
func (a *Adapter) GetKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) (*adapter.Keyword, error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：单条关键词详情统一走 Platform API V1，避免旧 SDK 访问已下线的 v5 详情地址并将 HTML 解析为 JSON。
	keyword, err := a.getASAKeyword(ctx, accountInfo, companyId, kid)
	if err != nil {
		return nil, wrapErr("GetKeyword failed", err)
	}
	if keyword == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network}
	}
	if keyword.AdGroupID <= 0 {
		keyword.AdGroupID = agid
	}
	return mapAsaKeyword(keyword, cid), nil
}

// getASAKeyword 通过 Platform API V1 查询单条普通关键词，并转换为旧 SDK 结构供更新请求复用。
func (a *Adapter) getASAKeyword(ctx context.Context, accountInfo string, companyId int, keywordID int64) (*asasdk.Keyword, error) {
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodGet, fmt.Sprintf(consts.AppleAdsPlatformKeywordDetailPathFormat, keywordID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 关键词详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var keyword asasdk.Keyword
	if err := json.Unmarshal(response.Data, &keyword); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 关键词详情失败: %w", err)
	}
	if keyword.ID <= 0 {
		return nil, nil
	}
	return &keyword, nil
}

// CreateKeywords 使用 Apple Ads targetingkeywords bulk 接口一次创建多个普通关键词，并按请求顺序返回平台关键词。
func (a *Adapter) CreateKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, reqs []adapter.CreateKeywordReq) ([]*adapter.Keyword, error) {
	if len(reqs) == 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量创建关键词列表不能为空", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	payload, err := buildASATargetingKeywordPayload(reqs, accountInfo)
	if err != nil {
		return nil, err
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] CreateKeywords request payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(payload), string(body))
	} else {
		logger.Warnf("[ASA] CreateKeywords request payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}

	var resp asasdk.KeywordListResponse
	if err = a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/targetingkeywords/bulk", cid, agid), payload, &resp); err != nil {
		// 本次调整：失败时同步打印 Apple 原始错误内容，便于定位出价、币种等平台校验问题。
		logger.Warnf("[ASA] CreateKeywords response failed campaignId=%d adGroupId=%d err=%v", cid, agid, err)
		return nil, err
	}
	// 本次调整：记录批量创建接口完整响应，便于核对 Apple 返回的关键词 ID、匹配类型和状态。
	if body, marshalErr := json.Marshal(resp); marshalErr == nil {
		logger.Infof("[ASA] CreateKeywords response payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(resp.Keywords), string(body))
	} else {
		logger.Warnf("[ASA] CreateKeywords response payload marshal failed campaignId=%d adGroupId=%d err=%v", cid, agid, marshalErr)
	}
	if responseErr := wrapAsaResponseError("CreateKeywords failed", resp.Error); responseErr != nil {
		return nil, responseErr
	}
	if len(resp.Keywords) != len(reqs) {
		// 本次修复：Apple bulk 成功响应数量不完整时也回查广告组关键词，兼容部分实体已创建但响应未完整返回的情况。
		return a.findAdGroupTargetingKeywordsByText(ctx, accountInfo, companyId, cid, agid, reqs)
	}

	// Apple 通常按请求顺序返回，但这里按文本和匹配类型建立队列，避免返回顺序变化时写错本地关键词。
	resultByKey := make(map[string][]*adapter.Keyword, len(resp.Keywords))
	responseValid := true
	for _, keyword := range resp.Keywords {
		mapped := mapAsaKeyword(keyword, cid)
		if mapped == nil || mapped.PlatformId == "0" {
			responseValid = false
			break
		}
		if mapped.AdGroupId == "0" {
			mapped.AdGroupId = strconv.FormatInt(agid, 10)
			if mapped.RawData != nil {
				mapped.RawData["ad_group_id"] = agid
			}
		}
		key := normalizeKeywordText(mapped.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(mapped.MatchType)
		resultByKey[key] = append(resultByKey[key], mapped)
	}

	results := make([]*adapter.Keyword, 0, len(reqs))
	for _, req := range reqs {
		key := normalizeKeywordText(req.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(req.MatchType)
		matches := resultByKey[key]
		if len(matches) == 0 {
			responseValid = false
			break
		}
		results = append(results, matches[0])
		resultByKey[key] = matches[1:]
	}
	if !responseValid {
		// 本次修复：部分 Apple 账号的 bulk 创建成功响应只返回出价和修改时间，缺少关键词 ID/文本；创建已成功时回查关键词列表补齐平台实体，避免误报失败。
		return a.findAdGroupTargetingKeywordsByText(ctx, accountInfo, companyId, cid, agid, reqs)
	}
	return results, nil
}

// CreateNegativeKeywords 使用 Apple Ads negativekeywords bulk 接口一次创建多个否定关键词，并按请求内容匹配返回结果。
// 本次调整：批量设置否定关键词不再循环调用单条创建接口，多个关键词只发起一次平台批量请求。
func (a *Adapter) CreateNegativeKeywords(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, reqs []adapter.CreateKeywordReq) ([]*adapter.Keyword, error) {
	if len(reqs) == 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量创建否定关键词列表不能为空", Platform: network}
	}
	payload, err := buildASANegativeKeywordPayload(reqs)
	if err != nil {
		return nil, err
	}

	var endpoint string
	var campaignID, adGroupID int64
	if strings.TrimSpace(adGroupId) == "" {
		campaignID, err = resolveKeywordCampaignID(campaignId)
		if err != nil {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
		}
		endpoint = fmt.Sprintf("campaigns/%d/negativekeywords/bulk", campaignID)
	} else {
		campaignID, adGroupID, err = resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
		if err != nil {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
		}
		endpoint = fmt.Sprintf("campaigns/%d/adgroups/%d/negativekeywords/bulk", campaignID, adGroupID)
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] CreateNegativeKeywords request campaignId=%d adGroupId=%d count=%d body=%s", campaignID, adGroupID, len(payload), string(body))
	} else {
		logger.Warnf("[ASA] CreateNegativeKeywords request marshal failed campaignId=%d adGroupId=%d err=%v", campaignID, adGroupID, marshalErr)
	}

	var resp asasdk.NegativeKeywordListResponse
	if err = a.doJSON(ctx, accountInfo, companyId, http.MethodPost, endpoint, payload, &resp); err != nil {
		logger.Warnf("[ASA] CreateNegativeKeywords response failed campaignId=%d adGroupId=%d error=%v", campaignID, adGroupID, err)
		return nil, err
	}
	if body, marshalErr := json.Marshal(resp); marshalErr == nil {
		logger.Infof("[ASA] CreateNegativeKeywords response campaignId=%d adGroupId=%d count=%d body=%s", campaignID, adGroupID, len(resp.Keywords), string(body))
	} else {
		logger.Warnf("[ASA] CreateNegativeKeywords response marshal failed campaignId=%d adGroupId=%d err=%v", campaignID, adGroupID, marshalErr)
	}
	if responseErr := wrapAsaResponseError("CreateNegativeKeywords failed", resp.Error); responseErr != nil {
		return nil, responseErr
	}
	if len(resp.Keywords) != len(reqs) {
		return nil, &adapter.AdPlatformError{
			Code:       "PLATFORM_ERROR",
			Message:    "CreateNegativeKeywords returned an unexpected number of keywords",
			Platform:   network,
			RawMessage: fmt.Sprintf("requested=%d returned=%d", len(reqs), len(resp.Keywords)),
		}
	}

	// Apple 通常按请求顺序返回，这里按文本和匹配类型建立队列，避免返回顺序变化时写错本地关键词。
	resultByKey := make(map[string][]*adapter.Keyword, len(resp.Keywords))
	for _, keyword := range resp.Keywords {
		mapped := mapAsaNegativeKeyword(keyword, campaignID, adGroupID)
		if mapped == nil || mapped.PlatformId == "0" {
			return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateNegativeKeywords returned an invalid keyword", Platform: network}
		}
		key := normalizeKeywordText(mapped.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(mapped.MatchType)
		resultByKey[key] = append(resultByKey[key], mapped)
	}

	results := make([]*adapter.Keyword, 0, len(reqs))
	for _, req := range reqs {
		key := normalizeKeywordText(req.Text) + consts.AppleAdsNegativeKeywordKeySeparator + normalizeAsaMatchType(req.MatchType)
		matches := resultByKey[key]
		if len(matches) == 0 {
			return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateNegativeKeywords response does not match request", Platform: network, RawMessage: key}
		}
		results = append(results, matches[0])
		resultByKey[key] = matches[1:]
	}
	return results, nil
}

// buildASANegativeKeywordPayload 校验否定关键词批量创建参数，并生成 Apple Ads negativekeywords bulk 请求体。
func buildASANegativeKeywordPayload(reqs []adapter.CreateKeywordReq) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(reqs))
	for _, req := range reqs {
		if !req.Negative {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词批量接口仅支持否定关键词", Platform: network}
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词文本不能为空", Platform: network}
		}
		matchType := normalizeAsaMatchType(req.MatchType)
		status := adapter.StatusActive
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			status = adapter.StatusPaused
		}
		payload = append(payload, map[string]any{
			"text":      text,
			"matchType": matchType,
			"status":    status,
		})
	}
	return payload, nil
}

// buildASATargetingKeywordPayload 校验普通关键词批量创建参数，并生成 Apple Ads bulk 请求体。
// 本次调整：零出价省略 bidAmount，支持 MAX_CONVERSIONS 自动出价及平台默认出价。
func buildASATargetingKeywordPayload(reqs []adapter.CreateKeywordReq, accountInfo string) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(reqs))
	for _, req := range reqs {
		if req.Negative {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "普通关键词批量接口不支持否定关键词", Platform: network}
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词文本不能为空", Platform: network}
		}
		if req.BidAmount < 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 关键词出价不能为负数", Platform: network}
		}
		matchType := normalizeAsaMatchType(req.MatchType)
		status := asasdk.KeywordStatusActive
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			status = asasdk.KeywordStatusPaused
		}
		item := map[string]any{
			"text":      text,
			"matchType": matchType,
			"status":    status,
		}
		if req.BidAmount > 0 {
			item["bidAmount"] = centsToMoney(req.BidAmount, resolveCurrency(accountInfo, req.Extra))
		}
		payload = append(payload, item)
	}
	return payload, nil
}

// CreateKeyword 创建关键词；普通关键词零出价省略平台出价字段，以兼容最大化转化广告系列。
func (a *Adapter) CreateKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, req adapter.CreateKeywordReq) (*adapter.Keyword, error) {
	// 本次调整：广告系列级否定关键词不携带 adGroupId，需调用 ASA 广告系列级资源端点。
	if req.Negative && strings.TrimSpace(adGroupId) == "" {
		cid, err := resolveKeywordCampaignID(campaignId)
		if err != nil {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
		}
		matchType := strings.ToUpper(strings.TrimSpace(req.MatchType))
		if matchType == "" {
			matchType = "EXACT"
		}
		if matchType != "EXACT" && matchType != "BROAD" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词匹配类型只支持 EXACT 或 BROAD", Platform: network}
		}
		payloadCandidates := [][]map[string]any{
			{{"text": strings.TrimSpace(req.Text), "matchType": matchType}},
		}
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			payloadCandidates = append(payloadCandidates, []map[string]any{{"text": strings.TrimSpace(req.Text), "matchType": matchType, "status": "PAUSED"}})
		}
		var lastErr error
		for idx, payload := range payloadCandidates {
			if b, marshalErr := json.Marshal(payload); marshalErr == nil {
				logger.Infof("[ASA] CreateCampaignNegativeKeyword request payload attempt=%d campaignId=%d body=%s", idx+1, cid, string(b))
			}
			var resp asasdk.NegativeKeywordListResponse
			err = a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/negativekeywords/bulk", cid), payload, &resp)
			if err == nil {
				err = wrapAsaResponseError("CreateCampaignNegativeKeyword failed", resp.Error)
			}
			if err == nil {
				if len(resp.Keywords) > 0 {
					return mapAsaNegativeKeyword(resp.Keywords[0], cid, 0), nil
				}
				break
			}
			lastErr = err
			if !strings.Contains(strings.ToUpper(err.Error()), "INVALID_FORMAT") {
				return nil, err
			}
		}
		created, err := a.findCampaignNegativeKeywordByText(ctx, accountInfo, companyId, cid, strings.TrimSpace(req.Text), matchType)
		if err != nil {
			return nil, err
		}
		if created == nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateCampaignNegativeKeyword returned empty data and lookup not found", Platform: network}
		}
		return mapAsaNegativeKeyword(created, cid, 0), nil
	}
	var err error
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	if req.Negative {
		matchType := strings.ToUpper(strings.TrimSpace(req.MatchType))
		if matchType == "" {
			matchType = "EXACT"
		}
		if matchType != "EXACT" && matchType != "BROAD" {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词匹配类型只支持 EXACT 或 BROAD", Platform: network}
		}
		status := "ACTIVE"
		if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
			status = "PAUSED"
		}
		payloadCandidates := [][]map[string]any{
			{
				{
					"text":      strings.TrimSpace(req.Text),
					"matchType": matchType,
					"status":    status,
				},
			},
			{
				{
					"adGroupId": agid,
					"text":      strings.TrimSpace(req.Text),
					"matchType": matchType,
					"status":    status,
				},
			},
			{
				{
					"text":      strings.TrimSpace(req.Text),
					"matchType": matchType,
				},
			},
		}
		var lastErr error
		for idx, payload := range payloadCandidates {
			if b, marshalErr := json.Marshal(payload); marshalErr == nil {
				logger.Infof("[ASA] CreateNegativeKeyword request payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
			} else {
				logger.Warnf("[ASA] CreateNegativeKeyword request payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
			}
			var resp asasdk.NegativeKeywordListResponse
			err = a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/negativekeywords/bulk", cid, agid), payload, &resp)
			if err == nil {
				if b, marshalErr := json.Marshal(resp); marshalErr == nil {
					logger.Infof("[ASA] CreateNegativeKeyword response payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
				} else {
					logger.Warnf("[ASA] CreateNegativeKeyword response payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
				}
				if respErr := wrapAsaResponseError("CreateNegativeKeyword failed", resp.Error); respErr != nil {
					return nil, respErr
				}
				if len(resp.Keywords) == 0 {
					// 某些 ASA 账户/接口版本在创建成功时不会返回 data，需二次查询回填平台关键词ID。
					created, lookupErr := a.findAdGroupNegativeKeywordByText(ctx, accountInfo, companyId, cid, agid, strings.TrimSpace(req.Text), matchType)
					if lookupErr != nil {
						return nil, lookupErr
					}
					if created != nil {
						return mapAsaNegativeKeyword(created, cid, agid), nil
					}
					return nil, &adapter.AdPlatformError{
						Code:     "PLATFORM_ERROR",
						Message:  "CreateNegativeKeyword returned empty data and lookup not found",
						Platform: network,
					}
				}
				return mapAsaNegativeKeyword(resp.Keywords[0], cid, agid), nil
			}
			logger.Warnf("[ASA] CreateNegativeKeyword request failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, err)
			lastErr = err
			if !strings.Contains(err.Error(), "INVALID_FORMAT") {
				break
			}
		}
		return nil, wrapErr("CreateNegativeKeyword failed", lastErr)
	}
	if req.BidAmount < 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 关键词出价不能为负数", Platform: network}
	}
	matchType := strings.ToUpper(strings.TrimSpace(req.MatchType))
	if matchType == "" {
		matchType = "EXACT"
	}
	if matchType != "EXACT" && matchType != "BROAD" {
		matchType = "EXACT"
	}
	status := asasdk.KeywordStatusActive
	if strings.EqualFold(strings.TrimSpace(req.Status), adapter.StatusPaused) {
		status = asasdk.KeywordStatusPaused
	}
	item := map[string]any{
		"text":      strings.TrimSpace(req.Text),
		"matchType": matchType,
		"status":    status,
	}
	if req.BidAmount > 0 {
		item["bidAmount"] = centsToMoney(req.BidAmount, resolveCurrency(accountInfo, req.Extra))
	}
	payloadCandidates := [][]map[string]any{
		{item},
		{
			func() map[string]any {
				withAdGroupID := map[string]any{}
				for k, v := range item {
					withAdGroupID[k] = v
				}
				withAdGroupID["adGroupId"] = agid
				return withAdGroupID
			}(),
		},
	}

	var (
		lastErr error
		resp    asasdk.KeywordListResponse
	)
	for idx, payload := range payloadCandidates {
		if b, marshalErr := json.Marshal(payload); marshalErr == nil {
			logger.Infof("[ASA] CreateKeyword request payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
		} else {
			logger.Warnf("[ASA] CreateKeyword request payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
		}
		resp = asasdk.KeywordListResponse{}
		err = a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/targetingkeywords/bulk", cid, agid), payload, &resp)
		if err == nil {
			if b, marshalErr := json.Marshal(resp); marshalErr == nil {
				logger.Infof("[ASA] CreateKeyword response payload attempt=%d campaignId=%d adGroupId=%d body=%s", idx+1, cid, agid, string(b))
			} else {
				logger.Warnf("[ASA] CreateKeyword response payload marshal failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, marshalErr)
			}
			if respErr := wrapAsaResponseError("CreateKeyword failed", resp.Error); respErr != nil {
				return nil, respErr
			}
			if len(resp.Keywords) == 0 {
				return nil, &adapter.AdPlatformError{Code: "PLATFORM_ERROR", Message: "CreateKeyword returned empty data", Platform: network}
			}
			return mapAsaKeyword(resp.Keywords[0], cid), nil
		}
		logger.Warnf("[ASA] CreateKeyword request failed attempt=%d campaignId=%d adGroupId=%d err=%v", idx+1, cid, agid, err)
		lastErr = err
		if !strings.Contains(err.Error(), "INVALID_FORMAT") {
			break
		}
	}
	return nil, wrapErr("CreateKeyword failed", lastErr)
}

// buildASAKeywordDetailBidPayload 构造 Platform API V1 单条关键词出价更新体，并校验出价必须为正数。
func buildASAKeywordDetailBidPayload(bidAmount int64, currency string) (map[string]any, error) {
	if bidAmount <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 普通关键词出价必须大于0", Platform: network}
	}
	return map[string]any{"bid": centsToMoney(bidAmount, currency)}, nil
}

// UpdateKeyword 更新关键词出价或状态；仅更新状态时返回成功后的状态，避免零出价关键词编辑后本地缓存仍为旧状态。
// 本次调整：Apple Ads 普通关键词不支持修改匹配类型，匹配类型仅使用平台当前值提交。
func (a *Adapter) UpdateKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string, req adapter.UpdateKeywordReq) (*adapter.Keyword, error) {
	if req.Text != nil || (req.MatchType != nil && strings.TrimSpace(*req.MatchType) != "") {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 普通关键词只允许修改出价和状态；修改文本或匹配类型请删除后重新创建", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：更新前读取改为 Platform API V1 单条详情，避免 v5 详情接口返回 HTML 导致 invalid character '<' 错误。
	curr, err := a.getASAKeyword(ctx, accountInfo, companyId, kid)
	if err != nil {
		return nil, wrapErr("GetKeyword before UpdateKeyword failed", err)
	}
	if curr == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network}
	}
	// 本次调整：单条 V1 更新只接收关键词 ID，因此沿用原 bulk 请求的广告组归属校验，避免错误的广告组参数更新到其他关键词。
	if curr.AdGroupID > 0 && curr.AdGroupID != agid {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network}
	}
	if req.BidAmount != nil && *req.BidAmount <= 0 {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "ASA 普通关键词出价必须大于0", Platform: network}
	}
	if req.BidAmount == nil {
		if req.Status != nil {
			if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusPaused) {
				if err := a.PauseKeyword(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId); err != nil {
					return nil, err
				}
				curr.Status = asasdk.KeywordStatusPaused
			} else if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusActive) {
				if err := a.ResumeKeyword(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId); err != nil {
					return nil, err
				}
				curr.Status = asasdk.KeywordStatusActive
			}
		}
		return mapAsaKeyword(curr, cid), nil
	}
	currency := resolveCurrency(accountInfo, req.Extra)
	updatePayload, err := buildASAKeywordDetailBidPayload(*req.BidAmount, currency)
	if err != nil {
		return nil, err
	}
	// 本次调整：单条出价改用 Platform API V1 的关键词详情更新接口，仅提交允许修改的 bid 字段，避免旧 bulk 请求携带只读字段后返回 HTML 错误页。
	if b, marshalErr := json.Marshal(updatePayload); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeyword request payload campaignId=%d adGroupId=%d keywordId=%d body=%s", cid, agid, kid, string(b))
	} else {
		logger.Warnf("[ASA] UpdateKeyword request payload marshal failed campaignId=%d adGroupId=%d keywordId=%d err=%v", cid, agid, kid, marshalErr)
	}
	var updateResp struct {
		Data *asasdk.Keyword `json:"data"`
	}
	responseBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf(consts.AppleAdsPlatformKeywordDetailPathFormat, kid), updatePayload, nil)
	if err != nil {
		return nil, wrapErr("UpdateKeyword failed", err)
	}
	if len(bytes.TrimSpace(responseBody)) > 0 {
		if err := json.Unmarshal(responseBody, &updateResp); err != nil {
			return nil, wrapErr("UpdateKeyword response decode failed", err)
		}
	}
	if b, marshalErr := json.Marshal(updateResp); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeyword response payload campaignId=%d adGroupId=%d keywordId=%d body=%s", cid, agid, kid, string(b))
	} else {
		logger.Warnf("[ASA] UpdateKeyword response payload marshal failed campaignId=%d adGroupId=%d keywordId=%d err=%v", cid, agid, kid, marshalErr)
	}
	updatedASA := updateResp.Data
	if updatedASA == nil || updatedASA.ID <= 0 {
		updatedASA = curr
		updatedASA.BidAmount = *centsToMoney(*req.BidAmount, currency)
	}
	if updatedASA.AdGroupID <= 0 {
		updatedASA.AdGroupID = agid
	}
	updated := mapAsaKeyword(updatedASA, cid)
	if req.Status != nil {
		if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusPaused) {
			if err := a.PauseKeyword(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId); err != nil {
				return nil, err
			}
			updated.Status = adapter.StatusPaused
		} else if strings.EqualFold(strings.TrimSpace(*req.Status), adapter.StatusActive) {
			if err := a.ResumeKeyword(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId); err != nil {
				return nil, err
			}
			updated.Status = adapter.StatusActive
		}
	}
	return updated, nil
}

func (a *Adapter) PauseKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error {
	return a.setKeywordStatus(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId, "PAUSED")
}

func (a *Adapter) ResumeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error {
	return a.setKeywordStatus(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId, "ACTIVE")
}

// UpdateNegativeKeyword 更新 Apple Ads 否定关键词状态；匹配类型和文本均不可编辑。
// 本次调整：移除匹配类型改写逻辑，避免提交 Apple Ads 不支持的字段变更。
func (a *Adapter) UpdateNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string, req adapter.UpdateKeywordReq) (*adapter.Keyword, error) {
	if (req.Text != nil && strings.TrimSpace(*req.Text) != "") || (req.MatchType != nil && strings.TrimSpace(*req.MatchType) != "") {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "Apple Ads 否定关键词文本和匹配类型不可修改，请删除后重新创建", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：否定关键词更新前读取统一走 Platform API V1，避免旧 SDK 单条详情接口返回 HTML。
	current, err := a.getASANegativeKeyword(ctx, accountInfo, companyId, kid)
	if err != nil {
		return nil, wrapErr("GetNegativeKeyword before update failed", err)
	}
	if current == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "negative keyword not found", Platform: network}
	}
	matchType := strings.ToUpper(strings.TrimSpace(string(current.MatchType)))
	if matchType != "EXACT" && matchType != "BROAD" {
		return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "否定关键词匹配类型只支持 EXACT 或 BROAD", Platform: network}
	}
	status := string(current.Status)
	if req.Status != nil && strings.TrimSpace(*req.Status) != "" {
		status = strings.ToUpper(strings.TrimSpace(*req.Status))
	}
	update := &asasdk.NegativeKeyword{
		ID:               kid,
		AdGroupID:        agid,
		MatchType:        asasdk.KeywordMatchType(matchType),
		ModificationTime: current.ModificationTime,
		Status:           asasdk.KeywordStatus(status),
	}
	client, err := a.newClient(ctx, accountInfo, companyId)
	if err != nil {
		return nil, err
	}
	resp, _, err := client.Keywords.UpdateAdGroupNegativeKeywords(ctx, cid, agid, []*asasdk.NegativeKeyword{update})
	if err != nil {
		return nil, wrapErr("UpdateNegativeKeyword failed", err)
	}
	if resp != nil {
		if err := wrapAsaResponseError("UpdateNegativeKeyword failed", resp.Error); err != nil {
			return nil, err
		}
		if len(resp.Keywords) > 0 {
			return mapAsaNegativeKeyword(resp.Keywords[0], cid, agid), nil
		}
	}
	return a.GetNegativeKeyword(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId)
}

// GetNegativeKeyword 查询 Apple Ads 广告组否定关键词详情并返回统一关键词模型。
func (a *Adapter) GetNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) (*adapter.Keyword, error) {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return nil, err
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return nil, err
	}
	// 本次调整：否定关键词详情统一走 Platform API V1，避免旧 SDK 访问下线的 v5 详情路径。
	keyword, err := a.getASANegativeKeyword(ctx, accountInfo, companyId, kid)
	if err != nil {
		return nil, wrapErr("GetNegativeKeyword failed", err)
	}
	if keyword == nil {
		return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "negative keyword not found", Platform: network}
	}
	if keyword.AdGroupID <= 0 {
		keyword.AdGroupID = agid
	}
	return mapAsaNegativeKeyword(keyword, cid, agid), nil
}

// getASANegativeKeyword 通过 Platform API V1 查询单条否定关键词，并转换为旧 SDK 结构供更新请求复用。
func (a *Adapter) getASANegativeKeyword(ctx context.Context, accountInfo string, companyId int, keywordID int64) (*asasdk.NegativeKeyword, error) {
	rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodGet, fmt.Sprintf(consts.AppleAdsPlatformNegativeKeywordDetailPathFormat, keywordID), nil, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &response); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词详情响应失败: %w", err)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, nil
	}
	var keyword asasdk.NegativeKeyword
	if err := json.Unmarshal(response.Data, &keyword); err != nil {
		return nil, fmt.Errorf("解析 Apple Ads 否定关键词详情失败: %w", err)
	}
	if keyword.ID <= 0 {
		return nil, nil
	}
	return &keyword, nil
}

func (a *Adapter) PauseNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error {
	return a.setNegativeKeywordStatus(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId, "PAUSED")
}

func (a *Adapter) ResumeNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error {
	return a.setNegativeKeywordStatus(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId, "ACTIVE")
}

func (a *Adapter) setNegativeKeywordStatus(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string, status string) error {
	_, err := a.UpdateNegativeKeyword(ctx, accountInfo, companyId, campaignId, adGroupId, keywordId, adapter.UpdateKeywordReq{Status: &status})
	return err
}

// UpdateKeywordStatuses 使用 Apple Ads targetingkeywords bulk 接口一次更新同一广告组的多条普通关键词状态。
// 本次调整：批量启停先通过一次列表请求取得各关键词的最新修改时间，再一次性提交状态，避免逐条 GET/PUT。
func (a *Adapter) UpdateKeywordStatuses(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, updates []adapter.KeywordStatusUpdate) error {
	if len(updates) == 0 {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词状态列表不能为空", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}

	keywordIDs := make(map[int64]struct{}, len(updates))
	for _, update := range updates {
		keywordID, parseErr := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if parseErr != nil || keywordID <= 0 {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		status := strings.ToUpper(strings.TrimSpace(update.Status))
		if status != adapter.StatusActive && status != adapter.StatusPaused {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词状态仅支持 ACTIVE 或 PAUSED", Platform: network, RawMessage: status}
		}
		if _, exists := keywordIDs[keywordID]; exists {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词状态列表包含重复关键词", Platform: network, RawMessage: update.KeywordId}
		}
		keywordIDs[keywordID] = struct{}{}
	}

	currentKeywords, err := a.getASATargetingKeywordsByID(ctx, accountInfo, companyId, agid, keywordIDs)
	if err != nil {
		return err
	}
	payload, err := buildASAKeywordStatusUpdatePayload(currentKeywords, updates, agid)
	if err != nil {
		return err
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeywordStatuses request payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(payload), string(body))
	}

	var resp asasdk.KeywordListResponse
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf(consts.AppleAdsTargetingKeywordsBulkPath, cid, agid), payload, &resp); err != nil {
		return err
	}
	if responseErr := wrapAsaResponseError("UpdateKeywordStatuses failed", resp.Error); responseErr != nil {
		return responseErr
	}
	return nil
}

// UpdateKeywordBids 使用 Apple Ads targetingkeywords bulk 接口一次更新同一广告组的多条普通关键词出价。
// 本次调整：批量修改先获取各关键词最新修改时间，再一次性提交 bidAmount，避免逐条调用平台接口。
func (a *Adapter) UpdateKeywordBids(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, updates []adapter.KeywordBidUpdate) error {
	if len(updates) == 0 {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词出价列表不能为空", Platform: network}
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}

	keywordIDs := make(map[int64]struct{}, len(updates))
	for _, update := range updates {
		keywordID, parseErr := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if parseErr != nil || keywordID <= 0 {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		if update.BidAmount <= 0 {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词出价必须大于 0", Platform: network, RawMessage: update.KeywordId}
		}
		if _, exists := keywordIDs[keywordID]; exists {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "批量关键词出价列表包含重复关键词", Platform: network, RawMessage: update.KeywordId}
		}
		keywordIDs[keywordID] = struct{}{}
	}

	currentKeywords, err := a.getASATargetingKeywordsByID(ctx, accountInfo, companyId, agid, keywordIDs)
	if err != nil {
		return err
	}
	payload, err := buildASAKeywordBidUpdatePayload(currentKeywords, updates, agid, resolveCurrency(accountInfo, nil))
	if err != nil {
		return err
	}
	if body, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] UpdateKeywordBids request payload campaignId=%d adGroupId=%d count=%d body=%s", cid, agid, len(payload), string(body))
	}

	var resp asasdk.KeywordListResponse
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf(consts.AppleAdsTargetingKeywordsBulkPath, cid, agid), payload, &resp); err != nil {
		return err
	}
	if responseErr := wrapAsaResponseError("UpdateKeywordBids failed", resp.Error); responseErr != nil {
		return responseErr
	}
	return nil
}

// getASATargetingKeywordsByID 通过 Platform V1 keywords/query 分页读取广告组关键词，并仅保留批量状态或出价更新所需的关键词。
// 本次调整：移除旧 SDK 的 GET targetingkeywords 链路，直接使用 Platform V1 POST 查询，避免旧地址或请求方法返回 HTML。
func (a *Adapter) getASATargetingKeywordsByID(ctx context.Context, accountInfo string, companyId int, adGroupID int64, keywordIDs map[int64]struct{}) (map[int64]*asasdk.Keyword, error) {
	result := make(map[int64]*asasdk.Keyword, len(keywordIDs))
	limit := int32(consts.AdsSyncKeywordPageSize)
	offset := int32(0)
	for {
		keywordQuery := map[string]any{
			"filters":    []any{map[string]any{"field": "adGroupId", "operator": "EQUALS", "value": adGroupID}},
			"pagination": map[string]any{"offset": offset, "pageSize": limit, "fetchTotalCount": true},
		}
		rawBody, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, consts.AppleAdsPlatformKeywordsQueryPath, keywordQuery, nil)
		if err != nil {
			return nil, wrapErr("List targeting keywords before bulk update failed", err)
		}
		var response struct {
			Keywords   []json.RawMessage  `json:"data"`
			Pagination *asasdk.PageDetail `json:"pagination"`
		}
		if err = json.Unmarshal(rawBody, &response); err != nil {
			return nil, wrapErr("List targeting keywords before bulk update failed", err)
		}
		for _, rawKeyword := range response.Keywords {
			var keyword asasdk.Keyword
			if err = json.Unmarshal(rawKeyword, &keyword); err != nil {
				return nil, wrapErr("List targeting keywords before bulk update failed", err)
			}
			if keyword.ID <= 0 {
				continue
			}
			if _, needed := keywordIDs[keyword.ID]; needed {
				keywordCopy := keyword
				result[keyword.ID] = &keywordCopy
			}
		}
		if len(result) == len(keywordIDs) || len(response.Keywords) == 0 {
			break
		}
		offset += int32(len(response.Keywords))
		if response.Pagination == nil || offset >= int32(response.Pagination.TotalResults) {
			break
		}
	}
	return result, nil
}

// buildASAKeywordStatusUpdatePayload 根据最新关键词对象生成 Apple bulk 状态更新请求体。
func buildASAKeywordStatusUpdatePayload(currentKeywords map[int64]*asasdk.Keyword, updates []adapter.KeywordStatusUpdate, adGroupID int64) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(updates))
	for _, update := range updates {
		keywordID, err := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if err != nil || keywordID <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		keyword := currentKeywords[keywordID]
		if keyword == nil || keyword.Deleted {
			return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network, RawMessage: update.KeywordId}
		}
		status := strings.ToUpper(strings.TrimSpace(update.Status))
		if status != adapter.StatusActive && status != adapter.StatusPaused {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词状态仅支持 ACTIVE 或 PAUSED", Platform: network, RawMessage: status}
		}
		payload = append(payload, map[string]any{
			"id":               keywordID,
			"adGroupId":        adGroupID,
			"matchType":        asaKeywordMatchType(string(keyword.MatchType)),
			"modificationTime": keyword.ModificationTime,
			"status":           status,
		})
	}
	return payload, nil
}

// buildASAKeywordBidUpdatePayload 根据最新关键词对象生成 Apple bulk 出价更新请求体。
func buildASAKeywordBidUpdatePayload(currentKeywords map[int64]*asasdk.Keyword, updates []adapter.KeywordBidUpdate, adGroupID int64, currency string) ([]map[string]any, error) {
	payload := make([]map[string]any, 0, len(updates))
	for _, update := range updates {
		keywordID, err := strconv.ParseInt(strings.TrimSpace(update.KeywordId), 10, 64)
		if err != nil || keywordID <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: update.KeywordId}
		}
		keyword := currentKeywords[keywordID]
		if keyword == nil || keyword.Deleted {
			return nil, &adapter.AdPlatformError{Code: "NOT_FOUND", Message: "keyword not found", Platform: network, RawMessage: update.KeywordId}
		}
		if update.BidAmount <= 0 {
			return nil, &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "关键词出价必须大于 0", Platform: network, RawMessage: update.KeywordId}
		}
		payload = append(payload, map[string]any{
			"id":               keywordID,
			"adGroupId":        adGroupID,
			"matchType":        asaKeywordMatchType(string(keyword.MatchType)),
			"modificationTime": keyword.ModificationTime,
			"bidAmount":        centsToMoney(update.BidAmount, currency),
		})
	}
	return payload, nil
}

// setKeywordStatus 通过 Platform API V1 提交单条普通关键词启停状态。
func (a *Adapter) setKeywordStatus(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string, status string) error {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}
	// 本次调整：单条启停改用 Platform API V1 关键词详情更新接口，仅提交允许修改的 status 字段，移除旧 bulk 请求的只读字段和额外查询。
	payload := map[string]any{
		"status": normalizeASAPlatformAdStatus(status),
	}
	if b, marshalErr := json.Marshal(payload); marshalErr == nil {
		logger.Infof("[ASA] setKeywordStatus request payload campaignId=%d adGroupId=%d keywordId=%d status=%s body=%s", cid, agid, kid, status, string(b))
	} else {
		logger.Warnf("[ASA] setKeywordStatus request payload marshal failed campaignId=%d adGroupId=%d keywordId=%d status=%s err=%v", cid, agid, kid, status, marshalErr)
	}
	return a.doJSON(ctx, accountInfo, companyId, http.MethodPut, fmt.Sprintf(consts.AppleAdsPlatformKeywordDetailPathFormat, kid), payload, nil)
}

func (a *Adapter) DeleteKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error {
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return err
	}
	return a.doJSON(ctx, accountInfo, companyId, http.MethodDelete, fmt.Sprintf("campaigns/%d/adgroups/%d/targetingkeywords/%d", cid, agid, kid), nil, nil)
}

func (a *Adapter) DeleteNegativeKeyword(ctx context.Context, accountInfo string, companyId int, campaignId string, adGroupId string, keywordId string) error {
	// 本次调整：广告系列级否定关键词没有 adGroupId，使用独立的广告系列级批量删除端点。
	if strings.TrimSpace(adGroupId) == "" {
		cid, err := resolveKeywordCampaignID(campaignId)
		if err != nil {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid campaignId", Platform: network, RawMessage: err.Error()}
		}
		kid, err := strconv.ParseInt(keywordId, 10, 64)
		if err != nil {
			return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
		}
		var resp asasdk.IntegerResponse
		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/negativekeywords/delete/bulk", cid), []int64{kid}, &resp); err != nil {
			return err
		}
		return wrapAsaResponseError("DeleteCampaignNegativeKeyword failed", resp.Error)
	}
	cid, agid, err := resolveKeywordCampaignAndAdGroupID(campaignId, adGroupId)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid adGroupId", Platform: network, RawMessage: err.Error()}
	}
	kid, err := strconv.ParseInt(keywordId, 10, 64)
	if err != nil {
		return &adapter.AdPlatformError{Code: "INVALID_PARAM", Message: "invalid keywordId", Platform: network, RawMessage: err.Error()}
	}

	// ASA 否定关键词与普通关键词不是同一资源，官方删除接口为 bulk POST。
	var resp asasdk.IntegerResponse
	if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("campaigns/%d/adgroups/%d/negativekeywords/delete/bulk", cid, agid), []int64{kid}, &resp); err != nil {
		return err
	}
	return wrapAsaResponseError("DeleteNegativeKeyword failed", resp.Error)
}

// ============================================================
// FetchCostData
// ============================================================

func normalizeAsaReportingTimezone(timezone string) asasdk.ReportingRequestTimeZone {
	switch strings.ToUpper(strings.TrimSpace(timezone)) {
	case "", consts.AdCostTimezoneUTC:
		return asasdk.ReportingRequestTimeZoneUTC
	case consts.AdCostTimezoneORTZ:
		return asasdk.ReportingRequestTimeZoneORTZ
	default:
		return asasdk.ReportingRequestTimeZoneORTZ
	}
}

type asaCostCampaignFilter struct {
	CampaignIDs []string
}

func (f asaCostCampaignFilter) Conditions() []*asasdk.Condition {
	if len(f.CampaignIDs) == 0 {
		return nil
	}
	return []*asasdk.Condition{
		{
			Field:    consts.ASACostReportFieldCampaignID,
			Operator: asasdk.ConditionOperatorIn,
			Values:   f.CampaignIDs,
		},
	}
}

func (a *Adapter) resolveCostCampaignFilter(ctx context.Context, accountInfo string, companyId int, opts adapter.CostFetchOptions) (asaCostCampaignFilter, error) {
	if campaignID := strings.TrimSpace(opts.CampaignId); campaignID != "" {
		return asaCostCampaignFilter{CampaignIDs: []string{campaignID}}, nil
	}
	// 中心在调用前从本地 attr_ad_entity 查出广告系列ID并随 opts 传入，
	// 适配器（尤其是部署在物理机上的 proxy-svc）不查中心库，保持无 DB 依赖。
	if ids := normalizeCostCampaignIDs(opts.CampaignIDs); len(ids) > 0 {
		return asaCostCampaignFilter{CampaignIDs: ids}, nil
	}
	appID := strings.TrimSpace(opts.AppId)
	if appID == "" {
		return asaCostCampaignFilter{}, nil
	}

	// 未传本地缓存时直接从 Apple 拉取广告系列作为兜底，
	// 避免手动和定时花费同步因缺少本地过滤条件被静默跳过。
	campaignIDs, err := a.listCostCampaignIDsByApp(ctx, accountInfo, companyId, appID)
	if err != nil {
		return asaCostCampaignFilter{}, err
	}
	if len(campaignIDs) == 0 {
		return asaCostCampaignFilter{}, &adapter.AdPlatformError{
			Code:     consts.ASACostCampaignNotFoundCode,
			Message:  fmt.Sprintf(consts.ASACostCampaignNotFoundMessage, appID),
			Platform: network,
		}
	}
	return asaCostCampaignFilter{CampaignIDs: campaignIDs}, nil
}

// normalizeCostCampaignIDs 去除空值、去重，保持顺序稳定。
func normalizeCostCampaignIDs(ids []string) []string {
	result := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, id)
	}
	return result
}

// listCostCampaignIDsByApp 按应用 ID 查询 Apple Ads 广告系列，用于广告实体缓存缺失时补齐花费同步范围。
func (a *Adapter) listCostCampaignIDsByApp(ctx context.Context, accountInfo string, companyID int, appID string) ([]string, error) {
	page := 1
	campaignIDs := make([]string, 0)
	seen := make(map[string]bool)
	for {
		result, err := a.ListCampaigns(ctx, accountInfo, companyID, adapter.ListOptions{
			Page:     page,
			PageSize: consts.AdsSyncCampaignPageSize,
			AppId:    appID,
		})
		if err != nil {
			return nil, err
		}
		for _, campaignID := range campaignIDsByApp(result.Items, appID) {
			if seen[campaignID] {
				continue
			}
			seen[campaignID] = true
			campaignIDs = append(campaignIDs, campaignID)
		}
		if len(result.Items) == 0 || page*consts.AdsSyncCampaignPageSize >= result.Total {
			break
		}
		page++
	}
	return campaignIDs, nil
}

func campaignIDsByApp(campaigns []*adapter.Campaign, appID string) []string {
	campaignIDs := make([]string, 0, len(campaigns))
	seen := make(map[string]bool, len(campaigns))
	for _, campaign := range campaigns {
		if campaign == nil || strings.TrimSpace(campaign.AppId) != appID {
			continue
		}
		campaignID := strings.TrimSpace(campaign.PlatformId)
		if campaignID == "" || seen[campaignID] {
			continue
		}
		seen[campaignID] = true
		campaignIDs = append(campaignIDs, campaignID)
	}
	return campaignIDs
}

func costRecordFromExtendedSpendRowWithLevel(row *asasdk.ExtendedSpendRow, campaignID string, adGroupID string, keywordID string, country string, reportLevel string) *adapter.CostRecord {
	if row == nil {
		return nil
	}
	currency := defaultCurrency
	cost := int64(0)
	avgCpt := int64(0)
	if row.LocalSpend != nil {
		currency = row.LocalSpend.Currency
		cost = moneyToCents(row.LocalSpend)
	}
	if row.AvgCPT != nil {
		avgCpt = moneyToCents(row.AvgCPT)
	}
	// 本次调整：同步 ASA totalAvgCPI，供广告花费表保存平台原始安装成本。
	avgCpi := moneyToCents(row.TotalAvgCPI)
	return &adapter.CostRecord{
		Date:           row.Date.Format("2006-01-02"),
		CampaignId:     campaignID,
		AdGroupId:      adGroupID,
		AdId:           "",
		KeywordId:      keywordID,
		Country:        country,
		Impressions:    row.Impressions,
		Clicks:         row.Taps,
		InstallCount:   row.TotalInstalls,
		AvgCpt:         avgCpt,
		AvgCpi:         avgCpi,
		TapInstallRate: row.TapInstallRate,
		Cost:           cost,
		Currency:       currency,
		ReportLevel:    reportLevel,
	}
}

func costRecordFromExtendedSpendRow(row *asasdk.ExtendedSpendRow, campaignID string, country string) *adapter.CostRecord {
	return costRecordFromExtendedSpendRowWithLevel(row, campaignID, "", "", country, consts.AdReportLevelCampaign)
}

func costRecordFromSpendRow(row *asasdk.SpendRow, date string, campaignID string, adGroupID string, keywordID string) *adapter.CostRecord {
	if row == nil {
		return nil
	}
	currency := defaultCurrency
	cost := int64(0)
	avgCpt := int64(0)
	if row.LocalSpend != nil {
		currency = row.LocalSpend.Currency
		cost = moneyToCents(row.LocalSpend)
	}
	if row.AvgCPT != nil {
		avgCpt = moneyToCents(row.AvgCPT)
	}
	// 本次调整：同步 ASA totalAvgCPI，供广告花费表保存平台原始安装成本。
	avgCpi := moneyToCents(row.TotalAvgCPI)
	return &adapter.CostRecord{
		Date:           date,
		CampaignId:     campaignID,
		AdGroupId:      adGroupID,
		KeywordId:      keywordID,
		Impressions:    row.Impressions,
		Clicks:         row.Taps,
		InstallCount:   row.TotalInstalls,
		AvgCpt:         avgCpt,
		AvgCpi:         avgCpi,
		TapInstallRate: row.TapInstallRate,
		Cost:           cost,
		Currency:       currency,
		ReportLevel:    consts.AdReportLevelKeyword,
	}
}

func asaCostAdGroupID(adGroupID int64) string {
	return fmt.Sprintf("%d", adGroupID)
}

func asaReportPageDone(resp *asasdk.ReportingResponseBody, offset uint32, limit uint32, rowCount int) bool {
	if rowCount == 0 {
		return true
	}
	if resp == nil || resp.Pagination == nil || resp.Pagination.TotalResults <= 0 {
		return rowCount < int(limit)
	}
	nextOffset := int(offset) + rowCount
	return nextOffset >= resp.Pagination.TotalResults
}

func asaDailyCountryReportRequest(start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, conditions []*asasdk.Condition, offset uint32, limit uint32) *asasdk.ReportingRequest {
	return &asasdk.ReportingRequest{
		StartTime:                  start,
		EndTime:                    end,
		Granularity:                asasdk.ReportingRequestGranularityTypeDaily,
		TimeZone:                   timezone,
		GroupBy:                    []asasdk.ReportingRequestGroupBy{asasdk.ReportingRequestGroupByTypeCountryOrRegion},
		ReturnGrandTotals:          false,
		ReturnRecordsWithNoMetrics: false,
		ReturnRowTotals:            false,
		Selector: &asasdk.Selector{
			Conditions: conditions,
			Pagination: &asasdk.Pagination{Limit: limit, Offset: offset},
			OrderBy: []*asasdk.Sorting{
				{
					Field:     consts.ASAReportFieldCountryOrRegion,
					SortOrder: asasdk.SortingOrderAscending,
				},
			},
		},
	}
}

func parseAsaReportDate(s string) (asasdk.Date, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return asasdk.Date{}, fmt.Errorf("invalid date %q: %w", s, err)
	}
	return asasdk.Date{Time: t}, nil
}

func asaInvalidDateError(err error) *adapter.AdPlatformError {
	return &adapter.AdPlatformError{
		Code:       "INVALID_PARAM",
		Message:    err.Error(),
		Platform:   network,
		RawMessage: err.Error(),
	}
}

func (a *Adapter) FetchCostData(ctx context.Context, accountInfo string, companyId int, startDate, endDate, timezone string, opts adapter.CostFetchOptions) ([]*adapter.CostRecord, error) {
	reports, err := a.FetchCostDataWithRaw(ctx, accountInfo, companyId, startDate, endDate, timezone, opts)
	if err != nil {
		return nil, err
	}
	return flattenCostReports(reports), nil
}

// FetchCostDataWithRaw 获取广告花费数据及平台原始响应；默认并行执行 campaign、adgroup、keyword 报表，支持账号级 Apple 报表解析应用归属并按应用拆分原始报告。
func (a *Adapter) FetchCostDataWithRaw(ctx context.Context, accountInfo string, companyId int, startDate, endDate, timezone string, opts adapter.CostFetchOptions) ([]*adapter.CostReport, error) {
	filter, err := a.resolveCostCampaignFilter(ctx, accountInfo, companyId, opts)
	if err != nil {
		return nil, err
	}

	start, err := parseAsaReportDate(startDate)
	if err != nil {
		return nil, asaInvalidDateError(err)
	}
	end, err := parseAsaReportDate(endDate)
	if err != nil {
		return nil, asaInvalidDateError(err)
	}

	reportTimezone := normalizeAsaReportingTimezone(timezone)
	level := strings.TrimSpace(opts.ReportLevel)
	tasks := make([]asaAdCostReportTask, 0, 3)
	if level == "" || level == consts.AdReportLevelCampaign {
		tasks = append(tasks, asaAdCostReportTask{
			name: consts.AdReportLevelCampaign,
			fetch: func(fetchCtx context.Context) ([]*adapter.CostReport, error) {
				return a.fetchCampaignCostDataWithRaw(fetchCtx, accountInfo, companyId, start, end, reportTimezone, filter)
			},
		})
	}

	if level == "" || level == consts.AdReportLevelAdgroup {
		tasks = append(tasks, asaAdCostReportTask{
			name: consts.AdReportLevelAdgroup,
			fetch: func(fetchCtx context.Context) ([]*adapter.CostReport, error) {
				return a.fetchAdGroupCostDataWithRaw(fetchCtx, accountInfo, companyId, start, end, reportTimezone, filter)
			},
		})
	}

	if level == "" || level == consts.AdReportLevelKeyword {
		tasks = append(tasks, asaAdCostReportTask{
			name: consts.AdReportLevelKeyword,
			fetch: func(fetchCtx context.Context) ([]*adapter.CostReport, error) {
				return a.fetchKeywordCostDataWithRaw(fetchCtx, accountInfo, companyId, start, end, reportTimezone, filter)
			},
		})
	}

	// 本次调整：同一账号下的 campaign/adgroup/keyword 三层报表固定串行执行，避免并发请求放大 Apple 侧限流与超时；
	// 不同账号之间仍由上层 worker 并发处理，且各层 fetch 闭包继续透传 companyId，请求统一直连发出。
	// opts.DisableReportConcurrency 保留兼容但不再影响 Apple 花费报表（恒为串行）。
	return fetchASAAdCostReportTasks(ctx, tasks, companyId, startDate, endDate, string(reportTimezone), true)
}

type asaAdCostReportTask struct {
	name  string
	fetch func(context.Context) ([]*adapter.CostReport, error)
}

type asaAdCostReportTaskResult struct {
	reports []*adapter.CostReport
	err     error
}

// fetchASAAdCostReportTasks 按选项并发或串行执行 Apple Ads 花费报表层级任务，按 campaign、adgroup、keyword 的稳定顺序合并结果并汇总失败层级错误，同时记录各层级执行耗时。
func fetchASAAdCostReportTasks(ctx context.Context, tasks []asaAdCostReportTask, companyId int, startDate, endDate, timezone string, serial bool) ([]*adapter.CostReport, error) {
	// 本次调整：并发任务启动前主动完成日志实例初始化，避免多个层级首次写日志时触发懒初始化竞态。
	logger.InitLogger()
	results := make([]asaAdCostReportTaskResult, len(tasks))
	if serial {
		for index, task := range tasks {
			results[index] = runASAAdCostReportTask(ctx, task, companyId, startDate, endDate, timezone)
			// 本次调整：账号列表单账号同步任一报表层级失败时立即返回，避免继续拉取后续层级的花费数据。
			if results[index].err != nil {
				return mergeASAAdCostReportTaskResults(tasks[:index+1], results[:index+1])
			}
		}
		return mergeASAAdCostReportTaskResults(tasks, results)
	}

	parallelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var waitGroup sync.WaitGroup
	waitGroup.Add(len(tasks))
	for index, task := range tasks {
		go func(index int, task asaAdCostReportTask) {
			results[index] = runASAAdCostReportTask(parallelCtx, task, companyId, startDate, endDate, timezone)
			if results[index].err != nil {
				// 本次调整：并发报表任一层级失败后取消共享上下文，停止其他层级的外部请求。
				cancel()
			}
			waitGroup.Done()
		}(index, task)
	}
	waitGroup.Wait()
	return mergeASAAdCostReportTaskResults(tasks, results)
}

// mergeASAAdCostReportTaskResults 按报表层级稳定顺序合并 Apple Ads 花费结果，并汇总失败层级错误。
// 本次调整：并发层级中由首个真实错误触发的 context canceled 只作为连带结果忽略，避免掩盖原始平台错误。
func mergeASAAdCostReportTaskResults(tasks []asaAdCostReportTask, results []asaAdCostReportTaskResult) ([]*adapter.CostReport, error) {
	reports := make([]*adapter.CostReport, 0)
	var taskErrors []error
	hasPrimaryError := false
	for _, result := range results {
		if result.err != nil && !errors.Is(result.err, context.Canceled) {
			hasPrimaryError = true
			break
		}
	}
	for index, result := range results {
		reports = append(reports, result.reports...)
		if result.err != nil {
			if hasPrimaryError && errors.Is(result.err, context.Canceled) {
				continue
			}
			taskErrors = append(taskErrors, fmt.Errorf("Apple Ads %s 花费报表同步失败: %w", tasks[index].name, result.err))
		}
	}
	if len(taskErrors) > 0 {
		return reports, errors.Join(taskErrors...)
	}
	return reports, nil
}

// runASAAdCostReportTask 执行单个 Apple Ads 花费报表任务，统一处理并发槽位、panic 隔离和耗时日志。
func runASAAdCostReportTask(ctx context.Context, task asaAdCostReportTask, companyId int, startDate, endDate, timezone string) (result asaAdCostReportTaskResult) {
	requestStartedAt := time.Time{}
	defer func() {
		if recovered := recover(); recovered != nil {
			result.err = fmt.Errorf("Apple Ads %s 花费报表同步 panic: %v\n%s", task.name, recovered, string(debug.Stack()))
			if !requestStartedAt.IsZero() {
				logASAAdCostReportTaskDuration(task.name, companyId, startDate, endDate, timezone, time.Since(requestStartedAt), len(result.reports), result.err)
			}
		}
	}()
	if err := acquireASAAdCostReportSlot(ctx); err != nil {
		result.err = err
		logASAAdCostReportTaskDuration(task.name, companyId, startDate, endDate, timezone, 0, 0, err)
		return result
	}
	defer releaseASAAdCostReportSlot()
	requestStartedAt = time.Now()
	result.reports, result.err = task.fetch(ctx)
	logASAAdCostReportTaskDuration(task.name, companyId, startDate, endDate, timezone, time.Since(requestStartedAt), len(result.reports), result.err)
	return result
}

// logASAAdCostReportTaskDuration 记录 Apple Ads 花费报表层级任务的执行耗时、日期范围、返回报告数量和错误信息，不输出账号凭证。
func logASAAdCostReportTaskDuration(taskName string, companyId int, startDate, endDate, timezone string, duration time.Duration, reportCount int, taskErr error) {
	if taskErr != nil {
		logger.Errorf("[ASA] Apple Ads 花费报表层级请求失败 level=%s companyId=%d startDate=%s endDate=%s timezone=%s durationMs=%d reportCount=%d err=%v", taskName, companyId, startDate, endDate, timezone, duration.Milliseconds(), reportCount, taskErr)
		return
	}
	logger.Infof("[ASA] Apple Ads 花费报表层级请求完成 level=%s companyId=%d startDate=%s endDate=%s timezone=%s durationMs=%d reportCount=%d", taskName, companyId, startDate, endDate, timezone, duration.Milliseconds(), reportCount)
}

// acquireASAAdCostReportSlot 获取 Apple Ads 花费报表并发槽位，等待期间响应同步上下文取消。
func acquireASAAdCostReportSlot(ctx context.Context) error {
	select {
	case asaAdCostReportSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseASAAdCostReportSlot 释放 Apple Ads 花费报表并发槽位。
func releaseASAAdCostReportSlot() {
	<-asaAdCostReportSlots
}

// FetchCampaignChartData 获取 Apple Ads 广告系列按指定时间粒度和拆分维度返回的图表原始指标。
func (a *Adapter) FetchCampaignChartData(ctx context.Context, accountInfo string, companyId int, startDate, endDate, timezone string, opts adapter.CampaignChartFetchOptions) ([]*adapter.CampaignChartRecord, error) {
	payload := asaCampaignChartReportPayload(startDate, endDate, timezone, opts)
	var response asaCampaignChartReportResponse
	if _, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, "reports/campaigns", payload, &response); err != nil {
		return nil, wrapErr("FetchCampaignChartData failed", err)
	}
	records := make([]*adapter.CampaignChartRecord, 0)
	for _, row := range response.Data.ReportingDataResponse.Rows {
		for _, metric := range row.Granularity {
			records = append(records, &adapter.CampaignChartRecord{
				CampaignId:       asaCampaignChartMetadataString(row.Metadata, "campaignId"),
				AdGroupId:        asaCampaignChartMetadataString(row.Metadata, "adGroupId"),
				StatTime:         metric.Date,
				DimensionValue:   asaCampaignChartDimensionValue(opts.Dimension, row.Metadata, row.Other),
				Impressions:      metric.Impressions,
				Clicks:           metric.Taps,
				InstallCount:     metric.TotalInstalls,
				TapInstalls:      metric.TapInstalls,
				ViewInstalls:     metric.ViewInstalls,
				TapPreOrders:     metric.TapPreOrders,
				ViewPreOrders:    metric.ViewPreOrders,
				TotalPreOrders:   metric.TotalPreOrders,
				AvgCpm:           asaCampaignChartMoneyToCents(metric.AvgCPM),
				AvgCpt:           asaCampaignChartMoneyToCents(metric.AvgCPT),
				AvgCpi:           asaCampaignChartMoneyToCents(metric.TotalAvgCPI),
				TapInstallCpi:    asaCampaignChartMoneyToCents(metric.TapInstallCPI),
				TotalInstallRate: metric.TotalInstallRate,
				TapInstallRate:   metric.TapInstallRate,
				Cost:             asaCampaignChartMoneyToCents(metric.LocalSpend),
				Currency:         asaCampaignChartMoneyCurrency(metric.LocalSpend),
			})
		}
	}
	return records, nil
}

// asaCampaignChartReportPayload 组装 Apple Ads 图表报表请求，固定提供 orderBy 满足 reports/campaigns 的必填约束。
func asaCampaignChartReportPayload(startDate, endDate, timezone string, opts adapter.CampaignChartFetchOptions) map[string]any {
	dimensionGroupBy := asaCampaignChartGroupBy(opts.Dimension)
	payload := map[string]any{
		"startTime":                  startDate,
		"endTime":                    endDate,
		"granularity":                strings.ToUpper(strings.TrimSpace(opts.Granularity)),
		"timeZone":                   normalizeAsaReportingTimezone(timezone),
		"returnGrandTotals":          false,
		"returnRecordsWithNoMetrics": false,
		"returnRowTotals":            false,
		"selector": map[string]any{
			"conditions": []map[string]any{{"field": "campaignId", "operator": "IN", "values": []string{opts.CampaignId}}},
			// 本次调整：Apple Ads reports/campaigns 强制要求 selector.orderBy；按展示量降序可用于所有图表拆分维度。
			"orderBy":    []map[string]any{{"field": consts.ASAReportFieldImpressions, "sortOrder": asasdk.SortingOrderDescending}},
			"pagination": map[string]any{"offset": 0, "limit": 1000},
		},
	}
	if dimensionGroupBy != "" {
		payload["groupBy"] = []string{dimensionGroupBy}
	}
	return payload
}

// asaCampaignChartGroupBy 将平台无关的图表拆分维度转换为 Apple Ads groupBy 值。
func asaCampaignChartGroupBy(dimension string) string {
	switch strings.TrimSpace(dimension) {
	case consts.AdsCampaignChartDimensionCountry:
		return consts.ASAChartGroupByCountry
	case consts.AdsCampaignChartDimensionDevice:
		return consts.ASAChartGroupByDevice
	case consts.AdsCampaignChartDimensionAge:
		return consts.ASAChartGroupByAge
	case consts.AdsCampaignChartDimensionGender:
		return consts.ASAChartGroupByGender
	case consts.AdsCampaignChartDimensionGeolocation:
		return consts.ASAChartGroupByGeolocation
	default:
		return ""
	}
}

// asaCampaignChartMetadataString 读取 Apple Ads 图表响应中的维度元数据值。
func asaCampaignChartMetadataString(metadata map[string]any, key string) string {
	if metadata == nil {
		return ""
	}
	return strings.TrimSpace(gconv.String(metadata[key]))
}

// asaCampaignChartDimensionValue 读取当前拆分维度的展示值，并保留 Apple 的 other 隐私聚合标记。
func asaCampaignChartDimensionValue(dimension string, metadata map[string]any, other bool) string {
	if other {
		return consts.ASAChartDimensionOther
	}
	key := ""
	switch strings.TrimSpace(dimension) {
	case consts.AdsCampaignChartDimensionCountry:
		key = consts.ASAChartGroupByCountry
	case consts.AdsCampaignChartDimensionDevice:
		key = consts.ASAChartGroupByDevice
	case consts.AdsCampaignChartDimensionAge:
		key = consts.ASAChartGroupByAge
	case consts.AdsCampaignChartDimensionGender:
		key = consts.ASAChartGroupByGender
	case consts.AdsCampaignChartDimensionGeolocation:
		key = consts.ASAChartGroupByGeolocation
	}
	if key == "" {
		return ""
	}
	return asaCampaignChartMetadataString(metadata, key)
}

// asaCampaignChartMoneyToCents 将 Apple Ads 图表金额转换为原始币种分。
func asaCampaignChartMoneyToCents(money *asaCampaignChartMoney) int64 {
	if money == nil {
		return 0
	}
	amount, err := strconv.ParseFloat(strings.TrimSpace(money.Amount), 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(amount * 100))
}

// asaCampaignChartMoneyCurrency 获取 Apple Ads 图表金额的原始币种。
func asaCampaignChartMoneyCurrency(money *asaCampaignChartMoney) string {
	if money == nil {
		return ""
	}
	return strings.ToUpper(strings.TrimSpace(money.Currency))
}

func flattenCostReports(reports []*adapter.CostReport) []*adapter.CostRecord {
	var records []*adapter.CostRecord
	for _, report := range reports {
		if report != nil {
			records = append(records, report.Records...)
		}
	}
	return records
}

func (a *Adapter) fetchCampaignCostDataWithRaw(ctx context.Context, accountInfo string, companyId int, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostReport, error) {
	const limit uint32 = 1000
	var reports []*adapter.CostReport
	for offset := uint32(0); ; offset += limit {
		req := asaDailyCountryReportRequest(start, end, timezone, filter.Conditions(), offset, limit)
		var resp asasdk.ReportingResponseBody
		rawJSON, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, "reports/campaigns", req, &resp)
		if err != nil {
			if isAsaReportDataNotFoundError(err) {
				return reports, nil
			}
			return reports, wrapErr("FetchCostData campaign report failed", err)
		}
		report := &adapter.CostReport{
			ReportKey: fmt.Sprintf("reports/campaigns#offset=%d", offset),
			RawJSON:   rawJSON,
		}
		if &resp == nil {
			err = json.Unmarshal(rawJSON, &resp)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range asaReportRows(&resp) {
			campaignID := ""
			country := ""
			if row.Metadata != nil {
				campaignID = strconv.FormatInt(row.Metadata.CampaignID, 10)
				country = strings.TrimSpace(row.Metadata.CountryOrRegion)
			}
			for _, granRow := range row.Granularity {
				if record := costRecordFromExtendedSpendRowWithLevel(granRow, campaignID, "", "", country, consts.AdReportLevelCampaign); record != nil {
					record.AppId = asaReportRowAppID(&row)
					report.Records = append(report.Records, record)
				}
			}
		}
		reports = appendASAReportByApp(reports, report)
		if asaReportPageDone(&resp, offset, limit, len(asaReportRows(&resp))) {
			break
		}
	}
	return reports, nil
}

func (a *Adapter) fetchAdGroupCostDataWithRaw(ctx context.Context, accountInfo string, companyId int, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostReport, error) {
	campaignIDs, err := a.costCampaignIDs(ctx, accountInfo, companyId, filter)
	if err != nil {
		return nil, err
	}
	var reports []*adapter.CostReport
	for _, campaignID := range campaignIDs {
		cid, err := strconv.ParseInt(campaignID, 10, 64)
		if err != nil {
			logger.Warnf("[ASA] FetchCostData parse campaign id failed campaignId=%s err=%v", campaignID, err)
			continue
		}
		campaignReports, err := a.fetchAdGroupCostDataForCampaignWithRaw(ctx, accountInfo, companyId, cid, start, end, timezone)
		if err != nil {
			return append(reports, campaignReports...), err
		}
		reports = append(reports, campaignReports...)
	}
	return reports, nil
}

func (a *Adapter) fetchAdGroupCostDataForCampaignWithRaw(ctx context.Context, accountInfo string, companyId int, campaignID int64, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone) ([]*adapter.CostReport, error) {
	const limit uint32 = 1000
	var reports []*adapter.CostReport
	path := fmt.Sprintf("reports/campaigns/%d/adgroups", campaignID)
	for offset := uint32(0); ; offset += limit {
		req := asaDailyCountryReportRequest(start, end, timezone, nil, offset, limit)
		var resp asasdk.ReportingResponseBody
		rawJSON, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, path, req, &resp)
		if err != nil {
			if isAsaReportDataNotFoundError(err) {
				return reports, nil
			}
			return reports, err
		}
		report := &adapter.CostReport{
			ReportKey: fmt.Sprintf("%s#offset=%d", path, offset),
			RawJSON:   rawJSON,
		}
		if &resp == nil {
			err = json.Unmarshal(rawJSON, &resp)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range asaReportRows(&resp) {
			if row.Metadata == nil || row.Metadata.AdGroupID <= 0 {
				continue
			}
			country := strings.TrimSpace(row.Metadata.CountryOrRegion)
			for _, granRow := range row.Granularity {
				if record := costRecordFromExtendedSpendRowWithLevel(granRow, strconv.FormatInt(campaignID, 10), asaCostAdGroupID(row.Metadata.AdGroupID), "", country, consts.AdReportLevelAdgroup); record != nil {
					record.AppId = asaReportRowAppID(&row)
					report.Records = append(report.Records, record)
				}
			}
		}
		reports = appendASAReportByApp(reports, report)
		if asaReportPageDone(&resp, offset, limit, len(asaReportRows(&resp))) {
			break
		}
	}
	return reports, nil
}

func (a *Adapter) fetchKeywordCostDataWithRaw(ctx context.Context, accountInfo string, companyId int, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostReport, error) {
	campaignIDs, err := a.costCampaignIDs(ctx, accountInfo, companyId, filter)
	if err != nil {
		return nil, err
	}
	var reports []*adapter.CostReport
	for _, campaignID := range campaignIDs {
		campaignID = strings.TrimSpace(campaignID)
		if campaignID == "" {
			continue
		}
		adGroups, err := a.listAllAdGroupsForCost(ctx, accountInfo, companyId, campaignID)
		if err != nil {
			return reports, err
		}
		for _, adGroup := range adGroups {
			if adGroup == nil || strings.TrimSpace(adGroup.PlatformId) == "" {
				continue
			}
			cid, agid, err := parseAdGroupId(adGroup.PlatformId)
			if err != nil {
				continue
			}
			keywordReports, err := a.fetchKeywordCostDataForAdGroupWithRaw(ctx, accountInfo, companyId, cid, agid, start, end, timezone)
			if err != nil {
				return append(reports, keywordReports...), err
			}
			reports = append(reports, keywordReports...)
		}
	}
	return reports, nil
}

func (a *Adapter) fetchKeywordCostDataForAdGroupWithRaw(ctx context.Context, accountInfo string, companyId int, campaignID, adGroupID int64, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone) ([]*adapter.CostReport, error) {
	const limit uint32 = 1000
	var reports []*adapter.CostReport
	path := fmt.Sprintf("reports/campaigns/%d/adgroups/%d/keywords", campaignID, adGroupID)
	for offset := uint32(0); ; offset += limit {
		req := asaDailyCountryReportRequest(start, end, timezone, nil, offset, limit)
		var resp asasdk.ReportingResponseBody
		rawJSON, _, err := a.doJSONRaw(ctx, accountInfo, companyId, http.MethodPost, path, req, &resp)
		if err != nil {
			if isAsaKeywordReportNoKeywordError(err) || isAsaReportDataNotFoundError(err) {
				return reports, nil
			}
			return reports, err
		}
		report := &adapter.CostReport{
			ReportKey: fmt.Sprintf("%s#offset=%d", path, offset),
			RawJSON:   rawJSON,
		}
		if &resp == nil {
			err = json.Unmarshal(rawJSON, &resp)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range asaReportRows(&resp) {
			if row.Metadata == nil || row.Metadata.KeywordID <= 0 {
				continue
			}
			country := strings.TrimSpace(row.Metadata.CountryOrRegion)
			for _, granRow := range row.Granularity {
				if record := costRecordFromExtendedSpendRowWithLevel(granRow, strconv.FormatInt(campaignID, 10), asaCostAdGroupID(adGroupID), strconv.FormatInt(row.Metadata.KeywordID, 10), country, consts.AdReportLevelKeyword); record != nil {
					record.AppId = asaReportRowAppID(&row)
					report.Records = append(report.Records, record)
				}
			}
		}
		reports = appendASAReportByApp(reports, report)
		if asaReportPageDone(&resp, offset, limit, len(asaReportRows(&resp))) {
			break
		}
	}
	return reports, nil
}

// 已确认该函数在 attrs-api 代码和测试中均无引用，暂时注释保留。
// func (a *Adapter) fetchCampaignCostData(ctx context.Context, accountInfo string, companyId int, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostRecord, error) {
// 	const limit uint32 = 1000
// 	var records []*adapter.CostRecord
// 	for offset := uint32(0); ; offset += limit {
// 		req := asaDailyCountryReportRequest(start, end, timezone, filter.Conditions(), offset, limit)
// 		var resp asasdk.ReportingResponseBody
// 		if err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, "reports/campaigns", req, &resp); err != nil {
// 			return nil, wrapErr("FetchCostData campaign report failed", err)
// 		}
// 		rows := asaReportRows(&resp)
// 		for _, row := range rows {
// 			campaignID := ""
// 			country := ""
// 			if row.Metadata != nil {
// 				campaignID = strconv.FormatInt(row.Metadata.CampaignID, 10)
// 				country = strings.TrimSpace(row.Metadata.CountryOrRegion)
// 			}
// 			for _, granRow := range row.Granularity {
// 				record := costRecordFromExtendedSpendRowWithLevel(granRow, campaignID, "", "", country, consts.AdReportLevelCampaign)
// 				if record == nil {
// 					continue
// 				}
// 				record.AppId = asaReportRowAppID(&row)
// 				records = append(records, record)
// 			}
// 		}
// 		if asaReportPageDone(&resp, offset, limit, len(rows)) {
// 			break
// 		}
// 	}
// 	return records, nil
// }

// 已确认该函数在 attrs-api 代码和测试中均无引用，暂时注释保留。
// func (a *Adapter) fetchAdGroupCostData(ctx context.Context, accountInfo string, companyId int, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostRecord, error) {
// 	campaignIDs, err := a.costCampaignIDs(ctx, accountInfo, companyId, filter)
// 	if err != nil {
// 		return nil, err
// 	}
//
// 	var records []*adapter.CostRecord
// 	for _, campaignID := range campaignIDs {
// 		cid, err := strconv.ParseInt(campaignID, 10, 64)
// 		if err != nil {
// 			logger.Warnf("[ASA] FetchCostData parse campaign id failed campaignId=%s err=%v", campaignID, err)
// 			continue
// 		}
// 		rows, err := a.fetchAdGroupCostDataForCampaign(ctx, accountInfo, companyId, cid, start, end, timezone)
// 		if err != nil {
// 			logger.Warnf("[ASA] FetchCostData adgroup report failed campaignId=%d err=%v", cid, err)
// 			return records, err
// 		}
// 		records = append(records, rows...)
// 	}
// 	return records, nil
// }

// 已确认该函数在 attrs-api 代码和测试中均无引用，暂时注释保留。
// func (a *Adapter) fetchAdGroupCostDataForCampaign(ctx context.Context, accountInfo string, companyId int, campaignID int64, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone) ([]*adapter.CostRecord, error) {
// 	const limit uint32 = 1000
// 	var records []*adapter.CostRecord
// 	for offset := uint32(0); ; offset += limit {
// 		req := asaDailyCountryReportRequest(start, end, timezone, nil, offset, limit)
// 		var resp asasdk.ReportingResponseBody
// 		err := a.doJSON(ctx, accountInfo, companyId, http.MethodPost, fmt.Sprintf("reports/campaigns/%d/adgroups", campaignID), req, &resp)
// 		if err != nil {
// 			return nil, err
// 		}
// 		rows := asaReportRows(&resp)
// 		for _, row := range rows {
// 			if row.Metadata == nil || row.Metadata.AdGroupID <= 0 {
// 				continue
// 			}
// 			country := strings.TrimSpace(row.Metadata.CountryOrRegion)
// 			for _, granRow := range row.Granularity {
// 				record := costRecordFromExtendedSpendRowWithLevel(
// 					granRow,
// 					strconv.FormatInt(campaignID, 10),
// 					asaCostAdGroupID(row.Metadata.AdGroupID),
// 					"",
// 					country,
// 					consts.AdReportLevelAdgroup,
// 				)
// 				if record == nil {
// 					continue
// 				}
// 				record.AppId = asaReportRowAppID(&row)
// 				records = append(records, record)
// 			}
// 		}
// 		if asaReportPageDone(&resp, offset, limit, len(rows)) {
// 			break
// 		}
// 	}
// 	return records, nil
// }

func (a *Adapter) costCampaignIDs(ctx context.Context, accountInfo string, companyId int, filter asaCostCampaignFilter) ([]string, error) {
	if len(filter.CampaignIDs) > 0 {
		return filter.CampaignIDs, nil
	}

	const pageSize = 1000
	campaignIDs := make([]string, 0)
	seen := make(map[string]bool)
	for page := 1; ; page++ {
		campaigns, err := a.ListCampaigns(ctx, accountInfo, companyId, adapter.ListOptions{Page: page, PageSize: pageSize})
		if err != nil {
			return nil, err
		}
		for _, campaign := range campaigns.Items {
			if campaign == nil {
				continue
			}
			campaignID := strings.TrimSpace(campaign.PlatformId)
			if campaignID == "" || seen[campaignID] {
				continue
			}
			seen[campaignID] = true
			campaignIDs = append(campaignIDs, campaignID)
		}
		if len(campaigns.Items) == 0 || page*pageSize >= campaigns.Total {
			break
		}
	}
	return campaignIDs, nil
}

func (a *Adapter) listAllAdGroupsForCost(ctx context.Context, accountInfo string, companyId int, campaignID string) ([]*adapter.AdGroup, error) {
	const pageSize = 1000
	var adGroups []*adapter.AdGroup
	for page := 1; ; page++ {
		result, err := a.ListAdGroups(ctx, accountInfo, companyId, campaignID, adapter.ListOptions{Page: page, PageSize: pageSize})
		if err != nil {
			return nil, err
		}
		adGroups = append(adGroups, result.Items...)
		if len(result.Items) == 0 || page*pageSize >= result.Total {
			break
		}
	}
	return adGroups, nil
}

// 已确认该函数在 attrs-api 代码和测试中均无引用，暂时注释保留。
// func (a *Adapter) fetchKeywordCostData(ctx context.Context, accountInfo string, companyId int, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone, filter asaCostCampaignFilter) ([]*adapter.CostRecord, error) {
// 	campaignIDs, err := a.costCampaignIDs(ctx, accountInfo, companyId, filter)
// 	if err != nil {
// 		return nil, err
// 	}
//
// 	var records []*adapter.CostRecord
// 	for _, campaignID := range campaignIDs {
// 		campaignID = strings.TrimSpace(campaignID)
// 		if campaignID == "" {
// 			continue
// 		}
// 		adGroups, err := a.listAllAdGroupsForCost(ctx, accountInfo, companyId, campaignID)
// 		if err != nil {
// 			logger.Warnf("[ASA] FetchCostData list adgroups failed campaignId=%s err=%v", campaignID, err)
// 			return records, err
// 		}
// 		for _, adGroup := range adGroups {
// 			if adGroup == nil || strings.TrimSpace(adGroup.PlatformId) == "" {
// 				continue
// 			}
// 			cid, agid, err := parseAdGroupId(adGroup.PlatformId)
// 			if err != nil {
// 				logger.Warnf("[ASA] FetchCostData parse adgroup id failed platformId=%s err=%v", adGroup.PlatformId, err)
// 				continue
// 			}
// 			rows, err := a.fetchKeywordCostDataForAdGroup(ctx, accountInfo, companyId, cid, agid, start, end, timezone)
// 			if err != nil {
// 				logger.Warnf("[ASA] FetchCostData keyword report failed campaignId=%d adGroupId=%d err=%v", cid, agid, err)
// 				return records, err
// 			}
// 			records = append(records, rows...)
// 		}
// 	}
// 	return records, nil
// }

func isAsaKeywordReportNoKeywordError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToUpper(err.Error()), consts.ASAKeywordReportNoKeywordMessage)
}

// isAsaSearchTermReportNoSearchTermError 判断广告系列不支持搜索词报表的 Apple 业务性空结果。
func isAsaSearchTermReportNoSearchTermError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToUpper(err.Error()), consts.ASASearchTermReportNoSearchTermMessage)
}

// isASAUnsupportedImpressionShareCountryError 判断 Apple Custom Report 是否因国家代码不受支持而失败。
func isASAUnsupportedImpressionShareCountryError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToUpper(err.Error())
	return strings.Contains(message, consts.ASAImpressionShareReportInvalidConditionInput) &&
		strings.Contains(message, consts.ASAImpressionShareReportInvalidCountryCodeText)
}

func isAsaReportDataNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var platformErr *adapter.AdPlatformError
	if !errors.As(err, &platformErr) {
		return false
	}
	return platformErr.Platform == network && strings.Contains(strings.ToUpper(platformErr.RawMessage), consts.ASAReportDataNotFoundMessage)
}

func asaReportRows(resp *asasdk.ReportingResponseBody) []asasdk.Row {
	if resp == nil || resp.ReportingCampaign == nil || resp.ReportingCampaign.ReportingDataResponse == nil {
		return nil
	}
	return resp.ReportingCampaign.ReportingDataResponse.Rows
}

// asaReportRowAppID 读取 Apple 花费报表行中的应用 ID，供账号级报表恢复应用归属。
func asaReportRowAppID(row *asasdk.Row) string {
	if row == nil || row.Metadata == nil || row.Metadata.App == nil || row.Metadata.App.AdamID <= 0 {
		return ""
	}
	return strconv.FormatInt(row.Metadata.App.AdamID, 10)
}

// appendASAReportByApp 将账号级 Apple 原始报表按应用拆分，避免同一份多应用原始 JSON 被重复保存到不同应用。
func appendASAReportByApp(reports []*adapter.CostReport, report *adapter.CostReport) []*adapter.CostReport {
	if report == nil {
		return reports
	}
	rowsByApp, err := asaRawReportRowsByApp(report.RawJSON)
	if err != nil || len(rowsByApp) == 0 {
		return append(reports, report)
	}

	recordsByApp := make(map[string][]*adapter.CostRecord)
	for _, record := range report.Records {
		if record == nil || strings.TrimSpace(record.AppId) == "" {
			continue
		}
		appID := strings.TrimSpace(record.AppId)
		recordsByApp[appID] = append(recordsByApp[appID], record)
	}
	appIDs := make([]string, 0, len(rowsByApp))
	for appID := range rowsByApp {
		appIDs = append(appIDs, appID)
	}
	sort.Strings(appIDs)
	for _, appID := range appIDs {
		scopedRawJSON, marshalErr := marshalASAReportRows(rowsByApp[appID])
		if marshalErr != nil {
			return append(reports, report)
		}
		reports = append(reports, &adapter.CostReport{
			ReportKey: report.ReportKey,
			AppId:     appID,
			RawJSON:   scopedRawJSON,
			Records:   recordsByApp[appID],
		})
	}
	return reports
}

// asaRawReportRowsByApp 按原始报表行中的应用 ID 分组，保留每个应用对应的原始行。
func asaRawReportRowsByApp(rawJSON json.RawMessage) (map[string][]json.RawMessage, error) {
	var payload struct {
		Data struct {
			ReportingDataResponse struct {
				Rows []json.RawMessage `json:"row"`
			} `json:"reportingDataResponse"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		return nil, err
	}
	rowsByApp := make(map[string][]json.RawMessage)
	for _, rawRow := range payload.Data.ReportingDataResponse.Rows {
		var row asasdk.Row
		if err := json.Unmarshal(rawRow, &row); err != nil {
			return nil, err
		}
		appID := asaReportRowAppID(&row)
		if appID == "" {
			// 本次调整：只要存在无法识别应用的报表行，就保留原始报告交由上层映射，避免拆分时丢失该行。
			return nil, nil
		}
		rowsByApp[appID] = append(rowsByApp[appID], rawRow)
	}
	return rowsByApp, nil
}

// marshalASAReportRows 生成包含指定 Apple 应用报表行的原始 JSON，供同步记录和历史指标修正复用。
func marshalASAReportRows(rows []json.RawMessage) (json.RawMessage, error) {
	payload := map[string]any{
		"data": map[string]any{
			"reportingDataResponse": map[string]any{
				"row": rows,
			},
		},
	}
	return json.Marshal(payload)
}

// 已确认该函数在 attrs-api 代码和测试中均无引用，暂时注释保留。
// func (a *Adapter) fetchKeywordCostDataForAdGroup(ctx context.Context, accountInfo string, companyId int, campaignID, adGroupID int64, start, end asasdk.Date, timezone asasdk.ReportingRequestTimeZone) ([]*adapter.CostRecord, error) {
// 	const limit uint32 = 1000
// 	var records []*adapter.CostRecord
// 	for offset := uint32(0); ; offset += limit {
// 		req := asaDailyCountryReportRequest(start, end, timezone, nil, offset, limit)
// 		var resp asasdk.ReportingResponseBody
// 		err := a.doJSON(
// 			ctx,
// 			accountInfo,
// 			companyId,
// 			http.MethodPost,
// 			fmt.Sprintf("reports/campaigns/%d/adgroups/%d/keywords", campaignID, adGroupID),
// 			req,
// 			&resp,
// 		)
// 		if err != nil {
// 			if isAsaKeywordReportNoKeywordError(err) {
// 				return records, nil
// 			}
// 			return nil, err
// 		}
//
// 		rows := asaReportRows(&resp)
// 		for _, row := range rows {
// 			if row.Metadata == nil || row.Metadata.KeywordID <= 0 {
// 				continue
// 			}
// 			country := strings.TrimSpace(row.Metadata.CountryOrRegion)
// 			for _, granRow := range row.Granularity {
// 				record := costRecordFromExtendedSpendRowWithLevel(
// 					granRow,
// 					strconv.FormatInt(campaignID, 10),
// 					asaCostAdGroupID(adGroupID),
// 					strconv.FormatInt(row.Metadata.KeywordID, 10),
// 					country,
// 					consts.AdReportLevelKeyword,
// 				)
// 				if record == nil {
// 					continue
// 				}
// 				record.AppId = asaReportRowAppID(&row)
// 				records = append(records, record)
// 			}
// 		}
// 		if asaReportPageDone(&resp, offset, limit, len(rows)) {
// 			break
// 		}
// 	}
// 	return records, nil
// }

// === 以下函数因搜索词链路调用而保留（清理时从原文件恢复） ===
func asaNegativeMatchType(extra map[string]any) asasdk.KeywordMatchType {
	matchType := ""
	if extra != nil {
		if raw, ok := extra[consts.AppleAdsExtraKeyNegativeKeywordMatchType].(string); ok {
			matchType = strings.ToUpper(strings.TrimSpace(raw))
		}
	}
	if matchType != consts.AppleAdsNegativeKeywordMatchTypeExact && matchType != consts.AppleAdsNegativeKeywordMatchTypeBroad {
		matchType = consts.AppleAdsNegativeKeywordMatchTypeBroad
	}
	return asasdk.KeywordMatchType(matchType)
}

// findASAImpressionShareCSVHeader 跳过 Apple CSV 的报告元信息，定位中英文搜索词表头行并提取报告起始日期。
func findASAImpressionShareCSVHeader(reader *csv.Reader) ([]string, string, error) {
	reportStartDate := ""
	for {
		record, err := reader.Read()
		if err != nil {
			return nil, reportStartDate, err
		}
		if reportStartDate == "" {
			for _, value := range record {
				if reportStartDate = firstASAImpressionShareReportDate(value); reportStartDate != "" {
					break
				}
			}
		}
		for _, column := range record {
			normalized := normalizeASAImpressionShareCSVColumn(column)
			if normalized == consts.ASAImpressionShareCSVSearchTermColumn || normalized == consts.ASAImpressionShareCSVSearchTermFallback {
				return record, reportStartDate, nil
			}
		}
	}
}

// normalizeASAImpressionShareCSVColumn 统一 Apple CSV 表头，兼容 BOM、空格、短横线和下划线差异。
func normalizeASAImpressionShareCSVColumn(value string) string {
	replacer := strings.NewReplacer(" ", "", "-", "", "_", "", "\ufeff", "")
	return replacer.Replace(strings.ToLower(strings.TrimSpace(value)))
}

// asaImpressionShareCSVValue 返回指定列值；索引缺失或行数据不足时统一视为空。
func asaImpressionShareCSVValue(record []string, index int, exists bool) string {
	if !exists || index < 0 || index >= len(record) {
		return ""
	}
	return strings.TrimSpace(record[index])
}

// firstASAImpressionShareReportDate 从 CSV 元信息中提取第一个 YYYY-MM-DD 日期。
func firstASAImpressionShareReportDate(value string) string {
	value = strings.TrimSpace(value)
	for index := 0; index+len(consts.DataBackfillDateFormat) <= len(value); index++ {
		candidate := value[index : index+len(consts.DataBackfillDateFormat)]
		if _, err := time.Parse(consts.DataBackfillDateFormat, candidate); err == nil {
			return candidate
		}
	}
	return ""
}

// === 以下函数因搜索词链路调用而保留（清理时从原文件恢复） ===
// equalASAImpressionShareStringSet 比较报告筛选条件中的字符串集合，忽略大小写、空格和重复值。
func equalASAImpressionShareStringSet(left, right []string) bool {
	leftSet := make(map[string]struct{}, len(left))
	for _, value := range left {
		if normalized := strings.ToUpper(strings.TrimSpace(value)); normalized != "" {
			leftSet[normalized] = struct{}{}
		}
	}
	rightSet := make(map[string]struct{}, len(right))
	for _, value := range right {
		if normalized := strings.ToUpper(strings.TrimSpace(value)); normalized != "" {
			rightSet[normalized] = struct{}{}
		}
	}
	if len(leftSet) != len(rightSet) {
		return false
	}
	for value := range leftSet {
		if _, ok := rightSet[value]; !ok {
			return false
		}
	}
	return true
}
