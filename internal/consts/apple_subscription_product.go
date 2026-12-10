package consts

// 独立 proxy-svc 只保留产品页/版本查询需要的 App Store Connect 基础常量。
// 中心服务的订阅产品同步、VAT、价格匹配等常量已随中心依赖一并移除。
const (
	AppleAppStoreConnectBaseURL   = "https://api.appstoreconnect.apple.com"
	AppleAppStoreConnectPageLimit = 200
	AppleAppStoreConnectAccept    = "application/json"
)
