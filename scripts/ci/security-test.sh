#!/usr/bin/env bash
# Tests the parts of ARVEDEPLOY that isolate apps and the panel, without
# installing it: loopback firewall, "arvedeploy loopback", GitHub login
# pinning, and the HTTPS panel in a real nginx. Everything runs in its own
# network namespace and a temp directory.
#
#   sudo bash scripts/ci/security-test.sh      needs nft, nginx, curl, openssl, python3
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
if [[ -z "${ARVEDEPLOY_SECURITY_TEST_NS:-}" ]]; then
  [[ "$(id -u)" -eq 0 ]] || { echo "run as root" >&2; exit 1; }
  ARVEDEPLOY_SECURITY_TEST_NS=1 exec unshare -n bash "${BASH_SOURCE[0]}"
fi
W="$(mktemp -d)"
cleanup() {
  kill "${API_PID:-}" 2>/dev/null || true
  [[ ! -f "${W}/nginx.pid" ]] || nginx -s stop -c "${W}/nginx.conf" 2>/dev/null || true
  sleep 0.3
  rm -rf "${W}"
}
trap cleanup EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY all_proxy

echo "--- arvedeploy loopback"
cat > "${W}/arvedeploy.env" <<'ENV'
ARVEDEPLOY_GITHUB_ALLOWED_LOGINS='octo,pinned:5,unknown'
ENV
mkdir -p "${W}/releases/proj_1/runtime" "${W}/fakebin" "${W}/api/users"
cat > "${W}/releases/proj_1/runtime/rel.env" <<'ENV'
PORT="30123"
SEARCH_URL="http://127.0.0.1:7700"
CACHE_URL="redis://localhost:6379/0"
PANEL="http://127.0.0.1:8080"
MAIL_PORT="1025"
CLOSED="http://localhost:7999"
ENV
printf '#!/bin/sh\nfor p in 22 6379 7700 1025 8080 30123; do echo "LISTEN 0 1 127.0.0.1:$p 0.0.0.0:*"; done\n' > "${W}/fakebin/ss"
chmod +x "${W}/fakebin/ss"
cli() {
  PATH="${W}/fakebin:${PATH}" ARVEDEPLOY_ENV_FILE="${W}/arvedeploy.env" ARVEDEPLOY_CLI_NO_RESTART=1 \
    ARVEDEPLOY_CLI_RELEASES_DIR="${W}/releases" ARVEDEPLOY_GITHUB_API_URL="file://${W}/api" \
    bash "${ROOT}/scripts/arvedeploy" "$@"
}
added() { cli loopback | sed -n 's/^Added    : //p'; }
cli loopback scan
[[ "$(added)" == "1025 7700" ]] || fail "scan kept: $(added)"
cli loopback allow 9200 >/dev/null
cli loopback deny 1025 >/dev/null
[[ "$(added)" == "7700 9200" ]] || fail "allow/deny gave: $(added)"
for port in 22 8080 30001 0 70000 "1 }" ""; do
  if cli loopback allow "${port}" >/dev/null 2>&1; then fail "port '${port}' must be refused"; fi
done

echo "--- firewall"
sed "s#/etc/arvedeploy/firewall.d#${W}/firewall.d#" "${ROOT}/deploy/firewall/arvedeploy.nft" > "${W}/rules.nft"
python3 "${ROOT}/scripts/ci/firewall_test.py" "${W}/rules.nft" 7700
nft delete table inet arvedeploy

echo "--- GitHub logins are pinned to an account ID"
printf '{\n  "login": "octo",\n  "id": 583231,\n  "node_id": "x"\n}' > "${W}/api/users/octo"
cli github-pin 2>/dev/null
grep -qx "ARVEDEPLOY_GITHUB_ALLOWED_LOGINS='octo:583231,pinned:5,unknown'" "${W}/arvedeploy.env" || fail "$(cat "${W}/arvedeploy.env")"

echo "--- HTTPS panel"
D=panel.example.com
mkdir -p "${W}/certs/${D}" "${W}/nginx/sites-available" "${W}/nginx/sites-enabled" "${W}/nginx/conf.d" "${W}/dash"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=${D}" \
  -keyout "${W}/certs/${D}/privkey.pem" -out "${W}/certs/${D}/fullchain.pem" 2>/dev/null
echo '<title>ARVEDEPLOY</title>' > "${W}/dash/index.html"
cat > "${W}/api.py" <<'PY'
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = self.rfile.read(int(self.headers.get("content-length", 0)))
        self.send_response(200); self.end_headers()
        self.wfile.write(f"api {self.headers['X-Forwarded-Proto']} {len(body)}".encode())
    do_POST = do_GET
    def log_message(self, *a): pass
