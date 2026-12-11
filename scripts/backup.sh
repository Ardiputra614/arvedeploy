#!/usr/bin/env bash
set -euo pipefail

# Encrypted backup of PostgreSQL metadata, /etc/arvedeploy, the active
# release list, application state (uploads, storage, SQLite, generated keys)
# and the per-project MariaDB and PostgreSQL databases, with 7-day retention.
BACKUP_DIR="${ARVEDEPLOY_BACKUP_DIR:-/var/backups/arvedeploy}"
DB_NAME="${ARVEDEPLOY_DB_NAME:-arvedeploy}"
ETC_DIR="${ARVEDEPLOY_ETC_DIR:-/etc/arvedeploy}"
RELEASES_ROOT="${ARVEDEPLOY_RELEASES_ROOT:-/var/lib/arvedeploy/releases}"
APPS_STATE_DIR="${ARVEDEPLOY_APPS_STATE_DIR:-/var/lib/arvedeploy/apps}"
RETENTION_DAYS="${ARVEDEPLOY_BACKUP_RETENTION_DAYS:-7}"
TIMESTAMP="$(date -u +%Y%m%dT%H%M%SZ)"

if [[ -z "${ARVEDEPLOY_BACKUP_PASSPHRASE:-}" ]]; then
  echo "Error: ARVEDEPLOY_BACKUP_PASSPHRASE must be set for encrypted backup." >&2
  exit 1
fi
if [[ "${#ARVEDEPLOY_BACKUP_PASSPHRASE}" -lt 12 ]]; then
  echo "Error: ARVEDEPLOY_BACKUP_PASSPHRASE must be at least 12 characters." >&2
  exit 1
fi

umask 077
mkdir -p "${BACKUP_DIR}"
chmod 0700 "${BACKUP_DIR}"

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT
chmod 0700 "${WORK_DIR}"

su - postgres -c "pg_dump -Fc $(printf '%q' "${DB_NAME}")" > "${WORK_DIR}/metadata.dump"
# A dump that pg_restore cannot list is useless; fail now, not at restore time.
pg_restore --list "${WORK_DIR}/metadata.dump" > /dev/null
cp -a "${ETC_DIR}" "${WORK_DIR}/etc_arvedeploy"
find "${RELEASES_ROOT}" -maxdepth 3 -name "current" -ls > "${WORK_DIR}/active_releases.txt" 2>/dev/null || true

# Application state written by running apps. Ownership is kept numerically;
# access works through the project group, so restored files stay usable.
if [[ -d "${APPS_STATE_DIR}" ]]; then
  tar -C "${APPS_STATE_DIR}" --numeric-owner -czf "${WORK_DIR}/apps_state.tar.gz" .
fi

# Per-project MariaDB databases (arv_*) and their users. Only when MariaDB
# is installed and running; other databases on the server are not touched.
if command -v mariadb >/dev/null 2>&1 && mariadb-admin --protocol=socket ping >/dev/null 2>&1; then
  mapfile -t APP_DBS < <(mariadb --protocol=socket -u root -N -B -e "SHOW DATABASES LIKE 'arv\\_%'")
  if [[ "${#APP_DBS[@]}" -gt 0 ]]; then
    mariadb-dump --protocol=socket -u root --single-transaction --routines --events \
      --databases "${APP_DBS[@]}" > "${WORK_DIR}/mariadb_apps.sql"
    {
      while IFS=$'\t' read -r user host; do
        printf "DROP USER IF EXISTS '%s'@'%s';\n" "${user}" "${host}"
        mariadb --protocol=socket -u root -N -B -e "SHOW CREATE USER '${user}'@'${host}'" | sed 's/$/;/'
        mariadb --protocol=socket -u root -N -B -e "SHOW GRANTS FOR '${user}'@'${host}'" | sed 's/$/;/'
      done < <(mariadb --protocol=socket -u root -N -B -e "SELECT User, Host FROM mysql.user WHERE User LIKE 'arv\\_%'")
      echo "FLUSH PRIVILEGES;"
    } > "${WORK_DIR}/mariadb_users.sql"
  fi
fi

# Per-project PostgreSQL databases (arv_*) and their roles, made by
# arvedeploy-db pg-create. Roles keep their password hash so the
# DATABASE_URL stored in the metadata keeps working after a restore.
mapfile -t PG_APP_DBS < <(su - postgres -c "psql -X -At -d postgres" <<'SQL'
SELECT datname FROM pg_database WHERE datname LIKE 'arv\_%' AND NOT datistemplate ORDER BY 1;
SQL
)
if [[ "${#PG_APP_DBS[@]}" -gt 0 ]]; then
  mkdir -p "${WORK_DIR}/postgres_apps"
  su - postgres -c "psql -X -At -v ON_ERROR_STOP=1 -d postgres" > "${WORK_DIR}/postgres_apps/roles.sql" <<'SQL'
SELECT format('DO $r$BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %L) THEN CREATE ROLE %I; END IF; END$r$;', rolname, rolname)
    || format(' ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT 50 PASSWORD %L;', rolname, rolpassword)
FROM pg_authid WHERE rolname LIKE 'arv\_%' ORDER BY rolname;
SQL
  for db in "${PG_APP_DBS[@]}"; do
    [[ "${db}" =~ ^arv_[a-z0-9_]+$ ]] || continue
    su - postgres -c "pg_dump -Fc --create $(printf '%q' "${db}")" > "${WORK_DIR}/postgres_apps/${db}.dump"
    pg_restore --list "${WORK_DIR}/postgres_apps/${db}.dump" > /dev/null
  done
fi

printf 'created_at=%s\ndb_name=%s\n' "${TIMESTAMP}" "${DB_NAME}" > "${WORK_DIR}/BACKUP_INFO"

ARCHIVE_PATH="${BACKUP_DIR}/arvedeploy-backup-${TIMESTAMP}.tar.gz.enc"
TMP_ARCHIVE="${ARCHIVE_PATH}.partial"
tar -czf - -C "${WORK_DIR}" . | \
  openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt -pass env:ARVEDEPLOY_BACKUP_PASSPHRASE -out "${TMP_ARCHIVE}"
chmod 0600 "${TMP_ARCHIVE}"
# Publish atomically so a crash never leaves a truncated archive that looks valid.
mv -f "${TMP_ARCHIVE}" "${ARCHIVE_PATH}"

find "${BACKUP_DIR}" -name "arvedeploy-backup-*.tar.gz.enc" -mtime +"${RETENTION_DAYS}" -delete
find "${BACKUP_DIR}" -name "arvedeploy-backup-*.partial" -mmin +60 -delete
echo "Encrypted backup created: ${ARCHIVE_PATH}"
