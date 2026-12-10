// Package agent 是部署在公司物理服务器上的 proxy-svc 的请求分发器。
// 每台实例启动时绑定唯一 COMPANY_ID(必填不可变), Handle 入口强校验请求 companyId 必须相等,
//
//	unequal 直接拒绝且不进入任何重试 —— 这是"一台服务器只处理一个公司"的核心锁。
package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/adapter"
	"proxy-svc/internal/adapter/appleclient"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
	"proxy-svc/internal/util/logger"
)

// AppleServer 是 dispatcher 需要的归因能力最小接口, 与 service.IAppleServer 一致。
// 订阅状态不再走此接口（其本地实现会查中心库），改为按本机凭证调用 StoreKitQuerier。
// 用注入方式避免依赖 internal/logic 包的 init 副作用, 便于单测。
type AppleServer interface {
	GetAttributionInfo(ctx context.Context, token string, companyId int) (*appleapi.AppleAttributionInfoResponse, string, error)
	GetAllSubscriptionStatuses(ctx context.Context, appid, anyTransactionId, environment string) (*appleapi.AppleSubscriptionStatusResult, error)
}

// OrganizationTimezoneResolver 是组织时区解析最小接口(asa.Adapter 具体方法, 不在标准接口内)。
type OrganizationTimezoneResolver interface {
	ResolveOrganizationTimezone(ctx context.Context, accountInfo string, companyID int) (string, error)
}

// OrganizationTimezoneResolverWithACL 复用调用方已获取的 ACL 结果, 避免重复请求 /v1/acls。
type OrganizationTimezoneResolverWithACL interface {
	ResolveOrganizationTimezoneWithACL(ctx context.Context, accountInfo string, companyID int, accounts []*adapter.AppleAdAccountOption) (string, error)
}

// SearchTermLister 是搜索词报表只读能力(业务层用局部接口断言的同一签名)。
type SearchTermLister interface {
	ListSearchTerms(ctx context.Context, accountInfo string, companyId int, campaignId, adGroupId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.SearchTerm], error)
	ListCampaignSearchTerms(ctx context.Context, accountInfo string, companyId int, campaignId string, opts adapter.ListOptions) (*adapter.ListResult[adapter.SearchTerm], error)
}

// Dispatcher 按 method 把请求分发到本地适配器。
// 编译期断言实现 contract.Handler。
var _ contract.Handler = (*Dispatcher)(nil)

// 迭代4：StoreKit/产品页/归因改为函数式注入，签名用纯包类型，
// 使 dispatcher 不再 import 含 dao 的 internal/logic/ads 与 internal/logic/appleserver。
type (
	attributionFn  func(ctx context.Context, token string) (*appleapi.AppleAttributionInfoResponse, string, error)
	storeKitFn     func(ctx context.Context, cfg appleclient.StoreKitAccountConfig, anyTransactionId, environment string) (*appleapi.AppleSubscriptionStatusResult, error)
	productPagesFn func(ctx context.Context, accountInfo, appId, productPageId string) (*appleapi.AdsAppleCustomProductPageListRes, error)
)

type Dispatcher struct {
	companyId    int
	ads          adapter.AdPlatformAdapter
	appleServer  AppleServer
	tzResolver   OrganizationTimezoneResolver
	searchTerms  SearchTermLister
	credentials  contract.CredentialStore // 本机凭证存储, 中心永不实现
	agentKeys    contract.AgentKeyStore   // 本机 HMAC 密钥存储, 不来自 yaml
	appleClient  *appleclient.Client      // 物理机纯 HTTP 客户端, 承接全部 Apple 请求
	attribution  attributionFn
	storeKit     storeKitFn
	productPages productPagesFn
}

// NewDispatcher 构造分发器。companyId 必须 > 0, 且一旦构造不可更改(对应本机 COMPANY_ID)。
// credentials 是本机凭证存储; 只有凭证 CRUD 与运行期加载会用, 由物理服务器启动代码注入。
func NewDispatcher(companyId int, ads adapter.AdPlatformAdapter, appleServer AppleServer, tz OrganizationTimezoneResolver, searchTerms SearchTermLister, credentials contract.CredentialStore) (*Dispatcher, error) {
	if companyId <= 0 {
		return nil, fmt.Errorf("agent: COMPANY_ID must be positive, got %d", companyId)
	}
	if ads == nil {
		return nil, fmt.Errorf("agent: ads adapter is nil")
	}
	return &Dispatcher{
		companyId:   companyId,
		ads:         ads,
		appleServer: appleServer,
		tzResolver:  tz,
		searchTerms: searchTerms,
		credentials: credentials,
	}, nil
}

// SetAgentKeyStore 注入本机 HMAC 密钥存储。中心请求只能写入/引用本机密钥，不能从 yaml 读取。
func (d *Dispatcher) SetAgentKeyStore(store contract.AgentKeyStore) {
	d.agentKeys = store
}

