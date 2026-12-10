#!/usr/bin/env bash
#
# 在离线签发机上生成 / 签发 proxy-svc mTLS 证书。
#
# 规则与代码严格对齐（cmd/proxy-svc/router/tls.go、internal/consts/apple_agent.go）：
#   - 服务端证书 CN = proxy-svc-company-<公司ID>
#   - 服务端证书 SAN 必须携带 URI:proxy-svc://company/<公司ID>（机器身份锚点）
#   - 服务端证书 EKU = serverAuth；中心客户端证书 EKU = clientAuth
#   - 服务端与客户端必须由同一个 CA 签发（物理机 clientCAFile 与中心 caFile 指向它）
#
# 用法：
#   ./gen-proxy-svc-certs.sh [输出目录]
#
# 安全约定：
#   - 本脚本只能在离线签发机执行，ca.key 永不离开本机。
#   - 已存在 CA 时默认拒绝重新生成，避免误轮换导致全网重签。
#   - 如需整体轮换 PKI，显式设置 ROTATE_CA=1 并自行做好 CA bundle 过渡。
#
set -euo pipefail

# ======================== 配置区 ========================

OUT_DIR="${1:-./proxy-svc-pki}"

KEY_BITS=2048
CA_DAYS=3650        # CA 有效期（天）
CERT_DAYS=825       # 服务端/客户端证书有效期（天）

CA_SUBJ="/CN=Rslytics Proxy SVC CA"
CLIENT_NAME="center-client"   # 中心共用客户端证书文件名前缀

# 重签服务端证书时是否复用已有 server.key。
# 仅证书到期续签用 true；私钥疑似泄露时必须改 false。
REUSE_SERVER_KEY="${REUSE_SERVER_KEY:-true}"

# 是否强制重新生成 CA（默认拒绝）。
ROTATE_CA="${ROTATE_CA:-0}"

# 公司清单：公司ID|中心访问用的DNS|中心访问用的IP
# DNS / IP 至少填一个；两者都填会同时写入 SAN。
# 每家公司一台物理机，一台机器只签一张服务端证书。
COMPANIES=(
  "5|172.26.0.2|34.220.98.141"
)

# ======================== 配置区结束 ========================

command -v openssl >/dev/null 2>&1 || { echo "openssl 未安装" >&2; exit 1; }

mkdir -p "$OUT_DIR"
chmod 700 "$OUT_DIR"

CA_KEY="$OUT_DIR/ca.key"
CA_CRT="$OUT_DIR/ca.crt"
CA_SRL="$OUT_DIR/ca.srl"

# ---------- 1. CA ----------
if [[ -f "$CA_KEY" && -f "$CA_CRT" && "$ROTATE_CA" != "1" ]]; then
  echo "[CA] 已存在 ${CA_CRT} / ${CA_KEY}，复用现有 CA（不重新签发）。"
elif [[ "$ROTATE_CA" == "1" ]]; then
  echo "[CA] ROTATE_CA=1，生成新 CA：请确认已准备好 CA bundle 过渡！" >&2
  openssl req -x509 -newkey "rsa:${KEY_BITS}" -nodes \
    -keyout "$CA_KEY" -out "$CA_CRT" \
    -days "$CA_DAYS" -subj "$CA_SUBJ"
else
  echo "[CA] 生成新 CA：$CA_CRT"
  openssl req -x509 -newkey "rsa:${KEY_BITS}" -nodes \
    -keyout "$CA_KEY" -out "$CA_CRT" \
    -days "$CA_DAYS" -subj "$CA_SUBJ"
fi
chmod 600 "$CA_KEY"
chmod 644 "$CA_CRT"

# ---------- 通用签发函数 ----------
# 参数：csr ext out_prefix
issue() {
  local csr="$1" ext="$2" prefix="$3"
  local serial_arg=(-CAserial "$CA_SRL")
  [[ -f "$CA_SRL" ]] || serial_arg=(-CAcreateserial)

  openssl x509 -req -in "$csr" \
    -CA "$CA_CRT" -CAkey "$CA_KEY" \
    "${serial_arg[@]}" \
    -out "${prefix}.crt" -days "$CERT_DAYS" \
    -extfile "$ext"
}

