#!/usr/bin/env bash
set -euo pipefail

# ARVEDEPLOY Idempotent Installer (Ubuntu Server LTS 64-bit)
# Ref: INSTALL.md

LOCK_FILE="/run/arvedeploy-install.lock"
LOG_FILE="/var/log/arvedeploy-install.log"

DOMAIN=""
ACCESS_MODE="both"
SSL_MODE="auto"
PANEL_PORT_OPT=""
RELEASE_VERSION="0.1.0"
NON_INTERACTIVE=false
SKIP_DOCKER=true
AUTO_YES=false
ADMIN_EMAIL=""
ADMIN_PASSWORD=""
ACME_EMAIL=""
GENERATED_ADMIN_PASSWORD=false
DRY_RUN=false
SKIP_TOOLCHAIN=false
REPO_URL="${ARVEDEPLOY_REPO_URL:-https://github.com/Ardiputra614/ARVEDEPLOY.git}"
REPO_REF="${ARVEDEPLOY_INSTALL_REF:-main}"
ORIGINAL_ARGS=("$@")

usage() {
  cat <<EOF
Usage: sudo bash install.sh [OPTIONS]

One-command install (recommended):
  curl -fsSL https://raw.githubusercontent.com/Ardiputra614/ARVEDEPLOY/main/scripts/install.sh \\
    | sudo bash -s -- --domain panel.example.com --admin-email you@example.com --acme-email you@example.com

Options:
  --domain HOSTNAME          Canonical dashboard domain
  --access both|domain|ip    Dashboard access mode (default: both)
  --panel-port PORT|random|classic
                             Where the panel listens. A port (or "random")
                             serves it at http://SERVER:PORT/<random entry>,
                             like aaPanel; "classic" serves it on port 80.
                             Default: random on a new install, unchanged on
                             an upgrade. Later: sudo arvedeploy-panel ...
  --ssl auto|manual|off      SSL mode (default: auto)
  --release-version VER      Release version to install
  --admin-email EMAIL        First owner account email (required on first install)
  --admin-password PASS      First owner password (generated when omitted)
  --acme-email EMAIL         Let's Encrypt contact email (or set it later in Settings > HTTPS)
  --non-interactive          Run without prompts
  --skip-docker              Skip Docker Engine installation (default)
  --yes                      Auto-confirm non-destructive prompts
  --dry-run                  Preflight checks and print the plan; change nothing
  --skip-toolchain           Do not download Go/Node.js. Use an existing
                             toolchain or artifact-only deployments.

Environment:
  ARVEDEPLOY_REPO_URL        Source repository (default: ${REPO_URL})
  ARVEDEPLOY_INSTALL_REF     Branch/tag to install (default: ${REPO_REF})
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain) DOMAIN="${2:-}"; shift 2 ;;
    --access) ACCESS_MODE="${2:-both}"; shift 2 ;;
    --panel-port) PANEL_PORT_OPT="${2:-}"; shift 2 ;;
    --ssl) SSL_MODE="${2:-auto}"; shift 2 ;;
    --release-version) RELEASE_VERSION="${2:-0.1.0}"; shift 2 ;;
    --admin-email) ADMIN_EMAIL="${2:-}"; shift 2 ;;
    --admin-password) ADMIN_PASSWORD="${2:-}"; shift 2 ;;
    --acme-email) ACME_EMAIL="${2:-}"; shift 2 ;;
    --non-interactive) NON_INTERACTIVE=true; shift ;;
    --skip-docker) SKIP_DOCKER=true; shift ;;
    --yes) AUTO_YES=true; shift ;;
    --dry-run) DRY_RUN=true; shift ;;
    --skip-toolchain) SKIP_TOOLCHAIN=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage; exit 1 ;;
  esac
done

# Locate the source tree. When this script is piped through curl, no local tree
# exists, so download a shallow copy and re-exec the real installer from it.
REPO_ROOT=""
resolve_repo_root() {
  local candidate=""
  if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    candidate="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
  elif [[ -n "${ARVEDEPLOY_BOOTSTRAP_DIR:-}" ]]; then
    candidate="${ARVEDEPLOY_BOOTSTRAP_DIR}"
  fi
  if [[ -n "${candidate}" && -f "${candidate}/backend/go.mod" ]]; then
    REPO_ROOT="${candidate}"
    return 0
  fi
  return 1
}

if ! resolve_repo_root; then
  if ! command -v git >/dev/null 2>&1; then
    if [[ "${EUID}" -eq 0 && "${DRY_RUN}" != "true" ]]; then
      apt-get update -qq
      apt-get install -y -qq git
    else
      echo "Error: git is required to download the ARVEDEPLOY source. Install git and retry." >&2
      exit 1
    fi
  fi
  BOOTSTRAP_DIR="$(mktemp -d /tmp/arvedeploy-src.XXXXXX)"
  echo "Downloading ARVEDEPLOY ${REPO_REF} from ${REPO_URL}..."
  if ! git clone --depth 1 --branch "${REPO_REF}" "${REPO_URL}" "${BOOTSTRAP_DIR}" >/dev/null 2>&1; then
    echo "Error: could not download ${REPO_URL} (ref: ${REPO_REF})." >&2
    rm -rf "${BOOTSTRAP_DIR}"
    exit 1
  fi
  export ARVEDEPLOY_BOOTSTRAP_DIR="${BOOTSTRAP_DIR}"
  exec bash "${BOOTSTRAP_DIR}/scripts/install.sh" "${ORIGINAL_ARGS[@]}"
fi

# Remove the temporary source checkout once the install finishes.
if [[ -n "${ARVEDEPLOY_BOOTSTRAP_DIR:-}" ]]; then
  trap 'rm -rf "${ARVEDEPLOY_BOOTSTRAP_DIR}"' EXIT
fi

port_in_use() {
  local port="$1"
  command -v ss >/dev/null 2>&1 || return 1
  ss -ltnH 2>/dev/null | awk '{print $4}' | grep -qE "[:.]${port}$"
}

# Reject values that cannot be represented safely in a systemd EnvironmentFile.
safe_env_value() {
  [[ "$1" != *$'\n'* && "$1" != *"'"* ]]
}

