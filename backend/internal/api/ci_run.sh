#!/bin/bash
# Runs on a GitHub Actions runner. The ARVEDEPLOY panel sends this file with
# the same build helper it uses on the server, so both build modes produce the
# same output. config.sh, env.sh and mask.txt are written by the panel.
set -euo pipefail

kit="$(cd "$(dirname "$0")" && pwd)"
. "${kit}/config.sh"
if [ -n "${SKIP_REASON:-}" ]; then
  echo "::notice::${SKIP_REASON}"
  exit 0
fi

audience="arvedeploy:${ARVEDEPLOY_PROJECT}"
api="${ARVEDEPLOY_URL}/api/v1/ci/${ARVEDEPLOY_PROJECT}"
log="${kit}/build.log"
answer="${kit}/answer"
toolchain_dir="${ARVEDEPLOY_TOOLCHAIN_DIR:-/opt/arvedeploy-toolchain}"
: > "${log}"

while IFS= read -r line || [ -n "${line}" ]; do
  [ -z "${line}" ] || echo "::add-mask::${line}"
done < "${kit}/mask.txt"
rm -f "${kit}/mask.txt"

# A fresh identity token per call: it lasts only a few minutes.
identity() { # AUDIENCE
  curl -fsS --retry 3 -G -H "Authorization: bearer ${ACTIONS_ID_TOKEN_REQUEST_TOKEN}" \
    --data-urlencode "audience=$1" "${ACTIONS_ID_TOKEN_REQUEST_URL}" | jq -er .value
}

# call PATH AUDIENCE [curl args]: prints the HTTP status; the body is in ${answer}.
call() {
  local path="$1" token
  token="$(identity "$2")"
  shift 2
  curl -sS --retry 3 -o "${answer}" -w '%{http_code}' -X POST \
    -H "Authorization: Bearer ${token}" "$@" "${api}/${path}" || true
}

refused() { # CODE
  echo "ARVEDEPLOY menjawab $1:"
  head -c 2000 "${answer}" 2>/dev/null || true
  echo
}

report() {
  local status=$?
  trap - EXIT
  if [ "${status}" -ne 0 ]; then
    tail -c 12000 "${log}" > "${kit}/tail.log" || true
    call "failed?deployment=${DEPLOYMENT_ID}" "${audience}" -H 'Content-Type: text/plain' \
      --data-binary "@${kit}/tail.log" >/dev/null || true
  fi
  exit "${status}"
}
trap report EXIT

build() {
  local ws code kind name value src
  local -a versions=()
  ws="$(realpath "${GITHUB_WORKSPACE}")"
  export ARVEDEPLOY_BUILDS_ROOT ARVEDEPLOY_BUILD_DIRECT=1 ARVEDEPLOY_BUILD_ENV_FILE="${kit}/env.sh"
  export ARVEDEPLOY_TOOLCHAIN_DIR="${toolchain_dir}"
  ARVEDEPLOY_BUILDS_ROOT="$(dirname "${ws}")"

  # The panel chooses the Go, Node.js and PHP versions, as it does for builds
  # on the server.
  sh "${kit}/arvedeploy-build" hints "${ws}" "${PRESET}" "${OUTPUT_DIR}" "${BUILD_TARGET}" > "${kit}/hints"
  code="$(call plan "${audience}" -H 'Content-Type: text/plain' --data-binary "@${kit}/hints")"
  if [ "${code}" != 200 ]; then refused "${code}"; return 1; fi
  cp "${answer}" "${kit}/plan"
  if [ ! -w "${toolchain_dir}" ]; then
    sudo mkdir -p "${toolchain_dir}"
    sudo chown "$(id -u):$(id -g)" "${toolchain_dir}"
  fi
  : > "${kit}/runtime"
  while IFS=' ' read -r kind name value; do
    case "${kind}" in
      log) echo "${name} ${value}" ;;
      tool)
        if [ -n "${value}" ]; then
          sh "${kit}/arvedeploy-toolchain" ensure-version "${name}" "${value}"
          versions+=("${name}=${value}")
        else
          sh "${kit}/arvedeploy-toolchain" install "${name}"
        fi
        ;;
      runtime) printf '&runtime=%s' "${name}" > "${kit}/runtime" ;;
    esac
  done < "${kit}/plan"

  sh "${kit}/arvedeploy-build" run "${ws}" "${PRESET}" "${OUTPUT_DIR}" "${BUILD_TARGET}" ${versions[@]+"${versions[@]}"}

  case "${PRESET}" in
    react-static) src="${ws}/${OUTPUT_DIR}" ;;
    go-binary)
      src="${kit}/out"
      mkdir -p "${src}"
      cp "${ws}/out/app" "${src}/app"
      [ -z "${OUTPUT_DIR}" ] || cp -R "${ws}/${OUTPUT_DIR}" "${src}/public"
      ;;
    *) src="${ws}/out/app" ;;
  esac
  tar -C "${src}" --owner=0 --group=0 -czf "${kit}/artifact.tar.gz" .
}

send() {
  local size digest code
  size="$(stat -c %s "${kit}/artifact.tar.gz")"
  echo "Mengirim hasil build ($((size / 1024 / 1024)) MB) ke ARVEDEPLOY"
  if [ "${size}" -gt "${MAX_BYTES}" ]; then
    echo "Hasil build lebih besar dari batas panel ($((MAX_BYTES / 1024 / 1024)) MB)."
    return 1
  fi
  digest="$(sha256sum "${kit}/artifact.tar.gz" | cut -d' ' -f1)"
  # This token is only good for this exact file.
  code="$(call "artifact?deployment=${DEPLOYMENT_ID}&sha256=${digest}$(cat "${kit}/runtime")" \
    "${audience}:sha256:${digest}" -H 'Content-Type: application/gzip' --data-binary "@${kit}/artifact.tar.gz")"
  case "${code}" in
    202) echo "Hasil build diterima. Lanjutannya terlihat di panel." ;;
    409)
      refused "${code}"
      echo "::warning::Deploy ini sudah dihentikan atau diganti push yang lebih baru, jadi hasilnya tidak dipakai."
      ;;
    413)
      refused "${code}"
      echo "Hasil build terlalu besar untuk jalur ke panel. Cloudflare gratis membatasi 100 MB per kiriman."
      return 1
      ;;
    *) refused "${code}"; return 1 ;;
  esac
}

# Not "build && send": that would switch off "set -e" inside both.
{ build; send; } 2>&1 | tee -a "${log}"
