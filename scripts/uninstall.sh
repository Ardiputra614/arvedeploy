#!/usr/bin/env bash
set -euo pipefail

# ARVEDEPLOY Safe Uninstaller
# Default: removes services, binaries, and ARVEDEPLOY-owned nginx config while
# preserving PostgreSQL data, releases, application data, and backups.

PURGE_DATA=false
if [[ "${1:-}" == "--purge-data" ]]; then
  PURGE_DATA=true
fi

if [[ "${EUID}" -ne 0 ]]; then
  echo "Error: run as root (sudo)." >&2
  exit 1
fi

NGINX_APP_DIR="/etc/nginx/arvedeploy.d"
NGINX_INCLUDE="/etc/nginx/conf.d/arvedeploy-sites.conf"
DASHBOARD_VHOST="/etc/nginx/sites-available/arvedeploy.conf"
DASHBOARD_LINK="/etc/nginx/sites-enabled/arvedeploy.conf"

systemctl stop arvedeploy-api arvedeploy-worker 2>/dev/null || true
# Stop only ARVEDEPLOY-owned transient application units.
for unit in $(systemctl list-units --plain --no-legend 'arvedeploy-app-*.service' 2>/dev/null | awk '{print $1}'); do
  systemctl stop "$unit" 2>/dev/null || true
  systemctl reset-failed "$unit" 2>/dev/null || true
done
# Services use KillMode=process so deployed native applications keep running
# across a service restart. Stop legacy process-mode applications explicitly.
if command -v pkill >/dev/null 2>&1; then
  pkill -u arvedeploy -f '/var/lib/arvedeploy/releases/' 2>/dev/null || true
fi
systemctl disable arvedeploy-api arvedeploy-worker 2>/dev/null || true
# App port guard: only useful while ARVEDEPLOY applications exist.
systemctl disable --now arvedeploy-firewall 2>/dev/null || true
if command -v nft >/dev/null 2>&1; then
  nft delete table inet arvedeploy 2>/dev/null || true
fi
rm -f /etc/systemd/system/arvedeploy-api.service /etc/systemd/system/arvedeploy-worker.service \
  /etc/systemd/system/arvedeploy-firewall.service
# Daily backup timer (arvedeploy backup setup).
systemctl disable --now arvedeploy-backup.timer 2>/dev/null || true
systemctl disable --now arvedeploy-guard arvedeploy-apps 2>/dev/null || true
rm -f /etc/systemd/system/arvedeploy-guard.service /etc/systemd/system/arvedeploy-apps.service \
  /etc/systemd/system/arvedeploy.slice /etc/systemd/system/arvedeploy-apps.slice /etc/systemd/system/arvedeploy-build.slice
for svc in nginx mariadb cloudflared; do
  rm -f "/etc/systemd/system/${svc}.service.d/arvedeploy.conf"
  rmdir "/etc/systemd/system/${svc}.service.d" 2>/dev/null || true
done
rm -rf /var/lib/arvedeploy-boot
rm -f /etc/systemd/system/arvedeploy-backup.service /etc/systemd/system/arvedeploy-backup.timer
systemctl daemon-reload
rm -rf /opt/arvedeploy
# Privileged helpers and the sudoers allowlist grant the control-plane workers
# their narrow root operations. Remove them together with the services.
rm -f /usr/local/sbin/arvedeploy-guard /usr/local/sbin/arvedeploy-build \
      /usr/local/sbin/arvedeploy-runtime \
      /usr/local/sbin/arvedeploy-certbot \
      /usr/local/sbin/arvedeploy-toolchain \
      /usr/local/sbin/arvedeploy-db \
      /usr/local/sbin/arvedeploy-github
rm -f /etc/sudoers.d/arvedeploy-nginx
# Panel port mode (arvedeploy-panel): its conf.d map and port-80 catch-all.
rm -f /etc/nginx/conf.d/arvedeploy-panel.conf /etc/nginx/sites-enabled/arvedeploy-default.conf \
  /etc/nginx/sites-available/arvedeploy-default.conf \
  /etc/nginx/sites-enabled/arvedeploy-tunnel.conf /etc/nginx/sites-available/arvedeploy-tunnel.conf /usr/local/sbin/arvedeploy-panel \
  /usr/local/bin/arvedeploy /usr/local/bin/arve
rm -rf /usr/local/share/arvedeploy
rm -f /etc/letsencrypt/renewal-hooks/deploy/arvedeploy-nginx-reload.sh

