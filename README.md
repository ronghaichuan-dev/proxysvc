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

本服务为独立 Go module（`module proxy-svc`），不与 attrs-api 共用构建。

---

## 一、构建与打包

前置：Go 1.25+ 工具链。

一键编译 Linux x86-64 二进制并打 `build/linux/proxy-svc-linux-x64.tar.gz`：

```bash
cd /path/to/proxy-svc
bash scripts/build-proxy-svc-package.sh
```

脚本行为：
- 交叉编译 Linux x86-64 静态二进制（`CGO_ENABLED=0`），写入 `build/linux/proxy-svc`；
- 证书路径完全按 `build/linux/config/config.prod.yaml` 的 `apple.agent.tls` 解析，只校验存在性与权限，不改配置、不搬证书、不读私钥内容；
- macOS 打包关闭 xattr 并排除 `._*` / `.DS_Store`，避免 Linux 解压告警；
- 打印压缩包 SHA256。

单独编译其他架构：

```bash
# macOS arm64（Apple Silicon 本机测试）
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o build/linux/proxy-svc-mac ./cmd/proxy-svc

# Linux ARM64（ARM 服务器）
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o build/linux/proxy-svc-arm64 ./cmd/proxy-svc
```

编译阶段不要指定 `-gf.gcfg.file`；配置文件统一在启动时用 `-gf.gcfg.file` 指定。

---

## 二、生成 mTLS 证书

新公司或首次部署时用签发脚本生成 CA、服务端证书、中心客户端证书：

```bash
bash scripts/gen-proxy-svc-certs.sh
```

脚本生成内容：
- `proxy-svc-pki/ca.crt` / `ca.key`：签发 CA（ca.key 妥善保管，不要外传）；
- `proxy-svc-pki/company-<ID>/server.crt` / `server.key`：服务端证书，SAN 含目标公网 IP 与 `URI:proxy-svc://company/<ID>`；
- `proxy-svc-pki/client/center-client.crt` / `center-client.key`：中心服务客户端证书。

服务端证书的公司 ID 必须与本机配置的 `companyId` 一致，否则启动/写入时会报 `machine identity mismatch`。

> 证书轮换后要同步做两件事：① 重新打包并把新 `pki/` 部署到物理机；② 把新的客户端证书与 CA 上传到 AWS Secrets Manager（见第四节），并重新部署中心服务。

---

## 三、Linux 物理机部署（systemd）

### 1. 解压与安装

把 `proxy-svc-linux-x64.tar.gz` 拷到服务器，解压并一键安装：

```bash
tar -xzf proxy-svc-linux-x64.tar.gz -C /tmp/proxy-svc-pkg
cd /tmp/proxy-svc-pkg
sudo bash systemd/install.sh
```

脚本安装：
- 二进制与配置到 `/opt/proxy-svc/`；
- systemd unit 到 `/etc/systemd/system/proxy-svc.service`；
- 环境变量模板到 `/etc/proxy-svc/.env`（已存在不覆盖）。

### 2. 改配置（必做）

```bash
sudo vi /opt/proxy-svc/config/config.yaml
```

重点确认：

```yaml
apple:
  agent:
    companyId: 5                              # 必须改成真实公司 ID，默认 1 是错的
    port: ":8843"                             # 监听所有网卡
    credentialFile: "/opt/proxy-svc/data/apple_credentials.json"
    keyFile: "/opt/proxy-svc/data/apple_agent_keys.json"
    hmac:
      require: true                           # 生产必须为 true
    tls:
      certFile: "/opt/proxy-svc/pki/server.crt"
      keyFile: "/opt/proxy-svc/pki/server.key"
      clientCAFile: "/opt/proxy-svc/pki/ca.crt"
```

> `companyId` 忘记改（默认 1）是最高频故障：轻则中心按公司 5 请求被拒、公司 1 的 active 密钥被顶掉；重则公司 5 的 secret 变成公司 1 的生效密钥，形成跨公司越权。`put-key` 已有 keyId 前缀校验兜底，但仍应先把配置改对。

