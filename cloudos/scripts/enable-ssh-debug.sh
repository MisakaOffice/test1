#!/usr/bin/env bash
set -euo pipefail

SSH_DEBUG_USER="${TCI_SSH_DEBUG_USER:-tci-debug}"
SSH_DEBUG_PASSWORD="${TCI_SSH_DEBUG_PASSWORD:-}"

if [[ -z "$SSH_DEBUG_PASSWORD" ]]; then
  echo "TCI_SSH_DEBUG_PASSWORD is required before enabling SSH debug access" >&2
  exit 2
fi

echo "PRODUCTION_HARDENING_REQUIRED: 警告：SSH 调试只用于安装和排障。生产环境必须修改密码、限制来源地址，并按学校安全要求关闭不必要的远程入口。"

if command -v apt-get >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y openssh-server
fi

if ! id "$SSH_DEBUG_USER" >/dev/null 2>&1; then
  useradd -m -s /bin/bash "$SSH_DEBUG_USER"
fi

echo "$SSH_DEBUG_USER:$SSH_DEBUG_PASSWORD" | chpasswd
usermod -aG sudo "$SSH_DEBUG_USER" || true

install -d -m 0755 /var/run/sshd
systemctl enable ssh
systemctl restart ssh

echo "SSH debug enabled for user: $SSH_DEBUG_USER"
