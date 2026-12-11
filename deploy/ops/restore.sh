#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V1.2 Section 6.2 & Phase 2)
# 阿里云 / 腾讯云 Linux 异机恢复与完整性校验脚本
# ==============================================================================
set -euo pipefail

if [[ $# -lt 1 ]]; then
  echo "Usage: $0 <snapshot_dir_or_tar_gz>"
  exit 1
fi

INPUT_PATH="$1"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
PG_CONTAINER="${PG_CONTAINER:-iot-postgres-db}"
DB_USER="${POSTGRES_USER:-iot_admin}"
DB_NAME="${POSTGRES_DB:-iot_platform}"

WORK_DIR="${INPUT_PATH}"
CLEANUP_TMP=""
if [[ -f "${INPUT_PATH}" && "${INPUT_PATH}" == *.tar.gz ]]; then
  CLEANUP_TMP="$(mktemp -d)"
  tar -xzf "${INPUT_PATH}" -C "${CLEANUP_TMP}"
  WORK_DIR="$(find "${CLEANUP_TMP}" -mindepth 1 -maxdepth 1 -type d | head -n 1)"
fi

trap '[[ -n "${CLEANUP_TMP}" ]] && rm -rf "${CLEANUP_TMP}"' EXIT

if [[ -f "${WORK_DIR}/MANIFEST_SHA256.txt" ]]; then
  echo "[RESTORE] Verifying SHA-256 manifest..."
  (cd "${WORK_DIR}" && sha256sum -c MANIFEST_SHA256.txt)
  echo "[RESTORE] Integrity check PASSED."
fi

# 1. 恢复 WAL 缓冲文件
if [[ -d "${WORK_DIR}/gateway_wal" ]]; then
  mkdir -p "${PROJECT_ROOT}/data/gateway"
  cp -rf "${WORK_DIR}/gateway_wal/." "${PROJECT_ROOT}/data/gateway/"
  echo "[RESTORE] Gateway WAL files restored."
fi

# 2. 恢复 PostgreSQL 16 数据库转储
if [[ -f "${WORK_DIR}/postgres_${DB_NAME}.sql.gz" ]]; then
  echo "[RESTORE] Restoring ${DB_NAME} into ${PG_CONTAINER}..."
  gunzip -c "${WORK_DIR}/postgres_${DB_NAME}.sql.gz" \
    | docker exec -i "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1
  docker restart iot-gateway iot-nocobase-app >/dev/null 2>&1 || true
  echo "[RESTORE] Database restore and service reload complete."
elif [[ -f "${WORK_DIR}/postgres_${DB_NAME}.sql" ]]; then
  echo "[RESTORE] Restoring ${DB_NAME} into ${PG_CONTAINER}..."
  docker exec -i "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1 \
    < "${WORK_DIR}/postgres_${DB_NAME}.sql"
  docker restart iot-gateway iot-nocobase-app >/dev/null 2>&1 || true
  echo "[RESTORE] Database restore and service reload complete."
else
  echo "[WARN] No postgres_${DB_NAME}.sql(.gz) found in snapshot; config & WAL check finished."
fi