### 3. 设置文件加密主密钥

本机密钥文件用 AES-256-GCM 加密落盘，主密钥是 32 字节 base64：

```bash
openssl rand -base64 32        # 生成一次，妥善保存
sudo vi /etc/proxy-svc/.env    # APPLE_AGENT_FILE_MASTER_KEY=<上一步的值>
sudo chmod 600 /etc/proxy-svc/.env
```

注意：
- `.env` 是 systemd `KEY=VALUE` 格式，**不要写 `export`**；
- 主密钥必须和 `put-key` 写入时的一致；丢失或改动会导致密钥文件无法解密，需要重新写入密钥。

### 4. 写入 Apple 密钥与凭证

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

StoreKit / ASC 私钥写入：

```bash
echo '<JSON>' | sudo env APPLE_AGENT_FILE_MASTER_KEY="$KEY" \
  /opt/proxy-svc/proxy-svc put-storekit-key \
  -gf.gcfg.file=/opt/proxy-svc/config/config.yaml
```

### 5. 启动与验证

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now proxy-svc
sudo systemctl status proxy-svc
journalctl -u proxy-svc -f
```

常用运维：

```bash
sudo systemctl restart proxy-svc
sudo systemctl stop proxy-svc
sudo systemctl disable proxy-svc
```

程序本身是前台进程，没有 `-d` / `daemon` / `status` / `stop` 子命令；启停一律用 `systemctl`，日志走 stdout → journald。

---

## 四、AWS Secrets Manager 配置（中心服务侧）

中心服务从 Secrets Manager 读取三项 mTLS 证书；HMAC 主密钥则由中心服务在运行时按 ARN 拉取。

### 1. 发布前要执行的脚本

```bash
cd /path/to/proxy-svc

# 更新 mTLS 证书（证书轮换、或物理机换 CA 后执行；secret 已存在则覆盖更新）
AWS_PROFILE=prod AWS_REGION=us-west-2 \
./scripts/upload-apple-mtls-certs.sh proxy-svc-pki/client
```

脚本默认取证书目录同级的 `proxy-svc-pki/ca.crt`（即 `proxy-svc-pki/client/../ca.crt`），无需额外指定；CA 放别处才用 `CA_CRT_FILE=<路径>` 覆盖。

生成中心主密钥（**仅首次**，已存在不要重跑，否则库中已加密数据无法解密）：

```bash
./scripts/generate_apple_agent_key_master_key.sh
```

> 该脚本内部固定写死 `AWS_PROFILE=test`，生产首次生成前需先把脚本里的 profile 改成 `prod`。SSO 过期时先执行 `aws sso login --profile prod`。

### 2. 四个 ARN 配在哪里

上面两个脚本执行时会直接打印 ARN；secret 已存在时用下面的命令取：

```bash
export AWS_PROFILE=prod
export AWS_REGION=us-west-2        # 不设置会报 NoRegion: You must specify a region

