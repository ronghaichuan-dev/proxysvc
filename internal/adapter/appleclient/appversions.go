package appleclient

// App Store Connect 应用历史版本查询平移到零中心依赖的纯包。
// 凭证由调用方从本机 CredentialStore 加载后传入，私钥只在本机内存中签发 JWT，
// HTTP 走标准库直连，不读取中心数据库或 gf 配置中心。

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
)

// ListAppStoreVersions 从 App Store Connect 拉取指定应用的全部历史版本。
// accountInfo 为本机凭证，由 dispatcher 按 AccountRef 加载后传入；私钥不出物理机。
func (c *Client) ListAppStoreVersions(ctx context.Context, accountInfo, appID string) ([]*appleapi.AppStoreVersionItem, error) {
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
	versionsPath := fmt.Sprintf(consts.AppleAppStoreConnectAppStoreVersionsPathFormat, url.PathEscape(appID))
	resources, _, err := fetchAppleASCResources(ctx, client, token, appleASCURL(versionsPath, nil))
	if err != nil {
		return nil, fmt.Errorf("查询App Store Connect历史版本失败: %w", err)
	}
	items := make([]*appleapi.AppStoreVersionItem, 0, len(resources))
	for _, resource := range resources {
		items = append(items, &appleapi.AppStoreVersionItem{
			Id:                  strings.TrimSpace(resource.Id),
			VersionString:       appleASCAttributeString(resource.Attributes, "versionString"),
			ReleaseDate:         appleASCAttributeString(resource.Attributes, "releaseDate"),
			EarliestReleaseDate: appleASCAttributeString(resource.Attributes, "earliestReleaseDate"),
		})
	}
	return items, nil
}
