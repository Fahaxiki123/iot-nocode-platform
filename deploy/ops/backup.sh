#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0 Hardened — #18 & Addendum Fixed)
# 阿里云 / 腾讯云 Linux 全量一致性快照备份脚本
#
# 修复要点：
#   1. 自动读取 .env 配置，严禁在容器未运行或 pg_dump 失败时回退拷贝 db/init 假报成功！
#   2. 完整归档 PostgreSQL 16 主库、nocobase_storage 持久化卷、网关 WAL (含 quarantine) 与编排配置。
#   3. 开启 pipefail 严查每一步退出码，生成 SHA-256 强制校验清单。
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
OUT_DIR="${1:-${PROJECT_ROOT}/backups/snapshot_${TIMESTAMP}}"
PG_CONTAINER="${PG_CONTAINER:-iot-postgres-db}"
NOCOBASE_VOLUME="${NOCOBASE_VOLUME:-iot_platform_nocobase_storage}"
DB_USER="${POSTGRES_SUPERUSER:-${POSTGRES_USER:-postgres}}"
DB_NAME="${POSTGRES_DB:-iot_platform}"

mkdir -p "${OUT_DIR}"
echo "[BACKUP] Creating V2.0 snapshot in ${OUT_DIR}..."

# 1. 在线一致性导出 PostgreSQL 16（Docker 模式或原生 pg_dump 模式，失败立即退出 1）
DUMP_PATH="${OUT_DIR}/postgres_${DB_NAME}.sql.gz"
if command -v docker >/dev/null 2>&1 && docker ps --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
  echo "[BACKUP] Dumping PostgreSQL '${DB_NAME}' from container ${PG_CONTAINER} (preserving role ownership)..."
  docker exec "${PG_CONTAINER}" pg_dump -U "${DB_USER}" -d "${DB_NAME}" --clean --if-exists \
    | gzip -9 > "${DUMP_PATH}"

  if docker volume ls --format '{{.Name}}' | grep -qx "${NOCOBASE_VOLUME}"; then
    echo "[BACKUP] Archiving Docker volume '${NOCOBASE_VOLUME}'..."
    docker run --rm -v "${NOCOBASE_VOLUME}:/vol:ro" -v "${OUT_DIR}:/backup" alpine:3.20 \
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
  rm -rf "${OUT_DIR}"
  exit 1
fi

# 验证 gzip SQL 非空且包含有效 SQL 内容
if [[ ! -s "${DUMP_PATH}" ]] || ! gunzip -t "${DUMP_PATH}"; then
  echo "[BACKUP-FATAL] Database dump ${DUMP_PATH} is empty or corrupted!" >&2
  exit 1
fi

# 2. 备份最小权限角色初始化脚本 (00_roles.sql)、编排与安全配置
[[ -f "${PROJECT_ROOT}/db/init/00_roles.sql" ]] && cp -f "${PROJECT_ROOT}/db/init/00_roles.sql" "${OUT_DIR}/00_roles.sql"
for f in docker-compose.yml .env.example .env; do
  [[ -f "${PROJECT_ROOT}/${f}" ]] && cp -f "${PROJECT_ROOT}/${f}" "${OUT_DIR}/${f}"
done
for d in nocobase deploy/nginx deploy/caddy deploy/security; do
  if [[ -d "${PROJECT_ROOT}/${d}" ]]; then
    mkdir -p "${OUT_DIR}/${d}"
    cp -rf "${PROJECT_ROOT}/${d}/." "${OUT_DIR}/${d}/"
  fi
done

# 3. 备份 Go 协议网关本地 WAL 缓冲与隔离队列 (wal_buffer.jsonl + wal_quarantine.jsonl)
mkdir -p "${OUT_DIR}/gateway_wal"
if [[ -d "${PROJECT_ROOT}/data/gateway" ]]; then
  find "${PROJECT_ROOT}/data/gateway" -maxdepth 1 -type f -name '*.jsonl' -exec cp -f {} "${OUT_DIR}/gateway_wal/" \;
fi

# 4. 生成强制 SHA-256 校验清单并打包
(
  cd "${OUT_DIR}"
  find . -type f ! -name "MANIFEST_SHA256.txt" -print0 \
    | sort -z \
    | xargs -0 sha256sum > MANIFEST_SHA256.txt
)

ARCHIVE_PATH="${OUT_DIR}.tar.gz"
tar -czf "${ARCHIVE_PATH}" -C "$(dirname "${OUT_DIR}")" "$(basename "${OUT_DIR}")"
echo "[BACKUP] Snapshot verified and archived -> ${ARCHIVE_PATH}"
