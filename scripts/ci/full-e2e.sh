#!/usr/bin/env bash
# Full end-to-end test on a disposable Ubuntu machine with systemd (CI runner):
# install ARVEDEPLOY with scripts/install.sh, then exercise the real product
# flow against GitHub, Nginx, systemd and PostgreSQL:
#
#   signed push webhook -> one push deploys two projects (Go + static)
#   -> traffic through Nginx -> redeploy v2 under continuous load with zero
#   failed requests -> simulated reboot (app units killed) recovers
#   -> rollback -> queue limit -> backup/verify.
#
# Requires: root, systemd as PID 1, outbound internet (github.com).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
FIXTURE_REPO="${E2E_FIXTURE_REPO:-Ardiputra614/ARVEDEPLOY}"
FIXTURE_BRANCH="e2e-fixture"
V1="${E2E_V1:-53737a4028d446c8da95a9ec9e71b101c09d42dd}"
V2="${E2E_V2:-46b5acdeec4589202f4f841f2090bcedc8f5dec6}"
NEXT_BRANCH="e2e-fixture-next"
N1="${E2E_N1:-0c21e38fb2a762d2985dfcbaacc7ab03bda957ff}"
N2="${E2E_N2:-671d7e95f3fc831598a2c9bc111fafb85cccb907}"
LARAVEL_BRANCH="e2e-fixture-laravel"
L1="${E2E_L1:-f3eb0dfbb0d98ad3129e82f6da28cc3320e8c555}"
L2="${E2E_L2:-164cb595441b43fbd5d7f750d965a10ca0790c04}"
WORDPRESS_BRANCH="e2e-fixture-wordpress"
W1="${E2E_W1:-ddc02c63045080d8c9a46f3be6dc16754ec0988e}"
W2="${E2E_W2:-a5a8958992e0adf5484ef80fc5687248f8676d85}"
ADMIN_EMAIL="admin@e2e.test"
ADMIN_PASSWORD="E2e-admin-password-123"
APPS_DOMAIN="apps.e2e.test"
API="http://127.0.0.1:8080"
JAR="$(mktemp)"
WORK="$(mktemp -d)"

