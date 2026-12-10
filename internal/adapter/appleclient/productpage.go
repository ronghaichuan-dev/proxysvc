package appleclient

// 迭代4：App Store Connect 自定产品页面查询平移到零中心依赖的纯包。
// 凭证由调用方以 JSON 字符串传入（issuer_id/key_id/private_key），私钥只在本机内存中签发 JWT，
// HTTP 走标准库直连，不读取中心数据库或 gf 配置中心。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
)

// appleASCHTTPGet 用标准库客户端执行一次带 JWT 的 GET，返回状态码与响应体。
func appleASCHTTPGet(ctx context.Context, client *http.Client, endpoint, token string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set(consts.AppleStoreKitHeaderAuthorization, consts.AppleStoreKitAuthorizationType+" "+token)
	req.Header.Set("Accept", consts.AppleAppStoreConnectAccept)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

// ListCustomProductPages 查询App Store Connect自定产品页面；传入 productPageID 时展开该页面素材。
// 凭证由调用方从本机 CredentialStore 加载后传入，私钥只在本机内存中使用。
func (c *Client) ListCustomProductPages(ctx context.Context, accountInfo, appID, productPageID string) (*appleapi.AdsAppleCustomProductPageListRes, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, fmt.Errorf("应用不能为空")
	}
	cfg, err := parseAppleASCAccountConfig(accountInfo)
	if err != nil {
		return nil, err
	}
	token, err := buildAppleASCJWT(cfg)
	if err != nil {
		return nil, fmt.Errorf("生成App Store Connect令牌失败: %w", err)
	}
	client := newDirectHTTPClient(time.Duration(consts.AppleAppStoreConnectRequestTimeoutSeconds) * time.Second)
	pagesPath := fmt.Sprintf(consts.AppleAppStoreConnectCustomProductPagesPathFormat, url.PathEscape(appID))
	pages, _, err := fetchAppleASCResources(ctx, client, token, appleASCURL(pagesPath, nil))
	if err != nil {
		return nil, fmt.Errorf("查询App Store Connect自定产品页面失败: %w", err)
	}
	items := make([]*appleapi.AdsAppleCustomProductPageItem, 0, len(pages))
	selectedID := strings.TrimSpace(productPageID)
	var selected *appleapi.AdsAppleCustomProductPageItem
	for _, page := range pages {
		item := mapAppleCustomProductPage(page)
		items = append(items, item)
		if selectedID != "" && page.Id == selectedID {
			selected = item
		}
	}
	if selectedID == "" {
		return &appleapi.AdsAppleCustomProductPageListRes{List: items, Total: len(items)}, nil
	}
	if selected == nil {
		return nil, fmt.Errorf("自定产品页面不存在或不属于当前应用")
	}
	if err := loadAppleCustomProductPageAssets(ctx, client, token, selected); err != nil {
		return nil, err
	}
	return &appleapi.AdsAppleCustomProductPageListRes{List: items, Total: len(items), Selected: selected}, nil
}

type appleASCResource struct {
	Type          string                          `json:"type"`
	Id            string                          `json:"id"`
	Attributes    map[string]any                  `json:"attributes"`
	Relationships map[string]appleASCRelationship `json:"relationships"`
}

type appleASCRelationship struct {
	Data json.RawMessage `json:"data"`
}

type appleASCListResponse struct {
	Data     []appleASCResource `json:"data"`
	Included []appleASCResource `json:"included"`
	Links    struct {
		Next string `json:"next"`
	} `json:"links"`
}

type appleASCAccountConfig struct {
	IssuerID   string
	KeyID      string
	PrivateKey string
}

func parseAppleASCAccountConfig(raw string) (appleASCAccountConfig, error) {
	var info map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &info); err != nil {
		return appleASCAccountConfig{}, fmt.Errorf("解析Apple开发者账号配置失败: %w", err)
	}
	// 本次调整：自定产品页面查询改用 App Store Connect API 配置，避免复用订阅状态查询密钥。
	configInfo := info
	if config, ok := info[consts.AppleAccountInfoKeyAppStoreConnect].(map[string]any); ok {
		configInfo = config
	}
	config := appleASCAccountConfig{
		IssuerID:   appleASCInfoString(configInfo, consts.AppleAccountInfoKeyIssuerId, consts.AppleAccountInfoKeyIssuerID),
		KeyID:      appleASCInfoString(configInfo, consts.AppleAccountInfoKeyKeyId, consts.AppleAccountInfoKeyKeyID),
		PrivateKey: normalizeApplePrivateKeyPEM(appleASCInfoString(configInfo, consts.AppleAccountInfoKeyPrivateKey, consts.AppleAccountInfoKeyPrivateKeyCamel)),
	}
	if config.IssuerID == "" || config.KeyID == "" || config.PrivateKey == "" {
		return appleASCAccountConfig{}, fmt.Errorf("Apple开发者账号缺少App Store Connect API配置: issuer_id、key_id或private_key")
	}
	return config, nil
}