// SetStoreKitFn 注入订阅状态查询函数，主要用于单测。未注入时走 appleclient 纯包。
func (d *Dispatcher) SetStoreKitFn(fn storeKitFn) {
	d.storeKit = fn
}

// SetProductPagesFn 注入产品页查询函数，主要用于单测。未注入时走 appleclient 纯包。
func (d *Dispatcher) SetProductPagesFn(fn productPagesFn) {
	d.productPages = fn
}

// SetAttributionFn 注入归因查询函数，主要用于单测。未注入时走 appleclient 纯包。
func (d *Dispatcher) SetAttributionFn(fn attributionFn) {
	d.attribution = fn
}

// SetAppleClient 注入纯 HTTP 客户端，使物理机的 Apple 请求走零中心依赖的 appleclient 包。
// 未注入时账号/广告类方法回退到旧适配器，保证调用方与单测的向后兼容。
func (d *Dispatcher) SetAppleClient(c *appleclient.Client) {
	d.appleClient = c
}

// logAppleInvokeRequest 记录每次进入物理机的接口与请求参数。
// 请求参数中的私钥、HMAC secret、归因 token 等敏感字段会脱敏，避免写入日志。
func logAppleInvokeRequest(req *appleapi.Request) {
	if req == nil {
		logger.Infof("[AppleAgent] invoke request: method=<nil> companyId=0 payload={}")
		return
	}
	refRaw, err := json.Marshal(req.AccountRef)
	if err != nil {
		refRaw = []byte("<marshal-failed>")
	}
	logger.Infof("[AppleAgent] invoke request: method=%s companyId=%d idempotencyKey=%s accountRef=%s payload=%s",
		req.Method, req.CompanyId, req.IdempotencyKey, string(refRaw), sanitizeApplePayloadForLog(req.Payload))
}

// sanitizeApplePayloadForLog 把请求 payload 中的敏感字段替换为占位符后序列化。
func sanitizeApplePayloadForLog(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "{}"
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "<invalid-json>"
	}
	var safe bytes.Buffer
	encoder := json.NewEncoder(&safe)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(redactAppleSensitiveFields(value)); err != nil {
		return "<marshal-failed>"
	}
	return strings.TrimSpace(safe.String())
}

// redactAppleSensitiveFields 递归脱敏 map/slice 中的敏感字段。
func redactAppleSensitiveFields(value any) any {
	switch node := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for key, item := range node {
			if isAppleSensitiveLogField(key) {
				out[key] = "<redacted>"
				continue
			}
			out[key] = redactAppleSensitiveFields(item)
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, item := range node {
			out[i] = redactAppleSensitiveFields(item)
		}
		return out
	default:
		return value
	}
}

// isAppleSensitiveLogField 判断日志字段名是否需要脱敏。
func isAppleSensitiveLogField(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(key, "_", ""))
	switch normalized {
	case "accountinfo", "secret", "token", "privatekey", "clientsecret", "password", "accesstoken", "refreshtoken", "authorization":
		return true
	default:
		return strings.Contains(normalized, "privatekey") ||
			strings.Contains(normalized, "secret") ||
			strings.Contains(normalized, "token")
	}
}

// Handle 实现 contract.Handler:
//  1. 公司身份强校验;
//  2. 凭证 CRUD 方法直接分发(配置期, 私钥只在此类请求里由 admin 写入本机);
//  3. 其它运行期方法按 AccountRef 从本机 CredentialStore 加载完整凭证, 注入本地适配器。
//
// 中心请求永不含 accountInfo —— 凭证绝不跨网落到中心日志或内存。
// 迭代4：物理机全部 Apple 请求走零中心依赖的 appleclient 纯包（直连 Apple），
// 不再需要给 ctx 打直连标志；中心服务不经此入口，行为不变。
func (d *Dispatcher) Handle(ctx context.Context, req *appleapi.Request) (*appleapi.Response, error) {
	// 每次请求先记录接口与参数；敏感字段在 helper 中统一脱敏。
	logAppleInvokeRequest(req)
	if rejection := contract.ValidateCompany(req, d.companyId); rejection != nil {
		return rejection, nil
	}
	p, err := contract.DecodePayload(req)
	if err != nil {
		return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", ""), nil
	}
	// 配置期: 凭证 CRUD 不加载凭证(写入方法本身就携带凭证)
	if isCredentialMethod(req.Method) {
		return d.dispatch(ctx, req.Method, "", req.AccountRef, p), nil
	}
	// 运行期凭证定位只按中心传来的 AccountRef：StoreKit/ASC 私钥属于开发者账号，
	// 本机键为 (companyId, purpose, developerAccountId)，不做按 appid 的兜底构造。
	ref := req.AccountRef
	// 运行期: 按 AccountRef 从本机加载凭证。归因(GetAttributionInfo)不需要账号凭证。
	accountInfo := ""
	if req.Method != consts.MethodGetAttributionInfo {
		accountInfo, err = d.loadCredentials(ctx, ref)
		if err != nil {
			// 账号发现类方法(配置期)允许退回内联凭证: 后台新建账号时本地尚未写入凭证。
			if contract.AllowsInlineCredentialFallback(req.Method) && strings.TrimSpace(p.AccountInfo) != "" {
				accountInfo = p.AccountInfo
			} else {
				return contract.Fail(consts.ErrAuthExpired, err.Error(), "apple", "", ""), nil
			}
		}
	}
	return d.dispatch(ctx, req.Method, accountInfo, ref, p), nil
}

