#!/usr/bin/env sh
# =============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0.1)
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
set -eu

APP_ENV_VAL="${APP_ENV:-development}"
MIGRATOR_PWD="${IOT_MIGRATOR_DB_PASSWORD:-${IOT_MIGRATOR_PASSWORD:-}}"
INGESTOR_PWD="${IOT_INGESTOR_DB_PASSWORD:-${IOT_INGESTOR_PASSWORD:-}}"
APP_PWD="${IOT_APP_DB_PASSWORD:-${IOT_APP_PASSWORD:-}}"
NOCOBASE_PWD="${NOCOBASE_DB_PASSWORD:-${NOCOBASE_PASSWORD:-}}"

is_weak_default() {
  case "$1" in
    ""|"iot_migrator_2026"|"iot_ingestor_2026"|"iot_app_2026"|"nocobase_2026"|"change_me"|"changeme"|"postgres")
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

if [ "$APP_ENV_VAL" = "production" ]; then
  if is_weak_default "$MIGRATOR_PWD" || is_weak_default "$INGESTOR_PWD" || is_weak_default "$APP_PWD" || is_weak_default "$NOCOBASE_PWD"; then
    echo "[00_roles.sh] FATAL: APP_ENV=production requires non-default IOT_MIGRATOR_DB_PASSWORD, IOT_INGESTOR_DB_PASSWORD, IOT_APP_DB_PASSWORD, and NOCOBASE_DB_PASSWORD." >&2
    exit 1
  fi
else
  MIGRATOR_PWD="${MIGRATOR_PWD:-iot_migrator_2026}"
  INGESTOR_PWD="${INGESTOR_PWD:-iot_ingestor_2026}"
  APP_PWD="${APP_PWD:-iot_app_2026}"
  NOCOBASE_PWD="${NOCOBASE_PWD:-nocobase_2026}"
fi

psql -v ON_ERROR_STOP=1 \
  --username "${POSTGRES_USER:-postgres}" \
  --dbname "${POSTGRES_DB:-iot_platform}" \
  -v iot_migrator_pwd="$MIGRATOR_PWD" \
  -v iot_ingestor_pwd="$INGESTOR_PWD" \
  -v iot_app_pwd="$APP_PWD" \
  -v nocobase_pwd="$NOCOBASE_PWD" <<'EOSQL'
SELECT set_config('iot.init_migrator_pwd', :'iot_migrator_pwd', false);
SELECT set_config('iot.init_ingestor_pwd', :'iot_ingestor_pwd', false);
SELECT set_config('iot.init_app_pwd',      :'iot_app_pwd',      false);
SELECT set_config('iot.init_nocobase_pwd', :'nocobase_pwd',     false);

DO $$
DECLARE
    v_role TEXT;
    v_pwd  TEXT;
BEGIN
    FOREACH v_role IN ARRAY ARRAY['iot_migrator', 'iot_ingestor', 'iot_app', 'nocobase_user'] LOOP
        v_pwd := CASE v_role
            WHEN 'iot_migrator'  THEN current_setting('iot.init_migrator_pwd')
            WHEN 'iot_ingestor'  THEN current_setting('iot.init_ingestor_pwd')
            WHEN 'iot_app'       THEN current_setting('iot.init_app_pwd')
            WHEN 'nocobase_user' THEN current_setting('iot.init_nocobase_pwd')
        END;

        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role) THEN
            EXECUTE format(
                'CREATE ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role, v_pwd
            );
        ELSE
            EXECUTE format(
                'ALTER ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role, v_pwd
            );
        END IF;
    END LOOP;
END;
$$;
EOSQL