# ---------- 2. 每家公司服务端证书 ----------
for entry in "${COMPANIES[@]}"; do
  IFS='|' read -r company_id server_dns server_ip <<< "$entry"
  company_id="$(echo "$company_id" | tr -d '[:space:]')"
  server_dns="$(echo "$server_dns" | tr -d '[:space:]')"
  server_ip="$(echo "$server_ip" | tr -d '[:space:]')"

  if ! [[ "$company_id" =~ ^[1-9][0-9]*$ ]]; then
    echo "[跳过] 非法公司ID: $entry" >&2
    continue
  fi
  if [[ -z "$server_dns" && -z "$server_ip" ]]; then
    echo "[跳过] 公司 $company_id 未配置 DNS 或 IP" >&2
    continue
  fi

  dir="$OUT_DIR/company-${company_id}"
  mkdir -p "$dir"
  chmod 700 "$dir"

  key="$dir/server.key"
  csr="$dir/server.csr"
  ext="$dir/server.ext"
  crt="$dir/server.crt"

  if [[ "$REUSE_SERVER_KEY" == "true" && -f "$key" ]]; then
    echo "[公司 $company_id] 复用现有 server.key"
    openssl req -new -key "$key" -out "$csr" \
      -subj "/CN=proxy-svc-company-${company_id}"
  else
    echo "[公司 $company_id] 生成新 server.key"
    openssl req -newkey "rsa:${KEY_BITS}" -nodes \
      -keyout "$key" -out "$csr" \
      -subj "/CN=proxy-svc-company-${company_id}"
  fi
  chmod 600 "$key"

  # 构造 SAN：DNS / IP 可选，URI 必带（put-key 机器身份校验依赖它）
  san="URI:proxy-svc://company/${company_id}"
  [[ -n "$server_dns" ]] && san="DNS:${server_dns},${san}"
  [[ -n "$server_ip" ]] && san="IP:${server_ip},${san}"

  cat > "$ext" <<EOF
basicConstraints=CA:FALSE
keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=${san}
EOF

  issue "$csr" "$ext" "$dir/server"
  echo "[公司 $company_id] 已签发 server.crt，SAN=${san}"
done

# ---------- 3. 中心客户端证书（所有物理机共用，由同一 CA 签发）----------
client_dir="$OUT_DIR/client"
mkdir -p "$client_dir"
chmod 700 "$client_dir"

client_key="$client_dir/${CLIENT_NAME}.key"
client_csr="$client_dir/${CLIENT_NAME}.csr"
client_ext="$client_dir/${CLIENT_NAME}.ext"
client_crt="$client_dir/${CLIENT_NAME}.crt"

echo "[中心] 生成客户端证书"
openssl req -newkey "rsa:${KEY_BITS}" -nodes \
  -keyout "$client_key" -out "$client_csr" \
  -subj "/CN=${CLIENT_NAME}"
chmod 600 "$client_key"

cat > "$client_ext" <<EOF
basicConstraints=CA:FALSE
keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=clientAuth
EOF

issue "$client_csr" "$client_ext" "$client_dir/${CLIENT_NAME}"

# ---------- 4. 校验 ----------
echo
echo "========== 校验 =========="
openssl verify -CAfile "$CA_CRT" "$client_crt"

for entry in "${COMPANIES[@]}"; do
  IFS='|' read -r company_id _ _ <<< "$entry"
  company_id="$(echo "$company_id" | tr -d '[:space:]')"
  crt="$OUT_DIR/company-${company_id}/server.crt"
  [[ -f "$crt" ]] || continue
  openssl verify -CAfile "$CA_CRT" "$crt"
  echo "--- 公司 $company_id 服务端证书关键字段 ---"
  openssl x509 -in "$crt" -noout -subject
  openssl x509 -in "$crt" -noout -ext subjectAltName
  openssl x509 -in "$crt" -noout -ext extendedKeyUsage
done

echo
echo "========== 分发清单 =========="
echo "每台物理机（以公司 1 为例）需要："
echo "  $OUT_DIR/company-1/server.crt  ->  apple.agent.tls.certFile"
echo "  $OUT_DIR/company-1/server.key  ->  apple.agent.tls.keyFile（权限 0600）"
echo "  $CA_CRT                        ->  apple.agent.tls.clientCAFile"
echo
echo "中心服务（admin/collector/job/webhook）需要："
echo "  $client_crt                    ->  apple.remote.tls.certFile"
echo "  $client_key                    ->  apple.remote.tls.keyFile（权限 0600）"
echo "  $CA_CRT                        ->  apple.remote.tls.caFile"
echo
echo "注意：ca.key 只能留在本机，禁止复制到物理机或中心服务器。"