log() { printf '\n== %s\n' "$*"; }
fail() {
  echo "FAIL: $*" >&2
  echo "--- api log"; journalctl -u arvedeploy-api -n 80 --no-pager || true
  echo "--- worker log"; journalctl -u arvedeploy-worker -n 150 --no-pager || true
  echo "--- nginx error log"; tail -20 /var/log/nginx/error.log 2>/dev/null || true
  for f in /etc/nginx/arvedeploy.d/*.conf; do [[ -f "$f" ]] && { echo "--- $f"; cat "$f"; }; done
  echo "--- release tree"; namei -l /var/lib/arvedeploy/releases/*/current/index.html 2>/dev/null | head -30 || true
  echo "--- app units"; systemctl list-units --all --no-legend 'arvedeploy-app-*' || true
  journalctl -u 'arvedeploy-app-*' -n 60 --no-pager || true
  for f in /var/lib/arvedeploy/releases/*/logs/*.log; do [[ -f "$f" ]] && { echo "--- app log $f"; tail -25 "$f"; }; done
  echo "--- app state"; ls -laR /var/lib/arvedeploy/apps 2>/dev/null | head -60 || true
  for f in /var/lib/arvedeploy/releases/*/logs/*.log; do [[ -f "$f" ]] && { echo "--- $f"; tail -20 "$f"; }; done
  exit 1
}
[[ "$(id -u)" -eq 0 ]] || fail "run as root"

log "install ARVEDEPLOY"
bash "${REPO_ROOT}/scripts/install.sh" --non-interactive --yes --skip-docker \
  --domain panel.e2e.test --access both --ssl off \
  --admin-email "${ADMIN_EMAIL}" --admin-password "${ADMIN_PASSWORD}" | tee "${WORK}/install.out"

ENV_FILE=/etc/arvedeploy/arvedeploy.env
log "install summary shows the login; the password is not left on disk"
grep -qE '^Panel    : http://[^ ]+:[0-9]+/[a-z0-9]{8}$' "${WORK}/install.out" || fail "summary has no panel address"
grep -q '^Domain   : http://panel.e2e.test:[0-9]*/' "${WORK}/install.out" || fail "summary has no domain address"
grep -qx "Email    : ${ADMIN_EMAIL}" "${WORK}/install.out" || fail "summary has no owner email"
grep -q "^Password : ${ADMIN_PASSWORD}" "${WORK}/install.out" || fail "summary has no password"
! grep -q '^ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD=' "${ENV_FILE}" || fail "bootstrap password left in ${ENV_FILE}"
! grep -q "${ADMIN_PASSWORD}" /var/log/arvedeploy-install.log || fail "password written to the installer log"
cat >> "${ENV_FILE}" <<EOF
ARVEDEPLOY_APPS_DOMAIN=${APPS_DOMAIN}
ARVEDEPLOY_DRAIN_TIMEOUT=5s
EOF
systemctl restart arvedeploy-api arvedeploy-worker
for _ in $(seq 1 60); do curl -fsS "${API}/healthz" >/dev/null 2>&1 && break; sleep 1; done
curl -fsS "${API}/healthz" >/dev/null || fail "API did not become healthy"
WEBHOOK_SECRET="$(sed -n 's/^ARVEDEPLOY_WEBHOOK_SECRET=//p' "${ENV_FILE}" | tr -d "'\"")"
[[ -n "${WEBHOOK_SECRET}" ]] || fail "webhook secret missing from env file"

log "login"
CSRF="$(curl -fsS -c "${JAR}" -H 'Content-Type: application/json' \
  -d "{\"email\":\"${ADMIN_EMAIL}\",\"password\":\"${ADMIN_PASSWORD}\"}" \
  "${API}/api/v1/auth/login" | jq -r .csrf_token)"
[[ -n "${CSRF}" && "${CSRF}" != null ]] || fail "login failed"
api() { # method path [json]
  local method="$1" path="$2" body="${3:-}"
  curl -sS -b "${JAR}" -H "X-CSRF-Token: ${CSRF}" -H 'Content-Type: application/json' \
    -X "${method}" ${body:+-d "${body}"} -w '\n%{http_code}' "${API}${path}"
}
api_ok() { # method path [json] -> body, fails on non-2xx
  local out code
  out="$(api "$@")"; code="${out##*$'\n'}"; out="${out%$'\n'*}"
  [[ "${code}" =~ ^2 ]] || fail "$1 $2 -> ${code}: ${out}"
  printf '%s' "${out}"
}

log "create a Go project and a static project on the same repo+branch"
GO_ID="$(api_ok POST /api/v1/projects "{\"name\":\"Go E2E\",\"slug\":\"goe2e\",\"repo_full_name\":\"${FIXTURE_REPO}\",\"branch\":\"${FIXTURE_BRANCH}\",\"preset\":\"go-binary\",\"health_check_path\":\"/healthz\"}" | jq -r .id)"
WEB_ID="$(api_ok POST /api/v1/projects "{\"name\":\"Static E2E\",\"slug\":\"webe2e\",\"repo_full_name\":\"${FIXTURE_REPO}\",\"branch\":\"${FIXTURE_BRANCH}\",\"preset\":\"react-static\",\"output_dir\":\"dist\"}" | jq -r .id)"
GO_HOST="goe2e.${APPS_DOMAIN}"
WEB_HOST="webe2e.${APPS_DOMAIN}"
api_ok GET "/api/v1/projects/${GO_ID}/domains" | jq -e ".domains[] | select(.hostname == \"${GO_HOST}\")" >/dev/null \
  || fail "apps domain was not assigned"

push() { # sha delivery-id [branch]
  local body sig branch="${3:-${FIXTURE_BRANCH}}"
  body="{\"ref\":\"refs/heads/${branch}\",\"after\":\"$1\",\"repository\":{\"full_name\":\"${FIXTURE_REPO}\"}}"
  sig="sha256=$(printf '%s' "${body}" | openssl dgst -sha256 -hmac "${WEBHOOK_SECRET}" -hex | sed 's/^.* //')"
  curl -sS -o "${WORK}/push.json" -w '%{http_code}' \
    -H "X-GitHub-Event: push" -H "X-GitHub-Delivery: $2" -H "X-Hub-Signature-256: ${sig}" \
    -H 'Content-Type: application/json' -d "${body}" "${API}/api/v1/webhooks/github"
}
wait_success() { # project-id sha [max-polls, 3s each]
  local status=""
  for _ in $(seq 1 "${3:-120}"); do
    status="$(api_ok GET "/api/v1/projects/$1/deployments" | jq -r ".deployments[] | select(.commit_sha == \"$2\") | .status" | head -1)"
    case "${status}" in
      SUCCESS) return 0 ;;
      FAILED|CANCELLED)
        echo "--- deployment log"
        su - postgres -c "psql -d arvedeploy -tAc \"SELECT level || ' ' || message FROM deployment_logs ORDER BY id DESC LIMIT 40\"" | tac || true
        fail "deployment of $2 for $1 ended ${status}: $(api_ok GET "/api/v1/projects/$1/deployments" | jq -c '.deployments[0]')" ;;
    esac
    sleep 3
  done
  fail "deployment of $2 for $1 did not finish (last status: ${status})"
}
get() { curl -sS -m 5 -H "Host: $1" http://127.0.0.1/; }
# nginx reloads asynchronously: right after a deploy reports success the old
# workers may still answer for a moment.
get_until() { # host expected
  local body=""
  for _ in $(seq 1 20); do body="$(get "$1" || true)"; [[ "${body}" == "$2" ]] && return 0; sleep 0.5; done
  printf '%s' "${body}"
  return 1
}

log "bad signature is rejected"
code="$(curl -sS -o /dev/null -w '%{http_code}' -H 'X-GitHub-Event: push' -H 'X-GitHub-Delivery: bad' \
  -H 'X-Hub-Signature-256: sha256=00' -d '{}' "${API}/api/v1/webhooks/github")"
[[ "${code}" == 401 ]] || fail "unsigned webhook returned ${code}"

log "push v1 deploys both projects"
code="$(push "${V1}" e2e-delivery-1)"
[[ "${code}" == 202 ]] || fail "push v1 returned ${code}: $(cat "${WORK}/push.json")"
[[ "$(jq '.deployments | length' "${WORK}/push.json")" == 2 ]] || fail "one push must deploy both projects"
[[ "$(push "${V1}" e2e-delivery-1)" == 200 ]] || fail "redelivery must be deduplicated"
wait_success "${GO_ID}" "${V1}"
wait_success "${WEB_ID}" "${V1}"
get_until "${GO_HOST}" go-v1 >/dev/null || fail "Go app not served through nginx: $(get "${GO_HOST}")"
get_until "${WEB_HOST}" static-v1 >/dev/null || fail "static site not served through nginx: $(get "${WEB_HOST}" | head -c 200)"

log "push v2 under continuous load: no failed request allowed"
LOAD_OUT="${WORK}/load.txt"
touch "${WORK}/load.on"
( end=$((SECONDS + 600))
  while [[ -f "${WORK}/load.on" && ${SECONDS} -lt ${end} ]]; do
    r="$(curl -sS -m 5 -o - -w ' %{http_code}' -H "Host: ${GO_HOST}" http://127.0.0.1/ 2>&1 || echo " curl-error")"
    echo "${r}" >> "${LOAD_OUT}"
    sleep 0.05
  done ) &
LOAD_PID=$!
sleep 2
[[ "$(push "${V2}" e2e-delivery-2)" == 202 ]] || fail "push v2 rejected: $(cat "${WORK}/push.json")"
wait_success "${GO_ID}" "${V2}"
wait_success "${WEB_ID}" "${V2}"
sleep 8 # past the 5s drain window, so the old process has been stopped
rm -f "${WORK}/load.on"
wait "${LOAD_PID}" || true
total="$(wc -l < "${LOAD_OUT}")"
bad="$(grep -vcE '^go-v[12] 200$' "${LOAD_OUT}" || true)"
v1="$(grep -c '^go-v1 200$' "${LOAD_OUT}" || true)"
v2="$(grep -c '^go-v2 200$' "${LOAD_OUT}" || true)"
echo "requests=${total} v1=${v1} v2=${v2} failed=${bad}"
[[ "${bad}" -eq 0 ]] || { grep -vE '^go-v[12] 200$' "${LOAD_OUT}" | sort | uniq -c | head; fail "${bad} requests failed during redeploy"; }
[[ "${v1}" -gt 0 && "${v2}" -gt 0 ]] || fail "load test did not observe the switch from v1 to v2"
[[ "$(tail -1 "${LOAD_OUT}")" == "go-v2 200" ]] || fail "traffic did not end on v2"
[[ "$(get "${WEB_HOST}")" == static-v2 ]] || fail "static site not updated to v2"
GO_UNIT_PREFIX="arvedeploy-app-$(tr '[:upper:]_' '[:lower:]-' <<<"${GO_ID}")-"
running="$(systemctl list-units --type=service --state=running --no-legend "${GO_UNIT_PREFIX}*" | wc -l)"
[[ "${running}" -eq 1 ]] || fail "expected exactly one Go app process after drain, found ${running}"

log "simulated reboot: app processes are gone, worker restart brings them back"
systemctl stop 'arvedeploy-app-*'
code="$(curl -sS -o "${WORK}/down.html" -D "${WORK}/down.hdr" -w '%{http_code}' -H "Host: ${GO_HOST}" http://127.0.0.1/ || true)"
[[ "${code}" == 503 ]] || fail "stopped app must get the ARVEDEPLOY page with 503 (got ${code})"
grep -qi '^Retry-After: 30' "${WORK}/down.hdr" || fail "down page lacks Retry-After"
grep -q 'Sebentar lagi kembali' "${WORK}/down.html" || fail "down page not served: $(head -c 200 "${WORK}/down.html")"
json="$(curl -sS -H "Host: ${GO_HOST}" -H 'Accept: application/json' http://127.0.0.1/api/x || true)"
[[ "$(jq -r .error <<<"${json}" 2>/dev/null)" == service_unavailable ]] || fail "JSON clients must get the JSON down body (got ${json})"
systemctl restart arvedeploy-worker
for _ in $(seq 1 60); do [[ "$(get "${GO_HOST}" 2>/dev/null)" == go-v2 ]] && break; sleep 1; done
[[ "$(get "${GO_HOST}")" == go-v2 ]] || fail "active release was not restarted after worker restart"
[[ "$(get "${WEB_HOST}")" == static-v2 ]] || fail "static site lost after restart"

log "rollback the Go project to v1, after nginx was restarted under a running worker"
# nginx gets a new pid file here; the helper must still be able to check nginx.
systemctl restart nginx
DEP_V1="$(api_ok GET "/api/v1/projects/${GO_ID}/deployments" | jq -r ".deployments[] | select(.commit_sha == \"${V1}\") | .id" | head -1)"
api_ok POST "/api/v1/deployments/${DEP_V1}/rollback" >/dev/null
for _ in $(seq 1 30); do [[ "$(get "${GO_HOST}")" == go-v1 ]] && break; sleep 1; done
[[ "$(get "${GO_HOST}")" == go-v1 ]] || fail "rollback did not move traffic to v1"

log "Next.js (server-rendered): push v1, then v2 under load"
NEXT_ID="$(api_ok POST /api/v1/projects "{\"name\":\"Next E2E\",\"slug\":\"nexte2e\",\"repo_full_name\":\"${FIXTURE_REPO}\",\"branch\":\"${NEXT_BRANCH}\",\"preset\":\"nextjs-node\",\"health_check_path\":\"/api/health\"}" | jq -r .id)"
NEXT_HOST="nexte2e.${APPS_DOMAIN}"
code="$(push "${N1}" e2e-next-1 "${NEXT_BRANCH}")"
[[ "${code}" == 202 ]] || fail "Next.js push v1 returned ${code}: $(cat "${WORK}/push.json")"
[[ "$(jq '.deployments | length' "${WORK}/push.json")" == 1 ]] || fail "Next.js push must deploy only the Next.js project"
wait_success "${NEXT_ID}" "${N1}"
first="$(get "${NEXT_HOST}")"
grep -q 'next-v1' <<<"${first}" || fail "Next.js v1 not served: ${first:0:200}"
sleep 1
second="$(get "${NEXT_HOST}")"
# React SSR separates static text from an expression with "<!-- -->".
rendered_at() { grep -oE 'rendered-at-(<!-- -->)?[0-9]+' <<<"$1" | grep -oE '[0-9]+$'; }
t1="$(rendered_at "${first}" || true)"
t2="$(rendered_at "${second}" || true)"
[[ -n "${t1}" && -n "${t2}" && "${t1}" != "${t2}" ]] \
  || fail "Next.js page was not rendered per request: '${t1}' vs '${t2}' in ${first:0:300}"
NEXT_LOAD="${WORK}/next-load.txt"
touch "${WORK}/next-load.on"
( while [[ -f "${WORK}/next-load.on" ]]; do
    r="$(curl -sS -m 5 -o "${WORK}/next-body" -w '%{http_code}' -H "Host: ${NEXT_HOST}" http://127.0.0.1/ 2>/dev/null || echo err)"
    v="$(grep -o 'next-v[12]' "${WORK}/next-body" 2>/dev/null | head -1)"
    echo "${v:-none} ${r}" >> "${NEXT_LOAD}"
    sleep 0.1
  done ) &
NEXT_LOAD_PID=$!
sleep 2
[[ "$(push "${N2}" e2e-next-2 "${NEXT_BRANCH}")" == 202 ]] || fail "Next.js push v2 rejected"
wait_success "${NEXT_ID}" "${N2}"
sleep 8
rm -f "${WORK}/next-load.on"
wait "${NEXT_LOAD_PID}" || true
total="$(wc -l < "${NEXT_LOAD}")"
bad="$(grep -vcE '^next-v[12] 200$' "${NEXT_LOAD}" || true)"
echo "next requests=${total} failed=${bad} v2=$(grep -c '^next-v2 200$' "${NEXT_LOAD}" || true)"
[[ "${bad}" -eq 0 ]] || { grep -vE '^next-v[12] 200$' "${NEXT_LOAD}" | sort | uniq -c | head; fail "${bad} Next.js requests failed during redeploy"; }
[[ "$(tail -1 "${NEXT_LOAD}")" == "next-v2 200" ]] || fail "Next.js traffic did not end on v2"
ss -ltnH | awk '{print $4}' | grep -E ':(3[0-9]{4})$' | grep -v '^127\.0\.0\.1:' && fail "an app port is listening beyond loopback"

log "Laravel: PHP installed on demand, composer + Vite, migrate, queue, scheduler, zero-downtime"
php_state() { api_ok GET /api/v1/toolchains | jq -r '.toolchains[] | select(.name == "php") | .state'; }
[[ "$(php_state)" == missing ]] || fail "PHP must not be installed before the first Laravel deploy (got $(php_state))"
LARA_ID="$(api_ok POST /api/v1/projects "{\"name\":\"Laravel E2E\",\"slug\":\"larae2e\",\"repo_full_name\":\"${FIXTURE_REPO}\",\"branch\":\"${LARAVEL_BRANCH}\",\"preset\":\"laravel\",\"health_check_path\":\"/up\"}" | jq -r .id)"
LARA_HOST="larae2e.${APPS_DOMAIN}"
code="$(push "${L1}" e2e-lara-1 "${LARAVEL_BRANCH}")"
[[ "${code}" == 202 ]] || fail "Laravel push v1 returned ${code}: $(cat "${WORK}/push.json")"
wait_success "${LARA_ID}" "${L1}" 300
[[ "$(php_state)" == ready ]] || fail "PHP toolchain not ready after the Laravel deploy: $(api_ok GET /api/v1/toolchains)"
page="$(get "${LARA_HOST}")"
grep -q '^laravel-v1 visits=1 ' <<<"${page}" || fail "Laravel v1 not served: ${page:0:300}"
asset_code="$(curl -sS -m 5 -o /dev/null -w '%{http_code}' -H "Host: ${LARA_HOST}" http://127.0.0.1/build/manifest.json)"
[[ "${asset_code}" == 200 ]] || fail "Vite manifest not served (got ${asset_code})"
[[ "$(get "${LARA_HOST}" | head -c 200)" =~ visits=2 ]] || fail "SQLite data did not persist between requests"
[[ "$(curl -sS -m 5 -H "Host: ${LARA_HOST}" http://127.0.0.1/queue)" == queued ]] || fail "queue route failed"
for _ in $(seq 1 30); do [[ "$(get "${LARA_HOST}")" =~ jobs=1 ]] && break; sleep 2; done
[[ "$(get "${LARA_HOST}")" =~ jobs=1 ]] || fail "queue worker did not run the job: $(get "${LARA_HOST}")"
for _ in $(seq 1 45); do [[ "$(get "${LARA_HOST}")" =~ ticks=[1-9] ]] && break; sleep 2; done
[[ "$(get "${LARA_HOST}")" =~ ticks=[1-9] ]] || fail "scheduler did not run: $(get "${LARA_HOST}")"

LARA_LOAD="${WORK}/lara-load.txt"
touch "${WORK}/lara-load.on"
( while [[ -f "${WORK}/lara-load.on" ]]; do
    r="$(curl -sS -m 10 -o "${WORK}/lara-body" -w '%{http_code}' -H "Host: ${LARA_HOST}" http://127.0.0.1/ 2>/dev/null || echo err)"
    v="$(grep -o '^laravel-v[12]' "${WORK}/lara-body" 2>/dev/null | head -1)"
    echo "${v:-none} ${r}" >> "${LARA_LOAD}"
    sleep 0.1
  done ) &
LARA_LOAD_PID=$!
sleep 2
[[ "$(push "${L2}" e2e-lara-2 "${LARAVEL_BRANCH}")" == 202 ]] || fail "Laravel push v2 rejected"
wait_success "${LARA_ID}" "${L2}" 200
sleep 12
rm -f "${WORK}/lara-load.on"
wait "${LARA_LOAD_PID}" || true
total="$(wc -l < "${LARA_LOAD}")"
bad="$(grep -vcE '^laravel-v[12] 200$' "${LARA_LOAD}" || true)"
echo "laravel requests=${total} failed=${bad} v2=$(grep -c '^laravel-v2 200$' "${LARA_LOAD}" || true)"
[[ "${bad}" -eq 0 ]] || { grep -vE '^laravel-v[12] 200$' "${LARA_LOAD}" | sort | uniq -c | head; fail "${bad} Laravel requests failed during redeploy"; }
[[ "$(tail -1 "${LARA_LOAD}")" == "laravel-v2 200" ]] || fail "Laravel traffic did not end on v2"
# v2 writes a column added by its own migration: this passing proves migrate
# ran before the switch, and the visit count proves the database persisted.
page="$(get "${LARA_HOST}")"
visits="$(grep -oE 'visits=[0-9]+' <<<"${page}" | cut -d= -f2)"
[[ "${visits:-0}" -gt "${total}" ]] || fail "Laravel data did not persist across releases: ${page}"
sched="$(pgrep -fc 'php-cli artisan schedule:work' || true)"
[[ "${sched}" == 1 ]] || { pgrep -fa artisan; fail "expected exactly one scheduler after the switch, found ${sched}"; }
ss -ltnH | awk '{print $4}' | grep -E ':(3[0-9]{4})$' | grep -v '^127\.0\.0\.1:' && fail "an app port is listening beyond loopback"

log "WordPress: MariaDB database on demand, core download, install, persistent uploads, zero-downtime"
WP_ID="$(api_ok POST /api/v1/projects "{\"name\":\"WordPress E2E\",\"slug\":\"wpe2e\",\"repo_full_name\":\"${FIXTURE_REPO}\",\"branch\":\"${WORDPRESS_BRANCH}\",\"preset\":\"wordpress\"}" | jq -r .id)"
WP_HOST="wpe2e.${APPS_DOMAIN}"
[[ "$(api_ok GET "/api/v1/projects/${WP_ID}" | jq -r .health_check_path)" == /arvedeploy-health.php ]] \
  || fail "WordPress projects must default to the PHP health file"
db_code=""
for _ in $(seq 1 60); do
  out="$(api POST "/api/v1/projects/${WP_ID}/database")"; db_code="${out##*$'\n'}"
  [[ "${db_code}" == 201 ]] && break
  [[ "${db_code}" == 202 ]] || fail "database request returned ${db_code}: ${out%$'\n'*}"
  sleep 5
done
[[ "${db_code}" == 201 ]] || fail "MariaDB database was not created: $(api_ok GET /api/v1/toolchains)"
api_ok GET "/api/v1/projects/${WP_ID}/env" | grep -q '"DB_PASSWORD"' || fail "DB_* variables were not stored"
[[ "$(api POST "/api/v1/projects/${WP_ID}/database" | tail -1)" == 200 ]] || fail "a second database request must not reset the password"
ss -ltnH | awk '{print $4}' | grep -qE '^(127\.0\.0\.1|\[::1\]):3306$' || { ss -ltn; fail "MariaDB must listen on localhost only"; }
ss -ltnH | awk '{print $4}' | grep -E ':3306$' | grep -vE '^(127\.0\.0\.1|\[::1\]):' && fail "MariaDB listens beyond localhost"

code="$(push "${W1}" e2e-wp-1 "${WORDPRESS_BRANCH}")"
[[ "${code}" == 202 ]] || fail "WordPress push v1 returned ${code}: $(cat "${WORK}/push.json")"
wait_success "${WP_ID}" "${W1}" 200
install_code="$(curl -sS -m 60 -o "${WORK}/wp-install.html" -w '%{http_code}' -H "Host: ${WP_HOST}" \
  --data-urlencode 'weblog_title=ARVE E2E' --data-urlencode 'user_name=admin' \
  --data-urlencode 'admin_password=E2e-wordpress-pass-123' --data-urlencode 'admin_password2=E2e-wordpress-pass-123' \
  --data-urlencode 'pw_weak=1' --data-urlencode 'admin_email=admin@e2e.test' --data-urlencode 'blog_public=0' \
  'http://127.0.0.1/wp-admin/install.php?step=2')"
[[ "${install_code}" == 200 ]] || fail "WordPress install returned ${install_code}: $(head -c 400 "${WORK}/wp-install.html")"
page="$(get "${WP_HOST}")"
[[ "${page}" == "wp-e2e-v1 home=http://${WP_HOST}" ]] || fail "WordPress v1 not served: ${page:0:300}"
upload_url="$(curl -sS -m 20 -H "Host: ${WP_HOST}" 'http://127.0.0.1/?e2e-upload=1')"
[[ "${upload_url}" == "http://${WP_HOST}/wp-content/uploads/"* ]] || fail "upload failed: ${upload_url}"
upload_path="${upload_url#http://${WP_HOST}}"
[[ "$(curl -sS -m 5 -H "Host: ${WP_HOST}" "http://127.0.0.1${upload_path}")" == uploaded-by-e2e ]] || fail "uploaded file not served"
ls /var/lib/arvedeploy/apps/*/wordpress/uploads/*/*/e2e-*.txt >/dev/null 2>&1 || fail "upload is not in the persistent state directory"
[[ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' -H "Host: ${WP_HOST}" http://127.0.0.1/wp-config.php)" == 404 ]] || fail "wp-config.php must not be reachable"
[[ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' -H "Host: ${WP_HOST}" http://127.0.0.1/start)" == 404 ]] || fail "the launcher must not be served"

WP_LOAD="${WORK}/wp-load.txt"
touch "${WORK}/wp-load.on"
( while [[ -f "${WORK}/wp-load.on" ]]; do
    r="$(curl -sS -m 10 -o "${WORK}/wp-body" -w '%{http_code}' -H "Host: ${WP_HOST}" http://127.0.0.1/ 2>/dev/null || echo err)"
    v="$(grep -o '^wp-e2e-v[12]' "${WORK}/wp-body" 2>/dev/null | head -1)"
    echo "${v:-none} ${r}" >> "${WP_LOAD}"
    sleep 0.1
  done ) &
WP_LOAD_PID=$!
sleep 2
[[ "$(push "${W2}" e2e-wp-2 "${WORDPRESS_BRANCH}")" == 202 ]] || fail "WordPress push v2 rejected"
wait_success "${WP_ID}" "${W2}" 200
sleep 12
rm -f "${WORK}/wp-load.on"
wait "${WP_LOAD_PID}" || true
total="$(wc -l < "${WP_LOAD}")"
bad="$(grep -vcE '^wp-e2e-v[12] 200$' "${WP_LOAD}" || true)"
echo "wordpress requests=${total} failed=${bad} v2=$(grep -c '^wp-e2e-v2 200$' "${WP_LOAD}" || true)"
[[ "${bad}" -eq 0 ]] || { grep -vE '^wp-e2e-v[12] 200$' "${WP_LOAD}" | sort | uniq -c | head; fail "${bad} WordPress requests failed during redeploy"; }
[[ "$(tail -1 "${WP_LOAD}")" == "wp-e2e-v2 200" ]] || fail "WordPress traffic did not end on v2"
[[ "$(curl -sS -m 5 -H "Host: ${WP_HOST}" "http://127.0.0.1${upload_path}")" == uploaded-by-e2e ]] || fail "upload lost after redeploy"

log "per-project queue limit"
systemctl stop arvedeploy-worker
codes=""
for _ in 1 2 3 4; do
  out="$(api POST "/api/v1/projects/${WEB_ID}/deployments" '{"commit_sha":"manual-trigger"}')"
  codes="${codes} ${out##*$'\n'}"
done
echo "trigger codes:${codes}"
[[ "${codes}" == " 202 202 202 429" ]] || fail "expected 3 accepted then 429, got${codes}"
systemctl start arvedeploy-worker

log "backup and verify on the installed system"
export ARVEDEPLOY_BACKUP_PASSPHRASE='e2e backup passphrase'
export ARVEDEPLOY_BACKUP_DIR="${WORK}/backups"
bash "${REPO_ROOT}/scripts/backup.sh"
bash "${REPO_ROOT}/scripts/restore.sh" --verify "$(ls "${ARVEDEPLOY_BACKUP_DIR}"/*.enc)" | tee "${WORK}/verify.out"
grep -q "mariadb databases: 1" "${WORK}/verify.out" || fail "the WordPress MariaDB database is not in the backup"
grep -qE "app state files: [1-9]" "${WORK}/verify.out" || fail "app state (uploads, SQLite) is not in the backup"

log "app ports are not reachable from outside, nginx is"
systemctl is-active --quiet arvedeploy-firewall || fail "app port guard service is not active"
# Ephemeral source ports overlap the app range; replies must still arrive.
# Any HTTP status proves the replies arrived (the API may rate-limit the
# shared runner IP with 403); 000 means the connection itself failed.
out_code="$(curl -sS -m 15 --local-port 35000-35100 -o /dev/null -w '%{http_code}' https://github.com/ || true)"
[[ "${out_code}" =~ ^[1-5][0-9][0-9]$ ]] || fail "outbound connection from a port in 30000-39999 failed (got ${out_code}); the guard drops replies"
# A client in its own network namespace stands in for the internet; traffic
# from the host to its own address would arrive on loopback.
ip netns add e2eclient
ip link add e2e-host type veth peer name e2e-client
ip link set e2e-client netns e2eclient
ip addr add 10.250.0.1/30 dev e2e-host && ip link set e2e-host up
ip netns exec e2eclient ip addr add 10.250.0.2/30 dev e2e-client
ip netns exec e2eclient ip link set e2e-client up
ip netns exec e2eclient ip link set lo up
python3 -m http.server 30999 --bind 0.0.0.0 >/dev/null 2>&1 &
OPEN_APP_PID=$!
sleep 1
curl -sS -m 3 -o /dev/null http://127.0.0.1:30999/ || fail "test app is not listening"
nginx_code="$(ip netns exec e2eclient curl -sS -m 5 -o /dev/null -w '%{http_code}' -H "Host: ${WEB_HOST}" http://10.250.0.1/ || true)"
[[ "${nginx_code}" == 200 ]] || fail "nginx not reachable from the outside client (got ${nginx_code})"
if ip netns exec e2eclient curl -sS -m 3 -o /dev/null http://10.250.0.1:30999/ 2>/dev/null; then
  fail "an app port bound to 0.0.0.0 is reachable from outside"
fi
kill "${OPEN_APP_PID}" 2>/dev/null || true
ip link del e2e-host 2>/dev/null || true
ip netns del e2eclient 2>/dev/null || true

log "apps cannot reach the panel API or change nginx"
as_app() { systemd-run --quiet --wait --pipe --collect --property=DynamicUser=yes -- "$@"; }
as_app curl -sS -m 5 -o /dev/null http://127.0.0.1:8080/healthz 2>/dev/null && fail "an app can reach the panel API on loopback"
curl -fsS -m 5 "${API}/healthz" >/dev/null || fail "the host itself must still reach the API"
as_app curl -sS -m 5 -o /dev/null -H "Host: ${WEB_HOST}" http://127.0.0.1/ || fail "an app must still reach nginx"
[[ "$(stat -c '%U %a' /etc/nginx/arvedeploy.d)" == "root 750" ]] || fail "arvedeploy.d must belong to root"
[[ -z "$(find /etc/nginx/arvedeploy.d -type f ! -user root)" ]] || fail "a site is not owned by root"
runuser -u arvedeploy -- sudo -n nginx -t >/dev/null 2>&1 && fail "the service user must not run nginx"

log "panel: own port behind a random entry path; port 80 does not show it"
PANEL_PORT="$(sed -n 's/^PANEL_PORT=//p' /etc/arvedeploy/panel.env)"
PANEL_ENTRY="$(sed -n 's/^PANEL_ENTRY=//p' /etc/arvedeploy/panel.env)"
[[ "$(sed -n 's/^PANEL_MODE=//p' /etc/arvedeploy/panel.env)" == port ]] || fail "a new install must use the private panel port"
[[ "${PANEL_PORT}" =~ ^[0-9]+$ && "${#PANEL_ENTRY}" -eq 8 ]] || fail "panel port/entry not generated: ${PANEL_PORT} ${PANEL_ENTRY}"
arvedeploy-panel info | grep -q ":${PANEL_PORT}/${PANEL_ENTRY}" || fail "arvedeploy-panel info does not show the entry URL"
P="http://127.0.0.1:${PANEL_PORT}"
code() { curl -sS -m 5 -o /dev/null -w '%{http_code}' "$@" || true; }
[[ "$(code "${P}/")" == 404 ]] || fail "panel must answer 404 before the entry path"
[[ "$(code "${P}/api/v1/auth/providers")" == 404 ]] || fail "panel API must answer 404 before the entry path"
[[ "$(code "${P}/wrongpath")" == 404 ]] || fail "a wrong entry path must answer 404"
PJAR="${WORK}/panel.jar"
[[ "$(code -c "${PJAR}" "${P}/${PANEL_ENTRY}")" == 302 ]] || fail "entry path must redirect"
grep -q arvedeploy_entry "${PJAR}" || fail "entry path did not set the cookie"
curl -sS -m 5 -b "${PJAR}" "${P}/" | grep -qi '<title>ARVEDEPLOY' || fail "panel not served after the entry path"
[[ "$(code -b "${PJAR}" "${P}/api/v1/auth/providers")" == 200 ]] || fail "panel API not reachable after the entry path"
# GitHub has no cookie: webhooks must reach the API (bad signature -> 401, not 404).
wh="$(code -X POST -H 'X-GitHub-Event: push' -H 'X-Hub-Signature-256: sha256=00' -d '{}' "${P}/api/v1/webhooks/github")"
[[ "${wh}" == 401 ]] || fail "webhooks must bypass the entry cookie (got ${wh})"
if curl -sS -m 5 -o /dev/null http://127.0.0.1/ 2>/dev/null; then
  fail "port 80 without an app domain must not answer (panel or anything else)"
fi
arvedeploy-panel reset-entry >/dev/null
# nginx reloads asynchronously; old workers answer for a moment.
for _ in $(seq 1 20); do [[ "$(code -b "${PJAR}" "${P}/")" == 404 ]] && break; sleep 0.5; done
[[ "$(code -b "${PJAR}" "${P}/")" == 404 ]] || fail "reset-entry must invalidate existing browser cookies"
NEW_ENTRY="$(sed -n 's/^PANEL_ENTRY=//p' /etc/arvedeploy/panel.env)"
[[ "${NEW_ENTRY}" != "${PANEL_ENTRY}" && "$(code "${P}/${NEW_ENTRY}")" == 302 ]] || fail "reset-entry did not create a new entry path"

log "nginx config is valid"
nginx -t

log "arvedeploy command line"
arvedeploy help | grep -q "arvedeploy connect github" || fail "arvedeploy help"
arvedeploy status | grep -q "arvedeploy-api" || fail "arvedeploy status"
arvedeploy info | grep -q "^Panel    : " || fail "arvedeploy info"
arvedeploy domain apps apps.arve-e2e.test >/dev/null || fail "arvedeploy domain apps"
grep -q "^ARVEDEPLOY_APPS_DOMAIN='apps.arve-e2e.test'" "${ENV_FILE}" || fail "arvedeploy did not set the apps domain"
curl -fsS "${API}/healthz" >/dev/null || fail "API unhealthy after arvedeploy changed the config"

log "owner password reset from the terminal (signs out every session)"
login_code() { curl -sS -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
  -d "{\"email\":\"${ADMIN_EMAIL}\",\"password\":\"$1\"}" "${API}/api/v1/auth/login"; }
reset_out="$(arvedeploy-panel password </dev/null)"
NEW_PASSWORD="$(sed -n 's/^Password : //p' <<<"${reset_out}")"
[[ "${#NEW_PASSWORD}" -ge 12 ]] || fail "password reset printed no password: ${reset_out}"
[[ "$(api GET /api/v1/me | tail -1)" == 401 ]] || fail "existing sessions must end after a password reset"
[[ "$(login_code "${NEW_PASSWORD}")" == 200 ]] || fail "new password does not log in"
[[ "$(login_code "${ADMIN_PASSWORD}")" == 401 ]] || fail "old password still logs in"

echo
echo "PASS: full end-to-end"