aws secretsmanager describe-secret --secret-id rslytics/proxy-svc-mtls/client-crt --query ARN --output text
aws secretsmanager describe-secret --secret-id rslytics/proxy-svc-mtls/client-key --query ARN --output text
aws secretsmanager describe-secret --secret-id rslytics/proxy-svc-mtls/ca-crt --query ARN --output text
aws secretsmanager describe-secret --secret-id rslytics/apple-agent-key-master --query ARN --output text
```

配置位置：**中心服务仓库 → GitHub Settings → Environments → `production` → Environment variables → Add variable**，逐项添加：

| Variable name | Value |
|---|---|
| `APPLE_TLS_CLIENT_CERT_ARN` | `rslytics/proxy-svc-mtls/client-crt` 的 ARN |
| `APPLE_TLS_CLIENT_KEY_ARN` | `rslytics/proxy-svc-mtls/client-key` 的 ARN |
| `APPLE_TLS_CA_CRT_ARN` | `rslytics/proxy-svc-mtls/ca-crt` 的 ARN |
| `APPLE_AGENT_KEY_MASTER_KEY_ARN` | `rslytics/apple-agent-key-master` 的 ARN |

注意：
- 填的是 **ARN**（`arn:aws:secretsmanager:...`），不是 secret 明文，也不是 secret 名称；
- workflow 读的是 `vars.X || secrets.X`，建在 Environment variables 即可，变量为空才回退同名 Environment secrets，两边不用都填；
- `APPLE_AGENT_KEY_MASTER_KEY_ARN` 通常由 Terraform `deployment_contract` 提供，仅 state 未刷新时靠它兜底，建议也填上；
- 任一 ARN 为空，部署渲染脚本会直接失败，不会产出缺证书或缺主密钥的 task definition。

### 3. 权限要求

- **OIDC deploy role**：需 `secretsmanager:GetSecretValue` 读取三项证书；
- **ECS task role**：需 `secretsmanager:GetSecretValue` 读取主密钥（由 `runtime-ecs` 的 `task_secrets` 生成，apply 后固化；运行中的 task 因 session 缓存旧权限，需滚动重启才生效）；
- mTLS 三项不走 ECS execution role：由流水线读取后作为普通环境变量注入 task definition，`entrypoint.sh` 启动时写到容器 `/tmp/proxy-svc-tls/`，中心服务配置的 `tls.*File` 指向该目录。

> secret 内容更新不会自动进 task definition。更新证书后必须重新跑中心服务的 deploy workflow，中心容器才会拿到新证书。

---

## 五、Amazon Lightsail 放行 8843 端口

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

## 六、常见故障排查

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

---

## 七、开发调试

前台启动（Ctrl+C 走 SIGINT 优雅退出）：

```bash
./proxy-svc-mac -gf.gcfg.file=config/config.dev.yaml     # macOS arm64
./proxy-svc     -gf.gcfg.file=config/config.dev.yaml     # Linux
curl http://127.0.0.1:8843/apple/health
```

程序不产生 `.log` / `.pid` 文件，日志直接输出到终端（systemd 模式进 journald）。

`-gf.gcfg.file` 用文件名匹配机制：若在源码仓库附近启动，GoFrame 可能合并同名文件；请把包拷到独立目录运行，或用绝对路径指定配置。

完整包内说明见 `build/linux/README.md`。

---

## 八、GitHub Actions 部署流水线

`.github/workflows/deploy.yml` 提供**手动触发、可选目标机器**的部署流水线：同一份代码构建一次 Linux 发布包，再按选择逐台部署到物理机；选择 `all` 则部署到清单内全部机器。

### 1. 机器清单

`deploy/targets.json` 维护可部署机器：

| 字段 | 说明 |
|---|---|
| `name` | 目标名（小写字母、数字、`-`、`_`），同时决定按机器隔离的 secret 后缀 |
| `label` | 显示名称，仅用于日志/摘要 |
| `host` | 公网 IP 或域名 |
| `ssh_user` / `ssh_port` | 可留空，回退到仓库变量 `PROXY_SVC_SSH_USER`（默认 `deploy`）和 `PROXY_SVC_SSH_PORT`（默认 `22`） |
| `company_id` | 本机公司 ID；首装时写入配置，非空时强校验目标机现有配置，防止跨公司部署。已有配置可留空 |
| `health_url` | 本机健康检查地址，默认 `https://127.0.0.1:8843/apple/health` |

已配置 `cn-prod-01` → `34.220.98.141`。新增机器时：在 `targets.json` 加一项，并在 `deploy.yml` 的 `workflow_dispatch.inputs.target.options` 加上对应 `name`（GitHub 下拉选项无法动态生成，两处需同步）。

