package consts

// 独立 proxy-svc 只保留 Apple 归因/StoreKit 直连所需的常量。
// 中心服务的归因队列、回传状态、订阅状态枚举、分页与飞书通知等常量已随中心依赖一并移除。
const (
	AppleAdServicesAttributionURL        = "https://api-adservices.apple.com/api/v1/"
	AppleAdServicesContentTypeTextPlain  = "text/plain"
	AppleAdServicesDefaultAppStoreRegion = "US"
	AppleAdServicesInvalidTokenResponse  = "Invalid token"
)

const (
	AppleStoreKitProductionBaseURL   = "https://api.storekit.apple.com/inApps"
	AppleStoreKitSandboxBaseURL      = "https://api.storekit-sandbox.apple.com/inApps"
	AppleStoreKitSubscriptionPath    = "/v1/subscriptions/"
	AppleStoreKitJWTAudience         = "appstoreconnect-v1"
	AppleStoreKitJWTExpireSeconds    = 1800
	AppleStoreKitAuthorizationType   = "Bearer"
	AppleStoreKitHeaderAuthorization = "Authorization"
	AppleStoreKitJWTType             = "JWT"
)

const (
	AppleAccountInfoKeyIssuerId        = "issuer_id"
	AppleAccountInfoKeyIssuerID        = "issuerId"
	AppleAccountInfoKeyKeyId           = "key_id"
	AppleAccountInfoKeyKeyID           = "keyId"
	AppleAccountInfoKeyPrivateKey      = "private_key"
	AppleAccountInfoKeyPrivateKeyCamel = "privateKey"
	AppleAccountInfoKeyAppStoreServer  = "app_store_server_api"
	AppleAccountInfoKeyAppStoreConnect = "app_store_connect_api"
	ApplePrivateKeyPEMHeader           = "-----BEGIN PRIVATE KEY-----"
	ApplePrivateKeyPEMFooter           = "-----END PRIVATE KEY-----"
	AppleECPrivateKeyPEMHeader         = "-----BEGIN EC PRIVATE KEY-----"
	AppleECPrivateKeyPEMFooter         = "-----END EC PRIVATE KEY-----"
)

// FeishuNotificationKeywords 是中心回传文案中保留的品牌关键字，物理机日志标识仍在使用。
const FeishuNotificationKeywords = "RS"
