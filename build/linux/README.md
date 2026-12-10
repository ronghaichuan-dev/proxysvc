# proxy-svc 测试包（Linux x86-64 / macOS arm64）

proxy-svc 是前台进程，不内置后台子命令； Linux 生产用包内 systemd unit 托管，Mac 本机直接前台运行验证。两个可执行文件共用同一份明文调试配置。

## 包内容

```
proxy-svc                  Linux x86-64 可执行文件（ELF 静态链接，无系统依赖）
proxy-svc-mac              macOS arm64 可执行文件（在 Mac 本机测试用这个）
config/config.dev.yaml     dev 明文调试配置（companyId=1，端口 8843，无 TLS/HMAC）
config/config.prod.yaml    生产配置模板（路径按 /opt/proxy-svc 布局，mTLS + HMAC）
systemd/proxy-svc.service  systemd unit（开机自启 + 崩溃拉起）
systemd/.env.example       环境变量模板（APPLE_AGENT_FILE_MASTER_KEY）
systemd/install.sh         一键安装脚本（需 root）
pki/ca.crt                 mTLS 客户端 CA 证书
pki/server.crt             服务端证书（路径以 config/config.prod.yaml 为准）
pki/server.key             服务端私钥（权限 600，路径以配置为准）
```

## 快速测试（前台）

**Mac 本机**（Apple Silicon）：进入目录，用 `proxy-svc-mac`，Ctrl+C 停止（走 SIGINT 优雅退出）：

```bash
./proxy-svc-mac -gf.gcfg.file=config/config.dev.yaml       # 前台启动，终端保持运行
# 另开一个终端：
curl http://127.0.0.1:8843/apple/health                   # {"companyId":1,"status":"ok"}
# 回到启动终端按 Ctrl+C 停止
```

**Linux x86-64 机器**：把 `proxy-svc` + `config/` 拷过去（或解 `proxy-svc-linux-x64.tar.gz`），用 `proxy-svc`，命令同上（把 `proxy-svc-mac` 换成 `proxy-svc`）。

> 注意：Linux x86-64 二进制在 arm64 Mac 上会报 `exec format error`，反之亦然，按平台选对文件。

程序不产生 `proxy-svc.log` / `proxy-svc.pid`；日志直接输出到启动它的终端（systemd 模式下进 journald）。

## 生产部署（systemd 开机自启）

Linux 物理机用 systemd 托管：程序是前台进程，systemd 负责后台化、开机自启、崩溃拉起和日志收集。一键安装：

```bash
sudo bash systemd/install.sh
```

脚本会安装二进制到 `/opt/proxy-svc/`、unit 到 `/etc/systemd/system/proxy-svc.service`、环境变量模板到 `/etc/proxy-svc/.env`（已存在的文件不覆盖）。之后按顺序：

```bash
# 1) 改配置：公司 ID、证书路径、密钥文件路径
sudo vi /opt/proxy-svc/config/config.yaml

# 2) 填文件加密主密钥（32 字节 base64，须与 put-key 写入时一致）
sudo vi /etc/proxy-svc/.env       # APPLE_AGENT_FILE_MASTER_KEY=<...>
sudo chmod 600 /etc/proxy-svc/.env

# 3) 写入 Apple 密钥（在物理机上执行，stdin 传 secret）
echo '{"key_id":"...","secret":"..."}' | \
  sudo /opt/proxy-svc/proxy-svc put-key -gf.gcfg.file=/opt/proxy-svc/config/config.yaml

# 4) 启动 + 开机自启
sudo systemctl enable --now proxy-svc

# 5) 验证
sudo systemctl status proxy-svc
journalctl -u proxy-svc -f
```

常用运维：

```bash
sudo systemctl restart proxy-svc     # 重启
sudo systemctl stop proxy-svc        # 停止（程序走 SIGTERM 优雅退出，内部 10s 超时）
sudo systemctl disable proxy-svc     # 取消开机自启
```

关键点：
- 程序本身是前台进程，没有 `-d`/`daemon`/`status`/`stop` 子命令；启停一律用 `systemctl`；
- 配置用绝对路径 `-gf.gcfg.file=/opt/proxy-svc/config/config.yaml`，避免文件名匹配合并；
- 日志走 stdout → journald；
- `EnvironmentFile=-/etc/proxy-svc/.env` 用 `-` 前缀表示文件缺失不报错；缺主密钥时 HMAC 密钥会明文落盘，生产务必设置。文件是 systemd `KEY=VALUE` 格式，**不要写 `export`**（与通用 dotenv 不同）。

## 说明

- 该包同时包含 dev 明文配置（`./data/` 相对路径，首次启动自动创建）和生产用 mTLS 证书（`pki/`）；生产请用包内 `config/config.prod.yaml` 或 `cmd/proxy-svc/config/config.yaml` 配 mTLS + HMAC，证书路径按实际公司 ID 调整。
- **配置路径注意**：`-gf.gcfg.file=config/config.dev.yaml` 用的是**文件名**匹配机制。若在源码仓库目录附近启动，GoFrame 可能把同名文件合并进来。请把整个包拷到独立目录再运行，或改用一个不重名的配置文件名。
- 若目标机是 ARM64（如 ARM 服务器/树莓派），此 x86-64 包不能运行，按下方「重新编译」生成对应架构的版本。
- 改了配置后重启进程：前台模式 Ctrl+C 后重跑；systemd 模式用 `sudo systemctl restart proxy-svc`。

## 重新编译

在 `proxy-svc` 仓库根目录执行（需要 Go 工具链）：

```bash
cd /path/to/proxy-svc

# Linux x86-64（包内 proxy-svc，静态链接无系统依赖）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o build/linux/proxy-svc ./cmd/proxy-svc

# macOS arm64（包内 proxy-svc-mac，在 Apple Silicon Mac 上本机测试用）
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o build/linux/proxy-svc-mac ./cmd/proxy-svc

# Linux ARM64（ARM 服务器/树莓派等目标机需要时再编）
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o build/linux/proxy-svc-arm64 ./cmd/proxy-svc
```

> 编译阶段**不要**指定 `-gf.gcfg.file`；配置文件统一在启动时用 `-gf.gcfg.file=config/config.dev.yaml` 指定。

重新编译并打包（在 `proxy-svc` 仓库根目录执行，脚本会按 `config/config.prod.yaml` 中的证书路径校验并打包，不修改配置、不搬移证书）：

```bash
bash scripts/build-proxy-svc-package.sh
```