// loadCredentials 按 AccountRef 从本机凭证存储加载完整凭证。
// 中心请求只带非敏感标识, 私钥全程不离开物理服务器。
func (d *Dispatcher) loadCredentials(ctx context.Context, ref *appleapi.AccountRef) (string, error) {
	if d.credentials == nil {
		return "", fmt.Errorf("agent: credential store not configured")
	}
	if ref == nil || contract.LocalKey(ref, d.companyId) == "" {
		return "", fmt.Errorf("agent: account ref is required for credential lookup")
	}
	return d.credentials.Get(ctx, d.companyId, ref)
}

// isCredentialMethod 判断是否为凭证 CRUD(配置期)方法。
func isCredentialMethod(method contract.Method) bool {
	switch method {
	case consts.MethodPutAccount, consts.MethodGetAccount, consts.MethodDeleteAccount, consts.MethodListAccounts,
		consts.MethodPutAgentKey:
		return true
	default:
		return false
	}
}

// dispatch 用 switch 按方法名路由。每个分支调用本地适配器并把结果编码为响应信封;
// 错误统一转成 contract.Fail 以保留 AdPlatformError 的码与原文。
func (d *Dispatcher) dispatch(ctx context.Context, method contract.Method, accountInfo string, ref *appleapi.AccountRef, p *appleapi.Payload) *appleapi.Response {
	// 记录原始请求的回调: 仅在 RecordRaw 时构造, 供回传
	var records []appleapi.RawRecord
	recorder := func(_ context.Context, r adapter.RawRequestRecord) {
		records = append(records, appleapi.RawRecord{
			RequestType: r.RequestType, Method: r.Method, URL: r.URL,
			RequestBody: r.RequestBody, ResponseStatus: r.ResponseStatus,
			ResponseHeaders: r.ResponseHeaders, ResponseBody: r.ResponseBody,
			Error: r.Error, StartDate: r.StartDate, EndDate: r.EndDate,
			CountryOrRegion: r.CountryOrRegion,
		})
	}
	withRecords := func(resp *appleapi.Response) *appleapi.Response {
		if len(records) > 0 {
			resp.RawRecords = records
		}
		return resp
	}
	asFail := func(err error) *appleapi.Response {
		if e, ok := err.(*adapter.AdPlatformError); ok {
			return contract.Fail(e.Code, e.Message, e.Platform, e.RawCode, e.RawMessage)
		}
		return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
	}
	encode := func(v any) *appleapi.Response {
		raw, err := contract.Marshal(v)
		if err != nil {
			return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
		}
		return contract.OK(raw)
	}

	// 把带回调的 ListOptions 注入: 从 payload.Opts 解码, 并按 RecordRaw 挂回调
	decodeListOpts := func() adapter.ListOptions {
		var opts adapter.ListOptions
		_ = contract.Unmarshal(p.Opts, &opts)
		if p.RecordRaw {
			opts.RawRequestRecorder = recorder
		}
		return opts
	}
	decodeCostOpts := func() adapter.CostFetchOptions {
		var opts adapter.CostFetchOptions
		_ = contract.Unmarshal(p.Opts, &opts)
		return opts
	}
	decodeChartOpts := func() adapter.CampaignChartFetchOptions {
		var opts adapter.CampaignChartFetchOptions
		_ = contract.Unmarshal(p.Opts, &opts)
		return opts
	}
	decodeReq := func(out any) error { return contract.Unmarshal(p.Req, out) }

	switch method {
	// --- Campaigns ---
	case consts.MethodListCampaigns:
		var v *adapter.ListResult[adapter.Campaign]
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.ListCampaigns(ctx, accountInfo, decodeListOpts())
		} else {
			v, err = d.ads.ListCampaigns(ctx, accountInfo, d.companyId, decodeListOpts())
		}
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))
	case consts.MethodGetCampaign:
		var v *adapter.Campaign
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.GetCampaign(ctx, accountInfo, p.CampaignId)
		} else {
			v, err = d.ads.GetCampaign(ctx, accountInfo, d.companyId, p.CampaignId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateCampaign:
		var r adapter.CreateCampaignReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Campaign
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateCampaign(ctx, accountInfo, r)
		} else {
			v, err = d.ads.CreateCampaign(ctx, accountInfo, d.companyId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodUpdateCampaign:
		var r adapter.UpdateCampaignReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Campaign
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.UpdateCampaign(ctx, accountInfo, p.CampaignId, r)
		} else {
			v, err = d.ads.UpdateCampaign(ctx, accountInfo, d.companyId, p.CampaignId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodPauseCampaign:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.PauseCampaign(ctx, accountInfo, p.CampaignId)
		} else {
			err = d.ads.PauseCampaign(ctx, accountInfo, d.companyId, p.CampaignId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodResumeCampaign:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.ResumeCampaign(ctx, accountInfo, p.CampaignId)
		} else {
			err = d.ads.ResumeCampaign(ctx, accountInfo, d.companyId, p.CampaignId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodDeleteCampaign:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.DeleteCampaign(ctx, accountInfo, p.CampaignId)
		} else {
			err = d.ads.DeleteCampaign(ctx, accountInfo, d.companyId, p.CampaignId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)

	// --- AdGroups ---
	case consts.MethodListAdGroups:
		// 迭代4：纯包已含 IncludeAdGroupReportingMeta 千展费用增强，物理机优先走纯包；为空回退旧适配器。
		var v *adapter.ListResult[adapter.AdGroup]
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.ListAdGroups(ctx, accountInfo, p.CampaignId, decodeListOpts())
		} else {
			v, err = d.ads.ListAdGroups(ctx, accountInfo, d.companyId, p.CampaignId, decodeListOpts())
		}
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))
	case consts.MethodGetAdGroup:
		var v *adapter.AdGroup
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.GetAdGroup(ctx, accountInfo, p.AdGroupId)
		} else {
			v, err = d.ads.GetAdGroup(ctx, accountInfo, d.companyId, p.AdGroupId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateAdGroup:
		var r adapter.CreateAdGroupReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.AdGroup
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateAdGroup(ctx, accountInfo, p.CampaignId, r)
		} else {
			v, err = d.ads.CreateAdGroup(ctx, accountInfo, d.companyId, p.CampaignId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodUpdateAdGroup:
		var r adapter.UpdateAdGroupReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.AdGroup
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.UpdateAdGroup(ctx, accountInfo, p.AdGroupId, r)
		} else {
			v, err = d.ads.UpdateAdGroup(ctx, accountInfo, d.companyId, p.AdGroupId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodPauseAdGroup:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.PauseAdGroup(ctx, accountInfo, p.AdGroupId)
		} else {
			err = d.ads.PauseAdGroup(ctx, accountInfo, d.companyId, p.AdGroupId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodResumeAdGroup:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.ResumeAdGroup(ctx, accountInfo, p.AdGroupId)
		} else {
			err = d.ads.ResumeAdGroup(ctx, accountInfo, d.companyId, p.AdGroupId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodDeleteAdGroup:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.DeleteAdGroup(ctx, accountInfo, p.AdGroupId)
		} else {
			err = d.ads.DeleteAdGroup(ctx, accountInfo, d.companyId, p.AdGroupId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)

	// --- Ads ---
	case consts.MethodListAds:
		var v *adapter.ListResult[adapter.Ad]
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.ListAds(ctx, accountInfo, p.AdGroupId, decodeListOpts())
		} else {
			v, err = d.ads.ListAds(ctx, accountInfo, d.companyId, p.AdGroupId, decodeListOpts())
		}
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))
	case consts.MethodGetAd:
		var v *adapter.Ad
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.GetAd(ctx, accountInfo, p.AdId)
		} else {
			v, err = d.ads.GetAd(ctx, accountInfo, d.companyId, p.AdId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateAd:
		var r adapter.CreateAdReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Ad
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateAd(ctx, accountInfo, p.AdGroupId, r)
		} else {
			v, err = d.ads.CreateAd(ctx, accountInfo, d.companyId, p.AdGroupId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodUpdateAd:
		var r adapter.UpdateAdReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Ad
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.UpdateAd(ctx, accountInfo, p.AdId, r)
		} else {
			v, err = d.ads.UpdateAd(ctx, accountInfo, d.companyId, p.AdId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodPauseAd:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.PauseAd(ctx, accountInfo, p.AdId)
		} else {
			err = d.ads.PauseAd(ctx, accountInfo, d.companyId, p.AdId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodResumeAd:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.ResumeAd(ctx, accountInfo, p.AdId)
		} else {
			err = d.ads.ResumeAd(ctx, accountInfo, d.companyId, p.AdId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodDeleteAd:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.DeleteAd(ctx, accountInfo, p.AdId)
		} else {
			err = d.ads.DeleteAd(ctx, accountInfo, d.companyId, p.AdId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)

	// --- Keywords ---
	case consts.MethodListKeywords:
		var v *adapter.ListResult[adapter.Keyword]
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.ListKeywords(ctx, accountInfo, p.CampaignId, p.AdGroupId, decodeListOpts())
		} else {
			v, err = d.ads.ListKeywords(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, decodeListOpts())
		}
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))
	case consts.MethodGetKeyword:
		var v *adapter.Keyword
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.GetKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			v, err = d.ads.GetKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateKeyword:
		var r adapter.CreateKeywordReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Keyword
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, r)
		} else {
			v, err = d.ads.CreateKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodUpdateKeyword:
		var r adapter.UpdateKeywordReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Keyword
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.UpdateKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId, r)
		} else {
			v, err = d.ads.UpdateKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodPauseKeyword:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.PauseKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			err = d.ads.PauseKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodResumeKeyword:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.ResumeKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			err = d.ads.ResumeKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodDeleteKeyword:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.DeleteKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			err = d.ads.DeleteKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)

	// --- Cost（迭代4：物理机优先走零中心依赖的 appleclient，未注入回退旧适配器）---
	case consts.MethodFetchCostData:
		var v []*adapter.CostRecord
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.FetchCostData(ctx, accountInfo, p.StartDate, p.EndDate, p.Timezone, decodeCostOpts())
		} else {
			v, err = d.ads.FetchCostData(ctx, accountInfo, d.companyId, p.StartDate, p.EndDate, p.Timezone, decodeCostOpts())
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodFetchCostDataWithRaw:
		var v []*adapter.CostReport
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.FetchCostDataWithRaw(ctx, accountInfo, p.StartDate, p.EndDate, p.Timezone, decodeCostOpts())
		} else {
			f, ok := d.ads.(adapter.CostDataRawFetcher)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "FetchCostDataWithRaw not supported", "apple", "", "")
			}
			v, err = f.FetchCostDataWithRaw(ctx, accountInfo, d.companyId, p.StartDate, p.EndDate, p.Timezone, decodeCostOpts())
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodFetchCampaignChartData:
		var v []*adapter.CampaignChartRecord
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.FetchCampaignChartData(ctx, accountInfo, p.StartDate, p.EndDate, p.Timezone, decodeChartOpts())
		} else {
			f, ok := d.ads.(adapter.CampaignChartDataFetcher)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "FetchCampaignChartData not supported", "apple", "", "")
			}
			v, err = f.FetchCampaignChartData(ctx, accountInfo, d.companyId, p.StartDate, p.EndDate, p.Timezone, decodeChartOpts())
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)

	// --- Apple Ads 扩展能力: 用可选接口断言, 未实现返回 NotSupported ---
	case consts.MethodListAppleAdAccounts:
		// 迭代1：物理机优先走零中心依赖的 appleclient 纯包，未注入时回退旧适配器。
		if d.appleClient != nil {
			v, err := d.appleClient.ListAppleAdAccounts(ctx, accountInfo, d.companyId)
			if err != nil {
				return asFail(err)
			}
			return encode(v)
		}
		f, ok := d.ads.(adapter.AppleAdAccountLister)
		if !ok {
			return contract.Fail(consts.ErrNotSupported, "ListAppleAdAccounts not supported", "apple", "", "")
		}
		v, err := f.ListAppleAdAccounts(ctx, accountInfo, d.companyId)
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodGetAdAccountPaymentModel:
		if d.appleClient != nil {
			v, err := d.appleClient.GetAdAccountPaymentModel(ctx, accountInfo, d.companyId, p.AdAccountId)
			if err != nil {
				return asFail(err)
			}
			return encode(v)
		}
		f, ok := d.ads.(adapter.AppleAdsAdAccountPaymentModelResolver)
		if !ok {
			return contract.Fail(consts.ErrNotSupported, "GetAdAccountPaymentModel not supported", "apple", "", "")
		}
		v, err := f.GetAdAccountPaymentModel(ctx, accountInfo, d.companyId, p.AdAccountId)
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodListSharedBudgets:
		if d.appleClient != nil {
			v, err := d.appleClient.ListSharedBudgets(ctx, accountInfo, d.companyId, p.AdAccountId)
			if err != nil {
				return asFail(err)
			}
			return encode(v)
		}
		f, ok := d.ads.(adapter.AppleAdsSharedBudgetLister)
		if !ok {
			return contract.Fail(consts.ErrNotSupported, "ListSharedBudgets not supported", "apple", "", "")
		}
		v, err := f.ListSharedBudgets(ctx, accountInfo, d.companyId, p.AdAccountId)
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodResolveOrganizationTZ:
		// 中心已拿到 ACL 时随请求透传, 物理机直接复用, 不再重复请求 /v1/acls。
		var acl []*adapter.AppleAdAccountOption
		if len(p.AdAccountACL) > 0 {
			if err := contract.Unmarshal(p.AdAccountACL, &acl); err != nil {
				return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
			}
		}
		if d.appleClient != nil {
			var v string
			var err error
			if len(acl) > 0 {
				v, err = d.appleClient.ResolveOrganizationTimezoneWithACL(ctx, accountInfo, d.companyId, acl)
			} else {
				v, err = d.appleClient.ResolveOrganizationTimezone(ctx, accountInfo, d.companyId)
			}
			if err != nil {
				return asFail(err)
			}
			return encode(v)
		}
		if d.tzResolver == nil {
			return contract.Fail(consts.ErrNotSupported, "ResolveOrganizationTimezone not supported", "apple", "", "")
		}
		var v string
		var err error
		if resolver, ok := d.tzResolver.(OrganizationTimezoneResolverWithACL); ok && len(acl) > 0 {
			v, err = resolver.ResolveOrganizationTimezoneWithACL(ctx, accountInfo, d.companyId, acl)
		} else {
			v, err = d.tzResolver.ResolveOrganizationTimezone(ctx, accountInfo, d.companyId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateKeywords:
		var reqs []adapter.CreateKeywordReq
		if err := contract.Unmarshal(p.Reqs, &reqs); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v []*adapter.Keyword
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateKeywords(ctx, accountInfo, p.CampaignId, p.AdGroupId, reqs)
		} else {
			f, ok := d.ads.(adapter.BatchKeywordCreator)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "CreateKeywords not supported", "apple", "", "")
			}
			v, err = f.CreateKeywords(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, reqs)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateNegativeKeywords:
		var reqs []adapter.CreateKeywordReq
		if err := contract.Unmarshal(p.Reqs, &reqs); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v []*adapter.Keyword
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateNegativeKeywords(ctx, accountInfo, p.CampaignId, p.AdGroupId, reqs)
		} else {
			f, ok := d.ads.(adapter.BatchNegativeKeywordCreator)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "CreateNegativeKeywords not supported", "apple", "", "")
			}
			v, err = f.CreateNegativeKeywords(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, reqs)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodCreateAppleCreative:
		var v *adapter.AppleCreative
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.CreateAppleCreative(ctx, accountInfo, p.AdamId, p.Name, p.CreativeType, p.ProductPageId)
		} else {
			f, ok := d.ads.(adapter.AppleCreativeCreator)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "CreateAppleCreative not supported", "apple", "", "")
			}
			v, err = f.CreateAppleCreative(ctx, accountInfo, d.companyId, p.AdamId, p.Name, p.CreativeType, p.ProductPageId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodFindAppleCreative:
		var v *adapter.AppleCreative
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.FindAppleCreative(ctx, accountInfo, p.AdamId, p.CreativeType, p.ProductPageId)
		} else {
			f, ok := d.ads.(adapter.AppleCreativeFinder)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "FindAppleCreative not supported", "apple", "", "")
			}
			v, err = f.FindAppleCreative(ctx, accountInfo, d.companyId, p.AdamId, p.CreativeType, p.ProductPageId)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodUpdateKeywordStatuses:
		var updates []adapter.KeywordStatusUpdate
		if err := contract.Unmarshal(p.Updates, &updates); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var err error
		if d.appleClient != nil {
			err = d.appleClient.UpdateKeywordStatuses(ctx, accountInfo, p.CampaignId, p.AdGroupId, updates)
		} else {
			f, ok := d.ads.(adapter.BatchKeywordStatusUpdater)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "UpdateKeywordStatuses not supported", "apple", "", "")
			}
			err = f.UpdateKeywordStatuses(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, updates)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodUpdateKeywordBids:
		var updates []adapter.KeywordBidUpdate
		if err := contract.Unmarshal(p.Updates, &updates); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var err error
		if d.appleClient != nil {
			err = d.appleClient.UpdateKeywordBids(ctx, accountInfo, p.CampaignId, p.AdGroupId, updates)
		} else {
			f, ok := d.ads.(adapter.BatchKeywordBidUpdater)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "UpdateKeywordBids not supported", "apple", "", "")
			}
			err = f.UpdateKeywordBids(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, updates)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodUpdateNegativeKeyword:
		var r adapter.UpdateKeywordReq
		if err := decodeReq(&r); err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		var v *adapter.Keyword
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.UpdateNegativeKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId, r)
		} else {
			f, ok := d.ads.(adapter.NegativeKeywordUpdater)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "UpdateNegativeKeyword not supported", "apple", "", "")
			}
			v, err = f.UpdateNegativeKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId, r)
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)
	case consts.MethodPauseNegativeKeyword:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.PauseNegativeKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			f, ok := d.ads.(adapter.NegativeKeywordUpdater)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "PauseNegativeKeyword not supported", "apple", "", "")
			}
			err = f.PauseNegativeKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodResumeNegativeKeyword:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.ResumeNegativeKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			f, ok := d.ads.(adapter.NegativeKeywordUpdater)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "ResumeNegativeKeyword not supported", "apple", "", "")
			}
			err = f.ResumeNegativeKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodDeleteNegativeKeyword:
		var err error
		if d.appleClient != nil {
			err = d.appleClient.DeleteNegativeKeyword(ctx, accountInfo, p.CampaignId, p.AdGroupId, p.KeywordId)
		} else {
			f, ok := d.ads.(adapter.NegativeKeywordUpdater)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "DeleteNegativeKeyword not supported", "apple", "", "")
			}
			err = f.DeleteNegativeKeyword(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, p.KeywordId)
		}
		if err != nil {
			return asFail(err)
		}
		return contract.OK(nil)
	case consts.MethodListCampaignNegativeKwds:
		var v *adapter.ListResult[adapter.Keyword]
		var err error
		if d.appleClient != nil {
			v, err = d.appleClient.ListCampaignNegativeKeywords(ctx, accountInfo, p.CampaignId, decodeListOpts())
		} else {
			f, ok := d.ads.(adapter.CampaignNegativeKeywordLister)
			if !ok {
				return contract.Fail(consts.ErrNotSupported, "ListCampaignNegativeKeywords not supported", "apple", "", "")
			}
			v, err = f.ListCampaignNegativeKeywords(ctx, accountInfo, d.companyId, p.CampaignId, decodeListOpts())
		}
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))
	case consts.MethodListSearchTerms:
		if d.searchTerms == nil {
			return contract.Fail(consts.ErrNotSupported, "ListSearchTerms not supported", "apple", "", "")
		}
		v, err := d.searchTerms.ListSearchTerms(ctx, accountInfo, d.companyId, p.CampaignId, p.AdGroupId, decodeListOpts())
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))
	case consts.MethodListCampaignSearchTerms:
		if d.searchTerms == nil {
			return contract.Fail(consts.ErrNotSupported, "ListCampaignSearchTerms not supported", "apple", "", "")
		}
		v, err := d.searchTerms.ListCampaignSearchTerms(ctx, accountInfo, d.companyId, p.CampaignId, decodeListOpts())
		if err != nil {
			return withRecords(asFail(err))
		}
		return withRecords(encode(v))

	// --- AdServices 归因（迭代4：物理机优先走零中心依赖的 appleclient）---
	case consts.MethodGetAttributionInfo:
		var info *appleapi.AppleAttributionInfoResponse
		var raw string
		var err error
		if d.attribution != nil {
			info, raw, err = d.attribution(ctx, p.Token)
		} else if d.appleClient != nil {
			info, raw, err = d.appleClient.GetAttributionInfo(ctx, p.Token)
		} else {
			if d.appleServer == nil {
				return contract.Fail(consts.ErrNotSupported, "GetAttributionInfo not supported", "apple", "", "")
			}
			info, raw, err = d.appleServer.GetAttributionInfo(ctx, p.Token, d.companyId)
		}
		if err != nil {
			return asFail(err)
		}
		rawInfo, _ := json.Marshal(info)
		return encode(appleapi.AttributionResult{Info: rawInfo, Raw: raw})

	// --- StoreKit 订阅状态（迭代4：物理机走 appleclient 纯包，凭证本机加载）---
	case consts.MethodGetAllSubscriptionStatuses:
		// 凭证必须由本机 CredentialStore 提供；不再调用本地 sAppleServer（它会查中心库）。
		if strings.TrimSpace(accountInfo) == "" {
			return contract.Fail(consts.ErrAuthExpired, "storekit credential is not configured on this agent", "apple", "", "")
		}
		cfg, err := appleclient.ParseStoreKitAccountConfig(accountInfo)
		if err != nil {
			return contract.Fail(consts.ErrInvalidParam, err.Error(), "apple", "", "")
		}
		// bundle_id 原实现来自中心 apps 表；优先用中心传来的非敏感标识覆盖。
		if bundleId := strings.TrimSpace(p.BundleId); bundleId != "" {
			cfg.BundleID = bundleId
		}
		var v *appleapi.AppleSubscriptionStatusResult
		if d.storeKit != nil {
			v, err = d.storeKit(ctx, cfg, p.TransactionId, p.Environment)
		} else if d.appleClient != nil {
			v, err = d.appleClient.GetAllSubscriptionStatuses(ctx, cfg, p.TransactionId, p.Environment)
		} else {
			return contract.Fail(consts.ErrNotSupported, "GetAllSubscriptionStatuses not supported", "apple", "", "")
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)

	// --- App Store Connect 自定产品页面（迭代4：物理机走 appleclient 纯包）---
	case consts.MethodListAppleCustomProductPages:
		// 私钥必须由本机 CredentialStore 提供；凭证缺失直接失败，不回退中心库。
		if strings.TrimSpace(accountInfo) == "" {
			return contract.Fail(consts.ErrAuthExpired, "app store connect credential is not configured on this agent", "apple", "", "")
		}
		var v *appleapi.AdsAppleCustomProductPageListRes
		var err error
		if d.productPages != nil {
			v, err = d.productPages(ctx, accountInfo, p.AppId, p.ProductPageId)
		} else if d.appleClient != nil {
			v, err = d.appleClient.ListCustomProductPages(ctx, accountInfo, p.AppId, p.ProductPageId)
		} else {
			return contract.Fail(consts.ErrNotSupported, "ListAppleCustomProductPages not supported", "apple", "", "")
		}
		if err != nil {
			return asFail(err)
		}
		return encode(v)

	// --- App Store Connect 应用历史版本（物理机走 appleclient 纯包）---
	case consts.MethodListAppStoreVersions:
		// 私钥必须由本机 CredentialStore 提供；凭证缺失直接失败，不回退中心库。
		if strings.TrimSpace(accountInfo) == "" {
			return contract.Fail(consts.ErrAuthExpired, "app store connect credential is not configured on this agent", "apple", "", "")
		}
		if d.appleClient == nil {
			return contract.Fail(consts.ErrNotSupported, "ListAppStoreVersions not supported", "apple", "", "")
		}
		v, err := d.appleClient.ListAppStoreVersions(ctx, accountInfo, p.AppId)
		if err != nil {
			return asFail(err)
		}
		return encode(v)

	// --- 凭证 CRUD(配置期): admin 调用 proxy-svc 在本机读写凭证 ---
	case consts.MethodPutAccount:
		if d.credentials == nil {
			return contract.Fail(consts.ErrInternal, "credential store not configured", "apple", "", "")
		}
		if strings.TrimSpace(p.AccountInfo) == "" {
			return contract.Fail(consts.ErrInvalidParam, "account_info is required for PutAccount", "apple", "", "")
		}
		if ref == nil {
			return contract.Fail(consts.ErrInvalidParam, "account_ref is required for PutAccount", "apple", "", "")
		}
		if err := d.credentials.Put(ctx, d.companyId, ref, p.AccountInfo); err != nil {
			return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
		}
		return contract.OK(nil)
	case consts.MethodGetAccount:
		if d.credentials == nil {
			return contract.Fail(consts.ErrInternal, "credential store not configured", "apple", "", "")
		}
		if ref == nil {
			return contract.Fail(consts.ErrInvalidParam, "account_ref is required for GetAccount", "apple", "", "")
		}
		// 只返回非敏感摘要, 绝不回传私钥
		list, err := d.credentials.List(ctx, d.companyId)
		if err != nil {
			return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
		}
		for _, item := range list {
			if item != nil && item.Ref != nil && contract.LocalKey(item.Ref, d.companyId) == contract.LocalKey(ref, d.companyId) {
				return encode(item)
			}
		}
		return contract.Fail(consts.ErrNotFound, "credential not found", "apple", "", "")
	case consts.MethodDeleteAccount:
		if d.credentials == nil {
			return contract.Fail(consts.ErrInternal, "credential store not configured", "apple", "", "")
		}
		if ref == nil {
			return contract.Fail(consts.ErrInvalidParam, "account_ref is required for DeleteAccount", "apple", "", "")
		}
		if err := d.credentials.Delete(ctx, d.companyId, ref); err != nil {
			return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
		}
		return contract.OK(nil)
	case consts.MethodListAccounts:
		if d.credentials == nil {
			return contract.Fail(consts.ErrInternal, "credential store not configured", "apple", "", "")
		}
		list, err := d.credentials.List(ctx, d.companyId)
		if err != nil {
			return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
		}
		return encode(list)

	case consts.MethodPutAgentKey:
		if d.agentKeys == nil {
			return contract.Fail(consts.ErrInternal, "agent key store not configured", "apple", "", "")
		}
		if strings.TrimSpace(p.KeyId) == "" || strings.TrimSpace(p.Secret) == "" {
			return contract.Fail(consts.ErrInvalidParam, "key_id and secret are required for PutAgentKey", "apple", "", "")
		}
		if err := d.agentKeys.Put(ctx, d.companyId, p.KeyId, p.Secret); err != nil {
			return contract.Fail(consts.ErrInternal, err.Error(), "apple", "", "")
		}
		return contract.OK(nil)

	default:
		return contract.Fail(consts.ErrNotSupported, "unknown method: "+string(method), "apple", "", "")
	}
}
