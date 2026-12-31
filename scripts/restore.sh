#!/usr/bin/env bash
set -euo pipefail

# Restore ARVEDEPLOY metadata, config, application state and per-project
# MariaDB and PostgreSQL databases from an encrypted backup archive.
#
#   ARVEDEPLOY_BACKUP_PASSPHRASE=... restore.sh --verify <archive>   # check only, changes nothing
#   ARVEDEPLOY_BACKUP_PASSPHRASE=... restore.sh <archive>            # restore
usage() {
  echo "Usage: ARVEDEPLOY_BACKUP_PASSPHRASE=... $0 [--verify] <backup.tar.gz.enc>" >&2
  exit 1
}

VERIFY_ONLY=0
if [[ "${1:-}" == "--verify" ]]; then
  VERIFY_ONLY=1
  shift
fi
[[ $# -eq 1 ]] || usage
ARCHIVE_PATH="$1"
DB_NAME="${ARVEDEPLOY_DB_NAME:-arvedeploy}"
ETC_DIR="${ARVEDEPLOY_ETC_DIR:-/etc/arvedeploy}"
APPS_STATE_DIR="${ARVEDEPLOY_APPS_STATE_DIR:-/var/lib/arvedeploy/apps}"
SERVICES=(arvedeploy-worker arvedeploy-api)

if [[ -z "${ARVEDEPLOY_BACKUP_PASSPHRASE:-}" ]]; then
  echo "Error: ARVEDEPLOY_BACKUP_PASSPHRASE must be set." >&2
  exit 1
fi
[[ -f "${ARCHIVE_PATH}" ]] || { echo "Error: ${ARCHIVE_PATH} not found." >&2; exit 1; }

umask 077
WORK_DIR="$(mktemp -d)"
STOPPED=0
cleanup() {
  rm -rf "${WORK_DIR}"
  # Never leave the control plane down because a restore step failed.
  if [[ "${STOPPED}" -eq 1 ]]; then
    systemctl start arvedeploy-api arvedeploy-worker 2>/dev/null || true
  fi
}
trap cleanup EXIT

# Decrypt and validate everything before touching the running system. A wrong
# passphrase or a damaged archive stops here.
if ! openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 -pass env:ARVEDEPLOY_BACKUP_PASSPHRASE -in "${ARCHIVE_PATH}" 2>/dev/null | \
    tar -xzf - -C "${WORK_DIR}" 2>/dev/null; then
  # Archives made before the iteration count was set used openssl's default.
  rm -rf "${WORK_DIR:?}"/* 2>/dev/null || true
  if ! openssl enc -d -aes-256-cbc -pbkdf2 -pass env:ARVEDEPLOY_BACKUP_PASSPHRASE -in "${ARCHIVE_PATH}" 2>/dev/null | \
      tar -xzf - -C "${WORK_DIR}" 2>/dev/null; then
    echo "Error: cannot decrypt ${ARCHIVE_PATH} (wrong passphrase or damaged archive)." >&2
    exit 1
  fi
fi
[[ -s "${WORK_DIR}/metadata.dump" ]] || { echo "Error: archive has no metadata.dump." >&2; exit 1; }
[[ -d "${WORK_DIR}/etc_arvedeploy" ]] || { echo "Error: archive has no etc_arvedeploy/." >&2; exit 1; }
pg_restore --list "${WORK_DIR}/metadata.dump" > /dev/null || { echo "Error: metadata.dump is not a valid dump." >&2; exit 1; }

if [[ "${VERIFY_ONLY}" -eq 1 ]]; then
  cat "${WORK_DIR}/BACKUP_INFO" 2>/dev/null || true
  echo "tables: $(pg_restore --list "${WORK_DIR}/metadata.dump" | grep -c ' TABLE DATA ')"
  echo "config files: $(find "${WORK_DIR}/etc_arvedeploy" -type f | wc -l)"
  if [[ -f "${WORK_DIR}/apps_state.tar.gz" ]]; then
    echo "app state files: $(tar -tzf "${WORK_DIR}/apps_state.tar.gz" | grep -vc '/$')"
  fi
  if [[ -f "${WORK_DIR}/mariadb_apps.sql" ]]; then
    echo "mariadb databases: $(grep -c '^CREATE DATABASE' "${WORK_DIR}/mariadb_apps.sql")"
  fi
  if [[ -d "${WORK_DIR}/postgres_apps" ]]; then
    echo "postgresql databases: $(find "${WORK_DIR}/postgres_apps" -name 'arv_*.dump' | wc -l)"
  fi
  if [[ -d "${WORK_DIR}/databases" ]]; then
    echo "project databases (restored by hand, see docs/BACKUP_RESTORE.md): $(find "${WORK_DIR}/databases" -name '*.dump' | wc -l)"
  fi
  echo "Backup verified: ${ARCHIVE_PATH}"
  exit 0
fi

if [[ -f "${WORK_DIR}/apps_state.tar.gz" ]]; then
  tar -tzf "${WORK_DIR}/apps_state.tar.gz" > /dev/null || { echo "Error: apps_state.tar.gz is damaged." >&2; exit 1; }
fi
for dump in "${WORK_DIR}"/postgres_apps/arv_*.dump; do
  [[ -e "${dump}" ]] || continue
  pg_restore --list "${dump}" > /dev/null || { echo "Error: $(basename "${dump}") is not a valid dump." >&2; exit 1; }
done
if [[ -f "${WORK_DIR}/mariadb_apps.sql" ]] && ! command -v mariadb >/dev/null 2>&1; then
  # The databases need a server; install it the same way the dashboard does.
  /usr/local/sbin/arvedeploy-toolchain ensure mariadb || { echo "Error: MariaDB is needed to restore app databases." >&2; exit 1; }
fi

for svc in "${SERVICES[@]}"; do
  systemctl stop "${svc}" 2>/dev/null || true
done
STOPPED=1
# Apps write to their state directory; stop them while it is replaced. The
# worker restarts every active release when it starts again.
if [[ -f "${WORK_DIR}/apps_state.tar.gz" ]]; then
  systemctl stop 'arvedeploy-app-*' 2>/dev/null || true
fi
chmod 0755 "${WORK_DIR}"
chmod 0644 "${WORK_DIR}/metadata.dump"
su - postgres -c "pg_restore --clean --if-exists --single-transaction -d $(printf '%q' "${DB_NAME}") $(printf '%q' "${WORK_DIR}/metadata.dump")"
cp -a "${WORK_DIR}/etc_arvedeploy/." "${ETC_DIR}/"
if [[ -f "${WORK_DIR}/apps_state.tar.gz" ]]; then
  install -d -m 0711 "${APPS_STATE_DIR}"
  find "${APPS_STATE_DIR}" -mindepth 1 -maxdepth 1 -exec rm -rf {} +
  tar -C "${APPS_STATE_DIR}" --numeric-owner -xzpf "${WORK_DIR}/apps_state.tar.gz"
  # Group IDs can differ on this host: let the runtime re-apply the project
  # group ACLs when each app starts again.
  find "${APPS_STATE_DIR}" -maxdepth 2 -name .arvedeploy-acl -type f -delete
fi
if [[ -f "${WORK_DIR}/mariadb_apps.sql" ]]; then
  mariadb --protocol=socket -u root < "${WORK_DIR}/mariadb_apps.sql"
  [[ ! -f "${WORK_DIR}/mariadb_users.sql" ]] || mariadb --protocol=socket -u root < "${WORK_DIR}/mariadb_users.sql"
fi

if [[ -d "${WORK_DIR}/postgres_apps" ]]; then
  # Roles first, so each database comes back owned by its own project role.
  [[ ! -f "${WORK_DIR}/postgres_apps/roles.sql" ]] || \
    su - postgres -c "psql -X -q -v ON_ERROR_STOP=1 -d postgres" < "${WORK_DIR}/postgres_apps/roles.sql"
  for dump in "${WORK_DIR}"/postgres_apps/arv_*.dump; do
    [[ -e "${dump}" ]] || continue
    db="$(basename "${dump}" .dump)"
    [[ "${db}" =~ ^arv_[a-z0-9_]+$ ]] || continue
    su - postgres -c "psql -X -q -d postgres -c \"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '${db}' AND pid <> pg_backend_pid()\"" > /dev/null
    su - postgres -c "pg_restore --clean --if-exists --create -d postgres" < "${dump}"
  done
fi

echo "Restore completed successfully from ${ARCHIVE_PATH}"
echo "If the backup is older than the installed version, re-run scripts/install.sh to apply newer migrations."
