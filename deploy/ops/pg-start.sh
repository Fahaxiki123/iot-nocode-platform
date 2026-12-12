#!/bin/sh
# Runs before the image entrypoint, including restarts with an existing PGDATA.
set -eu
case "$APP_ENV" in
  development) ;;
  production)
    for password in "$POSTGRES_PASSWORD" "$IOT_MIGRATOR_DB_PASSWORD" "$IOT_INGESTOR_DB_PASSWORD" "$IOT_APP_DB_PASSWORD" "$NOCOBASE_DB_PASSWORD"; do
      case "$password" in
        'PgSuper_ChangeBeforeProd_2026!'|iot_migrator_2026|iot_ingestor_2026|iot_app_2026|nocobase_2026) password='' ;;
      esac
      if [ "${#password}" -lt 16 ]; then
        echo 'Production requires non-default PostgreSQL passwords of at least 16 characters.' >&2
        exit 1
      fi
    done ;;
  *) echo 'APP_ENV must be development or production' >&2; exit 1 ;;
esac
exec docker-entrypoint.sh postgres
