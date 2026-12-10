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
| Actions 报 `Permission denied (publickey)` / `scp: Connection closed` | Secret 里的私钥对应的公钥没装到 `ec2-user` 的 `authorized_keys`；或 Secret 填成了公钥、填错密钥、被 `_<ALIAS>` 覆盖、`.ssh` 权限不对 | 见下方「流水线 SSH 认证失败排查」 |
| `WARNING: connection is not using a post-quantum key exchange algorithm` | 实例 OpenSSH 版本较老，与认证失败无关 | 可忽略；需要时再升级实例 OpenSSH |

### 流水线 SSH 认证失败排查

1. **确认本地私钥和指纹**。用你填进 `PROXY_SVC_SSH_KEY` 的那把私钥在本地执行：

```bash
ssh-keygen -y -f ~/.ssh/proxy_svc_deploy | ssh-keygen -lf -
# 若填的是 Lightsail 下载的 PEM：ssh-keygen -y -f /path/to/lightsail-key.pem | ssh-keygen -lf -
ssh-keygen -lf ~/.ssh/proxy_svc_deploy.pub   # 公钥指纹，应与上一条一致
```

   如果报 `No such file or directory`，先 `ls -la ~/.ssh` 找实际文件名（可能是连字符版本或 `.pem`，Lightsail PEM 通常在 `~/Downloads/`），换成实际路径；没生成过就按 2.1 重新生成并把私钥回填 GitHub Secret。workflow 的「配置 SSH 凭据」步骤也会打印 `部署密钥指纹：...`，三者应一致。若配了 `PROXY_SVC_SSH_KEY_CN_PROD_01`，它会**优先于**通用项，检查的应是这把。

2. **确认实例上的登录用户和已授权公钥**。SSH 登不进去时，用 **Lightsail 控制台的「Connect via SSH」网页终端**登录实例，执行：

```bash
whoami                                   # 看网页终端实际登录的用户，通常是 ec2-user 或 ubuntu
echo "$HOME"
ls -ld "$HOME/.ssh" "$HOME/.ssh/authorized_keys"
ssh-keygen -lf "$HOME/.ssh/authorized_keys"
cat "$HOME/.ssh/authorized_keys"
```

   把最后打印的指纹与第 1 步对比。若不一致或没有该公钥，把本地 `cat ~/.ssh/proxy_svc_deploy.pub` 的**整行公钥**追加进去（不是私钥）。**下面三条命令在 Lightsail 网页终端里执行，不是在本地 Mac**；`echo` 里的 `~` 指实例上第 2 步 `whoami` 那个用户的 home：

```bash
mkdir -p ~/.ssh && chmod 700 ~/.ssh
echo 'ssh-ed25519 AAAA... proxy-svc-deploy' >> ~/.ssh/authorized_keys
chmod 600 ~/.ssh/authorized_keys
```

   如果用的是 Lightsail 建实例时下载的 PEM，必须用创建**这台**实例时配对的那一把，不能拿另一台实例的 PEM。

3. **修正权限**（网页终端执行，把用户换成第 2 步 `whoami` 的结果）：

```bash
chmod 700 /home/<用户>/.ssh
chmod 600 /home/<用户>/.ssh/authorized_keys
chown -R <用户>:<用户> /home/<用户>/.ssh
```

4. **本地直连测试**，通过后再重跑 workflow：

```bash
ssh -i ~/.ssh/proxy_svc_deploy ec2-user@34.220.98.141 true
# 若仍失败，看详细过程：是否 Offering 了这把 key、服务端是否 Server accepts key
ssh -vvv -i ~/.ssh/proxy_svc_deploy ec2-user@34.220.98.141 true 2>&1 \
  | grep -E 'Offering public key|Server accepts key|Permission denied|Authentications that can continue'
```

   `Offering public key` 出现但没有 `Server accepts key`，就说明服务端 `authorized_keys` 里没有这把公钥，回到第 2 步。