# Remove only ARVEDEPLOY-managed nginx configuration. User sites, the default
# site, and any unrelated vhost are never touched.
nginx_changed=false
if [[ -L "${DASHBOARD_LINK}" ]]; then
  rm -f "${DASHBOARD_LINK}"
  nginx_changed=true
fi
if [[ -f "${DASHBOARD_VHOST}" ]] && grep -q 'Managed by ARVEDEPLOY' "${DASHBOARD_VHOST}"; then
  rm -f "${DASHBOARD_VHOST}"
  nginx_changed=true
elif [[ -f "${DASHBOARD_VHOST}" ]]; then
  echo "Warning: ${DASHBOARD_VHOST} is not marked as ARVEDEPLOY-managed; leaving it in place."
fi
if [[ -f "${NGINX_INCLUDE}" ]] && grep -qF "${NGINX_APP_DIR}/*.conf;" "${NGINX_INCLUDE}"; then
  rm -f "${NGINX_INCLUDE}"
  nginx_changed=true
fi
CLOUDFLARE_CONF="/etc/nginx/conf.d/arvedeploy-cloudflare.conf"
if [[ -f "${CLOUDFLARE_CONF}" ]] && grep -q 'Managed by ARVEDEPLOY' "${CLOUDFLARE_CONF}"; then
  rm -f "${CLOUDFLARE_CONF}"
  nginx_changed=true
fi
if [[ -d "${NGINX_APP_DIR}" ]]; then
  # Application vhosts are named proj_<hex>-<hostname>.conf by the worker.
  find "${NGINX_APP_DIR}" -maxdepth 1 -type f -name 'proj_*.conf' -delete 2>/dev/null || true
  rmdir --ignore-fail-on-non-empty "${NGINX_APP_DIR}" 2>/dev/null || true
  nginx_changed=true
fi
if [[ "${nginx_changed}" == "true" ]] && command -v nginx >/dev/null 2>&1; then
  if nginx -t >/dev/null 2>&1; then
    systemctl reload nginx 2>/dev/null || true
  else
    echo "Warning: nginx configuration test failed after removal; not reloading nginx." >&2
  fi
fi

echo "Removed ARVEDEPLOY services, binaries, privileged helpers, sudoers allowlist, and managed nginx config."
echo "Preserved: /etc/arvedeploy, /var/lib/arvedeploy, application releases/data, PostgreSQL database,"
echo "           toolchains in /opt/arvedeploy-toolchain (Go, Node.js, PHP) and MariaDB."

if [[ "${PURGE_DATA}" == "true" ]]; then
  echo "WARNING: --purge-data requested. Paths to delete: /etc/arvedeploy /var/lib/arvedeploy /var/cache/arvedeploy /var/log/arvedeploy /opt/arvedeploy-toolchain"
  read -r -p "Type DELETE_ALL_DATA to confirm permanent removal: " CONFIRM
  if [[ "${CONFIRM}" == "DELETE_ALL_DATA" ]]; then
    rm -rf /etc/arvedeploy /var/lib/arvedeploy /var/cache/arvedeploy /var/log/arvedeploy \
      /opt/arvedeploy-toolchain
    # Remove per-project runtime groups only after their release trees are gone.
    while IFS=: read -r group _; do
      [[ "${group}" == arvedeploy-app-* ]] && groupdel "${group}" 2>/dev/null || true
    done < <(getent group | grep -E '^arvedeploy-app-')
    # Accounts, projects and secrets live in PostgreSQL. Secrets are encrypted
    # with the key that was in /etc/arvedeploy, so the database is useless now.
    if command -v psql >/dev/null 2>&1 && id postgres >/dev/null 2>&1; then
      runuser -u postgres -- psql -X -q -c 'DROP DATABASE IF EXISTS arvedeploy' >/dev/null 2>&1 \
        && runuser -u postgres -- psql -X -q -c 'DROP ROLE IF EXISTS arvedeploy' >/dev/null 2>&1 \
        && echo "PostgreSQL database and role 'arvedeploy' removed." \
        || echo "Warning: could not remove the PostgreSQL database 'arvedeploy'; remove it with: sudo -u postgres dropdb arvedeploy" >&2
    fi
    echo "Data directories, toolchains, database and per-project runtime groups removed."
    echo "Not removed: MariaDB (packages and arv_* databases), per-project PostgreSQL arv_* databases"
    echo "and roles, and the PostgreSQL server itself;"
    echo "remove them yourself if nothing else on this server uses them."
  else
    echo "Aborted data deletion."
  fi
fi