validate_admin_credentials() {
  if [[ -n "${ADMIN_EMAIL}" ]]; then
    if [[ "${ADMIN_EMAIL}" != *"@"* ]] || ! safe_env_value "${ADMIN_EMAIL}"; then
      echo "Error: --admin-email must be a valid email without quotes or newlines" >&2
      exit 1
    fi
  fi
  if [[ -n "${ADMIN_PASSWORD}" ]]; then
    if [[ ${#ADMIN_PASSWORD} -lt 12 ]]; then
      echo "Error: --admin-password must be at least 12 characters" >&2
      exit 1
    fi
    if ! safe_env_value "${ADMIN_PASSWORD}"; then
      echo "Error: --admin-password must not contain single quotes or newlines" >&2
      exit 1
    fi
  fi
  if [[ -n "${ACME_EMAIL}" ]]; then
    if [[ "${ACME_EMAIL}" != *"@"* ]] || ! safe_env_value "${ACME_EMAIL}"; then
      echo "Error: --acme-email must be a valid email without quotes or newlines" >&2
      exit 1
    fi
  fi
}

validate_domain() {
  [[ -z "${DOMAIN}" ]] && return 0
  if [[ ${#DOMAIN} -gt 253 ]]; then
    echo "Error: --domain is too long" >&2
    exit 1
  fi
  if ! [[ "${DOMAIN}" =~ ^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$ ]]; then
    echo "Error: --domain must be a valid hostname" >&2
    exit 1
  fi
  if ! safe_env_value "${DOMAIN}"; then
    echo "Error: --domain must not contain quotes or newlines" >&2
    exit 1
  fi
}

validate_admin_credentials
validate_domain

print_dry_run() {
  local os_name="unknown" listening="" nginx_state="" pg_state=""
  if [[ -r /etc/os-release ]]; then
    # shellcheck disable=SC1091
    os_name="$(. /etc/os-release; echo "${PRETTY_NAME:-${ID:-unknown}}")"
  fi
  echo "ARVEDEPLOY installer dry-run - no changes will be made"
  echo "  source:            ${REPO_ROOT} (ref: ${REPO_REF})"
  echo "  os:                ${os_name}"
  echo "  arch:              $(uname -m)"
  echo "  disk free (/):     $(( $(df -Pk / | awk 'NR==2 {print $4}') / 1024 )) MiB"
  echo "  existing env file: $([[ -f /etc/arvedeploy/arvedeploy.env ]] && echo yes || echo no)"
  nginx_state="$(systemctl is-active nginx 2>/dev/null || true)"
  pg_state="$(systemctl is-active postgresql 2>/dev/null || true)"
  echo "  nginx installed:   $(command -v nginx >/dev/null 2>&1 && echo yes || echo no)"
  echo "  nginx active:      ${nginx_state:-no}"
  echo "  postgres installed: $(command -v psql >/dev/null 2>&1 && echo yes || echo no)"
  echo "  postgres active:   ${pg_state:-no}"
  echo "  arvedeploy units:  $(systemctl list-unit-files 'arvedeploy-*.service' --no-legend 2>/dev/null | awk '{print $1}' | paste -sd, -)"
  for p in 80 443 8080; do
    if port_in_use "$p"; then listening="${listening} ${p}"; fi
  done
  echo "  ports in use:      ${listening:- none}"
  echo "  nginx site:        /etc/nginx/sites-available/arvedeploy.conf$([[ -f /etc/nginx/sites-available/arvedeploy.conf ]] && echo ' (will be backed up)' || echo ' (new)')"
  echo "  planned changes:   users, packages, /opt/arvedeploy, /etc/arvedeploy, database, units, nginx site"
  if [[ "${SKIP_TOOLCHAIN}" == "true" ]]; then
    echo "  toolchain:         skip download (use existing Go/Node or artifact-only deploy)"
  else
    echo "  toolchain:         ensure Go ${GO_VERSION_PIN:-1.27.5} and Node.js ${NODE_VERSION_PIN:-20.18.1} (system or pinned download)"
  fi
  exit 0
}

if [[ "${DRY_RUN}" == "true" ]]; then
  print_dry_run
fi

if [[ "${EUID}" -ne 0 ]]; then
  echo "Error: installer must be run as root (sudo)." >&2
  exit 1
fi

case "${ACCESS_MODE}" in
  both|domain|ip) ;;
  *) echo "Error: --access must be both, domain, or ip" >&2; exit 1 ;;
esac

case "${SSL_MODE}" in
  auto|manual|off) ;;
  *) echo "Error: --ssl must be auto, manual, or off" >&2; exit 1 ;;
esac

mkdir -p /run /var/log
exec 9>"${LOCK_FILE}"
if ! flock -n 9; then
  echo "Error: another installer instance is already running (${LOCK_FILE})." >&2
  exit 1
fi

touch "${LOG_FILE}"
chmod 0600 "${LOG_FILE}"
log() { printf '[%s] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" | tee -a "${LOG_FILE}"; }
# Operator-facing notices that must never be written to the installer log.
notice() { printf '%s\n' "$*" >&2; }

case "${PANEL_PORT_OPT}" in
  ""|random|classic) ;;
  *[!0-9]*) echo "Error: --panel-port must be a port number, random, or classic" >&2; exit 1 ;;
  *) if (( PANEL_PORT_OPT < 1024 || PANEL_PORT_OPT > 65535 || PANEL_PORT_OPT == 8080 )) \
       || (( PANEL_PORT_OPT >= 30000 && PANEL_PORT_OPT <= 39999 )); then
       echo "Error: --panel-port must be 1024-65535, not 8080 or 30000-39999 (app ports)" >&2; exit 1
     fi ;;
esac
# Decided before the environment file exists: a new install gets the private
# panel port by default, an upgrade keeps how it was reached.
FRESH_INSTALL=false
[[ -f /etc/arvedeploy/arvedeploy.env ]] || FRESH_INSTALL=true

log "Starting ARVEDEPLOY installer v${RELEASE_VERSION} (access=${ACCESS_MODE}, ssl=${SSL_MODE})"

# 1. OS & Resource Checks
ARCH="$(uname -m)"
if [[ "${ARCH}" != "x86_64" && "${ARCH}" != "aarch64" ]]; then
  log "Unsupported architecture: ${ARCH}"
  exit 1
fi

if [[ -r /etc/os-release ]]; then
  # shellcheck disable=SC1091
  source /etc/os-release
  if [[ "${ID:-}" != "ubuntu" ]]; then
    log "Warning: tested primarily on Ubuntu Server LTS (detected ${ID:-unknown})"
  fi
fi

AVAIL_KB=$(df -Pk / | awk 'NR==2 {print $4}')
if [[ "${AVAIL_KB}" -lt 4194304 ]]; then
  log "Error: less than 4 GiB free disk space on /"
  exit 1
fi

# Refuse to clobber an unrelated service on the API port. Upgrades are fine
# because our own API unit already owns the port.
if port_in_use 8080 && ! systemctl is-active --quiet arvedeploy-api; then
  log "Error: port 8080 is already in use by another service; set ARVEDEPLOY_LISTEN_ADDR after install or free the port."
  exit 1
fi

# 2. System user & directories (least privilege)
if ! id -u arvedeploy >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin arvedeploy
fi
if ! getent group arvedeploy-apps >/dev/null 2>&1; then
  groupadd --system arvedeploy-apps
fi
if ! id -u arvedeploy-apps >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin \
    --gid arvedeploy-apps arvedeploy-apps
fi

install -d -m 0755 /opt/arvedeploy /opt/arvedeploy/dashboard /var/www/certbot
install -d -m 0750 -o root -g arvedeploy /etc/arvedeploy
# Releases are traversable but not listable by unprivileged identities: nginx
# (static) and each app's per-project group reach only their own directory.
install -d -m 0711 -o arvedeploy -g arvedeploy /var/lib/arvedeploy /var/lib/arvedeploy/releases
install -d -m 0750 -o arvedeploy -g arvedeploy /var/lib/arvedeploy/projects /var/log/arvedeploy /run/arvedeploy
# Source builds run as arvedeploy-apps but are created and packaged by the
# worker user, so the directory is group-writable and setgid.
install -d -m 2770 -o arvedeploy -g arvedeploy-apps /var/lib/arvedeploy/builds
# Which apps to start after a boot. Not inside /var/lib/arvedeploy: root writes
# here, so no folder on the way may belong to the service user.
install -d -m 0750 -o root -g arvedeploy /var/lib/arvedeploy-boot
# Per-app cache directories live here (created by arvedeploy-runtime).
install -d -m 0711 -o root -g root /var/cache/arvedeploy