5. **核对用户名**。如果第 2 步 `whoami` 显示的是 `ubuntu` 而不是 `ec2-user`，把 `deploy/targets.json` 的 `ssh_user` 改成 `ubuntu` 再跑；Amazon Linux 通常是 `ec2-user`，Ubuntu 镜像是 `ubuntu`。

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

已配置 `cn-prod-01` → `34.220.98.141`（AWS Lightsail 实例，Amazon Linux 镜像，SSH 用户 `ec2-user`）。新增机器时：在 `targets.json` 加一项，并在 `deploy.yml` 的 `workflow_dispatch.inputs.target.options` 加上对应 `name`（GitHub 下拉选项无法动态生成，两处需同步）。

### 2. GitHub 仓库配置

位置：仓库 **Settings → Secrets and variables → Actions**。当前 workflow 未绑定 Environment，用仓库级配置即可；如需上线审批，可给 deploy job 绑定 Environment 并设 required reviewers。

**Secrets（必填）**

| 名称 | 说明 | 生成方式 |
|---|---|---|
| `PROXY_SVC_SSH_KEY` | 无密码短语的 Ed25519 **私钥**；公钥放到各物理机部署用户的 `authorized_keys` | `ssh-keygen -t ed25519 -C "proxy-svc-deploy" -f ~/.ssh/proxy_svc_deploy` → `cat ~/.ssh/proxy_svc_deploy` 全文粘贴（详见 2.1） |
| `PROXY_SVC_SSH_KEY_<ALIAS>` | 按机器隔离的私钥，优先于通用项；`<ALIAS>` = `name` 转大写、`-` 转 `_`，如 `CN_PROD_01`。当前只有一台机器时可不配，用通用项即可 | 每台机器重复 2.1，用不同文件名（如 `~/.ssh/proxy_svc_deploy_cn_prod_01`），私钥全文填到带后缀的 Secret，公钥装到该机（详见 2.4） |
| `PROXY_SVC_KNOWN_HOSTS` | 各物理机 host key；必须配置，避免中间人风险 | `ssh-keyscan -H 34.220.98.141` 的输出整段粘贴（详见 2.2） |

> **必填的含义**：每台机器至少要能解析出一把私钥——通用项 `PROXY_SVC_SSH_KEY` 和该机器的 `PROXY_SVC_SSH_KEY_<ALIAS>` **二选一即可**。多台机器可以全部共用通用项（把同一把公钥装到每台机器的 `authorized_keys`），**不是**每台都必须配 `_<ALIAS>`；只有在需要不同机器用不同私钥时才配它，配了就优先于通用项。`PROXY_SVC_KNOWN_HOSTS` 是唯一真正每台都要有对应条目的项（多条 host key 合并到同一个 Secret）。

**Secrets（可选，证书轮换时才配）**

| 名称 | 说明 |
|---|---|
| `PROXY_SVC_TLS_CA` / `PROXY_SVC_TLS_CERT` / `PROXY_SVC_TLS_KEY` | 物理机自己的 CA、服务端证书、服务端私钥，完整 PEM 内容；三项必须同时配，否则脚本保留机器上现有 `pki/` 文件 |
| `PROXY_SVC_TLS_CA_<ALIAS>` 等 | 按机器隔离的证书，优先于通用项；不同公司/机器证书不同时用这种 |

注意：这里的三项证书是**物理机服务端**用的，与第四节上传到 AWS Secrets Manager、供中心服务使用的客户端证书不是一回事。

**Variables（可选）**

| 名称 | 默认值 |
|---|---|
| `PROXY_SVC_SSH_USER` | `deploy`；当前 Lightsail 目标在清单里显式设为 `ec2-user` |
| `PROXY_SVC_SSH_PORT` | `22` |

#### 2.1 生成 SSH 部署密钥（本地执行）

**方式一（推荐）：新生成一把专用 Ed25519 部署密钥。** 与 Lightsail 控制台登录用的密钥分开，便于单独轮换和吊销，也不会把人工运维密钥放进 GitHub Actions。