// appleASCInfoString 按候选键读取账号配置字符串，统一处理数字和空值。
func appleASCInfoString(info map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := info[key]; ok {
			result := strings.TrimSpace(fmt.Sprint(value))
			if result != "" && result != "<nil>" {
				return result
			}
		}
	}
	return ""
}

// buildAppleASCJWT 生成访问 App Store Connect API 的短时 ES256 JWT。
func buildAppleASCJWT(config appleASCAccountConfig) (string, error) {
	privateKey, err := parseAppleECPrivateKeyPEM(config.PrivateKey)
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": config.IssuerID,
		"iat": now,
		// 本次调整：按 App Store Connect API 官方令牌有效期限制使用 20 分钟。
		"exp": now + consts.AppleAppStoreConnectJWTExpireSeconds,
		"aud": consts.AppleStoreKitJWTAudience,
	})
	token.Header["kid"] = config.KeyID
	token.Header["typ"] = consts.AppleStoreKitJWTType
	return token.SignedString(privateKey)
}

// appleASCURL 构造 App Store Connect API 地址，并统一补充分页大小。
func appleASCURL(path string, query url.Values) string {
	values := url.Values{}
	for key, items := range query {
		for _, item := range items {
			values.Add(key, item)
		}
	}
	if values.Get("limit") == "" {
		values.Set("limit", strconv.Itoa(consts.AppleAppStoreConnectPageLimit))
	}
	return consts.AppleAppStoreConnectBaseURL + path + "?" + values.Encode()
}

// fetchAppleASCResources 请求 App Store Connect JSON:API 资源并跟随 next 链接获取完整列表。
func fetchAppleASCResources(ctx context.Context, client *http.Client, token string, endpoint string) ([]appleASCResource, []appleASCResource, error) {
	data := make([]appleASCResource, 0)
	included := make([]appleASCResource, 0)
	for strings.TrimSpace(endpoint) != "" {
		statusCode, responseBody, err := appleASCHTTPGet(ctx, client, endpoint, token)
		if err != nil {
			return nil, nil, err
		}
		if statusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("App Store Connect请求失败 status=%d response=%s", statusCode, string(responseBody))
		}
		var payload appleASCListResponse
		if err := json.Unmarshal(responseBody, &payload); err != nil {
			return nil, nil, fmt.Errorf("解析App Store Connect响应失败: %w", err)
		}
		data = append(data, payload.Data...)
		included = append(included, payload.Included...)
		nextEndpoint := strings.TrimSpace(payload.Links.Next)
		if nextEndpoint == "" {
			break
		}
		// 本次调整：Apple 响应中的 next 链接属于外部可控数据，必须校验协议与 host，
		// 避免跟随伪造链接造成 SSRF（迁移到公司 agent 后同样要保留该防护）。
		if !isAllowedAppleASCEndpoint(nextEndpoint) {
			return nil, nil, fmt.Errorf("App Store Connect 返回非法的分页链接，已拒绝请求: %s", nextEndpoint)
		}
		endpoint = nextEndpoint
	}
	return data, included, nil
}

// isAllowedAppleASCEndpoint 校验 App Store Connect 分页链接只允许 https 与官方 API 域名。
func isAllowedAppleASCEndpoint(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return false
	}
	allowedHost, err := url.Parse(consts.AppleAppStoreConnectBaseURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Host, allowedHost.Host)
}

// mapAppleCustomProductPage 将 App Store Connect 页面资源转换成管理端选项。
func mapAppleCustomProductPage(resource appleASCResource) *appleapi.AdsAppleCustomProductPageItem {
	return &appleapi.AdsAppleCustomProductPageItem{
		Id:      strings.TrimSpace(resource.Id),
		Name:    appleASCAttributeString(resource.Attributes, "name"),
		State:   appleASCAttributeString(resource.Attributes, "state"),
		Visible: appleASCAttributeBool(resource.Attributes, "visible"),
	}
}

