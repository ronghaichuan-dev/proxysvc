# proxy-svc

公司物理机上的 Apple 请求直连服务（服务名沿用 `proxy-svc`）。中心服务（admin / collector / job / webhook）按 `companyId` 把 Apple Ads / ASC / StoreKit / 产品页等请求分发到对应公司的物理机；本服务在这台机器上**直连 Apple 接口**，不读取公司代理配置、不走 HTTP/SOCKS 代理。

本服务是**纯服务项目**：不连接 MySQL、Redis 或任何其他第三方组件，不读中心数据库、不连中心缓存。缓存与去重只用进程内 `sync.Map`/`singleflight`/互斥锁；凭证与 HMAC 密钥只存本机文件；运行时只依赖本机文件系统与直连 Apple 的 HTTPS。

核心约束：**一台物理机只服务一个公司**。启动时绑定唯一 `companyId`，所有请求入口强校验请求里的公司 ID，不匹配直接拒绝、不重试、不回退其他公司。

安全机制（三层）：

1. **mTLS**：中心服务带客户端证书访问，服务端校验证书必须由本机信任的 CA 签发；
2. **HMAC 验签**：中心用本机写入的 `keyId/secret` 对请求签名，服务端验签；生产禁止关闭（`apple.agent.hmac.require=true`）；
3. **keyId 公司归属校验**：`put-key` 写入前解析 keyId 前缀 `apple-agent-<公司ID>-`，与本机配置不一致直接拒绝，防止跨公司密钥写错机器。

## 项目结构

```
proxy-svc/
├── cmd/proxy-svc/            服务入口、CLI 子命令（put-key / put-storekit-key）、配置
│   ├── main.go
│   └── config/               dev / test / docker / 默认配置
├── api/ internal/           服务依赖的领域代码（脱离 attrs-api 独立维护）
├── scripts/
│   ├── build-proxy-svc-package.sh          一键编译 + 打包 Linux 发布包
│   ├── gen-proxy-svc-certs.sh              生成 mTLS 证书（CA / 服务端 / 客户端）
│   ├── upload-apple-mtls-certs.sh          上传 mTLS 证书到 AWS Secrets Manager
│   └── generate_apple_agent_key_master_key.sh  生成中心侧 HMAC 主密钥（仅首次）
├── build/linux/              Linux 发布包素材与产物（config / systemd / pki）
└── proxy-svc-pki/            证书签发目录（CA 私钥、服务端与客户端证书/CSR）
```
---

## 一、生成 mTLS 证书

新公司或首次部署时用签发脚本生成 CA、服务端证书、中心客户端证书：

```bash
bash scripts/gen-proxy-svc-certs.sh
```

脚本生成内容：
- `proxy-svc-pki/ca.crt` / `ca.key`：签发 CA（ca.key 妥善保管，不要外传）；
- `proxy-svc-pki/company-<ID>/server.crt` / `server.key`：服务端证书，SAN 含目标公网 IP 与 `URI:proxy-svc://company/<ID>`；
- `proxy-svc-pki/client/center-client.crt` / `center-client.key`：中心服务客户端证书。

服务端证书的公司 ID 必须与本机配置的 `companyId` 一致，否则启动/写入时会报 `machine identity mismatch`。

> 证书轮换后要同步做两件事：① 重新打包并把新 `pki/` 部署到物理机；② 把新的客户端证书与 CA 上传到 AWS Secrets Manager（见 `deploy/README.md` 的中心服务侧配置），并重新部署中心服务。

---

## 二、密钥初始化（物理机手工执行）

物理机上的部署与启停已由 GitHub Actions 流水线完成（见 `deploy/README.md`）。流水线**不覆盖** `/etc/proxy-svc/.env` 与 `/opt/proxy-svc/data/`，因此密钥初始化仍需手工执行。

### 1. 设置文件加密主密钥

本机密钥文件用 AES-256-GCM 加密落盘，主密钥是 32 字节 base64：

```bash
openssl rand -base64 32        # 生成一次，妥善保存
sudo vi /etc/proxy-svc/.env    # APPLE_AGENT_FILE_MASTER_KEY=<上一步的值>
sudo chmod 600 /etc/proxy-svc/.env
```

注意：
- `.env` 是 systemd `KEY=VALUE` 格式，**不要写 `export`**；
- 主密钥必须和 `put-key` 写入时的一致；丢失或改动会导致密钥文件无法解密，需要重新写入密钥。

### 2. 写入 Apple 密钥与凭证

keyId/secret 由 admin 后台「企业管理」生成后，在物理机用 stdin 写入：

```bash
echo '{"key_id":"apple-agent-5-xxxx","secret":"..."}' | \
  sudo env APPLE_AGENT_FILE_MASTER_KEY="$KEY" \
  /opt/proxy-svc/proxy-svc put-key \
  -gf.gcfg.file=/opt/proxy-svc/config/config.yaml
```

- `sudo` 只作用于 `echo` 时环境变量传不进去，必须用上面这种 `sudo env VAR=... cmd` 形式；
- `put-key` 必须是第一个参数，配置文件参数放后面；
- 写入前会依次校验：keyId 公司归属 → 本机证书身份 → 配置公司 ID，任一不符即拒绝落盘。
---