```bash
ssh-keygen -t ed25519 -C "proxy-svc-deploy" -f ~/.ssh/proxy_svc_deploy
# 提示输入 passphrase 时直接回车两次，私钥必须无密码短语

# ① 私钥全文 → GitHub Secret PROXY_SVC_SSH_KEY
#    多台机器各自不同时用 PROXY_SVC_SSH_KEY_CN_PROD_01
cat ~/.ssh/proxy_svc_deploy

# ② 公钥安装到物理机（用户与 PROXY_SVC_SSH_USER / targets.json 的 ssh_user 一致）
#    Lightsail Amazon Linux 镜像默认用户是 ec2-user；Ubuntu 镜像是 ubuntu
ssh-copy-id -i ~/.ssh/proxy_svc_deploy.pub ec2-user@34.220.98.141
# 或手工追加：
cat ~/.ssh/proxy_svc_deploy.pub   # 粘贴到物理机 ~/.ssh/authorized_keys

# ③ 验证：私钥无 passphrase、能免密登录
ssh-keygen -y -f ~/.ssh/proxy_svc_deploy >/dev/null && echo "私钥可用"
ssh -i ~/.ssh/proxy_svc_deploy ec2-user@34.220.98.141 true
```

**方式二（可选）：复用 Lightsail 创建实例时下载的 `.pem` 私钥。** Lightsail 已把对应公钥装到 `ec2-user` 的 `authorized_keys`，能少装一次公钥，但轮换会影响人工登录，不推荐长期使用。

```bash
cat /path/to/lightsail-key.pem   # 整段（含 BEGIN/END 行）粘贴到 PROXY_SVC_SSH_KEY
ssh-keygen -y -f /path/to/lightsail-key.pem >/dev/null && echo "私钥可用"
```

两种方式粘贴到 GitHub Secret 时都保留 `-----BEGIN ...-----` / `-----END ...-----` 及中间全部内容，不要加引号、不要改行；多台机器用不同密钥时填 `PROXY_SVC_SSH_KEY_CN_PROD_01`（`name` 转大写、`-` 转 `_`），优先于通用项。

#### 2.2 生成 PROXY_SVC_KNOWN_HOSTS（本地执行）

**执行位置**：在你自己的电脑（本地 Mac/任意能连通实例 22 端口的机器）上执行，不是在 GitHub Actions runner 里现场扫描，也不是在物理机内部执行。扫描结果只是一次性生成要粘贴到 GitHub Secret 的文本；以后每次部署 runner 都用这份文本校验主机身份。

```bash
# 在本地执行，确保本机已放行到 34.220.98.141:22 的网络
ssh-keyscan -H 34.220.98.141 > proxy-svc-known_hosts
# 新增机器时追加（每台一行或多行）：
ssh-keyscan -H <新IP> >> proxy-svc-known_hosts

# 建议核对指纹：从实例上取一遍，和扫描结果对比，确认没被中间人替换
ssh ec2-user@34.220.98.141 'ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub'
ssh-keygen -lf proxy-svc-known_hosts
# 如果私钥还没装到机器上，先用 Lightsail 网页终端登录实例执行上面那条 ssh-keygen

# 整段输出粘贴到 Secret PROXY_SVC_KNOWN_HOSTS
cat proxy-svc-known_hosts
```

多台机器时把所有机器的 `ssh-keyscan -H <IP>` 输出**合并进同一个** `PROXY_SVC_KNOWN_HOSTS` Secret。

#### 2.3 生成 TLS 证书（仅需要流水线同步证书时执行）

```bash
bash scripts/gen-proxy-svc-certs.sh

# 依次填入对应 Secret（<ID> 为真实公司 ID）
cat proxy-svc-pki/ca.crt                          # PROXY_SVC_TLS_CA
cat proxy-svc-pki/company-<ID>/server.crt         # PROXY_SVC_TLS_CERT
cat proxy-svc-pki/company-<ID>/server.key         # PROXY_SVC_TLS_KEY（权限 0600，不要外传）
```

