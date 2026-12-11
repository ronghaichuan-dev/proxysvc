#!/usr/bin/env bash
#
# 向 proxy-svc 发起一次 AdServices 归因请求（ads.GetAttributionInfo），用于联调验证。
#
# 请求链路（与中心服务一致）：
#   1. POST https://<host>:8843/apple/invoke，body 是统一信封 Request；
#   2. method = ads.GetAttributionInfo，payload = {"token":"<AdServices token>"}；
#   3. 五个请求头：Company / Key-Id / Timestamp / Nonce / Signature；
#   4. 签名 = HMAC-SHA256(secret, keyId + "\n" + timestamp + "\n" + nonce + "\n" + body)，取十六进制；
#   5. 双向 TLS：客户端带 center-client 证书，并用 CA 校验服务端证书。
#
# 注意：归因请求不需要 AccountRef（aggregation 方法不加载账号凭证）；secret 只用于本地签名，不出现在请求里。
#
# 用法：
#   KEY_ID=apple-agent-5-xxxx SECRET=xxxx ./test-attribution-request.sh <attribution-token>
#   cat token.txt | KEY_ID=... SECRET=... ./test-attribution-request.sh        # 从 stdin 读 token
#
# 必填：
#   KEY_ID   put-key 写入 agent 的 keyId（非敏感）
#   SECRET   与该 keyId 配对的 secret（敏感，仅本地签名用；与 put-key 写入时一致）
#   TOKEN    AdServices attribution token，可命令行传入、TOKEN 环境变量传入或 stdin 读入
#
# 可选环境变量：
#   PROXY_URL       目标地址，默认 https://34.220.98.141:8843
#   COMPANY_ID      目标公司 ID，默认 5
#   CLIENT_CERT     mTLS 客户端证书，默认脚本上一级的 proxy-svc-pki/client/center-client.crt
#   CLIENT_KEY      mTLS 客户端私钥，默认 proxy-svc-pki/client/center-client.key
#   CA_CRT          校验服务端证书的 CA，默认 proxy-svc-pki/ca.crt
#   CURL_TIMEOUT    超时秒数，默认 30
#
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

PROXY_URL="${PROXY_URL:-https://34.220.98.141:8843}"
COMPANY_ID="${COMPANY_ID:-5}"
CLIENT_CERT="${CLIENT_CERT:-${ROOT_DIR}/proxy-svc-pki/client/center-client.crt}"
CLIENT_KEY="${CLIENT_KEY:-${ROOT_DIR}/proxy-svc-pki/client/center-client.key}"
CA_CRT="${CA_CRT:-${ROOT_DIR}/proxy-svc-pki/ca.crt}"
CURL_TIMEOUT="${CURL_TIMEOUT:-30}"

command -v curl >/dev/null 2>&1 || { echo "缺少 curl" >&2; exit 1; }
command -v openssl >/dev/null 2>&1 || { echo "缺少 openssl" >&2; exit 1; }
command -v jq >/dev/null 2>&1 || { echo "缺少 jq（用于构造 JSON）" >&2; exit 1; }

if [[ $# -gt 0 ]]; then
  TOKEN="$1"
elif [[ -n "${TOKEN:-}" ]]; then
  : # 由环境变量提供
elif [[ ! -t 0 ]]; then
  TOKEN="$(cat)"
else
  echo "用法: KEY_ID=<keyId> SECRET=<secret> $0 <attribution-token>（也可用 TOKEN 环境变量或 stdin）" >&2
  exit 1
fi

: "${KEY_ID:?请设置 KEY_ID（put-key 写入的 keyId）}"
: "${SECRET:?请设置 SECRET（put-key 写入的 secret，仅本地签名用）}"
: "${TOKEN:?归因 token 不能为空}"

[[ "$COMPANY_ID" =~ ^[0-9]+$ ]] || { echo "COMPANY_ID 必须是十进制数字" >&2; exit 1; }
for f in "$CLIENT_CERT" "$CLIENT_KEY" "$CA_CRT"; do
  [[ -f "$f" ]] || { echo "缺少证书文件: $f" >&2; exit 1; }
done

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT
BODY_FILE="${TMP_DIR}/body.json"
SIGN_FILE="${TMP_DIR}/sign.bin"
RESP_FILE="${TMP_DIR}/response.json"

# 构造统一信封；company_id 必须是 JSON 数字，token 里的特殊字符由 jq 转义。
jq -nc --arg token "$TOKEN" --argjson cid "$COMPANY_ID" \
  '{method:"ads.GetAttributionInfo",company_id:$cid,payload:{token:$token}}' >"$BODY_FILE"

# 签名内容严格按服务端 verifySignature 的顺序拼接：前三行各带换行，随后紧接原始 body 字节。
TIMESTAMP="$(date +%s)"
NONCE="$(openssl rand -hex 16)"
{
  printf '%s\n' "$KEY_ID" "$TIMESTAMP" "$NONCE"
  cat "$BODY_FILE"
} > "$SIGN_FILE"
SIGNATURE="$(openssl dgst -sha256 -hmac "$SECRET" -hex "$SIGN_FILE" | awk '{print $2}')"

echo "[attribution] POST ${PROXY_URL}/apple/invoke" >&2
echo "[attribution] companyId=${COMPANY_ID} keyId=${KEY_ID} nonce=${NONCE}" >&2

HTTP_CODE="$(curl -sS --max-time "$CURL_TIMEOUT" \
  --cacert "$CA_CRT" --cert "$CLIENT_CERT" --key "$CLIENT_KEY" \
  -o "$RESP_FILE" -w '%{http_code}' \
  -X POST "${PROXY_URL}/apple/invoke" \
  -H 'Content-Type: application/json' \
  -H "X-Apple-Remote-Company: ${COMPANY_ID}" \
  -H "X-Apple-Remote-Key-Id: ${KEY_ID}" \
  -H "X-Apple-Remote-Timestamp: ${TIMESTAMP}" \
  -H "X-Apple-Remote-Nonce: ${NONCE}" \
  -H "X-Apple-Remote-Signature: ${SIGNATURE}" \
  --data-binary @"${BODY_FILE}")"

echo "HTTP ${HTTP_CODE}"
if jq -e . "$RESP_FILE" >/dev/null 2>&1; then
  jq . "$RESP_FILE"
else
  cat "$RESP_FILE"; echo
fi

[[ "$HTTP_CODE" == "200" ]] || { echo "请求失败（HTTP ${HTTP_CODE}）" >&2; exit 1; }
