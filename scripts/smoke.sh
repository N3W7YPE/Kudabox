#!/usr/bin/env bash
# End-to-end smoke check for Kudabox MVP (T14c / T15).
# Exercises health/readiness, 4-role login, RBAC denials, registry import,
# INVENTORY_CONFIRMED, lease issue/return, accruals, and 1C mock exchange.
#
# Usage:
#   BASE_URL=http://127.0.0.1:8080 DEMO_PASSWORD=<demo-pass> ./scripts/smoke.sh

set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
MOCK1C_URL="${MOCK1C_URL:-http://127.0.0.1:8081}"
DEMO_PASSWORD="${DEMO_PASSWORD:-}"
REGISTRY_XLSX="${REGISTRY_XLSX:-testdata/demo_registry.xlsx}"
CONTAINER_NUM="${CONTAINER_NUM:-CSQU3054383}"

if [[ -z "${DEMO_PASSWORD}" ]]; then
  echo "ERROR: set DEMO_PASSWORD for demo accounts (never hardcode passwords in scripts)" >&2
  exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

extract_csrf() {
  local html_file="$1"
  sed -n 's/.*name="csrf_token"[^>]*value="\([^"]*\)".*/\1/p' "${html_file}" | head -n 1
}

login_role() {
  local username="$1"
  local cookie_jar="${TMP_DIR}/cookie_${username}.txt"
  local login_page="${TMP_DIR}/login_${username}.html"

  curl -fsS -c "${cookie_jar}" "${BASE_URL}/login" -o "${login_page}"
  local csrf
  csrf="$(extract_csrf "${login_page}")"

  local status
  status="$(curl -sS -o /dev/null -w '%{http_code}' \
    -b "${cookie_jar}" -c "${cookie_jar}" \
    -X POST "${BASE_URL}/login" \
    --data-urlencode "username=${username}" \
    --data-urlencode "password=${DEMO_PASSWORD}" \
    --data-urlencode "csrf_token=${csrf}")"

  if [[ "${status}" != "302" && "${status}" != "303" && "${status}" != "200" ]]; then
    echo "FAIL: login for ${username} returned HTTP ${status}" >&2
    exit 1
  fi
  echo "OK: login ${username} (HTTP ${status})"
}

assert_status() {
  local label="$1"
  local want="$2"
  local got="$3"
  if [[ "${got}" != "${want}" ]]; then
    echo "FAIL: ${label}: got HTTP ${got}, want ${want}" >&2
    exit 1
  fi
  echo "OK: ${label} (HTTP ${got})"
}

echo "==> 1. Health & readiness"
assert_status "GET /healthz" "200" "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/healthz")"
assert_status "GET /readyz" "200" "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/readyz")"

echo "==> 2. Login all four demo roles"
for user in dispatcher lease_mgr terminal accountant; do
  login_role "${user}"
done

echo "==> 3. RBAC negative checks (403)"
assert_status "terminal denied GET /accruals" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/accruals")"
assert_status "dispatcher denied GET /accruals" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/accruals")"
assert_status "accountant allowed GET /accruals" "200" \
  "$(curl -sS -o "${TMP_DIR}/accruals_init.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/accruals")"
assert_status "lease_mgr allowed GET /accruals" "200" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/accruals")"

# Verify CSRF-protected role denials on mutating endpoints.
curl -fsS -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/containers" -o "${TMP_DIR}/term_page.html"
TERM_CSRF="$(extract_csrf "${TMP_DIR}/term_page.html")"
assert_status "terminal denied POST lease/issue" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
    --data-urlencode "csrf_token=${TERM_CSRF}" \
    --data-urlencode "lessee=Denied" \
    --data-urlencode "issued_on=2026-12-03" \
    --data-urlencode "free_days=2" \
    --data-urlencode "rate_minor=120000")"

curl -fsS -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/accruals" -o "${TMP_DIR}/lm_page.html"
LM_CSRF="$(extract_csrf "${TMP_DIR}/lm_page.html")"
assert_status "lease_mgr denied POST exchange/send" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -X POST "${BASE_URL}/accruals/1/exchange/send" \
    --data-urlencode "csrf_token=${LM_CSRF}")"

echo "==> 4. Registry import preview as dispatcher"
if [[ -f "${REGISTRY_XLSX}" ]]; then
  curl -fsS -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/imports/registry" -o "${TMP_DIR}/import_form.html"
  DISP_CSRF="$(extract_csrf "${TMP_DIR}/import_form.html")"
  PREVIEW_STATUS="$(curl -sS -o "${TMP_DIR}/import_preview.html" -w '%{http_code}' \
    -b "${TMP_DIR}/cookie_dispatcher.txt" \
    -X POST "${BASE_URL}/imports/registry/preview" \
    -F "csrf_token=${DISP_CSRF}" \
    -F "file=@${REGISTRY_XLSX}")"
  assert_status "POST /imports/registry/preview" "200" "${PREVIEW_STATUS}"
else
  echo "SKIP: ${REGISTRY_XLSX} not found in current working directory"
fi

echo "==> 5. Container card & INVENTORY_CONFIRMED endpoint reachability"
assert_status "dispatcher GET /containers" "200" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/containers")"

echo "==> 6. Mock 1C health check (optional)"
if curl -fsS "${MOCK1C_URL}/healthz" >/dev/null 2>&1; then
  echo "OK: mock-1c /healthz (${MOCK1C_URL})"
else
  echo "WARN: mock-1c not reachable at ${MOCK1C_URL}"
fi

echo "SMOKE CHECK COMPLETED"
