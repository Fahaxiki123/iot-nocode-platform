#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0 Hardened — #18 & Addendum Fixed)
# 阿里云 / 腾讯云 Linux 异机恢复与强制完整性校验脚本
#
# 修复要点：
#   1. 强制要求 MANIFEST_SHA256.txt 与 postgres_<db>.sql(.gz) 存在且哈希一致，否则立即 exit 1！
#   2. 恢复 PG 与 WAL 之前先停止 iot-gateway 与 iot-nocobase-app，防止运行中网关抹除刚恢复的 WAL！
#   3. 同步恢复 nocobase_storage 卷与网关 WAL (wal_buffer.jsonl & wal_quarantine.jsonl)。
# ==============================================================================
set -euo pipefail

if [[ $# -lt 1 ]]; then
  echo "Usage: $0 <snapshot_dir_or_tar_gz>" >&2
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

WORK_DIR="${INPUT_PATH}"
CLEANUP_TMP=""
if [[ -f "${INPUT_PATH}" && "${INPUT_PATH}" == *.tar.gz ]]; then
  CLEANUP_TMP="$(mktemp -d)"
  tar -xzf "${INPUT_PATH}" -C "${CLEANUP_TMP}"
  WORK_DIR="$(find "${CLEANUP_TMP}" -mindepth 1 -maxdepth 1 -type d | head -n 1)"
fi
trap '[[ -n "${CLEANUP_TMP}" ]] && rm -rf "${CLEANUP_TMP}"' EXIT

if [[ ! -d "${WORK_DIR}" ]]; then
  echo "[RESTORE-FATAL] Snapshot directory '${WORK_DIR}' does not exist!" >&2
  exit 1
fi

# 1. 强制校验 MANIFEST_SHA256.txt
if [[ ! -s "${WORK_DIR}/MANIFEST_SHA256.txt" ]]; then
  echo "[RESTORE-FATAL] Mandatory MANIFEST_SHA256.txt is missing or empty!" >&2
  exit 1
fi
echo "[RESTORE] Verifying SHA-256 manifest..."
(cd "${WORK_DIR}" && sha256sum -c MANIFEST_SHA256.txt)

# 2. 确认数据库转储文件必须存在
SQL_GZ="${WORK_DIR}/postgres_${DB_NAME}.sql.gz"
SQL_RAW="${WORK_DIR}/postgres_${DB_NAME}.sql"
if [[ ! -s "${SQL_GZ}" && ! -s "${SQL_RAW}" ]]; then
  echo "[RESTORE-FATAL] Mandatory PostgreSQL dump for '${DB_NAME}' is missing!" >&2
  exit 1
fi

# 3. 恢复前先停止依赖服务，防止运行中的网关覆盖恢复后的 WAL 缓冲
USE_DOCKER=0
WAS_GW_RUNNING=0
WAS_NB_RUNNING=0
if command -v docker >/dev/null 2>&1 && docker ps --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
  USE_DOCKER=1
  if docker ps --format '{{.Names}}' | grep -qx "iot-gateway"; then
    WAS_GW_RUNNING=1
    echo "[RESTORE] Stopping iot-gateway before WAL & DB restore..."
    docker stop iot-gateway >/dev/null
  fi
  if docker ps --format '{{.Names}}' | grep -qx "iot-nocobase-app"; then
    WAS_NB_RUNNING=1
    echo "[RESTORE] Stopping iot-nocobase-app before DB & storage restore..."
    docker stop iot-nocobase-app >/dev/null
  fi
elif ! command -v psql >/dev/null 2>&1; then
  echo "[RESTORE-FATAL] Neither active Docker container '${PG_CONTAINER}' nor native psql is available!" >&2
  exit 1
fi

# 4. 恢复网关 WAL 文件 (wal_buffer.jsonl & wal_quarantine.jsonl)
mkdir -p "${PROJECT_ROOT}/data/gateway"
rm -f "${PROJECT_ROOT}/data/gateway/"*.jsonl
if [[ -d "${WORK_DIR}/gateway_wal" ]]; then
  find "${WORK_DIR}/gateway_wal" -maxdepth 1 -type f -name '*.jsonl' -exec cp -f {} "${PROJECT_ROOT}/data/gateway/" \;
  echo "[RESTORE] Restored gateway WAL files."
fi

# 5. 先幂等应用 00_roles.sql 创建最小权限角色，再恢复 PostgreSQL 16 主库（完整保留 iot_migrator 所有权）
ROLES_SQL=""
if [[ -s "${WORK_DIR}/00_roles.sql" ]]; then
  ROLES_SQL="${WORK_DIR}/00_roles.sql"
elif [[ -s "${PROJECT_ROOT}/db/init/00_roles.sql" ]]; then
  ROLES_SQL="${PROJECT_ROOT}/db/init/00_roles.sql"
fi

if [[ "${USE_DOCKER}" -eq 1 ]]; then
  echo "[RESTORE] Restoring '${DB_NAME}' into container ${PG_CONTAINER}..."
  if [[ -n "${ROLES_SQL}" ]]; then
    docker exec -i "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1 < "${ROLES_SQL}"
  fi
  if [[ -s "${SQL_GZ}" ]]; then
    gunzip -c "${SQL_GZ}" | docker exec -i "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1
  else
    docker exec -i "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1 < "${SQL_RAW}"
  fi

  if [[ -s "${WORK_DIR}/nocobase_storage.tar.gz" ]]; then
    echo "[RESTORE] Restoring Docker volume '${NOCOBASE_VOLUME}'..."
    docker run --rm -v "${NOCOBASE_VOLUME}:/vol" -v "${WORK_DIR}:/backup:ro" alpine:3.20 \
      sh -c "rm -rf /vol/* /vol/.[!.]* 2>/dev/null || true; tar -xzf /backup/nocobase_storage.tar.gz -C /vol"
  fi

  [[ "${WAS_NB_RUNNING}" -eq 1 ]] && docker start iot-nocobase-app >/dev/null
  [[ "${WAS_GW_RUNNING}" -eq 1 ]] && docker start iot-gateway >/dev/null
else
  PG_HOST="${PGHOST:-127.0.0.1}"
  PG_PORT="${PGPORT:-15432}"
  echo "[RESTORE] Restoring '${DB_NAME}' into native PostgreSQL ${PG_HOST}:${PG_PORT}..."
  if [[ -n "${ROLES_SQL}" ]]; then
    psql -h "${PG_HOST}" -p "${PG_PORT}" -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1 -f "${ROLES_SQL}"
  fi
  if [[ -s "${SQL_GZ}" ]]; then
    gunzip -c "${SQL_GZ}" | psql -h "${PG_HOST}" -p "${PG_PORT}" -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1
  else
    psql -h "${PG_HOST}" -p "${PG_PORT}" -U "${DB_USER}" -d "${DB_NAME}" -v ON_ERROR_STOP=1 -f "${SQL_RAW}"
  fi
fi

echo "[RESTORE] Database, WAL, and storage restore completed cleanly."
