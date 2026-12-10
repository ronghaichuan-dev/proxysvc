KEY_FILE="$(mktemp)"
openssl rand -base64 32 > "$KEY_FILE"
chmod 600 "$KEY_FILE"

AWS_PROFILE=test aws secretsmanager create-secret \
  --name rslytics/apple-agent-key-master \
  --secret-string "file://$KEY_FILE" \
  --region us-west-2 \
  --query ARN --output text

rm -P "$KEY_FILE"
