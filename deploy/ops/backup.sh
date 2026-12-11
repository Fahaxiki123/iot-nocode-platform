#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V1.2 Section 6.2 & Phase 2)
# 阿里云 / 腾讯云 Linux 全量快照备份脚本（PostgreSQL 16 + NocoBase 配置 + WAL 缓冲）
# ==============================================================================
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
TIMESTAMP="$(date +%Y%m%d_%H%M%S)"
OUT_DIR="${1:-${PROJECT_ROOT}/backups/snapshot_${TIMESTAMP}}"
PG_CONTAINER="${PG_CONTAINER:-iot-postgres-db}"
DB_USER="${POSTGRES_USER:-iot_admin}"
DB_NAME="${POSTGRES_DB:-iot_platform}"

mkdir -p "${OUT_DIR}"
echo "[BACKUP] Creating V1.2 snapshot in ${OUT_DIR}..."

# 1. 备份编排与反向代理配置
for f in docker-compose.yml .env.example .env; do
  [[ -f "${PROJECT_ROOT}/${f}" ]] && cp -f "${PROJECT_ROOT}/${f}" "${OUT_DIR}/${f}"
done
for d in nocobase deploy/nginx deploy/caddy deploy/security; do
  if [[ -d "${PROJECT_ROOT}/${d}" ]]; then
    mkdir -p "${OUT_DIR}/${d}"
    cp -rf "${PROJECT_ROOT}/${d}/." "${OUT_DIR}/${d}/"
  fi
done

# 2. 备份 Go 网关 WAL 本地缓冲
if [[ -d "${PROJECT_ROOT}/data/gateway" ]]; then
  mkdir -p "${OUT_DIR}/gateway_wal"
  cp -rf "${PROJECT_ROOT}/data/gateway/." "${OUT_DIR}/gateway_wal/"
  echo "[BACKUP] Captured gateway WAL buffer."
fi

# 3. 在线一致性导出 PostgreSQL 16 统一主库（含台账、无代码动态表、时间分区数据）
if command -v docker >/dev/null 2>&1 && docker ps --format '{{.Names}}' | grep -q "^${PG_CONTAINER}$"; then
  echo "[BACKUP] Dumping PostgreSQL database '${DB_NAME}' from ${PG_CONTAINER}..."
  docker exec "${PG_CONTAINER}" pg_dump -U "${DB_USER}" -d "${DB_NAME}" --clean --if-exists --no-owner \
    | gzip -9 > "${OUT_DIR}/postgres_${DB_NAME}.sql.gz"
  echo "[BACKUP] Database dump written to ${OUT_DIR}/postgres_${DB_NAME}.sql.gz"
else
  echo "[WARN] Container ${PG_CONTAINER} not running; archiving db/init schema scripts instead."
  if [[ -d "${PROJECT_ROOT}/db/init" ]]; then
    mkdir -p "${OUT_DIR}/db_init_fallback"
    cp -rf "${PROJECT_ROOT}/db/init/." "${OUT_DIR}/db_init_fallback/"
  fi
fi

# 4. 生成 SHA-256 完整性清单并打包 tar.gz
(
  cd "${OUT_DIR}"
  find . -type f ! -name "MANIFEST_SHA256.txt" -print0 | sort -z | xargs -0 sha256sum > MANIFEST_SHA256.txt
)
ARCHIVE_PATH="${OUT_DIR}.tar.gz"
tar -czf "${ARCHIVE_PATH}" -C "$(dirname "${OUT_DIR}")" "$(basename "${OUT_DIR}")"
echo "[BACKUP] Done -> ${ARCHIVE_PATH}"