若证书已经在物理机上且近期不轮换，**不要配置这三项 Secret**，流水线会保留原证书。`proxy-svc-pki/` 已被 `.gitignore` 忽略，不会误提交私钥。

**如果本地 `build/linux/pki/` 下已有与目标机匹配的证书，可以直接用它们，不必重新生成**。先用 `openssl x509` 核对证书里的公司 ID 和 IP 是否就是目标机：

```bash
openssl x509 -in build/linux/pki/server.crt -noout -subject -ext subjectAltName
# 应看到 CN=proxy-svc-company-<公司ID>、IP Address:<目标机IP>、URI:proxy-svc://company/<公司ID>

# 然后把这三个文件的内容分别填入对应 Secret（推荐按机器隔离）
cat build/linux/pki/ca.crt       # → PROXY_SVC_TLS_CA_CN_PROD_01
cat build/linux/pki/server.crt   # → PROXY_SVC_TLS_CERT_CN_PROD_01
cat build/linux/pki/server.key   # → PROXY_SVC_TLS_KEY_CN_PROD_01
```

注意：`build/` 和 `proxy-svc-pki/` 都已被 `.gitignore` 忽略，**这些证书文件不会随仓库上到 GitHub**，GitHub Actions runner 的 checkout 里看不到它们。所以本地目录里有证书 ≠ 流水线能拿到证书；必须通过上面的 Secret 注入。这样既能用现有证书，也不会把私钥提交进仓库。配置后日志里就不会再出现「发布包未携带证书，保留目标机现有 pki 文件」。

#### 2.4 按机器隔离的私钥 `PROXY_SVC_SSH_KEY_<ALIAS>` 怎么生成（多台机器才需要）

`<ALIAS>` 取 `targets.json` 里的 `name` 转大写、`-` 转 `_`；当前 `cn-prod-01` 对应 `CN_PROD_01`，即 `PROXY_SVC_SSH_KEY_CN_PROD_01`。给每台机器生成一把独立密钥：

```bash
# 第二台机器示例（name: cn-prod-02 → ALIAS: CN_PROD_02）
ssh-keygen -t ed25519 -C "proxy-svc-deploy-cn-prod-02" -f ~/.ssh/proxy_svc_deploy_cn_prod_02
# passphrase 留空

cat ~/.ssh/proxy_svc_deploy_cn_prod_02          # → Secret PROXY_SVC_SSH_KEY_CN_PROD_02
cat ~/.ssh/proxy_svc_deploy_cn_prod_02.pub      # → 该机 ec2-user 的 authorized_keys
ssh-copy-id -i ~/.ssh/proxy_svc_deploy_cn_prod_02.pub ec2-user@<第二台机器的IP>

ssh-keygen -y -f ~/.ssh/proxy_svc_deploy_cn_prod_02 >/dev/null && echo "私钥可用"
```

当前只有 `34.220.98.141` 一台机器，**只配通用项 `PROXY_SVC_SSH_KEY` 就够了**；新增机器并配置了 `_<ALIAS>` 后，该机器优先用隔离密钥，没配则回退到通用项。

### 3. 物理机前置条件（AWS Lightsail）

- 部署用户可通过上面的 SSH 私钥登录。Lightsail Amazon Linux 镜像默认用户是 `ec2-user`（自带免密 sudo，无需额外配 sudoers），Ubuntu 镜像是 `ubuntu`；当前 `targets.json` 已按 Amazon Linux 填 `ec2-user`，换镜像时请改 `ssh_user`。
- **Lightsail 实例防火墙**（控制台：实例 → Networking → IPv4 Firewall）需放行 TCP 22 给 GitHub Actions runner。runner IP 不固定，可放行 `0.0.0.0/0`，或按 GitHub 官方 runner IP 段收紧。追加规则用 `open-instance-public-ports`，不要用 `put-instance-public-ports`（会覆盖 SSH/80/443 等已有规则）：

```bash
aws lightsail open-instance-public-ports \
  --instance-name <实例名> \
  --port-info fromPort=22,toPort=22,protocol=TCP
```

