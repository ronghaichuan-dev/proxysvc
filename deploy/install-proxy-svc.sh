#!/usr/bin/env bash
# 在目标物理机上原子替换 proxy-svc 二进制、systemd unit、可选配置与证书。
# 用法：bash install-proxy-svc.sh <release_version> <archive_path> <expected_company_id> <do_healthcheck> [health_url]
# 设计要点：配置与 .env 已存在时不覆盖；companyId 不一致直接拒绝；健康检查失败自动回滚二进制。
set -euo pipefail

RELEASE_VERSION="${1:-}"
ARCHIVE_PATH="${2:-}"
EXPECTED_COMPANY_ID="${3:-}"
DO_HEALTHCHECK="${4:-1}"
HEALTH_URL="${5:-https://127.0.0.1:8843/apple/health}"

INSTALL_DIR="/opt/proxy-svc"
ENV_DIR="/etc/proxy-svc"
UNIT_FILE="/etc/systemd/system/proxy-svc.service"
BACKUP_BIN="${INSTALL_DIR}/proxy-svc.prev"
STAGING_DIR="$(mktemp -d /tmp/proxy-svc-deploy.XXXXXX)"

# cleanup 在退出时清理临时解压目录以及本次上传的发布包和脚本，避免 /tmp 残留。
cleanup() {
  rm -rf "$STAGING_DIR"
  if [[ -n "$ARCHIVE_PATH" ]]; then
    rm -f "$ARCHIVE_PATH"
  fi
  # 只清理流水线上传到 /tmp 的脚本，避免误删本地仓库里的同名文件。
  case "$0" in
    /tmp/proxy-svc-*.sh) rm -f -- "$0" ;;
  esac
}
trap cleanup EXIT

# fail 输出统一格式的错误信息并以非零状态退出，由 trap 完成清理。
fail() {
  echo "[proxy-svc deploy] ERROR: $*" >&2
  exit 1
}

# run_sudo 在 root 下直接执行命令，普通用户下要求免密 sudo（sudo -n）。
run_sudo() {
  if [[ "$(id -u)" -eq 0 ]]; then
    "$@"
  else
    sudo -n "$@"
  fi
}

# config_value 从简单 YAML 的 key: value 结构里读取第一个匹配值，去掉注释、引号和空白。
# 第三个参数传 tls 时只在 apple.agent.tls 段内查找，避免 keyFile 命中上一层的 agent.keyFile。
config_value() {
  local key="$1"
  local file="$2"
  local scope="${3:-}"
  awk -v key="$key" -v scope="$scope" '
    /^[[:space:]]*tls:[[:space:]]*$/ { in_tls = (scope == "tls"); next }
    {
      if (scope == "tls" && !in_tls) next
      if ($0 ~ "^[[:space:]]*" key ":") {
        sub(/^[^:]*:[[:space:]]*/, "", $0)
        print
        exit
      }
    }
  ' "$file" | sed -E "s/[[:space:]]+#.*$//; s/^[[:space:]]+//; s/[[:space:]]+$//; s/^\"//; s/\"$//; s/^'//; s/'$//"
}

# rollback 在健康检查失败时恢复上一版二进制并重启服务，保证物理机不长时间处于不可用状态。
rollback() {
  echo "[proxy-svc deploy] 健康检查失败，开始回滚二进制" >&2
  if run_sudo test -f "$BACKUP_BIN"; then
    run_sudo mv -f "$BACKUP_BIN" "${INSTALL_DIR}/proxy-svc"
  else
    run_sudo rm -f "${INSTALL_DIR}/proxy-svc"
  fi
  if run_sudo systemctl is-active --quiet proxy-svc; then
    run_sudo systemctl restart proxy-svc
  fi
}

