package apple

import applejwt "proxy-svc/internal/service/appleapi"

// SubscriptionStatusResponse 是 App Store Server API Get All Subscription Statuses 的响应。
type SubscriptionStatusResponse struct {
	Environment string                             `json:"environment"`
	AppAppleID  int64                              `json:"appAppleId"`
	BundleID    string                             `json:"bundleId"`
	Data        []*SubscriptionGroupIdentifierItem `json:"data"`
}

// SubscriptionGroupIdentifierItem 是订阅分组及该分组下的最近交易。
type SubscriptionGroupIdentifierItem struct {
	SubscriptionGroupIdentifier string                  `json:"subscriptionGroupIdentifier"`
	LastTransactions            []*LastTransactionsItem `json:"lastTransactions"`
}

// LastTransactionsItem 是最近交易条目，包含签名原文与本地解出的签名负载。
type LastTransactionsItem struct {
	OriginalTransactionID string                    `json:"originalTransactionId"`
	Status                int                       `json:"status"`
	SignedRenewalInfo     string                    `json:"signedRenewalInfo"`
	SignedTransactionInfo string                    `json:"signedTransactionInfo"`
	RenewalInfo           *applejwt.RenewalInfo     `json:"-"`
	TransactionInfo       *applejwt.TransactionInfo `json:"-"`
}

// AppleSubscriptionStatusResult 是 agent 返回的订阅状态查询结果，包含完整响应与目标交易。
type AppleSubscriptionStatusResult struct {
	Response        *SubscriptionStatusResponse `json:"response"`
	LastTransaction *LastTransactionsItem       `json:"lastTransaction"`
}