// loadAppleCustomProductPageAssets 加载选中页面的最新版本、本地化以及截图和预览素材。
func loadAppleCustomProductPageAssets(ctx context.Context, client *http.Client, token string, page *appleapi.AdsAppleCustomProductPageItem) error {
	versionPath := fmt.Sprintf(consts.AppleAppStoreConnectCustomProductPageVersionsPathFormat, url.PathEscape(page.Id))
	versionQuery := url.Values{}
	versionQuery.Set("include", "appCustomProductPageLocalizations")
	versions, included, err := fetchAppleASCResources(ctx, client, token, appleASCURL(versionPath, versionQuery))
	if err != nil {
		return fmt.Errorf("查询自定产品页面版本失败: %w", err)
	}
	version := latestAppleASCResource(versions)
	if version.Id == "" {
		return nil
	}
	page.Version = appleASCAttributeString(version.Attributes, "version")
	page.VersionState = appleASCAttributeString(version.Attributes, "state")
	localizations := appleASCResourcesByType(included, "appCustomProductPageLocalizations")
	if len(localizations) == 0 {
		localizationPath := fmt.Sprintf(consts.AppleAppStoreConnectCustomProductPageLocalizationsPathFormat, url.PathEscape(version.Id))
		localizations, _, err = fetchAppleASCResources(ctx, client, token, appleASCURL(localizationPath, nil))
		if err != nil {
			return fmt.Errorf("查询自定产品页面本地化失败: %w", err)
		}
	}
	assets := make([]*appleapi.AdsAppleCustomProductPageAsset, 0)
	for _, localization := range localizations {
		locale := appleASCAttributeString(localization.Attributes, "locale")
		localeAssets, err := fetchAppleLocalizationAssets(ctx, client, token, localization, locale)
		if err != nil {
			return err
		}
		assets = append(assets, localeAssets...)
	}
	sort.SliceStable(assets, func(i, j int) bool {
		if assets[i].Locale != assets[j].Locale {
			return assets[i].Locale < assets[j].Locale
		}
		if assets[i].Type != assets[j].Type {
			return assets[i].Type < assets[j].Type
		}
		return assets[i].DisplayType < assets[j].DisplayType
	})
	page.Assets = assets
	return nil
}

// fetchAppleLocalizationAssets 读取一个本地化版本下的截图集和预览集，并保留素材尺寸与交付状态。
func fetchAppleLocalizationAssets(ctx context.Context, client *http.Client, token string, localization appleASCResource, locale string) ([]*appleapi.AdsAppleCustomProductPageAsset, error) {
	assets := make([]*appleapi.AdsAppleCustomProductPageAsset, 0)
	sets := []struct {
		pathFormat   string
		assetType    string
		resourceType string
		attributeKey string
		urlFormat    string
	}{
		{consts.AppleAppStoreConnectScreenshotSetsPathFormat, consts.AppleAdsProductPageAssetTypeScreenshot, "appScreenshots", "screenshotDisplayType", consts.AppleAppStoreConnectScreenshotsPathFormat},
		{consts.AppleAppStoreConnectPreviewSetsPathFormat, consts.AppleAdsProductPageAssetTypePreview, "appPreviews", "previewType", consts.AppleAppStoreConnectPreviewsPathFormat},
	}
	for _, setInfo := range sets {
		path := fmt.Sprintf(setInfo.pathFormat, url.PathEscape(localization.Id))
		query := url.Values{}
		query.Set("include", setInfo.resourceType)
		setResources, included, err := fetchAppleASCResources(ctx, client, token, appleASCURL(path, query))
		if err != nil {
			return nil, fmt.Errorf("查询Apple %s素材集失败: %w", setInfo.assetType, err)
		}
		includedAssets := appleASCResourcesByType(included, setInfo.resourceType)
		for _, setResource := range setResources {
			displayType := appleASCAttributeString(setResource.Attributes, setInfo.attributeKey)
			assetResources := appleASCResourcesByIDs(includedAssets, appleASCRelationshipIDs(setResource, setInfo.resourceType))
			if len(assetResources) == 0 && len(setResources) == 1 {
				assetResources = includedAssets
			}
			if len(assetResources) == 0 {
				assetIDs := appleASCRelationshipIDs(setResource, setInfo.resourceType)
				for _, assetID := range assetIDs {
					assetPath := fmt.Sprintf(setInfo.urlFormat, url.PathEscape(setResource.Id))
					assetQuery := url.Values{}
					assetQuery.Set("filter[id]", assetID)
					assetRows, _, assetErr := fetchAppleASCResources(ctx, client, token, appleASCURL(assetPath, assetQuery))
					if assetErr != nil {
						return nil, fmt.Errorf("查询Apple %s素材失败: %w", setInfo.assetType, assetErr)
					}
					assetResources = append(assetResources, assetRows...)
				}
			}
			for _, assetResource := range assetResources {
				asset := mapAppleProductPageAsset(assetResource, setInfo.assetType, locale, displayType)
				if asset.Url != "" {
					assets = append(assets, asset)
				}
			}
		}
	}
	return assets, nil
}