# --- 参数校验 ---
[[ "$RELEASE_VERSION" =~ ^[A-Za-z0-9._-]+$ ]] || fail "release_version 含非法字符：$RELEASE_VERSION"
[[ -n "$ARCHIVE_PATH" && -f "$ARCHIVE_PATH" ]] || fail "发布包不存在：$ARCHIVE_PATH"
[[ "$DO_HEALTHCHECK" == "0" || "$DO_HEALTHCHECK" == "1" ]] || fail "do_healthcheck 只能是 0 或 1：$DO_HEALTHCHECK"
[[ "$HEALTH_URL" =~ ^https?://[A-Za-z0-9.:/_-]+$ ]] || fail "health_url 格式非法：$HEALTH_URL"

if [[ -n "$EXPECTED_COMPANY_ID" ]]; then
  [[ "$EXPECTED_COMPANY_ID" =~ ^[0-9]+$ ]] || fail "expected_company_id 必须是纯数字：$EXPECTED_COMPANY_ID"
fi

# --- 解包与文件完整性检查 ---
tar -xzf "$ARCHIVE_PATH" -C "$STAGING_DIR"
for f in proxy-svc config/config.prod.yaml systemd/proxy-svc.service systemd/.env.example; do
  [[ -f "${STAGING_DIR}/${f}" ]] || fail "发布包缺少文件：$f"
done

# --- 公司身份校验：禁止把错公司的包部署到物理机 ---
if [[ -n "$EXPECTED_COMPANY_ID" ]]; then
  staged_cid="$(config_value companyId "${STAGING_DIR}/config/config.prod.yaml")"
  [[ "$staged_cid" == "$EXPECTED_COMPANY_ID" ]] \
    || fail "发布包 companyId=${staged_cid:-<空>} 与目标期望 ${EXPECTED_COMPANY_ID} 不一致"
  if run_sudo test -f "${INSTALL_DIR}/config/config.yaml"; then
    run_sudo cp "${INSTALL_DIR}/config/config.yaml" "${STAGING_DIR}/current-config.yaml"
    current_cid="$(config_value companyId "${STAGING_DIR}/current-config.yaml")"
    [[ "$current_cid" == "$EXPECTED_COMPANY_ID" ]] \
      || fail "目标机现有 companyId=${current_cid:-<空>} 与期望 ${EXPECTED_COMPANY_ID} 不一致，拒绝跨公司部署"
  fi
fi

# --- 安装二进制与目录 ---
run_sudo mkdir -p "${INSTALL_DIR}/config" "${INSTALL_DIR}/data" "${INSTALL_DIR}/pki" "$ENV_DIR"
if run_sudo test -f "${INSTALL_DIR}/proxy-svc"; then
  run_sudo cp -p "${INSTALL_DIR}/proxy-svc" "$BACKUP_BIN"
fi
run_sudo install -m 0755 "${STAGING_DIR}/proxy-svc" "${INSTALL_DIR}/proxy-svc.new"
run_sudo mv -f "${INSTALL_DIR}/proxy-svc.new" "${INSTALL_DIR}/proxy-svc"

# --- 配置与环境文件：已存在则保留，避免覆盖本机密钥和主密钥 ---
if ! run_sudo test -f "${INSTALL_DIR}/config/config.yaml"; then
  [[ -n "$EXPECTED_COMPANY_ID" ]] \
    || fail "目标机缺少 config.yaml，且流水线未配置 company_id，拒绝安装默认 companyId=1 的配置"
  run_sudo install -m 0644 "${STAGING_DIR}/config/config.prod.yaml" "${INSTALL_DIR}/config/config.yaml"
  echo "[proxy-svc deploy] 已首次安装 config.yaml（companyId=${EXPECTED_COMPANY_ID}）"
else
  echo "[proxy-svc deploy] 保留目标机现有 config.yaml"
fi
if ! run_sudo test -f "${ENV_DIR}/.env"; then
  run_sudo install -m 0600 "${STAGING_DIR}/systemd/.env.example" "${ENV_DIR}/.env"
  echo "[proxy-svc deploy] 已首次安装 .env，请填入 APPLE_AGENT_FILE_MASTER_KEY"
fi
run_sudo chmod 0600 "${ENV_DIR}/.env"

# --- 证书：发布包携带三项证书时按生效配置安装，否则保留目标机现有证书 ---
pki_count=0
for f in ca.crt server.crt server.key; do
  [[ -f "${STAGING_DIR}/pki/${f}" ]] && pki_count=$((pki_count + 1))
done
if (( pki_count > 0 )); then
  [[ "$pki_count" -eq 3 ]] || fail "发布包内 pki 证书不完整（需要 ca.crt / server.crt / server.key）"
  run_sudo cp "${INSTALL_DIR}/config/config.yaml" "${STAGING_DIR}/effective-config.yaml"
  ca_path="$(config_value clientCAFile "${STAGING_DIR}/effective-config.yaml" tls)"
  cert_path="$(config_value certFile "${STAGING_DIR}/effective-config.yaml" tls)"
  key_path="$(config_value keyFile "${STAGING_DIR}/effective-config.yaml" tls)"
  [[ "$ca_path" == /* && "$cert_path" == /* && "$key_path" == /* ]] \
    || fail "配置中的证书路径必须是绝对路径：$ca_path / $cert_path / $key_path"
  run_sudo mkdir -p "$(dirname "$ca_path")" "$(dirname "$cert_path")" "$(dirname "$key_path")"
  run_sudo install -m 0644 "${STAGING_DIR}/pki/ca.crt" "$ca_path"
  run_sudo install -m 0644 "${STAGING_DIR}/pki/server.crt" "$cert_path"
  run_sudo install -m 0600 "${STAGING_DIR}/pki/server.key" "$key_path"
  echo "[proxy-svc deploy] 已更新 mTLS 证书"
else
  echo "[proxy-svc deploy] 发布包未携带证书，保留目标机现有 pki 文件"
fi

# --- systemd 切换版本 ---
printf 'version=%s\n' "$RELEASE_VERSION" > "${STAGING_DIR}/RELEASE"
run_sudo install -m 0644 "${STAGING_DIR}/RELEASE" "${INSTALL_DIR}/RELEASE"
run_sudo mkdir -p "$(dirname "$UNIT_FILE")"
run_sudo install -m 0644 "${STAGING_DIR}/systemd/proxy-svc.service" "$UNIT_FILE"
run_sudo systemctl daemon-reload
run_sudo systemctl enable proxy-svc >/dev/null
if run_sudo systemctl is-active --quiet proxy-svc; then
  run_sudo systemctl restart proxy-svc
else
  run_sudo systemctl start proxy-svc
fi

# --- 健康检查与失败回滚 ---
if [[ "$DO_HEALTHCHECK" == "1" ]]; then
  healthy=0
  for _ in $(seq 1 10); do
    if curl -fsS -k --max-time 3 "$HEALTH_URL" >/dev/null 2>&1; then
      healthy=1
      break
    fi
    sleep 2
  done
  if [[ "$healthy" -ne 1 ]]; then
    echo "[proxy-svc deploy] 健康检查响应：$HEALTH_URL" >&2
    curl -sS -k --max-time 3 "$HEALTH_URL" >&2 || true
    rollback
    echo "[proxy-svc deploy] 排查提示：journalctl -u proxy-svc -n 100；检查 /etc/proxy-svc/.env 主密钥与 config.yaml" >&2
    fail "健康检查未通过，已回滚到上一版本"
  fi
  echo "[proxy-svc deploy] 健康检查通过：$HEALTH_URL"
else
  echo "[proxy-svc deploy] 已跳过健康检查"
fi

echo "[proxy-svc deploy] 部署完成：version=${RELEASE_VERSION}"
run_sudo systemctl --no-pager --lines=0 status proxy-svc || true