# 3. Backup existing config before upgrade
if [[ -f /etc/arvedeploy/arvedeploy.env ]]; then
  cp -a /etc/arvedeploy/arvedeploy.env "/etc/arvedeploy/arvedeploy.env.bak.$(date +%Y%m%d%H%M%S)"
fi

# 4. Install dependencies (Nginx, PostgreSQL, Certbot if auto SSL)
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq nginx postgresql postgresql-contrib openssl openssh-client sudo ca-certificates make curl git xz-utils nftables acl
if [[ "${SSL_MODE}" == "auto" ]]; then
  apt-get install -y -qq certbot python3-certbot-nginx
fi
# apt only starts services on first install. A PostgreSQL or Nginx that was
# installed earlier and later stopped stays down, so start both explicitly.
systemctl enable --now postgresql
systemctl enable nginx
# A broken site can keep nginx down; it is set aside further on.
systemctl start nginx || log "Warning: nginx does not start yet"
for _ in $(seq 1 30); do
  su - postgres -c "pg_isready -q" 2>/dev/null && break
  sleep 1
done
su - postgres -c "pg_isready -q" || { log "Error: PostgreSQL did not become ready"; exit 1; }

# ARVEDEPLOY-owned nginx include directory. Only root writes here: the API and
# worker ask the root helper "arvedeploy-api nginx-site", which renders each
# site from checked values. On an upgrade the directory changes owner together
# with the new binaries (see "Switch to the new version" below), so a deploy
# that runs during the update still works.
NGINX_APP_DIR="/etc/nginx/arvedeploy.d"
NGINX_INCLUDE="/etc/nginx/conf.d/arvedeploy-sites.conf"
install -d -m 0755 /etc/nginx/conf.d
[[ -d "${NGINX_APP_DIR}" ]] || install -d -m 0750 -o root -g arvedeploy "${NGINX_APP_DIR}"
if ! grep -qF "include ${NGINX_APP_DIR}/*.conf;" "${NGINX_INCLUDE}" 2>/dev/null; then
  if [[ -f "${NGINX_INCLUDE}" ]]; then
    cp -a "${NGINX_INCLUDE}" "${NGINX_INCLUDE}.bak.$(date +%Y%m%d%H%M%S)"
  fi
  cat >> "${NGINX_INCLUDE}" <<EOF
