#!/usr/bin/env sh
# =============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0.2)
# db/init/00_roles.sh — Docker postgres:16-alpine 环境变量驱动角色口令初始化脚本
#
# 安全约定:
#   1. 从统一 .env 环境变量读取四角色口令，彻底消除 00_roles.sql 硬编码口令漂移：
#      - IOT_MIGRATOR_DB_PASSWORD (兼容回退 IOT_MIGRATOR_PASSWORD)
#      - IOT_INGESTOR_DB_PASSWORD (兼容回退 IOT_INGESTOR_PASSWORD)
#      - IOT_APP_DB_PASSWORD      (兼容回退 IOT_APP_PASSWORD)
#      - NOCOBASE_DB_PASSWORD     (兼容回退 NOCOBASE_PASSWORD)
#   2. 当 APP_ENV=production 时，若任一口令为空或仍为开发默认值，立即 fail-fast (exit 1)。
#   3. 严格使用 POSIX sh + LF 换行符，兼容 postgres:16-alpine 官方入口脚本。
# =============================================================================
(
set -eu

APP_ENV_VAL="${APP_ENV:-development}"
MIGRATOR_PWD="${IOT_MIGRATOR_DB_PASSWORD:-${IOT_MIGRATOR_PASSWORD:-}}"
INGESTOR_PWD="${IOT_INGESTOR_DB_PASSWORD:-${IOT_INGESTOR_PASSWORD:-}}"
APP_PWD="${IOT_APP_DB_PASSWORD:-${IOT_APP_PASSWORD:-}}"
NOCOBASE_PWD="${NOCOBASE_DB_PASSWORD:-${NOCOBASE_PASSWORD:-}}"

is_weak_default() {
  case "$1" in
    ""|"iot_migrator_2026"|"iot_ingestor_2026"|"iot_app_2026"|"nocobase_2026"|"change_me"|"changeme"|"postgres"|"PgSuper_ChangeBeforeProd_2026!")
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

if [ "$APP_ENV_VAL" = "production" ]; then
  if is_weak_default "${POSTGRES_PASSWORD:-}" || is_weak_default "$MIGRATOR_PWD" || is_weak_default "$INGESTOR_PWD" || is_weak_default "$APP_PWD" || is_weak_default "$NOCOBASE_PWD"; then
    echo "[00_roles.sh] FATAL: APP_ENV=production requires non-default POSTGRES_PASSWORD, IOT_MIGRATOR_DB_PASSWORD, IOT_INGESTOR_DB_PASSWORD, IOT_APP_DB_PASSWORD, and NOCOBASE_DB_PASSWORD." >&2
    exit 1
  fi
else
  MIGRATOR_PWD="${MIGRATOR_PWD:-iot_migrator_2026}"
  INGESTOR_PWD="${INGESTOR_PWD:-iot_ingestor_2026}"
  APP_PWD="${APP_PWD:-iot_app_2026}"
  NOCOBASE_PWD="${NOCOBASE_PWD:-nocobase_2026}"
fi

# psql variables are read from the environment. Do not print secrets or put them in process arguments.
export IOT_MIGRATOR_DB_PASSWORD="$MIGRATOR_PWD" IOT_INGESTOR_DB_PASSWORD="$INGESTOR_PWD"
export IOT_APP_DB_PASSWORD="$APP_PWD" NOCOBASE_DB_PASSWORD="$NOCOBASE_PWD"
psql -X -v ON_ERROR_STOP=1 \
  --username "${POSTGRES_USER:-postgres}" \
  --dbname "${POSTGRES_DB:-iot_platform}" <<'EOSQL'
\getenv iot_migrator_pwd IOT_MIGRATOR_DB_PASSWORD
\getenv iot_ingestor_pwd IOT_INGESTOR_DB_PASSWORD
\getenv iot_app_pwd IOT_APP_DB_PASSWORD
\getenv nocobase_pwd NOCOBASE_DB_PASSWORD
\i /docker-entrypoint-initdb.d/00_roles.sql
EOSQL
)