## 三、加密与鉴权机制

proxy-svc 与中心服务之间有三套彼此独立的安全机制：**本机文件加密**（落盘）、**HMAC 签名验签**（请求鉴权）、**mTLS**（传输加密）。三者用的密钥互不相同，不能混用。

### 1. 两套密钥先分清

| 密钥 | 存放位置 | 用途 | 谁持有 |
|---|---|---|---|
| `APPLE_AGENT_FILE_MASTER_KEY` | 物理机 `/etc/proxy-svc/.env` | **本机文件加解密**主密钥（32 字节 base64） | 只有物理机；不写 yaml、不进 GitHub Secret、流水线不碰 |
| `rslytics/apple-agent-key-master` | AWS Secrets Manager | 中心侧生成/派生每个公司的 `keyId/secret`，secret 加密落库 | 只有中心服务按 ARN 拉取；物理机不持有 |

前者保护**本机磁盘上的文件**，后者用于**中心发出请求时签名**。名字里都有 master key，但不是同一把，不能互相替代：丢了本机主密钥只影响文件解密，丢了中心主密钥只影响签名。

### 2. 本机文件加密（AES-256-GCM）

两个本机敏感文件在落盘时整体加密：

- `credentialFile`（`/opt/proxy-svc/data/apple_credentials.json`）：Apple Ads / StoreKit / ASC 的 `account_info`（含 `private_key`）；
- `keyFile`（`/opt/proxy-svc/data/apple_agent_keys.json`）：HMAC 的 `keyId/secret`（`active` 映射 + `secrets` 映射）。

实现要点：

- 算法：**AES-256-GCM**，主密钥取自环境变量 `APPLE_AGENT_FILE_MASTER_KEY`，必须 base64 解码后恰好 32 字节；
- 信封格式：格式元信息保持明文，业务内容整体进 `data`，落盘文件形如：

```json
{
  "version": 1,
  "algorithm": "AES-256-GCM",
  "data": "<base64(nonce || 密文 || GCM tag)>"
}
```

- 每次写入都用 `crypto/rand` 生成新的随机 nonce（12 字节）前置在密文里，同一份明文两次写入结果不同；
- 目录权限 `0700`、文件权限 `0600`；
- **明文兼容**：未配置主密钥时以旧明文格式落盘并打印告警；主密钥配置错误（base64 非法或长度不为 32）直接报错拒绝启动，不会静默降级；启用加密后首次读取到旧明文文件会立即回写为密文；
- 解密失败（密钥被换、文件损坏、tag 校验不过）会直接报错，不会返回半明文。

> 也因此，主密钥是「一次性设置、长期保管」的：`put-key` 写入时用它加密，服务启动时用它解密。改动或丢失主密钥会导致两个文件无法解密，只能用同一把密钥重新写入凭证。

### 3. HMAC 签名验签（中心 → proxy-svc）

中心调用业务接口时不传 secret，只传签名；proxy-svc 用本机 secret 验签。secret 不随请求传输、不写 yaml。

- **secret 下发**：中心按公司生成 `keyId`（形如 `apple-agent-<公司ID>-xxxxxxxx`）与 `secret`，由 `put-key` 写入本机 `apple_agent_keys.json`（受上述文件加密保护）；
- **签名算法**：`HMAC-SHA256(secret, keyId + "\n" + timestamp + "\n" + nonce + "\n" + body)`，结果取十六进制；

```text
X-Apple-Remote-Key-Id:      apple-agent-5-xxxxxxxx
X-Apple-Remote-Timestamp:   <Unix 秒>
X-Apple-Remote-Nonce:       <随机串，防重放>
X-Apple-Remote-Signature:   <HMAC-SHA256 十六进制>
X-Apple-Remote-Company:     <公司 ID>
```

- **验签顺序**：按 `keyId` 从本机解析 secret（必须是该公司当前 active 的 key）→ 校验时间戳在 ±300 秒内 → 用 `hmac.Equal` 常量时间比较签名 → 记录 nonce，6 分钟内重复即拒绝。任一环节失败直接返回，请求不会进入 Apple 适配器；
- 生产环境强制开启（`apple.agent.hmac.require=true`）；仅中心持有的 secret 泄露也无法跨公司使用，因为 `keyId` 带公司前缀且与本机 active key 绑定。

### 4. mTLS 传输加密

- proxy-svc 自身是 HTTPS 服务端（TLS 1.2+），不需要 nginx；中心带客户端证书访问；
- 服务端用 `server.crt`/`server.key`，客户端证书必须由本机 `clientCAFile` 指定的 CA 签发；prod/docker 环境三项缺一即拒绝启动，不会降级为明文 HTTP；
- `/apple/health` 探针允许不带证书；业务端点 `/apple/invoke` 强制要求已验证的客户端证书。

### 5. 中心侧派生逻辑的边界