### 2. GitHub 配置

在仓库 **Settings → Secrets and variables → Actions** 配置（如需审批，可再绑定 Environment 并设 required reviewers）：

**Secrets**

| 名称 | 说明 |
|---|---|
| `PROXY_SVC_SSH_KEY` | 无密码短语的 Ed25519 私钥；公钥放到各物理机 `deploy` 用户的 `authorized_keys` |
| `PROXY_SVC_SSH_KEY_<ALIAS>` | 可选，按机器隔离的私钥，优先于通用项；`<ALIAS>` 为 `name` 转大写、`-` 转 `_`（如 `CN_PROD_01`） |
| `PROXY_SVC_KNOWN_HOSTS` | 各机器 host key，用 `ssh-keyscan -H 34.220.98.141` 生成后整段粘贴；避免中间人风险 |
| `PROXY_SVC_TLS_CA` / `PROXY_SVC_TLS_CERT` / `PROXY_SVC_TLS_KEY` | 可选，完整 PEM 证书内容；三项必须同时配置，否则脚本保留物理机现有 `pki/` 文件 |
| `PROXY_SVC_TLS_CA_<ALIAS>` 等 | 可选，按机器隔离的证书，优先于通用项；不同公司/不同机器证书不同则用这种 |

**Variables（可选）**

| 名称 | 默认值 |
|---|---|
| `PROXY_SVC_SSH_USER` | `deploy` |
| `PROXY_SVC_SSH_PORT` | `22` |

部署用户需要**免密 sudo**（脚本用 `sudo -n`）执行 `install/cp/mv/rm/mkdir/chmod/systemctl`；也可把 `ssh_user` 直接设为 `root`。示例 sudoers（按需收窄路径）：

```
deploy ALL=(root) NOPASSWD: /usr/bin/install, /bin/cp, /bin/mv, /bin/rm, /bin/mkdir, /bin/chmod, /usr/bin/systemctl
```

### 3. 触发部署

Actions → **Deploy proxy-svc to physical machines** → Run workflow：

- `target`：选单台机器或 `all`；
- `ref`：留空用触发分支，也可填指定分支/tag（版本号取实际检出的 HEAD，避免错版）；
- `healthcheck`：默认开启，失败自动回滚。

### 4. 流水线行为

1. 校验 `targets.json` 与所有字段，生成部署矩阵；
2. `go test ./...`，交叉编译 Linux x86-64 静态二进制并打包（**不携带仓库内的默认证书**，避免错公司证书上机）；
3. 每台机器按 `company_id` 渲染配置、按 secret 注入该机证书，重新打包；
4. SSH 上传发布包和 `deploy/install-proxy-svc.sh`，远程执行：二进制先写 `.new` 再原子替换，旧版留作 `proxy-svc.prev`；已有 `config.yaml`、`.env`、`data/` **一律不覆盖**；安装 systemd unit → `daemon-reload` → `enable` → `restart`；
5. 本机 `curl https://127.0.0.1:8843/apple/health` 重试 10 次（每次间隔 2 秒），失败恢复 `.prev` 并重启；
6. Summary 展示目标、版本、公司 ID 和包 SHA256。

### 5. 注意事项与手动回滚

- 首装时若目标机没有 `config.yaml` 且清单未填 `company_id`，脚本会拒绝安装默认的 `companyId: 1`；填好真实公司 ID 再跑。
- 若清单填了 `company_id`，而目标机现有配置公司 ID 不一致，流水线会直接失败，不会跨公司部署。
- `.env` 里的 `APPLE_AGENT_FILE_MASTER_KEY` 和 `data/` 密钥文件仍按第三节手工初始化/写入，流水线不碰。
- 需要手动回滚时在物理机执行：`sudo cp -p /opt/proxy-svc/proxy-svc.prev /opt/proxy-svc/proxy-svc && sudo systemctl restart proxy-svc`。