// mapAppleProductPageAsset 提取截图或预览的访问地址、尺寸和交付状态。
// 本次调整：补齐 Apple 素材 URL 的格式占位符，避免图片地址被编码为 %7Bf%7D 后返回 404。
func mapAppleProductPageAsset(resource appleASCResource, assetType, locale, displayType string) *appleapi.AdsAppleCustomProductPageAsset {
	width := appleASCNestedInt(resource.Attributes, "imageAsset", "width")
	height := appleASCNestedInt(resource.Attributes, "imageAsset", "height")
	fileName := appleASCAttributeString(resource.Attributes, "fileName")
	assetURL := appleASCNestedString(resource.Attributes, "imageAsset", "templateUrl")
	if assetType == consts.AppleAdsProductPageAssetTypePreview {
		assetURL = appleASCAttributeString(resource.Attributes, "videoUrl")
		if assetURL == "" {
			assetURL = appleASCNestedString(resource.Attributes, "previewFrameImage", "templateUrl")
		}
	}
	assetURL = normalizeAppleAssetURL(assetURL, width, height, fileName)
	deliveryState := appleASCAttributeString(resource.Attributes, "assetDeliveryState")
	if deliveryState == "" {
		deliveryState = appleASCAttributeString(resource.Attributes, "videoDeliveryState")
	}
	return &appleapi.AdsAppleCustomProductPageAsset{
		Id:            strings.TrimSpace(resource.Id),
		Type:          assetType,
		Locale:        locale,
		DisplayType:   displayType,
		FileName:      fileName,
		Url:           assetURL,
		Width:         width,
		Height:        height,
		DeliveryState: deliveryState,
	}
}

// normalizeAppleAssetURL 将 Apple 的素材模板地址替换为浏览器可直接访问的地址。
// 本次调整：同时替换尺寸和格式占位符，并兼容 Apple 返回的 URL 编码占位符，修复素材预览 404。
func normalizeAppleAssetURL(assetURL string, width, height int, fileName string) string {
	assetURL = replaceAppleAssetTemplateValue(assetURL, "{w}", strconv.Itoa(width))
	assetURL = replaceAppleAssetTemplateValue(assetURL, "{h}", strconv.Itoa(height))
	if format := appleAssetFileFormat(fileName, assetURL); format != "" {
		assetURL = replaceAppleAssetTemplateValue(assetURL, "{f}", format)
	}
	return assetURL
}

// replaceAppleAssetTemplateValue 替换 Apple 素材模板中的占位符，并兼容已进行 URL 编码的占位符。
func replaceAppleAssetTemplateValue(assetURL, placeholder, value string) string {
	assetURL = strings.ReplaceAll(assetURL, placeholder, value)
	return strings.ReplaceAll(assetURL, url.PathEscape(placeholder), value)
}

// appleAssetFileFormat 从素材文件名或模板 URL 的原始文件名中提取 Apple CDN 所需的格式后缀。
func appleAssetFileFormat(fileName, assetURL string) string {
	candidates := []string{fileName}
	parsedURL, err := url.Parse(assetURL)
	if err == nil {
		segments := strings.Split(strings.Trim(parsedURL.Path, "/"), "/")
		if len(segments) >= 2 {
			candidates = append(candidates, segments[len(segments)-2])
		}
	}
	for _, candidate := range candidates {
		candidate, err = url.PathUnescape(strings.TrimSpace(candidate))
		if err != nil {
			continue
		}
		format := strings.TrimPrefix(strings.ToLower(path.Ext(candidate)), ".")
		if format != "" && !strings.ContainsAny(format, "{}%") {
			return format
		}
	}
	return ""
}