# Managed by ARVEDEPLOY. Loads ARVEDEPLOY-owned application vhosts only.
include ${NGINX_APP_DIR}/*.conf;
EOF
fi
chmod 0644 "${NGINX_INCLUDE}"

# Behind Cloudflare, take the visitor's address from CF-Connecting-IP (only on
# connections from Cloudflare). Covers every site, the existing ones too.
CLOUDFLARE_CONF="/etc/nginx/conf.d/arvedeploy-cloudflare.conf"
NGINX_WAS_OK=false
if nginx -t >/dev/null 2>&1; then NGINX_WAS_OK=true; fi
install -m 0644 "${REPO_ROOT}/deploy/nginx/cloudflare-realip.conf" "${CLOUDFLARE_CONF}"
if [[ "${NGINX_WAS_OK}" == true ]] && ! nginx -t >/dev/null 2>&1; then
  # nginx allows real_ip_header once: this server may already set its own.
  rm -f "${CLOUDFLARE_CONF}"
  log "Warning: nginx -t failed with ${CLOUDFLARE_CONF}, so it was not installed. Behind Cloudflare, sites would see Cloudflare's addresses."
fi

# Migrate application vhosts written by older releases from the shared
# sites-enabled directory. Only regular ARVEDEPLOY files (project IDs are
# proj_<hex>) are moved; unrelated sites and symlinks are never touched.
shopt -s nullglob
for old_site in /etc/nginx/sites-enabled/proj_[0-9a-f]*.conf; do
  if [[ -L "${old_site}" ]]; then
    log "Warning: ${old_site} is a symlink; move it to ${NGINX_APP_DIR} manually"
    continue
  fi
  target="${NGINX_APP_DIR}/$(basename "${old_site}")"
  if [[ -e "${target}" ]]; then
    log "Warning: ${target} already exists; leaving ${old_site} in place"
    continue
  fi
  mv "${old_site}" "${target}"
done
shopt -u nullglob

# Constrained root helpers for the unprivileged services (see sudoers below).
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-certbot" /usr/local/sbin/arvedeploy-certbot
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-runtime" /usr/local/sbin/arvedeploy-runtime
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-build" /usr/local/sbin/arvedeploy-build
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-toolchain" /usr/local/sbin/arvedeploy-toolchain
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-db" /usr/local/sbin/arvedeploy-db
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-github" /usr/local/sbin/arvedeploy-github
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-guard" /usr/local/sbin/arvedeploy-guard
CERTBOT_WRAPPER="/usr/local/sbin/arvedeploy-certbot"
RUNTIME_HELPER="/usr/local/sbin/arvedeploy-runtime"
BUILD_HELPER="/usr/local/sbin/arvedeploy-build"
TOOLCHAIN_HELPER="/usr/local/sbin/arvedeploy-toolchain"
DB_HELPER="/usr/local/sbin/arvedeploy-db"
GITHUB_HELPER="/usr/local/sbin/arvedeploy-github"

# certbot keeps live/ and archive/ at 0700. The API and worker (user
# arvedeploy) must see that a certificate exists to switch a site to HTTPS, so
# grant traverse-only access; private keys stay 0600 root.
install -d -m 0700 /etc/letsencrypt/live /etc/letsencrypt/archive
if command -v setfacl >/dev/null 2>&1; then
  setfacl -m u:arvedeploy:x /etc/letsencrypt/live /etc/letsencrypt/archive || \
    log "Warning: could not let arvedeploy reach /etc/letsencrypt; HTTPS sites stay on HTTP."
fi

# Reload nginx after every successful certificate renewal.
install -d -m 0755 /etc/letsencrypt/renewal-hooks/deploy
cat > /etc/letsencrypt/renewal-hooks/deploy/arvedeploy-nginx-reload.sh <<'EOF'
#!/bin/sh
set -eu
/usr/bin/systemctl reload nginx || true
EOF
chmod 0755 /etc/letsencrypt/renewal-hooks/deploy/arvedeploy-nginx-reload.sh

# 5. Configure PostgreSQL & apply migrations idempotently
# Reuse the existing database password when the env file is still present so
# upgrades never rotate the credential behind the application's back.
DB_PASS=""
if [[ -f /etc/arvedeploy/arvedeploy.env ]]; then
  DB_PASS="$(sed -n 's#^ARVEDEPLOY_DB_DSN=postgres://arvedeploy:\([^@]*\)@.*#\1#p' /etc/arvedeploy/arvedeploy.env | head -n1)"
fi
if [[ -z "${DB_PASS}" ]]; then
  DB_PASS="$(openssl rand -hex 24)"
fi
# The password is interpolated into a PostgreSQL shell command and a URL. Reject
# characters that would let it break out of either context.
if [[ "${DB_PASS}" =~ [\'\"\\\$\`[:space:]] ]]; then
  echo "Error: database password contains characters that cannot be used safely" >&2
  exit 1
fi
if ! su - postgres -c "psql -tAc \"SELECT 1 FROM pg_roles WHERE rolname='arvedeploy'\"" | grep -q 1; then
  su - postgres -c "psql -c \"CREATE USER arvedeploy WITH PASSWORD '${DB_PASS}';\"" >/dev/null
elif [[ ! -f /etc/arvedeploy/arvedeploy.env ]]; then
  # Role exists but its password is unknown (env file was removed): rotate it.
  su - postgres -c "psql -c \"ALTER USER arvedeploy WITH PASSWORD '${DB_PASS}';\"" >/dev/null
fi
if ! su - postgres -c "psql -tAc \"SELECT 1 FROM pg_database WHERE datname='arvedeploy'\"" | grep -q 1; then
  su - postgres -c "psql -c \"CREATE DATABASE arvedeploy OWNER arvedeploy;\"" >/dev/null
fi
# Project databases (arv_*) live in this PostgreSQL too; only the arvedeploy
# role (the owner) may connect to ARVEDEPLOY's own database.
su - postgres -c "psql -q -c \"GRANT CONNECT, TEMPORARY ON DATABASE arvedeploy TO arvedeploy;\"" >/dev/null
su - postgres -c "psql -q -c \"REVOKE CONNECT, TEMPORARY ON DATABASE arvedeploy FROM PUBLIC;\"" >/dev/null
# Objects created by migrations must belong to the arvedeploy role the API
# connects as. Earlier installers ran them as postgres, which left every table
# owned by postgres and the API failing with "permission denied"; hand any such
# objects to arvedeploy first so later migrations can alter them.
su - postgres -c "psql -v ON_ERROR_STOP=1 -q -d arvedeploy" >/dev/null <<'SQL'
DO $$
DECLARE r record;
BEGIN
  -- Tables first: ALTER TABLE also moves the sequences they own.
  FOR r IN SELECT c.relname, c.relkind FROM pg_class c
           JOIN pg_namespace n ON n.oid = c.relnamespace
           WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v')
             AND pg_get_userbyid(c.relowner) <> 'arvedeploy'
  LOOP
    IF r.relkind = 'v' THEN
      EXECUTE format('ALTER VIEW public.%I OWNER TO arvedeploy', r.relname);
    ELSE
      EXECUTE format('ALTER TABLE public.%I OWNER TO arvedeploy', r.relname);
    END IF;
  END LOOP;
  -- Then standalone sequences that are still not owned by arvedeploy.
  FOR r IN SELECT c.relname FROM pg_class c
           JOIN pg_namespace n ON n.oid = c.relnamespace
           WHERE n.nspname = 'public' AND c.relkind = 'S'
             AND pg_get_userbyid(c.relowner) <> 'arvedeploy'
  LOOP
    EXECUTE format('ALTER SEQUENCE public.%I OWNER TO arvedeploy', r.relname);
  END LOOP;
END $$;
SQL
for migration in "${REPO_ROOT}"/migrations/*.sql; do
  [[ -e "${migration}" ]] || continue
  # Feed the file through stdin (/root is not readable by the postgres user)
  # and create everything as the arvedeploy role.
  { echo "SET ROLE arvedeploy;"; cat "${migration}"; } | \
    su - postgres -c "psql -v ON_ERROR_STOP=1 -q -d arvedeploy" >/dev/null
done

# 6. Environment file (mode 0640 root:arvedeploy, never log secrets)
if [[ ! -f /etc/arvedeploy/arvedeploy.env ]]; then
  if [[ -z "${ADMIN_EMAIL}" && "${NON_INTERACTIVE}" == "true" ]]; then
    echo "Error: --admin-email is required on first install with --non-interactive" >&2
    echo "       (production fails closed until the first owner account exists)" >&2
    exit 1
  fi
  if [[ -z "${ADMIN_EMAIL}" && -r /dev/tty ]]; then
    read -r -p "Dashboard owner email: " ADMIN_EMAIL < /dev/tty || true
    ADMIN_EMAIL="${ADMIN_EMAIL// /}"
    validate_admin_credentials
  fi
  if [[ -z "${ADMIN_EMAIL}" ]]; then
    echo "Error: --admin-email is required on first install" >&2
    exit 1
  fi
  # -r /dev/tty can be true without a controlling terminal; try to open it.
  if [[ -z "${ADMIN_PASSWORD}" && "${NON_INTERACTIVE}" != "true" ]] && ( exec </dev/tty ) 2>/dev/null; then
    while true; do
      read -r -s -p "Dashboard owner password (min 12 characters, Enter = generate): " ADMIN_PASSWORD < /dev/tty || ADMIN_PASSWORD=""
      echo > /dev/tty
      [[ -n "${ADMIN_PASSWORD}" ]] || break
      if [[ ${#ADMIN_PASSWORD} -lt 12 ]] || ! safe_env_value "${ADMIN_PASSWORD}"; then
        echo "Password must be at least 12 characters, without single quotes or newlines." > /dev/tty
        continue
      fi
      read -r -s -p "Repeat the password: " ADMIN_PASSWORD2 < /dev/tty || ADMIN_PASSWORD2=""
      echo > /dev/tty
      [[ "${ADMIN_PASSWORD}" == "${ADMIN_PASSWORD2}" ]] && break
      echo "Passwords do not match." > /dev/tty
    done
    unset ADMIN_PASSWORD2
  fi
  if [[ -z "${ADMIN_PASSWORD}" ]]; then
    ADMIN_PASSWORD="$(openssl rand -hex 12)"
    GENERATED_ADMIN_PASSWORD=true
  fi

  MASTER_KEY="$(openssl rand -hex 32)"
  WEBHOOK_SEC="$(openssl rand -hex 32)"
  ACME_EMAIL_LINE=""
  if [[ -n "${ACME_EMAIL}" ]]; then
    ACME_EMAIL_LINE="ARVEDEPLOY_ACME_EMAIL='${ACME_EMAIL}'"
  fi
  cat > /etc/arvedeploy/arvedeploy.env <<EOF
ARVEDEPLOY_ENV=production
ARVEDEPLOY_LISTEN_ADDR=127.0.0.1:8080
ARVEDEPLOY_DB_DSN=postgres://arvedeploy:${DB_PASS}@127.0.0.1:5432/arvedeploy?sslmode=disable
ARVEDEPLOY_MASTER_KEY=${MASTER_KEY}
ARVEDEPLOY_WEBHOOK_SECRET=${WEBHOOK_SEC}
ARVEDEPLOY_ACCESS_MODE=${ACCESS_MODE}
ARVEDEPLOY_SSL_MODE=${SSL_MODE}
ARVEDEPLOY_NGINX_SITES_DIR=/etc/nginx/arvedeploy.d
ARVEDEPLOY_NGINX_USE_SUDO=1
ARVEDEPLOY_CANONICAL_DOMAIN='${DOMAIN}'
ARVEDEPLOY_TRUSTED_PROXIES=127.0.0.1
ARVEDEPLOY_BUILD_CONCURRENCY=0
ARVEDEPLOY_APPLY_CONCURRENCY=1
ARVEDEPLOY_CERTBOT_BIN=/usr/local/sbin/arvedeploy-certbot
ARVEDEPLOY_CERT_ROOT=/etc/letsencrypt/live
ARVEDEPLOY_CERTBOT_WEBROOT=/var/www/certbot
ARVEDEPLOY_RUNTIME_MODE=systemd
ARVEDEPLOY_RUNTIME_BIN=/usr/local/sbin/arvedeploy-runtime
ARVEDEPLOY_RUNTIME_USE_SUDO=1
ARVEDEPLOY_BUILDS_DIR=/var/lib/arvedeploy/builds
ARVEDEPLOY_BUILD_ENABLED=1
ARVEDEPLOY_BUILD_HELPER_BIN=/usr/local/sbin/arvedeploy-build
ARVEDEPLOY_BUILD_USE_SUDO=1
${ACME_EMAIL_LINE}
ARVEDEPLOY_BOOTSTRAP_ADMIN_EMAIL='${ADMIN_EMAIL}'
ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD='${ADMIN_PASSWORD}'
ARVEDEPLOY_DRAIN_TIMEOUT=10s
ARVEDEPLOY_MAX_QUEUED_JOBS=20
ARVEDEPLOY_MAX_QUEUED_PER_PROJECT=3
# --- GitHub (optional, see docs/GITHUB_APP.md) ---
# ARVEDEPLOY_PUBLIC_URL=https://${DOMAIN}
# ARVEDEPLOY_GITHUB_APP_ID=
# ARVEDEPLOY_GITHUB_APP_SLUG=
# ARVEDEPLOY_GITHUB_APP_PRIVATE_KEY_FILE=/etc/arvedeploy/github-app.pem
# ARVEDEPLOY_GITHUB_CLIENT_ID=
# ARVEDEPLOY_GITHUB_CLIENT_SECRET=
# ARVEDEPLOY_GITHUB_ALLOWED_LOGINS=your-github-username
# --- Automatic <project>.<apps domain> URLs (needs wildcard DNS) ---
# ARVEDEPLOY_APPS_DOMAIN=apps.example.com
EOF
  chown root:arvedeploy /etc/arvedeploy/arvedeploy.env
  chmod 0640 /etc/arvedeploy/arvedeploy.env

  notice ""
  notice "First owner account: ${ADMIN_EMAIL} (the password is shown at the end of the install)"
  notice ""
else
  if ! grep -q '^ARVEDEPLOY_BOOTSTRAP_ADMIN_EMAIL=' /etc/arvedeploy/arvedeploy.env; then
    log "Warning: existing env file has no bootstrap admin; production startup fails closed until a user exists or bootstrap vars are added"
  fi
  if ! grep -q '^ARVEDEPLOY_NGINX_USE_SUDO=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_NGINX_USE_SUDO=1' >> /etc/arvedeploy/arvedeploy.env
  fi
  # Point upgraded installs at the dedicated include directory. Only this
  # ARVEDEPLOY-owned key is rewritten; the rest of the env file is preserved.
  if grep -q '^ARVEDEPLOY_NGINX_SITES_DIR=' /etc/arvedeploy/arvedeploy.env; then
    sed -i 's|^ARVEDEPLOY_NGINX_SITES_DIR=.*|ARVEDEPLOY_NGINX_SITES_DIR=/etc/nginx/arvedeploy.d|' /etc/arvedeploy/arvedeploy.env
  else
    echo 'ARVEDEPLOY_NGINX_SITES_DIR=/etc/nginx/arvedeploy.d' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_CERTBOT_BIN=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_CERTBOT_BIN=/usr/local/sbin/arvedeploy-certbot' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_CERT_ROOT=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_CERT_ROOT=/etc/letsencrypt/live' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_CERTBOT_WEBROOT=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_CERTBOT_WEBROOT=/var/www/certbot' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_RUNTIME_MODE=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_RUNTIME_MODE=systemd' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_RUNTIME_BIN=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_RUNTIME_BIN=/usr/local/sbin/arvedeploy-runtime' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_RUNTIME_USE_SUDO=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_RUNTIME_USE_SUDO=1' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_BUILDS_DIR=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_BUILDS_DIR=/var/lib/arvedeploy/builds' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_BUILD_ENABLED=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_BUILD_ENABLED=1' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_BUILD_HELPER_BIN=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_BUILD_HELPER_BIN=/usr/local/sbin/arvedeploy-build' >> /etc/arvedeploy/arvedeploy.env
  fi
  if ! grep -q '^ARVEDEPLOY_BUILD_USE_SUDO=' /etc/arvedeploy/arvedeploy.env; then
    echo 'ARVEDEPLOY_BUILD_USE_SUDO=1' >> /etc/arvedeploy/arvedeploy.env
  fi
  if [[ -n "${ACME_EMAIL}" ]] && ! grep -q '^ARVEDEPLOY_ACME_EMAIL=' /etc/arvedeploy/arvedeploy.env; then
    echo "ARVEDEPLOY_ACME_EMAIL='${ACME_EMAIL}'" >> /etc/arvedeploy/arvedeploy.env
  fi
fi

# 7. Build (when needed) and install binaries, dashboard assets, systemd units & Nginx site

# Download and verify a pinned toolchain into /opt/arvedeploy-toolchain so the
# installer works on minimal Ubuntu hosts without touching the system-wide Go or
# Node.js that other applications may depend on.
TOOLCHAIN_DIR="/opt/arvedeploy-toolchain"
GO_VERSION_PIN="1.27.5"
NODE_VERSION_PIN="20.18.1"

download_checked() {
  local url="$1" dest="$2" sha="$3"
  curl -fsSL "${url}" -o "${dest}"
  printf '%s  %s\n' "${sha}" "${dest}" | sha256sum -c - >/dev/null
}

# The build helper searches a fixed PATH. Only accept a toolchain in a
# location that PATH actually contains; otherwise install the pinned one.
# Activating a toolchain also prepends its directory to PATH so the installer's
# own backend/dashboard builds use the same binary the helper will use.
go_binary_ok() {
  local candidate v
  for candidate in "${TOOLCHAIN_DIR}/go/bin/go" /usr/local/go/bin/go \
    /usr/local/bin/go /usr/bin/go /bin/go; do
    [[ -x "${candidate}" ]] || continue
    v="$("${candidate}" env GOVERSION 2>/dev/null | sed 's/^go//')"
    if [[ -n "${v}" ]] && printf '%s\n%s\n' "1.27" "${v}" | sort -V -C; then
      export PATH="$(dirname "${candidate}"):${PATH}"
      return 0
    fi
  done
  return 1
}

ensure_go() {
  go_binary_ok && return 0
  local goarch sha
  case "${ARCH}" in
    x86_64)
      goarch="amd64"
      sha="174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
      ;;
    aarch64)
      goarch="arm64"
      sha="6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb"
      ;;
  esac
  log "Installing Go ${GO_VERSION_PIN} into ${TOOLCHAIN_DIR} (downloaded, checksum verified)"
  install -d -m 0755 "${TOOLCHAIN_DIR}"
  local archive
  archive="$(mktemp /tmp/go-toolchain.XXXXXX.tar.gz)"
  if ! download_checked "https://dl.google.com/go/go${GO_VERSION_PIN}.linux-${goarch}.tar.gz" "${archive}" "${sha}"; then
    rm -f "${archive}"
    log "Error: could not download or verify Go ${GO_VERSION_PIN}. Install Go 1.27+ manually and retry."
    exit 1
  fi
  rm -rf "${TOOLCHAIN_DIR}/go"
  tar -C "${TOOLCHAIN_DIR}" -xzf "${archive}"
  rm -f "${archive}"
  export PATH="${TOOLCHAIN_DIR}/go/bin:${PATH}"
}

node_binary_ok() {
  local candidate dir major
  for candidate in "${TOOLCHAIN_DIR}/node/bin/node" /usr/local/bin/node \
    /usr/bin/node /bin/node; do
    [[ -x "${candidate}" ]] || continue
    dir="${candidate%/*}"
    [[ -x "${dir}/npm" ]] || continue
    major="$("${candidate}" -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)"
    if [[ "${major}" -ge 18 ]]; then
      export PATH="${dir}:${PATH}"
      return 0
    fi
  done
  return 1
}

ensure_node() {
  node_binary_ok && return 0
  local nodearch sha
  case "${ARCH}" in
    x86_64)
      nodearch="x64"
      sha="c6fa75c841cbffac851678a472f2a5bd612fff8308ef39236190e1f8dbb0e567"
      ;;
    aarch64)
      nodearch="arm64"
      sha="44d1ffc5905c005ace4515ca6f8c090c4c7cfce3a9a67df0dba35c727590b8f6"
      ;;
  esac
  log "Installing Node.js ${NODE_VERSION_PIN} into ${TOOLCHAIN_DIR} (downloaded, checksum verified)"
  install -d -m 0755 "${TOOLCHAIN_DIR}/node"
  local archive
  archive="$(mktemp /tmp/node-toolchain.XXXXXX.tar.xz)"
  if ! download_checked "https://nodejs.org/dist/v${NODE_VERSION_PIN}/node-v${NODE_VERSION_PIN}-linux-${nodearch}.tar.xz" "${archive}" "${sha}"; then
    rm -f "${archive}"
    log "Error: could not download or verify Node.js ${NODE_VERSION_PIN}. Install Node 18+ manually and retry."
    exit 1
  fi
  rm -rf "${TOOLCHAIN_DIR}/node"
  install -d -m 0755 "${TOOLCHAIN_DIR}/node"
  tar -C "${TOOLCHAIN_DIR}/node" --strip-components=1 -xJf "${archive}"
  rm -f "${archive}"
  export PATH="${TOOLCHAIN_DIR}/node/bin:${PATH}"
}

# Source deployments compile repository code on the host, so the build helper
# needs Go and Node.js even when the installer itself does not compile anything.
# --skip-toolchain is for offline hosts or artifact-only deployments.
if [[ "${SKIP_TOOLCHAIN}" == "true" ]]; then
  if ! go_binary_ok; then
    log "Skipping Go toolchain (--skip-toolchain): source builds will fail until Go 1.22+ is installed."
  fi
  if ! node_binary_ok; then
    log "Skipping Node.js toolchain (--skip-toolchain): source builds will fail until Node 18+ is installed."
  fi
else
  ensure_go
  ensure_node
fi
if [[ ! -x "${REPO_ROOT}/bin/arvedeploy-api" || ! -x "${REPO_ROOT}/bin/arvedeploy-worker" ]]; then
  if ! go_binary_ok; then
    log "Error: backend binaries are missing and Go 1.22+ is not available. Install Go or omit --skip-toolchain."
    exit 1
  fi
  log "Building backend binaries from source"
  ( cd "${REPO_ROOT}" && make build APP_VERSION="${RELEASE_VERSION}" )
fi
if [[ ! -d "${REPO_ROOT}/dashboard/dist" ]]; then
  if ! node_binary_ok; then
    log "Error: dashboard assets are missing and Node.js 18+ is not available. Install Node.js or omit --skip-toolchain."
    exit 1
  fi
  log "Building dashboard from source"
  ( cd "${REPO_ROOT}/dashboard" && npm ci && npm run build )
fi
if [[ ! -x "${REPO_ROOT}/bin/arvedeploy-api" || ! -x "${REPO_ROOT}/bin/arvedeploy-worker" ]]; then
  log "Error: backend binaries are missing after the build step"
  exit 1
fi
if [[ ! -d "${REPO_ROOT}/dashboard/dist" ]]; then
  log "Error: dashboard build output is missing"
  exit 1
fi

# From here until the new version has answered, any error brings the version
# that worked back. The deployed sites do not depend on either.
PREVIOUS=/opt/arvedeploy/previous
SWITCHING=false
if [[ -x /opt/arvedeploy/arvedeploy-api && -x /opt/arvedeploy/arvedeploy-worker ]]; then
  rm -rf "${PREVIOUS}"
  install -d -m 0755 "${PREVIOUS}"
  cp -a /opt/arvedeploy/arvedeploy-api /opt/arvedeploy/arvedeploy-worker /opt/arvedeploy/dashboard "${PREVIOUS}/"
  SWITCHING=true
fi
go_back() {
  local code=$?
  if [[ "${SWITCHING}" == true && "${code}" -ne 0 ]]; then
    SWITCHING=false
    log "Update failed. Going back to the version that worked; the sites were not touched."
    mv -f "${PREVIOUS}/arvedeploy-api" "${PREVIOUS}/arvedeploy-worker" /opt/arvedeploy/ || true
    rm -rf /opt/arvedeploy/dashboard
    mv "${PREVIOUS}/dashboard" /opt/arvedeploy/dashboard || true
    systemctl daemon-reload || true
    systemctl restart arvedeploy-api arvedeploy-worker || true
  fi
  [[ -z "${ARVEDEPLOY_BOOTSTRAP_DIR:-}" ]] || rm -rf "${ARVEDEPLOY_BOOTSTRAP_DIR}"
}
trap go_back EXIT
install -m 0755 "${REPO_ROOT}/bin/arvedeploy-api" /opt/arvedeploy/arvedeploy-api
install -m 0755 "${REPO_ROOT}/bin/arvedeploy-worker" /opt/arvedeploy/arvedeploy-worker
rm -rf /opt/arvedeploy/dashboard
install -d -m 0755 /opt/arvedeploy/dashboard
cp -r "${REPO_ROOT}/dashboard/dist/." /opt/arvedeploy/dashboard/

# Refuse to overwrite another application's virtual host for the same domain.
# Only our own arvedeploy.conf may already claim it.
if [[ -n "${DOMAIN}" ]]; then
  DOMAIN_RE="${DOMAIN//./\\.}"
  CONFLICT_SITE="$(grep -RlsE "server_name[^;]*[[:space:]]${DOMAIN_RE}([[:space:];]|\$)" \
    /etc/nginx/sites-enabled "${NGINX_APP_DIR}" 2>/dev/null | grep -v '/arvedeploy\.conf$' | head -n1 || true)"
  if [[ -n "${CONFLICT_SITE}" ]]; then
    log "Error: domain ${DOMAIN} is already configured in ${CONFLICT_SITE}. Choose another domain or move that site first."
    exit 1
  fi
fi

# Back up only files owned by ARVEDEPLOY before replacing them.
if [[ -f /etc/nginx/sites-available/arvedeploy.conf ]]; then
  cp -a /etc/nginx/sites-available/arvedeploy.conf \
    "/etc/nginx/sites-available/arvedeploy.conf.bak.$(date +%Y%m%d%H%M%S)"
fi

cp "${REPO_ROOT}/deploy/systemd/arvedeploy-api.service" /etc/systemd/system/arvedeploy-api.service
cp "${REPO_ROOT}/deploy/systemd/arvedeploy-worker.service" /etc/systemd/system/arvedeploy-worker.service
cp "${REPO_ROOT}/deploy/systemd/arvedeploy-firewall.service" /etc/systemd/system/arvedeploy-firewall.service
# Daily backup to Google Drive; the timer stays off until
# "arvedeploy backup setup".
cp "${REPO_ROOT}/deploy/systemd/arvedeploy-backup.service" /etc/systemd/system/arvedeploy-backup.service
cp "${REPO_ROOT}/deploy/systemd/arvedeploy-backup.timer" /etc/systemd/system/arvedeploy-backup.timer
# Starts the apps after a boot on its own, and keeps logs and a filling disk
# from taking the server down.
for unit in arvedeploy-apps.service arvedeploy-guard.service \
  arvedeploy.slice arvedeploy-apps.slice arvedeploy-build.slice; do
  install -m 0644 "${REPO_ROOT}/deploy/systemd/${unit}" "/etc/systemd/system/${unit}"
done
# What every site depends on: restarted when it stops, and the last to go
# when memory runs out. A file for a service that is not installed does nothing.
install -d -m 0755 /etc/systemd/system/nginx.service.d
install -m 0644 "${REPO_ROOT}/deploy/systemd/nginx.conf" /etc/systemd/system/nginx.service.d/arvedeploy.conf
for svc in mariadb cloudflared; do
  install -d -m 0755 "/etc/systemd/system/${svc}.service.d"
  install -m 0644 "${REPO_ROOT}/deploy/systemd/core.conf" "/etc/systemd/system/${svc}.service.d/arvedeploy.conf"
done
install -m 0644 -o root -g root "${REPO_ROOT}/deploy/firewall/arvedeploy.nft" /etc/arvedeploy/firewall.nft
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy-panel" /usr/local/sbin/arvedeploy-panel
install -d -m 0755 /usr/local/share/arvedeploy
install -m 0644 "${REPO_ROOT}/deploy/nginx/arvedeploy.conf.tmpl" /usr/local/share/arvedeploy/panel.conf.tmpl
# "arvedeploy" command line and the scripts it runs. (Early builds called
# it "arve"; remove that name.)
install -m 0755 "${REPO_ROOT}/scripts/arvedeploy" /usr/local/bin/arvedeploy
rm -f /usr/local/bin/arve
install -m 0755 "${REPO_ROOT}/scripts/backup.sh" /usr/local/share/arvedeploy/backup.sh
install -m 0755 "${REPO_ROOT}/scripts/restore.sh" /usr/local/share/arvedeploy/restore.sh
install -m 0755 "${REPO_ROOT}/scripts/uninstall.sh" /usr/local/share/arvedeploy/uninstall.sh
release_rev="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || true)"
printf '%s%s\n' "${RELEASE_VERSION}" "${release_rev:+ (${release_rev})}" > /etc/arvedeploy/release
chmod 0644 /etc/arvedeploy/release
# Never remove a site someone configured: this server may host unrelated
# production applications. The one exception is Ubuntu's stock "Welcome to
# nginx" site, and only while it is byte-for-byte the packaged file: it claims
# default_server on port 80, which makes nginx refuse ARVEDEPLOY's panel.
STOCK_DEFAULT_LINK=/etc/nginx/sites-enabled/default
STOCK_DEFAULT_FILE=/etc/nginx/sites-available/default
if [[ -L "${STOCK_DEFAULT_LINK}" && "$(readlink -f "${STOCK_DEFAULT_LINK}")" == "${STOCK_DEFAULT_FILE}" ]]; then
  pkg_md5="$(dpkg-query -W -f='${Conffiles}\n' nginx-common 2>/dev/null | awk -v f="${STOCK_DEFAULT_FILE}" '$1 == f {print $2}')"
  cur_md5="$(md5sum "${STOCK_DEFAULT_FILE}" | cut -d' ' -f1)"
  if [[ -n "${pkg_md5}" && "${pkg_md5}" == "${cur_md5}" ]]; then
    rm -f "${STOCK_DEFAULT_LINK}"
    log "Disabled Ubuntu's unmodified stock nginx default site (file kept in ${STOCK_DEFAULT_FILE})"
  fi
fi
# A project site that is broken already must not stop the update halfway.
/opt/arvedeploy/arvedeploy-api nginx-guard || true
systemctl start nginx
# Panel site. arvedeploy-panel renders it, keeps another site's default_server
# on port 80, checks nginx and reloads.
case "${PANEL_PORT_OPT}" in
  classic) /usr/local/sbin/arvedeploy-panel disable >/dev/null ;;
  random) /usr/local/sbin/arvedeploy-panel enable >/dev/null ;;
  "")
    if [[ -f /etc/arvedeploy/panel.env ]]; then
      /usr/local/sbin/arvedeploy-panel apply
    elif [[ "${FRESH_INSTALL}" == true ]]; then
      /usr/local/sbin/arvedeploy-panel enable >/dev/null
    else
      /usr/local/sbin/arvedeploy-panel disable >/dev/null
    fi
    ;;
  *) /usr/local/sbin/arvedeploy-panel enable "${PANEL_PORT_OPT}" >/dev/null ;;
esac

systemctl daemon-reload
systemctl enable arvedeploy-api arvedeploy-worker arvedeploy-apps arvedeploy-guard
systemctl restart arvedeploy-guard
if systemctl is-active --quiet mariadb; then
  /usr/local/sbin/arvedeploy-db limit || log "Warning: could not limit MariaDB connections per app"
fi
# The new memory priority also for what is running now.
for svc in nginx mariadb cloudflared; do
  pid="$(systemctl show -p MainPID --value "${svc}" 2>/dev/null || true)"
  [[ "${pid}" =~ ^[1-9][0-9]*$ ]] || continue
  for one in "${pid}" $(pgrep -P "${pid}" || true); do echo -600 > "/proc/${one}/oom_score_adj" 2>/dev/null || true; done
done
# A backup set up earlier picks up the new schedule, and the panel watches it.
if [[ -s /etc/arvedeploy/drive.json ]]; then
  /opt/arvedeploy/arvedeploy-api backup record /var/lib/arvedeploy/backup-status.json enable || \
    log "Warning: could not write the backup status"
  systemctl try-restart arvedeploy-backup.timer || true
fi
# Local ports apps may use (see the firewall file). The first update to this
# version keeps the ones the deployed apps already rely on.
if [[ ! -d /etc/arvedeploy/firewall.d ]]; then
  install -d -m 0755 /etc/arvedeploy/firewall.d
  [[ "${FRESH_INSTALL}" == true ]] || /usr/local/bin/arvedeploy loopback scan || \
    log "Warning: could not check which local ports the apps use; see: arvedeploy loopback"
fi
# Allowed GitHub logins saved as plain usernames get their account ID.
[[ "${FRESH_INSTALL}" == true ]] || /usr/local/bin/arvedeploy github-pin || true
# App ports must only be reachable through nginx. restart (not start) so an
# upgrade reloads changed rules.
if systemctl enable arvedeploy-firewall >/dev/null 2>&1 && systemctl restart arvedeploy-firewall; then
  log "Port guard active: ports 30000-39999 accept loopback traffic only, and apps reach only shared services on this server"
else
  log "Warning: could not load the nftables app port guard; apps that bind 0.0.0.0 are reachable directly on ports 30000-39999. Block them in your firewall."
fi

# 8. Optional TLS via Certbot if domain is provided & SSL_MODE=auto
EFFECTIVE_ACME_EMAIL="${ACME_EMAIL}"
if [[ -z "${EFFECTIVE_ACME_EMAIL}" && -f /etc/arvedeploy/arvedeploy.env ]]; then
  EFFECTIVE_ACME_EMAIL="$(sed -n "s/^ARVEDEPLOY_ACME_EMAIL='\([^']*\)'.*/\1/p" /etc/arvedeploy/arvedeploy.env | head -n1)"
