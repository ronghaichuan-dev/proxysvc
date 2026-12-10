#!/usr/bin/env bash
#
# 把中心服务的 mTLS 客户端证书上传到 AWS Secrets Manager。
#
# 背景：中心服务跑在 ECS Fargate，代码从文件路径读证书，容器没有可 scp 的持久目录。
# 链路：本脚本把 PEM 存进 Secrets Manager -> task definition 用 secrets 注入成环境变量
#       -> entrypoint.sh 启动时写入容器临时目录 -> config.yaml 的 tls.*File 指向该目录。
#
# 用法：
#   AWS_REGION=ap-southeast-1 ./upload-apple-mtls-certs.sh ./proxy-svc-pki/client
#
# 可选环境变量：
#   SECRET_PREFIX       secret 名称前缀，默认 rslytics/proxy-svc-mtls
#   CLIENT_CERT_FILE    客户端证书路径，默认 <证书目录>/center-client.crt
#   CLIENT_KEY_FILE     客户端私钥路径，默认 <证书目录>/center-client.key
#   CA_CRT_FILE         CA 证书路径，默认 <证书目录>/../ca.crt
#   AWS_PROFILE         使用的 AWS profile
#
# 幂等：secret 已存在则更新值，不存在则创建。
# 前置：执行者需要有 secretsmanager:CreateSecret / PutSecretValue / DescribeSecret 权限。
#
set -euo pipefail

command -v aws >/dev/null 2>&1 || { echo "aws cli 未安装" >&2; exit 1; }

CERT_DIR="${1:?用法: upload-apple-mtls-certs.sh <证书目录>}"
SECRET_PREFIX="${SECRET_PREFIX:-rslytics/proxy-svc-mtls}"
AWS_REGION="${AWS_REGION:?请设置 AWS_REGION}"

CLIENT_CERT="${CLIENT_CERT_FILE:-${CERT_DIR}/center-client.crt}"
CLIENT_KEY="${CLIENT_KEY_FILE:-${CERT_DIR}/center-client.key}"
CA_CRT="${CA_CRT_FILE:-${CERT_DIR}/../ca.crt}"

for f in "$CLIENT_CERT" "$CLIENT_KEY" "$CA_CRT"; do
  if [[ ! -f "$f" ]]; then
    echo "缺少文件: ${f}" >&2
    exit 1
  fi
done

echo "即将上传以下文件到 Secrets Manager（前缀 ${SECRET_PREFIX}）："
echo "  客户端证书: ${CLIENT_CERT}"
echo "  客户端私钥: ${CLIENT_KEY}"
echo "  CA 证书:    ${CA_CRT}"
echo

# 上传单个 secret；日志走 stderr，纯 ARN 走 stdout 便于捕获
# 参数: secret_id 文件路径
put_secret() {
  local secret_id="$1" file="$2" arn

  if aws secretsmanager describe-secret \
      --secret-id "$secret_id" --region "$AWS_REGION" >/dev/null 2>&1; then
    aws secretsmanager put-secret-value \
      --secret-id "$secret_id" \
      --secret-string "file://${file}" \
      --region "$AWS_REGION" >/dev/null
    echo "[更新] ${secret_id}" >&2
  else
    aws secretsmanager create-secret \
      --name "$secret_id" \
      --secret-string "file://${file}" \
      --region "$AWS_REGION" >/dev/null
    echo "[创建] ${secret_id}" >&2
  fi

  aws secretsmanager describe-secret \
    --secret-id "$secret_id" --region "$AWS_REGION" \
    --query ARN --output text
}

CERT_ARN="$(put_secret "${SECRET_PREFIX}/client-crt" "$CLIENT_CERT")"
KEY_ARN="$(put_secret "${SECRET_PREFIX}/client-key" "$CLIENT_KEY")"
CA_ARN="$(put_secret "${SECRET_PREFIX}/ca-crt" "$CA_CRT")"

echo
echo "========== 下一步：配置 ECS task definition 的 secrets =========="
echo
echo "在每个中心服务（admin/collector/job/webhook）的 task definition 里加入："
echo
cat <<EOF
  "secrets": [
    { "name": "APPLE_TLS_CLIENT_CERT", "valueFrom": "${CERT_ARN}" },
    { "name": "APPLE_TLS_CLIENT_KEY",  "valueFrom": "${KEY_ARN}" },
    { "name": "APPLE_TLS_CA_CRT",      "valueFrom": "${CA_ARN}" }
  ]
EOF
echo
echo "并确保 task execution role 有 secretsmanager:GetSecretValue 权限（见脚本注释）。"
echo "然后按 entrypoint.sh 的落盘逻辑，config.yaml 的 tls.certFile/keyFile/caFile 指向 /tmp/proxy-svc-tls/。"
