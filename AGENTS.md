# proxy-svc 项目规范

## api/v1/apple 目录规范（强制）

- **唯一用途**：`api/v1/apple/` 只存放中心服务与 proxy-svc agent 之间的**请求结构体和响应结构体**。
- **只允许 `type Xxx struct { ... }` 声明**，包含字段、JSON tag 和必要的中文注释；不得定义函数、方法、常量、变量、接口或任何业务逻辑。
- **测试文件也不放此目录**：针对结构体的行为测试统一放到行为所在包（如 `internal/contract/`）。
- **行为放 `internal/contract/`**：信封构造（`NewRequest`）、编解码（`Marshal`/`Unmarshal`/`DecodePayload`）、响应构造（`OK`/`Fail`）、身份校验（`ValidateCompany`）、凭证键生成（`LocalKey`）、方法白名单判断（`AllowsInlineCredentialFallback`）以及 `CredentialStore`/`AgentKeyStore`/`Transport`/`Handler` 等接口，均定义在 `internal/contract/`。
- **常量放 `internal/consts/`**：方法名、Purpose、错误码等常量集中定义在 `internal/consts/apple_api.go`；`api/v1/apple/` 内不得出现任何 `const`。
- 新增结构体时以 `Req`/`Res`/`Item`/`Result` 等语义后缀命名，字段必须带 `json` tag；时间字段按 UTC 自然日处理，禁止在 tag 或字段中硬编码业务常量。
- 修改后必须执行 `go build ./...`、`go test ./...` 针对性验证，确认没有把行为代码写回该目录。

## 纯服务约定（强制）

- proxy-svc 是部署在物理机上的**纯服务进程**，**不连接 MySQL、Redis、消息队列或任何其他第三方组件**；运行时只依赖本机文件系统与直连 Apple 的 HTTPS。
- `go.mod` 禁止引入数据库驱动、ORM、Redis/Valkey 客户端等第三方存储依赖；新增依赖前先确认不产生外部组件连接。
- 需要缓存或去重时使用**进程内** `sync.Map` / `singleflight` / 互斥锁，禁止引入跨实例缓存、分布式锁或共享会话。
- 凭证（`credentialstore`）与 HMAC 密钥（`agentkeys`）只写入本机文件，绝不落库、不进中心日志。
- 原中心服务的数据表实体（`internal/model/entity/`、`orm` tag）、DAO、crontab 与同步任务落库逻辑均不属于本项目，禁止重新引入。

## 直连约定（强制）

- 服务名虽为 `proxy-svc`，但本服务**没有任何 HTTP/SOCKS 代理逻辑**：所有 Apple Ads / ASC / StoreKit 请求都由本机直连 Apple 接口。
- 禁止读取或传入公司代理配置（`CompanyProxyConfig`、`ProxyConfig`、`WithDirectConnection`、`ProxyKind` 等代理概念不得重新引入）；`internal/logic/httpclient/` 只负责构造直连客户端与 Apple Ads 鉴权传输层。
- 直连传输层统一使用 `internal/util/direct_http.go` 的 `NewDirectTransport`，慢报表接口用请求总超时覆盖默认响应头等待上限。
- Apple Ads 鉴权客户端实现统一放 `internal/logic/httpclient/apple_search_ads_http.go`；`internal/util/` 只保留 `NewDirectTransport` 等无业务状态的工具。
- HTTP 客户端构造不得依赖任何查库 getter。

## 其他约定

- `internal/consts/` 只定义常量，不定义函数；零引用常量应按引用统计及时清理。
- `internal/service/` 由 logic 层注册自动生成，禁止手工改动。
- 所有新增或修改的函数必须补充中文注释；修改既有逻辑时补充改动原因与影响范围，保持向后兼容。
- 时间筛选统一按 UTC 处理；涉及金额的展示按账号币种决定符号，禁止硬编码美元符号。
- 默认使用简洁代码与最小改动；任务完成后仅测试修改的逻辑。