fi
if [[ -n "${DOMAIN}" && "${SSL_MODE}" == "auto" ]]; then
  if [[ -z "${EFFECTIVE_ACME_EMAIL}" ]]; then
    log "Warning: --acme-email not set; skipping Let's Encrypt issuance. Set the Let's Encrypt email in the dashboard (Settings > HTTPS) or ARVEDEPLOY_ACME_EMAIL."
  else
    log "Attempting Let's Encrypt issuance for ${DOMAIN} (requires valid DNS A/AAAA and port 80)"
    # arvedeploy-panel serves the ACME challenge, requests the certificate and
    # switches the panel to HTTPS; on failure the panel stays as it was.
    /usr/local/sbin/arvedeploy-panel https "${DOMAIN}" "${EFFECTIVE_ACME_EMAIL}" >/dev/null || \
      log "Warning: no HTTPS yet, the panel stays on HTTP. Point ${DOMAIN} at this server, then run: arvedeploy panel https ${DOMAIN}"
  fi
fi

# Switch to the new version: sudo rules, nginx site ownership and services
# together. The services may no longer run nginx or write its configuration;
# files left by an older version become root's.
sudoers_tmp="$(mktemp)"
cat > "${sudoers_tmp}" <<EOF
arvedeploy ALL=(root) NOPASSWD: /opt/arvedeploy/arvedeploy-api nginx-site, ${CERTBOT_WRAPPER} *, ${RUNTIME_HELPER} start *, ${RUNTIME_HELPER} remember *, ${RUNTIME_HELPER} stop *, ${RUNTIME_HELPER} active *, ${RUNTIME_HELPER} shell *, ${RUNTIME_HELPER} purge *, ${BUILD_HELPER} resolve *, ${BUILD_HELPER} checkout *, ${BUILD_HELPER} run *, ${BUILD_HELPER} hints *, ${BUILD_HELPER} cleanup *, ${TOOLCHAIN_HELPER} status, ${TOOLCHAIN_HELPER} ensure *, ${TOOLCHAIN_HELPER} ensure-version *, ${TOOLCHAIN_HELPER} install *, ${DB_HELPER} create *, ${DB_HELPER} drop *, ${DB_HELPER} pg-create *, ${DB_HELPER} pg-drop *, ${GITHUB_HELPER} apply, /opt/arvedeploy/arvedeploy-api files *
EOF
# Check before installing: a broken file would disable sudo for the services.
visudo -cf "${sudoers_tmp}" >/dev/null
install -m 0440 -o root -g root "${sudoers_tmp}" /etc/sudoers.d/arvedeploy-nginx
rm -f "${sudoers_tmp}"
chown root:arvedeploy "${NGINX_APP_DIR}"
chmod 0750 "${NGINX_APP_DIR}"
find "${NGINX_APP_DIR}" -mindepth 1 -maxdepth 1 -type f -exec chown root:root {} + -exec chmod 0644 {} +

