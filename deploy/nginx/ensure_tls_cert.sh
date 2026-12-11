#!/bin/sh
# ==============================================================================
# Nginx Docker Entrypoint Hook (/docker-entrypoint.d/15-ensure-tls-cert.sh)
# 当宿主机尚未挂载正式 CA 签发证书时，自动生成本地开发/内网用自签名 TLS 证书，
# 确保 nginx.conf 中激活态 :8443 HTTPS server 块开箱即用。
# 生产环境请直接挂载正式证书至 /etc/nginx/certs/{fullchain.pem,privkey.pem}。
# ==============================================================================
set -eu

CERT_DIR="/etc/nginx/certs"
FULLCHAIN="${CERT_DIR}/fullchain.pem"
PRIVKEY="${CERT_DIR}/privkey.pem"
CN="${TLS_CERT_CN:-localhost}"

mkdir -p "${CERT_DIR}"

if [ -s "${FULLCHAIN}" ] && [ -s "${PRIVKEY}" ]; then
  echo "[TLS] Using existing TLS certificate in ${CERT_DIR}"
  exit 0
fi

echo "[TLS] No custom certificate found in ${CERT_DIR}; generating self-signed fallback for CN=${CN}..."
if ! command -v openssl >/dev/null 2>&1; then
  apk add --no-cache openssl >/dev/null 2>&1 || true
fi

if command -v openssl >/dev/null 2>&1; then
  openssl req -x509 -nodes -newkey rsa:2048 -days 365 \
    -keyout "${PRIVKEY}" \
    -out "${FULLCHAIN}" \
    -subj "/CN=${CN}/O=IoT-NoCode-Platform-Dev" \
    -addext "subjectAltName=DNS:${CN},DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1
  chmod 600 "${PRIVKEY}"
  chmod 644 "${FULLCHAIN}"
  echo "[TLS] Generated self-signed certificate at ${FULLCHAIN}"
else
  echo "[TLS-FATAL] openssl not available and no custom certificate mounted at ${CERT_DIR}" >&2
  exit 1
fi