- 业务端口 8843 按第五节放行给中心服务出口 IP；建议给实例绑定静态 IP，避免重建后 `targets.json` 的 `host` 失效。
- 免密 sudo：脚本用 `sudo -n` 执行 `install/cp/mv/rm/mkdir/chmod/systemctl`。镜像默认用户通常已自带免密 sudo；如需给其他用户配置，示例（按需收窄路径）：

```
<用户名> ALL=(root) NOPASSWD: /usr/bin/install, /usr/bin/cp, /usr/bin/mv, /usr/bin/rm, /usr/bin/mkdir, /usr/bin/chmod, /usr/bin/systemctl
```

- 也可把 `PROXY_SVC_SSH_USER`（或清单里的 `ssh_user`）直接设为 `root`，跳过 sudo。
- systemd 正常。
- 首次上线需在物理机设置文件加密主密钥（**不是 GitHub Secret**，流水线不碰 `.env`）：

```bash
openssl rand -base64 32            # 生成一次并妥善保存
sudo vi /etc/proxy-svc/.env        # APPLE_AGENT_FILE_MASTER_KEY=<上一步输出>
sudo chmod 600 /etc/proxy-svc/.env
```

  随后按第四节用 `put-key` / `put-storekit-key` 写入 Apple 密钥；已有数据不会被流水线覆盖。

### 4. 触发部署

Actions → **Deploy proxy-svc to physical machines** → Run workflow：

- `target`：选单台机器或 `all`；
- `ref`：留空用触发分支，也可填指定分支/tag（版本号取实际检出的 HEAD，避免错版）；
- `healthcheck`：默认开启，失败自动回滚。

### 5. 流水线行为

1. 校验 `targets.json` 与所有字段，生成部署矩阵；
2. `go test ./...`，交叉编译 Linux x86-64 静态二进制并打包（**不携带仓库内的默认证书**，避免错公司证书上机）；
3. 每台机器按 `company_id` 渲染配置、按 secret 注入该机证书，重新打包；
4. SSH 上传发布包和 `deploy/install-proxy-svc.sh`，远程执行：二进制先写 `.new` 再原子替换，旧版留作 `proxy-svc.prev`；已有 `config.yaml`、`.env`、`data/` **一律不覆盖**；安装 systemd unit → `daemon-reload` → `enable` → `restart`；
5. 本机 `curl https://127.0.0.1:8843/apple/health` 重试 10 次（每次间隔 2 秒），失败恢复 `.prev` 并重启；
6. Summary 展示目标、版本、公司 ID 和包 SHA256。

### 6. 注意事项与手动回滚

- 首装时若目标机没有 `config.yaml` 且清单未填 `company_id`，脚本会拒绝安装默认的 `companyId: 1`；填好真实公司 ID 再跑。
- 若清单填了 `company_id`，而目标机现有配置公司 ID 不一致，流水线会直接失败，不会跨公司部署。
- `.env` 里的 `APPLE_AGENT_FILE_MASTER_KEY` 和 `data/` 密钥文件仍按第三节（Linux 物理机部署）手工初始化/写入，流水线不碰。
- 日志 `[proxy-svc deploy] 发布包未携带证书，保留目标机现有 pki 文件` 是**正常提示，不是报错**：表示没配置 TLS Secret，脚本保留了物理机上已有的证书。若目标机证书正确可忽略；首装或轮换时按 2.3 把证书内容填进 Secret。
- 证书身份要与 `targets.json` 的 `company_id` 一致：当前 `build/linux/pki/server.crt` 的 CN 是 `proxy-svc-company-5`、SAN 含 IP `34.220.98.141`。如果这台机器就是公司 5，`company_id` 应填 `"5"`；填 `"1"` 会与证书身份不一致，启动或 `put-key` 时会报 `machine identity mismatch`。
- 需要手动回滚时在物理机执行：`sudo cp -p /opt/proxy-svc/proxy-svc.prev /opt/proxy-svc/proxy-svc && sudo systemctl restart proxy-svc`。
