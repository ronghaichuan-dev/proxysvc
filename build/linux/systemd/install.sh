#!/usr/bin/env bash
# proxy-svc systemd 一键安装脚本（在解压后的包目录运行，需 root）。
# 用法：sudo bash systemd/install.sh
set -euo pipefail

PKG_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALL_DIR="/opt/proxy-svc"
ENV_DIR="/etc/proxy-svc"
SERVICE_FILE="/etc/systemd/system/proxy-svc.service"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "请用 root 运行：sudo bash systemd/install.sh" >&2
  exit 1
fi

for f in "$PKG_DIR/proxy-svc" "$PKG_DIR/config/config.prod.yaml" "$PKG_DIR/systemd/proxy-svc.service" "$PKG_DIR/systemd/.env.example"; do
  if [[ ! -f "$f" ]]; then
    echo "缺少文件：$f（请在完整解压目录运行）" >&2
    exit 2
  fi
done

echo "==> 创建目录 $INSTALL_DIR/{config,data,pki} 与 $ENV_DIR"
mkdir -p "$INSTALL_DIR/config" "$INSTALL_DIR/data" "$INSTALL_DIR/pki" "$ENV_DIR"

echo "==> 安装二进制与配置"
# 兼容解压目录正好是 /opt/proxy-svc 的场景：源与目标为同一文件时 install 会报错，改为仅确保可执行位。
if [[ "$PKG_DIR/proxy-svc" -ef "$INSTALL_DIR/proxy-svc" ]]; then
  chmod 0755 "$INSTALL_DIR/proxy-svc"
  echo "    解压目录即安装目录，跳过二进制复制"
else
  install -m 0755 "$PKG_DIR/proxy-svc" "$INSTALL_DIR/proxy-svc"
fi
if [[ ! -f "$INSTALL_DIR/config/config.yaml" ]]; then
  install -m 0644 "$PKG_DIR/config/config.prod.yaml" "$INSTALL_DIR/config/config.yaml"
  echo "    已生成 $INSTALL_DIR/config/config.yaml（请按实际公司 ID / 证书路径修改）"
else
  echo "    保留现有 $INSTALL_DIR/config/config.yaml（未覆盖）"
fi

echo "==> 安装 systemd unit"
install -m 0644 "$PKG_DIR/systemd/proxy-svc.service" "$SERVICE_FILE"

if [[ ! -f "$ENV_DIR/.env" ]]; then
  install -m 0600 "$PKG_DIR/systemd/.env.example" "$ENV_DIR/.env"
  echo "    已生成 $ENV_DIR/.env（请填入 APPLE_AGENT_FILE_MASTER_KEY）"
else
  echo "    保留现有 $ENV_DIR/.env（未覆盖）"
fi
chmod 0600 "$ENV_DIR/.env"

echo "==> daemon-reload"
systemctl daemon-reload

cat <<EOF

安装完成。接下来按顺序操作：

1) 修改配置：$INSTALL_DIR/config/config.yaml
   - companyId 改为本公司 ID
   - tls 三项证书路径指向 $INSTALL_DIR/pki/ 下的实际文件
   - 用 put-key / put-storekit-key 写入密钥（写入与运行须用同一份 config.yaml）

2) 设置主密钥：$ENV_DIR/.env
   - APPLE_AGENT_FILE_MASTER_KEY=<base64 32 字节>
   - 注意是 systemd EnvironmentFile 格式：KEY=VALUE，不要写 export

3) 启动并开机自启：
   systemctl enable --now proxy-svc

4) 查看状态与日志：
   systemctl status proxy-svc
   journalctl -u proxy-svc -f
   curl -s http://127.0.0.1:8843/apple/health    # 生产为 HTTPS + mTLS，需带客户端证书

注意：proxy-svc 是前台进程，不提供 -d / status / stop 子命令，
     启停统一用 systemctl start|stop|restart proxy-svc。
EOF
