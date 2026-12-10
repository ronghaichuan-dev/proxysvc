package apple

// AppStoreVersionItem 是 proxy-svc 返回的 App Store Connect 应用历史版本条目。
// 只承载中心写库所需的非敏感字段，私钥不随响应回传。
type AppStoreVersionItem struct {
	Id                  string `json:"id"`
	VersionString       string `json:"version_string"`
	ReleaseDate         string `json:"release_date"`
	EarliestReleaseDate string `json:"earliest_release_date"`
}