// latestAppleASCResource 从版本列表中选择版本号最大的页面版本。
func latestAppleASCResource(resources []appleASCResource) appleASCResource {
	if len(resources) == 0 {
		return appleASCResource{}
	}
	sort.SliceStable(resources, func(i, j int) bool {
		left, leftErr := strconv.Atoi(appleASCAttributeString(resources[i].Attributes, "version"))
		right, rightErr := strconv.Atoi(appleASCAttributeString(resources[j].Attributes, "version"))
		if leftErr == nil && rightErr == nil && left != right {
			return left > right
		}
		return resources[i].Id > resources[j].Id
	})
	return resources[0]
}

// appleASCResourcesByType 过滤 JSON:API included 资源并按原始顺序返回。
func appleASCResourcesByType(resources []appleASCResource, resourceType string) []appleASCResource {
	result := make([]appleASCResource, 0)
	for _, resource := range resources {
		if resource.Type == resourceType {
			result = append(result, resource)
		}
	}
	return result
}

// appleASCResourcesByIDs 按关系中的资源ID筛选 included 素材，避免多个素材集之间发生重复展示。
func appleASCResourcesByIDs(resources []appleASCResource, ids []string) []appleASCResource {
	if len(ids) == 0 {
		return nil
	}
	idSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		idSet[strings.TrimSpace(id)] = struct{}{}
	}
	result := make([]appleASCResource, 0, len(ids))
	for _, resource := range resources {
		if _, ok := idSet[resource.Id]; ok {
			result = append(result, resource)
		}
	}
	return result
}

// appleASCRelationshipIDs 读取 JSON:API 关系中的资源ID，兼容单对象和数组两种格式。
func appleASCRelationshipIDs(resource appleASCResource, relation string) []string {
	relationship, ok := resource.Relationships[relation]
	if !ok || len(relationship.Data) == 0 {
		return nil
	}
	var many []struct {
		Id string `json:"id"`
	}
	if json.Unmarshal(relationship.Data, &many) == nil {
		ids := make([]string, 0, len(many))
		for _, item := range many {
			if strings.TrimSpace(item.Id) != "" {
				ids = append(ids, strings.TrimSpace(item.Id))
			}
		}
		return ids
	}
	var one struct {
		Id string `json:"id"`
	}
	if json.Unmarshal(relationship.Data, &one) == nil && strings.TrimSpace(one.Id) != "" {
		return []string{strings.TrimSpace(one.Id)}
	}
	return nil
}

// appleASCAttributeString 从动态属性中读取字符串字段。
func appleASCAttributeString(attributes map[string]any, key string) string {
	if value, ok := attributes[key]; ok {
		result := strings.TrimSpace(fmt.Sprint(value))
		if result != "<nil>" {
			return result
		}
	}
	return ""
}

// appleASCAttributeBool 从动态属性中读取布尔字段。
func appleASCAttributeBool(attributes map[string]any, key string) bool {
	value, ok := attributes[key]
	if !ok {
		return false
	}
	if result, ok := value.(bool); ok {
		return result
	}
	return strings.EqualFold(strings.TrimSpace(fmt.Sprint(value)), "true")
}

// appleASCNestedString 读取图片资源对象中的模板地址。
func appleASCNestedString(attributes map[string]any, parentKey, key string) string {
	parent, ok := attributes[parentKey].(map[string]any)
	if !ok {
		return ""
	}
	return appleASCAttributeString(parent, key)
}

// appleASCNestedInt 读取图片资源对象中的尺寸字段。
func appleASCNestedInt(attributes map[string]any, parentKey, key string) int {
	value := appleASCNestedString(attributes, parentKey, key)
	if value == "" {
		parent, ok := attributes[parentKey].(map[string]any)
		if !ok {
			return 0
		}
		if number, ok := parent[key].(float64); ok {
			return int(number)
		}
		return 0
	}
	result, _ := strconv.Atoi(value)
	return result
}