nginx -t
systemctl reload nginx
systemctl restart arvedeploy-api arvedeploy-worker

# 9. Post-install validation: the new version has to answer and stay up.
api_addr="$(sed -n "s/^ARVEDEPLOY_LISTEN_ADDR=['\"]\{0,1\}\([^'\"]*\).*/\1/p" /etc/arvedeploy/arvedeploy.env | tail -n1)"
answered=0
for _ in $(seq 1 45); do
  if curl -fsS -m 3 "http://${api_addr:-127.0.0.1:8080}/healthz" >/dev/null 2>&1 \
    && systemctl is-active --quiet arvedeploy-api && systemctl is-active --quiet arvedeploy-worker; then
    answered=$((answered + 1))
    [[ "${answered}" -lt 4 ]] || break
  else
    answered=0
  fi
  sleep 1
done
if [[ "${answered}" -lt 4 ]]; then
  log "Error: the new version does not stay up. See: arvedeploy logs api"
  exit 1
fi
SWITCHING=false
systemctl is-active --quiet nginx

log "ARVEDEPLOY installation complete. Access mode: ${ACCESS_MODE}. Logs: /var/log/arvedeploy/"

# The API creates the first owner from the bootstrap variables when it
# starts. Once that account exists the plaintext password is not needed in
# the env file any more: show it in the summary below, then remove it.
SUMMARY_PASSWORD=""
SUMMARY_NOTE=""
if [[ "${FRESH_INSTALL}" == true ]]; then
  SUMMARY_PASSWORD="${ADMIN_PASSWORD}"
