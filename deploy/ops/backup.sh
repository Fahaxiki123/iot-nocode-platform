#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (v2.0.1 Atomic & Redacted Backup)
# 阿里云 / 腾讯云 Linux 全量一致性快照备份脚本
#
# v2.0.1 关键加固：
#   1. 始终创建全新独占子目录 backup_<ts>_<rand>，失败清理 trap 仅删除本次自建子目录，绝不误删调用方已有目录！
#   2. 绝不归档明文 .env：输出脱敏 .env.redacted（设置 BACKUP_PASSPHRASE 时额外用 OpenSSL AES-256-CBC PBKDF2 输出 .env.enc）。
#   3. 保留 iot_migrator 所有权，归档 00_roles.sql + PG .sql.gz + nocobase_storage.tar.gz + WAL + SHA-256 清单。
# ==============================================================================
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

if [[ -f "${PROJECT_ROOT}/.env" ]]; then
  set -a
  # shellcheck disable=SC1091
  source "${PROJECT_ROOT}/.env"
  set +a
fi

TIMESTAMP="$(date -u +%Y%m%d_%H%M%S)"
RAND_HEX="$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')"
BASE_DIR="${1:-${PROJECT_ROOT}/backups}"

if [[ -e "${BASE_DIR}" ]]; then
  RUN_DIR="${BASE_DIR%/}/backup_${TIMESTAMP}_${RAND_HEX}"
else
  RUN_DIR="${BASE_DIR}"
fi

mkdir -p "${RUN_DIR}"
BACKUP_OK=0
cleanup_on_err() {
  if [[ "${BACKUP_OK}" -ne 1 && -d "${RUN_DIR}" ]]; then
    rm -rf "${RUN_DIR}"
  fi
}
trap cleanup_on_err EXIT

PG_CONTAINER="${PG_CONTAINER:-iot-postgres-db}"
NOCOBASE_VOLUME="${NOCOBASE_VOLUME:-iot_platform_nocobase_storage}"
DB_USER="${POSTGRES_SUPERUSER:-${POSTGRES_USER:-postgres}}"
DB_NAME="${POSTGRES_DB:-iot_platform}"

echo "[BACKUP] Creating v2.0.1 snapshot in exclusive dir ${RUN_DIR}..."

DUMP_PATH="${RUN_DIR}/postgres_${DB_NAME}.sql.gz"
if command -v docker >/dev/null 2>&1 && docker ps --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
  echo "[BACKUP] Dumping PostgreSQL '${DB_NAME}' from container ${PG_CONTAINER} (preserving role ownership)..."
  docker exec "${PG_CONTAINER}" pg_dump -U "${DB_USER}" -d "${DB_NAME}" --clean --if-exists \
    | gzip -9 > "${DUMP_PATH}"

  if docker volume ls --format '{{.Name}}' | grep -qx "${NOCOBASE_VOLUME}"; then
    echo "[BACKUP] Archiving Docker volume '${NOCOBASE_VOLUME}'..."
    docker run --rm -v "${NOCOBASE_VOLUME}:/vol:ro" -v "${RUN_DIR}:/backup" alpine:3.20 \
      tar -czf /backup/nocobase_storage.tar.gz -C /vol .
  fi
elif command -v pg_dump >/dev/null 2>&1; then
  PG_HOST="${PGHOST:-127.0.0.1}"
  PG_PORT="${PGPORT:-15432}"
  echo "[BACKUP] Dumping native PostgreSQL '${DB_NAME}' from ${PG_HOST}:${PG_PORT} (preserving role ownership)..."
  pg_dump -h "${PG_HOST}" -p "${PG_PORT}" -U "${DB_USER}" -d "${DB_NAME}" --clean --if-exists \
    | gzip -9 > "${DUMP_PATH}"
else
  echo "[BACKUP-FATAL] Neither active Docker container '${PG_CONTAINER}' nor native pg_dump is available!" >&2
  exit 1
fi

if [[ ! -s "${DUMP_PATH}" ]] || ! gunzip -t "${DUMP_PATH}"; then
  echo "[BACKUP-FATAL] Database dump ${DUMP_PATH} is empty or corrupted!" >&2
  exit 1
fi

# 2. 备份角色脚本、编排配置与脱敏 .env.redacted（严禁含明文 .env！）
for rf in db/init/00_roles.sql db/init/00_roles.sh; do
  [[ -f "${PROJECT_ROOT}/${rf}" ]] && cp -f "${PROJECT_ROOT}/${rf}" "${RUN_DIR}/$(basename "${rf}")"
done
for f in docker-compose.yml .env.example; do
  [[ -f "${PROJECT_ROOT}/${f}" ]] && cp -f "${PROJECT_ROOT}/${f}" "${RUN_DIR}/${f}"
done
if [[ -f "${PROJECT_ROOT}/.env" ]]; then
  awk '
    /^[[:space:]]*#/ || /^[[:space:]]*$/ { print; next }
    /^[[:space:]]*[A-Za-z0-9_]*(PASSWORD|SECRET|KEY|TOKEN|PASSPHRASE|DSN|DATABASE_URL)[A-Za-z0-9_]*=/ {
      split($0, a, "="); print a[1] "=***REDACTED***"; next
    }
    { print }
  ' "${PROJECT_ROOT}/.env" > "${RUN_DIR}/.env.redacted"
  if [[ -n "${BACKUP_PASSPHRASE:-}" ]] && command -v openssl >/dev/null 2>&1; then
    openssl enc -aes-256-cbc -pbkdf2 -iter 120000 -salt \
      -in "${PROJECT_ROOT}/.env" \
      -out "${RUN_DIR}/.env.enc" \
      -pass env:BACKUP_PASSPHRASE
  fi
fi

for d in nocobase deploy/nginx deploy/caddy deploy/security; do
  if [[ -d "${PROJECT_ROOT}/${d}" ]]; then
    mkdir -p "${RUN_DIR}/${d}"
    cp -rf "${PROJECT_ROOT}/${d}/." "${RUN_DIR}/${d}/"
  fi
done

# 3. 备份 Go 网关 WAL (wal_buffer.jsonl & wal_quarantine.jsonl)
mkdir -p "${RUN_DIR}/gateway_wal"
if [[ -d "${PROJECT_ROOT}/data/gateway" ]]; then
  find "${PROJECT_ROOT}/data/gateway" -maxdepth 1 -type f -name '*.jsonl' -exec cp -f {} "${RUN_DIR}/gateway_wal/" \;
fi

# 4. 生成强制 SHA-256 校验清单并打包
(
  cd "${RUN_DIR}"
  find . -type f ! -name "MANIFEST_SHA256.txt" -print0 \
    | sort -z \
    | xargs -0 sha256sum > MANIFEST_SHA256.txt
)

ARCHIVE_PATH="${RUN_DIR}.tar.gz"
tar -czf "${ARCHIVE_PATH}" -C "$(dirname "${RUN_DIR}")" "$(basename "${RUN_DIR}")"
BACKUP_OK=1
echo "SNAPSHOT_DIR=${RUN_DIR}"
echo "ARCHIVE_PATH=${ARCHIVE_PATH}"
echo "[BACKUP] Snapshot verified and archived -> ${ARCHIVE_PATH}"
