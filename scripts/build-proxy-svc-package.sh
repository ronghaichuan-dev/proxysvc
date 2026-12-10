#!/usr/bin/env bash
# 一键编译并打包 proxy-svc Linux x86-64 发布包。
# 用法：bash scripts/build-proxy-svc-package.sh
# 产物：build/linux/proxy-svc-linux-x64.tar.gz
#
# 说明：
# - 压缩包同时包含 Linux x86-64 与 macOS arm64 两个二进制，因此脚本会分别编译。
# - 脚本不修改 config.prod.yaml，也不按默认目录搬移证书；pki 文件路径完全以
#   config.prod.yaml 中 apple.agent.tls 的 certFile/keyFile/clientCAFile 为准，
#   只校验这些文件存在与权限，不读取私钥内容。
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
project_root="$(cd "${script_dir}/.." && pwd)"
package_dir="${project_root}/build/linux"
archive="${package_dir}/proxy-svc-linux-x64.tar.gz"
prod_config="${package_dir}/config/config.prod.yaml"

# pki_rel_from_config 从生产配置的 apple.agent.tls 段读取指定字段，
# 并把 /opt/proxy-svc/pki/... 映射到压缩包内的 pki/... 相对路径。
pki_rel_from_config() {
  local field="$1"
  local value
  value=$(awk -v field="$field" '
    /^[[:space:]]*tls:[[:space:]]*$/ { in_tls = 1; next }
    in_tls && $0 ~ "^[[:space:]]*" field ":" {
      sub(/^[^:]*:[[:space:]]*/, "", $0)
      print
      exit
    }
  ' "$prod_config" | sed -E "s/[[:space:]]+#.*$//; s/^[[:space:]]+//; s/[[:space:]]+$//; s/^\"//; s/\"$//" | tr -d "'")

  if [[ -z "$value" || "$value" != *"/pki/"* ]]; then
    echo "无法从 ${prod_config} 的 apple.agent.tls.${field} 解析出 pki/ 下的包内路径：${value:-<空>}" >&2
    return 2
  fi
  printf 'pki/%s\n' "${value#*/pki/}"
}

echo "==> 检查打包目录：${package_dir}"
for f in \
  "${package_dir}/config/config.dev.yaml" \
  "${prod_config}" \
  "${package_dir}/systemd/proxy-svc.service" \
  "${package_dir}/systemd/.env.example" \
  "${package_dir}/systemd/install.sh" \
  "${package_dir}/README.md"; do
  if [[ ! -f "$f" ]]; then
    echo "缺少打包文件：$f" >&2
    exit 2
  fi
done

ca_rel="$(pki_rel_from_config clientCAFile)"
crt_rel="$(pki_rel_from_config certFile)"
key_rel="$(pki_rel_from_config keyFile)"
echo "==> 按配置使用证书路径：${ca_rel}, ${crt_rel}, ${key_rel}"

for rel in "$ca_rel" "$crt_rel" "$key_rel"; do
  if [[ ! -f "${package_dir}/${rel}" ]]; then
    echo "缺少配置声明的证书文件：${rel}（请先按 config.prod.yaml 的路径放好证书）" >&2
    exit 2
  fi
done

echo "==> 编译 Linux x86-64 二进制"
(cd "$project_root" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "${package_dir}/proxy-svc" ./cmd/proxy-svc)

echo "==> 修正文件权限"
chmod 0755 "${package_dir}/proxy-svc" "${package_dir}/systemd/install.sh"
chmod 0644 "${package_dir}/config/config.dev.yaml" \
  "${prod_config}" \
  "${package_dir}/systemd/proxy-svc.service" \
  "${package_dir}/systemd/.env.example" \
  "${package_dir}/${ca_rel}" \
  "${package_dir}/${crt_rel}" \
  "${package_dir}/README.md"
chmod 0600 "${package_dir}/${key_rel}"

# macOS 的 bsdtar 需要显式关闭 xattr，避免 Linux 解压时报未知 PAX 头；GNU tar 无此问题。
create_archive() {
  if tar --version 2>&1 | grep -qi bsdtar; then
    COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata \
      --exclude='._*' --exclude='.DS_Store' "$@"
  else
    tar --exclude='._*' --exclude='.DS_Store' "$@"
  fi
}

echo "==> 生成压缩包：${archive}"
create_archive -czf "$archive" -C "$package_dir" \
  proxy-svc \
  config/config.dev.yaml \
  config/config.prod.yaml \
  systemd/proxy-svc.service \
  systemd/.env.example \
  systemd/install.sh \
  "$ca_rel" \
  "$crt_rel" \
  "$key_rel" \
  README.md

tar -tzf "$archive" >/dev/null

echo "==> 压缩包校验通过"
if command -v shasum >/dev/null 2>&1; then
  shasum -a 256 "$archive"
else
  sha256sum "$archive"
fi
echo "完成：${archive}"
