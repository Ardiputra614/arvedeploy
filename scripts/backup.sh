#!/usr/bin/env bash
set -euo pipefail

# Encrypted backup of PostgreSQL metadata, /etc/arvedeploy, the active
# release list, application state (uploads, storage, SQLite, generated keys),
# the per-project MariaDB and PostgreSQL databases, and the other databases the
# projects' variables name (hosted services such as Supabase or Aiven), with
# 7-day retention.
BACKUP_DIR="${ARVEDEPLOY_BACKUP_DIR:-/var/backups/arvedeploy}"
DB_NAME="${ARVEDEPLOY_DB_NAME:-arvedeploy}"
ETC_DIR="${ARVEDEPLOY_ETC_DIR:-/etc/arvedeploy}"
RELEASES_ROOT="${ARVEDEPLOY_RELEASES_ROOT:-/var/lib/arvedeploy/releases}"
APPS_STATE_DIR="${ARVEDEPLOY_APPS_STATE_DIR:-/var/lib/arvedeploy/apps}"
RETENTION_DAYS="${ARVEDEPLOY_BACKUP_RETENTION_DAYS:-7}"
API_BIN="${ARVEDEPLOY_API_BIN:-/opt/arvedeploy/arvedeploy-api}"
MIN_FREE_MB="${ARVEDEPLOY_BACKUP_MIN_FREE_MB:-1024}"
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

# A full disk stops the apps and PostgreSQL: refuse to start without room for
# the work files and the archive, three times the last one and at least 1 GB.
need="${MIN_FREE_MB}"
last="$(ls -1t "${BACKUP_DIR}"/arvedeploy-backup-*.tar.gz.enc 2>/dev/null | head -n1 || true)"
if [[ -n "${last}" ]]; then
  size=$(( $(stat -c %s "${last}") * 3 / 1048576 ))
  (( size <= need )) || need="${size}"
fi
for place in "${BACKUP_DIR}" "${TMPDIR:-/tmp}"; do
  free="$(df -Pm "${place}" | awk 'NR==2 {print $4}')"
  if (( free < need )); then
    echo "Error: only ${free} MB free on ${place}, ${need} MB needed; nothing was changed." >&2
    exit 1
  fi
done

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

# Databases the projects use that are not arv_* on this server: Supabase,
# Aiven and the like. Their addresses and passwords are read from the
# encrypted variables; one that cannot be dumped is recorded in the manifest
# and the rest of the backup goes on.
if [[ -x "${API_BIN}" && -f "${ETC_DIR}/arvedeploy.env" ]]; then
  echo "Database dari project:"
  "${API_BIN}" backup dumps "${ETC_DIR}/arvedeploy.env" "${WORK_DIR}/databases" \
    || echo "Warning: the projects' databases were not backed up." >&2
  if [[ -n "${ARVEDEPLOY_BACKUP_MANIFEST_OUT:-}" && -f "${WORK_DIR}/databases/manifest.json" ]]; then
    cp "${WORK_DIR}/databases/manifest.json" "${ARVEDEPLOY_BACKUP_MANIFEST_OUT}"
  fi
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
