#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (v2.0.1 Atomic Staging-DB Restore & Cross-OS Interop)
# 阿里云 / 腾讯云 Linux 原子暂存库先验恢复与双向格式兼容脚本
# ==============================================================================
set -euo pipefail

if [[ $# -lt 1 ]]; then
  echo "Usage: $0 <snapshot_dir_or_tar_or_tar_gz>" >&2
  exit 1
fi

INPUT_PATH="$1"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

if [[ -f "${PROJECT_ROOT}/.env" ]]; then
  set -a
  # shellcheck disable=SC1091
  source "${PROJECT_ROOT}/.env"
  set +a
fi

PG_CONTAINER="${PG_CONTAINER:-iot-postgres-db}"
NOCOBASE_VOLUME="${NOCOBASE_VOLUME:-iot_platform_nocobase_storage}"
DB_USER="${POSTGRES_SUPERUSER:-${POSTGRES_USER:-postgres}}"
DB_NAME="${POSTGRES_DB:-iot_platform}"
STAGING_DB="${DB_NAME}_restore_staging"
OLD_BACKUP_DB="${DB_NAME}_pre_restore_$(date -u +%Y%m%d%H%M%S)"

WORK_DIR="${INPUT_PATH}"
CLEANUP_TMP=""
if [[ -f "${INPUT_PATH}" && ( "${INPUT_PATH}" == *.tar.gz || "${INPUT_PATH}" == *.tgz || "${INPUT_PATH}" == *.tar ) ]]; then
  CLEANUP_TMP="$(mktemp -d)"
  tar -xf "${INPUT_PATH}" -C "${CLEANUP_TMP}"
  if [[ -f "${CLEANUP_TMP}/MANIFEST_SHA256.txt" ]]; then
    WORK_DIR="${CLEANUP_TMP}"
  else
    WORK_DIR="$(find "${CLEANUP_TMP}" -mindepth 1 -maxdepth 1 -type d | head -n 1)"
  fi
fi
trap '[[ -n "${CLEANUP_TMP}" ]] && rm -rf "${CLEANUP_TMP}"' EXIT

if [[ ! -d "${WORK_DIR}" || ! -s "${WORK_DIR}/MANIFEST_SHA256.txt" ]]; then
  echo "[RESTORE-FATAL] Snapshot directory or mandatory MANIFEST_SHA256.txt is missing!" >&2
  exit 1
fi

echo "[RESTORE] Verifying SHA-256 manifest..."
(cd "${WORK_DIR}" && sha256sum -c MANIFEST_SHA256.txt)

SQL_GZ="${WORK_DIR}/postgres_${DB_NAME}.sql.gz"
SQL_RAW="${WORK_DIR}/postgres_${DB_NAME}.sql"
if [[ ! -s "${SQL_GZ}" && ! -s "${SQL_RAW}" ]]; then
  echo "[RESTORE-FATAL] Neither postgres_${DB_NAME}.sql.gz nor postgres_${DB_NAME}.sql found!" >&2
  exit 1
fi

ROLES_SQL=""
if [[ -s "${WORK_DIR}/00_roles.sql" ]]; then
  ROLES_SQL="${WORK_DIR}/00_roles.sql"
elif [[ -s "${PROJECT_ROOT}/db/init/00_roles.sql" ]]; then
  ROLES_SQL="${PROJECT_ROOT}/db/init/00_roles.sql"
fi

USE_DOCKER=0
if command -v docker >/dev/null 2>&1 && docker ps --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
  USE_DOCKER=1
elif ! command -v psql >/dev/null 2>&1; then
  echo "[RESTORE-FATAL] Neither active Docker container '${PG_CONTAINER}' nor native psql is available!" >&2
  exit 1
fi

PG_HOST="${PGHOST:-127.0.0.1}"
PG_PORT="${PGPORT:-15432}"

run_sql_c() {
  local db="$1"; local sql="$2"
  if [[ "${USE_DOCKER}" -eq 1 ]]; then
    docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${db}" -v ON_ERROR_STOP=1 -tAc "${sql}"
  else
    psql -h "${PG_HOST}" -p "${PG_PORT}" -U "${DB_USER}" -d "${db}" -v ON_ERROR_STOP=1 -tAc "${sql}"
  fi
}

run_sql_stream() {
  local db="$1"
  if [[ "${USE_DOCKER}" -eq 1 ]]; then
    docker exec -i "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${db}" -v ON_ERROR_STOP=1
  else
    psql -h "${PG_HOST}" -p "${PG_PORT}" -U "${DB_USER}" -d "${db}" -v ON_ERROR_STOP=1
  fi
}

# Phase 1: 原子暂存库先验恢复与完整性核验（失败自动清理暂存库，原库与 WAL 零损伤！）
echo "[RESTORE] Phase 1/2: Restoring & verifying inside staging DB '${STAGING_DB}'..."
run_sql_c postgres "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '${STAGING_DB}' AND pid <> pg_backend_pid();" >/dev/null
run_sql_c postgres "DROP DATABASE IF EXISTS \"${STAGING_DB}\";" >/dev/null
run_sql_c postgres "CREATE DATABASE \"${STAGING_DB}\" ENCODING 'UTF8';" >/dev/null

rollback_staging() {
  echo "[RESTORE-ROLLBACK] Staging verification failed; dropping '${STAGING_DB}' — original '${DB_NAME}' & WAL untouched!" >&2
  run_sql_c postgres "DROP DATABASE IF EXISTS \"${STAGING_DB}\";" >/dev/null 2>&1 || true
  exit 1
}

if [[ -n "${ROLES_SQL}" ]]; then
  run_sql_stream "${STAGING_DB}" < "${ROLES_SQL}" || rollback_staging
fi
if [[ -s "${SQL_GZ}" ]]; then
  gunzip -c "${SQL_GZ}" | run_sql_stream "${STAGING_DB}" || rollback_staging
else
  run_sql_stream "${STAGING_DB}" < "${SQL_RAW}" || rollback_staging
fi

TBL_CNT="$(run_sql_c "${STAGING_DB}" "SELECT COUNT(*) FROM pg_tables WHERE schemaname = 'public';" | tr -d '[:space:]')"
[[ "${TBL_CNT:-0}" -ge 1 ]] || rollback_staging
HAS_META="$(run_sql_c "${STAGING_DB}" "SELECT CASE WHEN to_regclass('public.iot_schema_meta') IS NOT NULL THEN '1' ELSE '0' END;" | tr -d '[:space:]')"
if [[ "${HAS_META}" == "1" ]]; then
  INIT_OK="$(run_sql_c "${STAGING_DB}" "SELECT init_complete::text FROM public.iot_schema_meta WHERE id = 1;" | tr -d '[:space:]')"
  [[ "${INIT_OK}" == "true" || "${INIT_OK}" == "t" ]] || rollback_staging
fi
echo "[RESTORE] Staging DB '${STAGING_DB}' verified (${TBL_CNT} public tables)."

# Phase 2: 停服务 -> 原子切换库名 -> 替换 WAL 与 nocobase_storage
echo "[RESTORE] Phase 2/2: Swapping verified staging DB -> '${DB_NAME}'..."
WAS_GW_RUNNING=0
WAS_NB_RUNNING=0
if [[ "${USE_DOCKER}" -eq 1 ]]; then
  if docker ps --format '{{.Names}}' | grep -qx "iot-gateway"; then
    WAS_GW_RUNNING=1
    docker stop iot-gateway >/dev/null
  fi
  if docker ps --format '{{.Names}}' | grep -qx "iot-nocobase-app"; then
    WAS_NB_RUNNING=1
    docker stop iot-nocobase-app >/dev/null
  fi
fi

ORIG_EXISTS="$(run_sql_c postgres "SELECT CASE WHEN EXISTS (SELECT 1 FROM pg_database WHERE datname = '${DB_NAME}') THEN '1' ELSE '0' END;" | tr -d '[:space:]')"
if [[ "${ORIG_EXISTS}" == "1" ]]; then
  run_sql_c postgres "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '${DB_NAME}' AND pid <> pg_backend_pid();" >/dev/null
  run_sql_c postgres "ALTER DATABASE \"${DB_NAME}\" RENAME TO \"${OLD_BACKUP_DB}\";" >/dev/null
fi
if ! run_sql_c postgres "ALTER DATABASE \"${STAGING_DB}\" RENAME TO \"${DB_NAME}\";" >/dev/null; then
  if [[ "${ORIG_EXISTS}" == "1" ]]; then
    run_sql_c postgres "ALTER DATABASE \"${OLD_BACKUP_DB}\" RENAME TO \"${DB_NAME}\";" >/dev/null 2>&1 || true
  fi
  exit 1
fi
if [[ "${ORIG_EXISTS}" == "1" ]]; then
  run_sql_c postgres "DROP DATABASE IF EXISTS \"${OLD_BACKUP_DB}\";" >/dev/null
fi

mkdir -p "${PROJECT_ROOT}/data/gateway"
rm -f "${PROJECT_ROOT}/data/gateway/"*.jsonl
if [[ -d "${WORK_DIR}/gateway_wal" ]]; then
  find "${WORK_DIR}/gateway_wal" -maxdepth 1 -type f -name '*.jsonl' -exec cp -f {} "${PROJECT_ROOT}/data/gateway/" \;
fi

if [[ "${USE_DOCKER}" -eq 1 ]]; then
  if [[ -s "${WORK_DIR}/nocobase_storage.tar.gz" ]]; then
    docker run --rm -v "${NOCOBASE_VOLUME}:/vol" -v "${WORK_DIR}:/backup:ro" alpine:3.20 \
      sh -c "rm -rf /vol/* /vol/.[!.]* 2>/dev/null || true; tar -xzf /backup/nocobase_storage.tar.gz -C /vol"
  elif [[ -s "${WORK_DIR}/nocobase_storage.tar" ]]; then
    docker run --rm -v "${NOCOBASE_VOLUME}:/vol" -v "${WORK_DIR}:/backup:ro" alpine:3.20 \
      sh -c "rm -rf /vol/* /vol/.[!.]* 2>/dev/null || true; tar -xf /backup/nocobase_storage.tar -C /vol"
  fi
  [[ "${WAS_NB_RUNNING}" -eq 1 ]] && docker start iot-nocobase-app >/dev/null
  [[ "${WAS_GW_RUNNING}" -eq 1 ]] && docker start iot-gateway >/dev/null
fi

echo "[RESTORE] Atomic staging-DB swap, WAL, and storage restore completed cleanly."
