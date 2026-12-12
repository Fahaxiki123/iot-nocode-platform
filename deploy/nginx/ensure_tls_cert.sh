#!/bin/sh
# Offline startup. The image already contains openssl and this executable hook.
set -eu
umask 077
dir=/etc/nginx/certs
cert=$dir/fullchain.pem
key=$dir/privkey.pem
cn=${TLS_CERT_CN:-localhost}
mkdir -p "$dir"
if [ -s "$cert" ] && [ -s "$key" ]; then
  exit 0
fi
if [ -e "$cert" ] || [ -e "$key" ]; then
  echo 'Incomplete TLS certificate pair. Existing files were preserved.' >&2
  exit 1
fi
case "$cn" in
  *[!A-Za-z0-9.-]*) echo 'Invalid TLS_CERT_CN' >&2; exit 1 ;;
esac
echo "[TLS] Generating a local development certificate for $cn"
openssl req -x509 -nodes -newkey rsa:2048 -days 365 \
  -keyout "$key.tmp" -out "$cert.tmp" \
  -subj "/CN=$cn/O=IoT-NoCode-Platform-Dev" \
  -addext "subjectAltName=DNS:$cn,DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1
chmod 644 "$cert.tmp"
mv "$key.tmp" "$key"
mv "$cert.tmp" "$cert"
