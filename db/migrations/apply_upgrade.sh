#!/usr/bin/env sh
# =============================================================================
# In-place v1.2 -> v2.0.2 PostgreSQL 16 upgrade helper (Linux / macOS / Docker)
# =============================================================================
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
REPO_ROOT="$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)"
MIGRATION_SQL="$SCRIPT_DIR/migrate_v1_2_to_v2.sql"
ENV_FILE="$REPO_ROOT/.env"

if [ -f "$ENV_FILE" ]; then
  # shellcheck disable=SC1090
  set -a
  . "$ENV_FILE"
  set +a
fi

DB_HOST="${DB_HOST:-127.0.0.1}"
DB_PORT="${DB_PORT:-5432}"
POSTGRES_DB="${POSTGRES_DB:-iot_platform}"
POSTGRES_USER="${POSTGRES_SUPERUSER:-${POSTGRES_USER:-postgres}}"
APP_ENV_VAL="${APP_ENV:-development}"
USE_DOCKER="${USE_DOCKER:-0}"
DOCKER_CONTAINER="${DOCKER_CONTAINER:-iot-postgres-db}"

MIGRATOR_PWD="${IOT_MIGRATOR_DB_PASSWORD:-${IOT_MIGRATOR_PASSWORD:-}}"
INGESTOR_PWD="${IOT_INGESTOR_DB_PASSWORD:-${IOT_INGESTOR_PASSWORD:-}}"
APP_PWD="${IOT_APP_DB_PASSWORD:-${IOT_APP_PASSWORD:-}}"
NOCOBASE_PWD="${NOCOBASE_DB_PASSWORD:-${NOCOBASE_PASSWORD:-}}"

is_weak_default() {
  case "$1" in
    ""|"iot_migrator_2026"|"iot_ingestor_2026"|"iot_app_2026"|"nocobase_2026"|"change_me"|"changeme")
      return 0 ;;
    *)
      return 1 ;;
  esac
}

if [ "$APP_ENV_VAL" = "production" ]; then
  if is_weak_default "$MIGRATOR_PWD" || is_weak_default "$INGESTOR_PWD" || is_weak_default "$APP_PWD" || is_weak_default "$NOCOBASE_PWD"; then
    echo "[upgrade] FATAL: APP_ENV=production requires non-default role passwords in .env" >&2
    exit 1
  fi
fi
# Keep existing credentials when no role password was supplied.
[ -z "$MIGRATOR_PWD" ] || export IOT_MIGRATOR_DB_PASSWORD="$MIGRATOR_PWD"
[ -z "$INGESTOR_PWD" ] || export IOT_INGESTOR_DB_PASSWORD="$INGESTOR_PWD"
[ -z "$APP_PWD" ] || export IOT_APP_DB_PASSWORD="$APP_PWD"
[ -z "$NOCOBASE_PWD" ] || export NOCOBASE_DB_PASSWORD="$NOCOBASE_PWD"
echo "[upgrade] Applying $MIGRATION_SQL to $POSTGRES_DB ..."
if [ "$USE_DOCKER" = "1" ]; then
  set --
  [ -z "$MIGRATOR_PWD" ] || set -- "$@" -e IOT_MIGRATOR_DB_PASSWORD
  [ -z "$INGESTOR_PWD" ] || set -- "$@" -e IOT_INGESTOR_DB_PASSWORD
  [ -z "$APP_PWD" ] || set -- "$@" -e IOT_APP_DB_PASSWORD
  [ -z "$NOCOBASE_PWD" ] || set -- "$@" -e NOCOBASE_DB_PASSWORD
  docker exec "$@" "$DOCKER_CONTAINER" psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /opt/iot-db/migrations/migrate_v1_2_to_v2.sql
  VER="$(docker exec "$DOCKER_CONTAINER" psql -X -U "$POSTGRES_USER" -d "$POSTGRES_DB" -t -A -c "SELECT schema_version || '|' || init_complete FROM public.iot_schema_meta WHERE id = 1;")"
else
  PGCLIENTENCODING=UTF8 psql -X -h "$DB_HOST" -p "$DB_PORT" -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v ON_ERROR_STOP=1 -f "$MIGRATION_SQL"
  VER="$(PGCLIENTENCODING=UTF8 psql -h "$DB_HOST" -p "$DB_PORT" -U "$POSTGRES_USER" -d "$POSTGRES_DB" -t -A -c "SELECT schema_version || '|' || init_complete FROM public.iot_schema_meta WHERE id = 1;")"
fi

if [ "$VER" != "2.0.2|true" ] && [ "$VER" != "2.0.2|t" ]; then
  echo "[upgrade] FATAL: expected '2.0.2|true', got '$VER'" >&2
  exit 1
fi
echo "[upgrade] SUCCESS: $POSTGRES_DB upgraded cleanly to schema_version=2.0.2 (init_complete=true)."
