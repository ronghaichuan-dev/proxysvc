package appleapi

// 独立 proxy-svc 只保留 StoreKit 签名 JWT 解析所需的结构体。
// 中心服务的订阅通知 V2 响应体、Getter 方法与原始通知解析函数已随中心依赖一并移除。
//
// 本次清理：删除 CreateFromRawNotification 等中心回调专用函数，保留的字段与 JSON tag 原样不变，
// 确保 storekit.go 的 JWT 解码与 apple_subscription_status.go 的结果结构不受影响。

// RenewalInfo 订阅续订信息（StoreKit 签名续订字段解码目标）。
type RenewalInfo struct {
	AutoRenewProductID            string `json:"autoRenewProductId"`
	AutoRenewStatus               int    `json:"autoRenewStatus"`
	BillingGracePeriodExpiresDate int64  `json:"billingGracePeriodExpiresDate,omitempty"`
	ExpirationIntent              int    `json:"expirationIntent,omitempty"`
	GracePeriodExpiresDate        int64  `json:"gracePeriodExpiresDate,omitempty"`
	IsInBillingRetryPeriod        bool   `json:"isInBillingRetryPeriod,omitempty"`
	OfferCodeRefName              string `json:"offerCodeRefName,omitempty"`
	OriginalTransactionID         string `json:"originalTransactionId"`
	PriceIncreaseStatus           int    `json:"priceIncreaseStatus,omitempty"`
	ProductID                     string `json:"productId"`
	RecentSubscriptionStartDate   int64  `json:"recentSubscriptionStartDate,omitempty"`
	RenewalDate                   int64  `json:"renewalDate,omitempty"`
	SignedDate                    int64  `json:"signedDate"`
	SubscriptionGroupID           string `json:"subscriptionGroupIdentifier,omitempty"`
	WebOrderLineItemID            string `json:"webOrderLineItemId,omitempty"`
}

// TransactionInfo 交易信息（StoreKit 签名交易字段解码目标）。
type TransactionInfo struct {
	AppAccountToken       string `json:"appAccountToken,omitempty"`
	BundleID              string `json:"bundleId"`
	Environment           string `json:"environment"`
	ExpiresDate           int64  `json:"expiresDate,omitempty"`
	InAppOwnershipType    string `json:"inAppOwnershipType"`
	IsUpgraded            bool   `json:"isUpgraded,omitempty"`
	OfferDiscountType     string `json:"offerDiscountType,omitempty"`
	OfferID               string `json:"offerId,omitempty"`
	OriginalPurchaseDate  int64  `json:"originalPurchaseDate"`
	OriginalTransactionID string `json:"originalTransactionId"`
	ProductID             string `json:"productId"`
	PurchaseDate          int64  `json:"purchaseDate"`
	Quantity              int    `json:"quantity"`
	Price                 int64  `json:"price"`
	Currency              string `json:"currency"`
	RevocationDate        int64  `json:"revocationDate,omitempty"`
	RevocationReason      int    `json:"revocationReason,omitempty"`
	SubscriptionGroupID   string `json:"subscriptionGroupIdentifier,omitempty"`
	TransactionID         string `json:"transactionId"`
	Type                  string `json:"type"`
	WebOrderLineItemID    string `json:"webOrderLineItemId"`
}
