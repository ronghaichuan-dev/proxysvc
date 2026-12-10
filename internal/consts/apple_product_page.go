package consts

const (
	AppleAppStoreConnectCustomProductPagesPathFormat             = "/v1/apps/%s/appCustomProductPages"
	AppleAppStoreConnectCustomProductPageVersionsPathFormat      = "/v1/appCustomProductPages/%s/appCustomProductPageVersions"
	AppleAppStoreConnectCustomProductPageLocalizationsPathFormat = "/v1/appCustomProductPageVersions/%s/appCustomProductPageLocalizations"
	AppleAppStoreConnectScreenshotSetsPathFormat                 = "/v1/appCustomProductPageLocalizations/%s/appScreenshotSets"
	AppleAppStoreConnectScreenshotsPathFormat                    = "/v1/appScreenshotSets/%s/appScreenshots"
	AppleAppStoreConnectPreviewSetsPathFormat                    = "/v1/appCustomProductPageLocalizations/%s/appPreviewSets"
	AppleAppStoreConnectPreviewsPathFormat                       = "/v1/appPreviewSets/%s/appPreviews"
	AppleAppStoreConnectRequestTimeoutSeconds                    = 30
	AppleAppStoreConnectJWTExpireSeconds                         = 1200
	AppleAdsCreativeListPageSize                                 = 1000
)