本仓库只包含 **proxy-svc 侧**的解密、验签实现。中心如何用 `apple-agent-key-master` 派生各公司的 `keyId/secret`、如何加密落库，属于中心服务仓库的代码，不在此项目中；排查「中心报签名失败」时需要核对的是：中心使用的 ARN 指向本次的 secret、中心已滚动重启拿到最新权限，以及本机 active key 与中心使用的 `keyId` 一致。

---

## 四、Amazon Lightsail 放行 8843 端口

proxy-svc 自身就是 HTTPS 服务端（`ListenAndServeTLS`，TLS 1.2+），不需要 nginx。外网直连需放行两层。

### 1. Lightsail 实例防火墙

控制台：实例 → Networking → IPv4 Firewall → Add rule：
- Application：`Custom`
- Protocol：`TCP`
- Port：`8843`
- 建议勾选 **Restrict to IP address**，只填中心服务出口 IP（如 `x.x.x.x/32`）；临时测试可留空。

CLI 追加（不覆盖已有规则）：

```bash
aws lightsail open-instance-public-ports \
  --instance-name 你的实例名 \
  --port-info fromPort=8843,toPort=8843,protocol=TCP,cidrs=203.0.113.10/32
```

> 不要用 `put-instance-public-ports` 追加，它会覆盖全部现有规则（SSH/80/443 都会被关掉）。查看实例名：`aws lightsail get-instances --query 'instances[].name' --output text`。

### 2. 系统内防火墙

Ubuntu / Debian：
```bash
sudo ufw allow 8843/tcp && sudo ufw reload
```

Amazon Linux / CentOS / RHEL：
```bash
sudo firewall-cmd --permanent --add-port=8843/tcp && sudo firewall-cmd --reload
```

确认配置监听所有网卡：`grep -n 'port:' /opt/proxy-svc/config/config.yaml` 应为 `port: ":8843"`。

### 3. 验证

```bash
nc -vz 公网IP 8843
curl -vk https://公网IP:8843/apple/healthz      # 自签 CA，测试可加 -k
```

- `nc` 超时 → Lightsail 防火墙没放通；
- `Connection refused` → 系统防火墙或服务没监听；
- 能连上但证书错误 → 网络已通，加 `--cacert pki/ca.crt` 或临时 `-k`；
- healthz 返回 `{"companyId":...,"status":"ok"}` → 完全通了。

业务接口 `/apple/invoke` 还需要客户端证书与 HMAC 签名，healthz 不需要。浏览器直接打开只能看到 healthz 或 403，这是设计如此。

---

## 五、常见故障排查

| 现象 | 根因 | 处理 |
|---|---|---|
| `file master key is not set` / `FATAL: file master key is not set` | `.env` 缺 `APPLE_AGENT_FILE_MASTER_KEY`，或与写入密钥时不一致 | 配好 `/etc/proxy-svc/.env` → `daemon-reload` → `restart`；必要时用同一 key 重写密钥 |
| `sudo echo ... | put-key` 报 permission denied | sudo 只作用于 echo，环境变量没传进进程 | 用 `sudo env APPLE_AGENT_FILE_MASTER_KEY="$KEY" ...` |
| `key_id company mismatch` | keyId 属于公司 5，本机配置却是公司 1 | 改 `companyId` 后重新 `put-key`；后台轮换公司 5 密钥 |
| `machine identity mismatch: cert=... config=...` | 服务端证书公司 ID 与配置不一致 | 用 `gen-proxy-svc-certs.sh` 按真实公司 ID 重签服务端证书 |
| 中心报 `unknown authority` / 物理机报 `bad certificate` | mTLS CA 不匹配：中心加载的 CA 不是签发服务端证书的那个 | 确认 secrets 里三项证书为最新、CA 与物理机服务端同签发者，重新部署中心服务 |
| 中心报 `unknown key id` / 签名失败 | 主密钥不匹配或 task 未滚动重启 | 确认 `APPLE_AGENT_KEY_MASTER_KEY_ARN` 指向本次使用的 secret，滚动重启 task |
| Linux 解压报 `LIBARCHIVE.xattr.*` / `._*` | macOS 打包带入扩展属性 | 用 `scripts/build-proxy-svc-package.sh` 重新打包（已关闭 xattr） |
| `install: ... are the same file` | 解压目录等于安装目录 | 已修复 install.sh 的 `-ef` 判断；用最新发布包 |

流水线 SSH 认证失败的排查见 `deploy/README.md`。

---

## 六、开发调试

前台启动（Ctrl+C 走 SIGINT 优雅退出）：

```bash
./proxy-svc-mac -gf.gcfg.file=config/config.dev.yaml     # macOS arm64
./proxy-svc     -gf.gcfg.file=config/config.dev.yaml     # Linux
curl http://127.0.0.1:8843/apple/health
```

程序不产生 `.log` / `.pid` 文件，日志直接输出到终端（systemd 模式进 journald）。

`-gf.gcfg.file` 用文件名匹配机制：若在源码仓库附近启动，GoFrame 可能合并同名文件；请把包拷到独立目录运行，或用绝对路径指定配置。

完整包内说明见 `build/linux/README.md`。