HTTPServer(("127.0.0.1", 8080), H).serve_forever()
PY
python3 "${W}/api.py" & API_PID=$!
chmod 0755 "${W}"
cat > "${W}/nginx.conf" <<NGINX
user root; pid ${W}/nginx.pid; error_log ${W}/error.log; events {}
http {
  access_log off;
  client_body_temp_path ${W}/t1; proxy_temp_path ${W}/t2; fastcgi_temp_path ${W}/t3; uwsgi_temp_path ${W}/t4; scgi_temp_path ${W}/t5;
  include ${W}/live.conf;
}
NGINX
panel() {
  PATH="${W}/fakebin:${PATH}" ARVEDEPLOY_PANEL_ENV="${W}/panel.env" ARVEDEPLOY_ENV_FILE="${W}/arvedeploy.env" \
    ARVEDEPLOY_NGINX_DIR="${W}/nginx" ARVEDEPLOY_PANEL_TEMPLATE="${ROOT}/deploy/nginx/arvedeploy.conf.tmpl" \
    ARVEDEPLOY_CERT_ROOT="${W}/certs" ARVEDEPLOY_PANEL_NO_RELOAD=1 bash "${ROOT}/scripts/arvedeploy-panel" "$@" 2>/dev/null
}
serve() {
  sed "s#/opt/arvedeploy/dashboard#${W}/dash#; /listen \[::\]/d" "${W}/nginx/sites-available/arvedeploy.conf" > "${W}/live.conf"
  if [[ -f "${W}/nginx.pid" ]]; then nginx -s reload -c "${W}/nginx.conf"; else nginx -c "${W}/nginx.conf"; fi
  sleep 1
}
get() { curl -sS -m 5 --noproxy '*' --cacert "${W}/certs/${D}/fullchain.pem" --resolve "${D}:24805:127.0.0.1" --resolve "${D}:443:127.0.0.1" "$@"; }
code() { get -o /dev/null -w '%{http_code} %{redirect_url}' "$@"; }
python3 - <<'PY'
import fcntl, socket, struct
fcntl.ioctl(socket.socket(), 0x8914, struct.pack("16sH14s", b"lo", 0x41, b""))
PY
head -c 300000 /dev/zero > "${W}/body"

panel enable 24805 | grep -q "Perhatian: panel masih lewat http" || fail "no warning about http"
grep -q panel-hsts "${W}/nginx/sites-available/arvedeploy.conf" && fail "marker left in the http panel"
panel https "${D}" > "${W}/out" || fail "https: $(cat "${W}/out")"
ENTRY="$(sed -n 's/^PANEL_ENTRY=//p' "${W}/panel.env")"
grep -qx "Panel    : https://${D}:24805/${ENTRY}" "${W}/out" || fail "$(cat "${W}/out")"
serve
[[ "$(code "http://127.0.0.1:24805/${ENTRY}")" == "301 https://${D}:24805/${ENTRY}" ]] || fail "http must redirect"
[[ "$(code -d x=1 http://127.0.0.1:24805/api/v1/auth/login)" == 301* ]] || fail "http login must not reach the panel"
[[ "$(get --data-binary "@${W}/body" http://127.0.0.1:24805/api/v1/webhooks/github)" == "api http 300000" ]] || fail "webhook over http"
[[ "$(code "https://${D}:24805/")" == 404* ]] || fail "entry cookie must still be needed"
get -c "${W}/jar" -D "${W}/headers" -o /dev/null "https://${D}:24805/${ENTRY}"
grep -qi '^set-cookie: .*; Secure' "${W}/headers" || fail "entry cookie is not Secure"
get -b "${W}/jar" -D "${W}/headers" "https://${D}:24805/" | grep -q ARVEDEPLOY || fail "panel not served"
for h in strict-transport-security "content-security-policy: default-src 'none'" x-frame-options x-content-type-options; do
  grep -qi "^${h}" "${W}/headers" || fail "missing header ${h}"
done
get -b "${W}/jar" -D "${W}/headers" "https://${D}:24805/api/v1/me" | grep -qx "api https 0" || fail "API over https"
grep -qi '^strict-transport-security' "${W}/headers" || fail "API without HSTS"

panel disable | grep -qx "Panel    : https://${D}/" || fail "classic https address"
serve
[[ "$(code http://127.0.0.1/x)" == "301 https://${D}/x" ]] || fail "classic http must redirect"
[[ "$(get "https://${D}/api/v1/me")" == "api https 0" ]] || fail "classic https"
panel https off | grep -qx "Panel    : http://.*" || fail "https off"
serve
[[ "$(get http://127.0.0.1/api/v1/me)" == "api http 0" ]] || fail "classic http after https off"
for bad in "nodot" 'a.com;x' "../etc" "-a.com"; do
  if panel https "${bad}" >/dev/null; then fail "domain ${bad} must be refused"; fi
done
echo "PASS: security tests"
