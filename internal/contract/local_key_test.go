package contract

import (
	"testing"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/consts"
)

// TestAccountRefLocalKeyDeveloperPurpose 验证 StoreKit/ASC 凭证严格按开发者账号主键定位，
// Apple Ads 仍按广告账号定位；开发者账号 ID 缺失时返回空键，拒绝定位避免读错账号凭证。
func TestAccountRefLocalKeyDeveloperPurpose(t *testing.T) {
	cases := []struct {
		name string
		ref  *appleapi.AccountRef
		want string
	}{
		{
			name: "storekit uses developer account id",
			ref:  &appleapi.AccountRef{Purpose: consts.PurposeStoreKit, AccountId: 42, AdAccountId: "6748907307"},
			want: "7|storekit|42",
		},
		{
			name: "asc uses developer account id",
			ref:  &appleapi.AccountRef{Purpose: consts.PurposeAppStoreConnect, AccountId: 42, AdAccountId: "6748907307"},
			want: "7|app_store_connect|42",
		},
		{
			name: "storekit without account id rejects",
			ref:  &appleapi.AccountRef{Purpose: consts.PurposeStoreKit, AdAccountId: "6748907307"},
			want: "",
		},
		{
			name: "asc without account id rejects",
			ref:  &appleapi.AccountRef{Purpose: consts.PurposeAppStoreConnect, AdAccountId: "6748907307"},
			want: "",
		},
		{
			name: "apple ads keeps ad account id",
			ref:  &appleapi.AccountRef{Purpose: consts.PurposeAppleAds, AccountId: 99, AdAccountId: "21554442"},
			want: "7|apple_ads|21554442",
		},
		{
			name: "nil ref",
			ref:  nil,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LocalKey(tc.ref, 7); got != tc.want {
				t.Fatalf("LocalKey = %q, want %q", got, tc.want)
			}
		})
	}
}
