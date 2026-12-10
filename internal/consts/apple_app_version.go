package consts

// 独立 proxy-svc 只保留历史版本查询接口路径常量。
// 中心服务的周同步任务、锁、表名等常量已随中心依赖一并移除。
const AppleAppStoreConnectAppStoreVersionsPathFormat = "/v1/apps/%s/appStoreVersions"