elif grep -q '^ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD=' /etc/arvedeploy/arvedeploy.env; then
  SUMMARY_PASSWORD="$(sed -n "s/^ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD='\{0,1\}\([^']*\)'\{0,1\}\$/\1/p" /etc/arvedeploy/arvedeploy.env | head -n1)"
  SUMMARY_NOTE="(password from the first install; if you changed it, use yours)"
fi
owner_exists=false
for _ in $(seq 1 30); do
  n="$(runuser -u postgres -- psql -X -q -A -t -d arvedeploy -c 'SELECT count(*) FROM users' 2>/dev/null || echo 0)"
  if [[ "${n}" =~ ^[1-9][0-9]*$ ]]; then owner_exists=true; break; fi
  sleep 1
done
# A fresh install on a server whose PostgreSQL database survived an earlier
# uninstall finds the old accounts, so the API does not create the owner. Put
# the password chosen in this install on that account instead of showing one
# that does not work.
if [[ "${FRESH_INSTALL}" == true && "${owner_exists}" == true && -n "${ADMIN_PASSWORD}" ]]; then
  if ARVEDEPLOY_PANEL_NEW_PASSWORD="${ADMIN_PASSWORD}" \
      /usr/local/sbin/arvedeploy-panel password "${ADMIN_EMAIL}" >/dev/null 2>&1; then
    SUMMARY_NOTE="(applied to the existing account ${ADMIN_EMAIL})"
  else
    SUMMARY_PASSWORD=""
    SUMMARY_NOTE=""
    log "Warning: accounts from an earlier install exist and ${ADMIN_EMAIL} is not one of them; log in with the old account or run: arvedeploy password EMAIL"
  fi
fi
if [[ "${owner_exists}" == true ]] && grep -q '^ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD=' /etc/arvedeploy/arvedeploy.env; then
  sed -i '/^ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD=/d' /etc/arvedeploy/arvedeploy.env
fi

echo
echo "=================================================================="
echo " ARVEDEPLOY is ready"
echo "=================================================================="
/usr/local/sbin/arvedeploy-panel info || true
if [[ -n "${SUMMARY_PASSWORD}" ]]; then
  echo "Password : ${SUMMARY_PASSWORD} ${SUMMARY_NOTE}"
  echo "           Store it now: it is not saved on this server any more."
else
  echo "Password : unchanged (forgot it? arvedeploy password)"
fi
echo "------------------------------------------------------------------"
echo "Show the address again : arvedeploy info"
echo "Reset the password     : arvedeploy password"
echo "Connect GitHub         : arvedeploy connect github"
echo "All commands           : arvedeploy help"
echo "=================================================================="
