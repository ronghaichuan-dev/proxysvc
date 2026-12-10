package apple

// AdsAppleCustomProductPageAsset Apple 自定产品页面中的截图或预览素材。
type AdsAppleCustomProductPageAsset struct {
	Id            string `json:"id" dc:"素材ID"`
	Type          string `json:"type" dc:"素材类型 screenshot/preview"`
	Locale        string `json:"locale" dc:"本地化语言"`
	DisplayType   string `json:"display_type" dc:"展示位置或设备类型"`
	FileName      string `json:"file_name" dc:"文件名"`
	Url           string `json:"url" dc:"素材地址"`
	Width         int    `json:"width" dc:"宽度"`
	Height        int    `json:"height" dc:"高度"`
	DeliveryState string `json:"delivery_state" dc:"素材交付状态"`
}

// AdsAppleCustomProductPageItem Apple 自定产品页面及其可选素材。
type AdsAppleCustomProductPageItem struct {
	Id           string                            `json:"id" dc:"自定产品页面ID"`
	Name         string                            `json:"name" dc:"页面名称"`
	State        string                            `json:"state" dc:"页面状态"`
	Visible      bool                              `json:"visible" dc:"是否可见"`
	Version      string                            `json:"version,omitempty" dc:"页面版本"`
	VersionState string                            `json:"version_state,omitempty" dc:"页面版本状态"`
	Assets       []*AdsAppleCustomProductPageAsset `json:"assets,omitempty" dc:"页面素材"`
}

// AdsAppleCustomProductPageListRes App Store Connect 自定产品页面查询响应。
type AdsAppleCustomProductPageListRes struct {
	List     []*AdsAppleCustomProductPageItem `json:"list" dc:"自定产品页面列表"`
	Total    int                              `json:"total" dc:"页面总数"`
	Selected *AdsAppleCustomProductPageItem   `json:"selected,omitempty" dc:"当前选中的页面"`
}
