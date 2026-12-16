#!/usr/bin/env bash
# End-to-end smoke check for Kudabox MVP (T14c / T15).
# Exercises health/readiness, 4-role login, registry import, INVENTORY_CONFIRMED,
# events import, lease issue/return, RBAC denials (403), accruals, and 1C mock exchange.
#
# Intended to run against a clean seeded database (4 demo users, 4 facilities,
# empty container registry) with INTEGRATION_MODE=mock and mock-1c running.
#
# Usage:
#   BASE_URL=http://127.0.0.1:8080 DEMO_PASSWORD=<demo-pass> ./scripts/smoke.sh

set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
MOCK1C_URL="${MOCK1C_URL:-http://127.0.0.1:8081}"
DEMO_PASSWORD="${DEMO_PASSWORD:-}"
REGISTRY_XLSX="${REGISTRY_XLSX:-testdata/demo_registry.xlsx}"
EVENTS_XLSX="${EVENTS_XLSX:-testdata/demo_events.xlsx}"
CONTAINER_NUM="${CONTAINER_NUM:-CSQU3054383}"

if [[ -z "${DEMO_PASSWORD}" ]]; then
  echo "ERROR: set DEMO_PASSWORD for demo accounts (never hardcode passwords in scripts)" >&2
  exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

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

assert_contains() {
  local label="$1"
  local file="$2"
  local pattern="$3"
  if ! grep -Fq "${pattern}" "${file}"; then
    echo "FAIL: ${label}: expected '${pattern}' in ${file}" >&2
    exit 1
  fi
  echo "OK: ${label} (matched '${pattern}')"
}

assert_not_contains() {
  local label="$1"
  local file="$2"
  local pattern="$3"
  if grep -Fq "${pattern}" "${file}"; then
    echo "FAIL: ${label}: unexpected '${pattern}' in ${file}" >&2
    exit 1
  fi
  echo "OK: ${label} (absent '${pattern}')"
}

extract_csrf() {
  local html_file="$1"
  sed -n 's/.*name="csrf_token"[^>]*value="\([^"]*\)".*/\1/p' "${html_file}" | head -n 1
}

extract_form_field() {
  local html_file="$1"
  local action_substr="$2"
  local field_name="$3"
  awk -v act="${action_substr}" '
    index($0, act) { in_form = 1 }
    in_form { print }
    in_form && /<\/form>/ { exit }
  ' "${html_file}" | sed -n "s/.*name=\"${field_name}\"[^>]*value=\"\([^\"]*\)\".*/\1/p" | head -n 1
}

extract_facility_id() {
  local html_file="$1"
  local name_substr="$2"
  sed -n "s/.*<option value=\"\([0-9][0-9]*\)\"[^>]*>${name_substr}[^<]*<\/option>.*/\1/p" "${html_file}" | head -n 1
}

login_role() {
  local username="$1"
  local cookie_jar="${TMP_DIR}/cookie_${username}.txt"
  local login_page="${TMP_DIR}/login_${username}.html"

  curl -fsS -c "${cookie_jar}" "${BASE_URL}/login" -o "${login_page}"
  local csrf
  csrf="$(extract_csrf "${login_page}")"
  if [[ -z "${csrf}" ]]; then
    echo "FAIL: could not extract login CSRF token for ${username}" >&2
    exit 1
  fi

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
  assert_status "authenticated GET /containers as ${username}" "200" \
    "$(curl -sS -o /dev/null -w '%{http_code}' -b "${cookie_jar}" "${BASE_URL}/containers")"
  echo "OK: login ${username} (HTTP ${status})"
}

echo "==> 1. Health & readiness"
assert_status "GET /healthz" "200" "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/healthz")"
assert_status "GET /readyz" "200" "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/readyz")"
if curl -fsS "${MOCK1C_URL}/healthz" >/dev/null 2>&1; then
  echo "OK: mock-1c /healthz (${MOCK1C_URL})"
else
  echo "INFO: mock-1c not directly reachable from host at ${MOCK1C_URL} (expected when running inside Compose network)"
fi

echo "==> 2. Unauthenticated rejection & 4-role login"
assert_status "unauthenticated GET /containers" "401" \
  "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/containers")"

for user in dispatcher lease_mgr terminal accountant; do
  login_role "${user}"
done

echo "==> 3. Registry import preview & confirm as dispatcher"
if [[ ! -f "${REGISTRY_XLSX}" ]]; then
  echo "FAIL: registry fixture not found at ${REGISTRY_XLSX}" >&2
  exit 1
fi
curl -fsS -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/imports/registry" -o "${TMP_DIR}/reg_form.html"
DISP_CSRF="$(extract_csrf "${TMP_DIR}/reg_form.html")"
if [[ -z "${DISP_CSRF}" ]]; then
  echo "FAIL: empty CSRF token on /imports/registry" >&2
  exit 1
fi

PREVIEW_STATUS="$(curl -sS -o "${TMP_DIR}/reg_preview.html" -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -H "X-CSRF-Token: ${DISP_CSRF}" \
  -X POST "${BASE_URL}/imports/registry/preview" \
  -F "file=@${REGISTRY_XLSX}")"
assert_status "POST /imports/registry/preview" "200" "${PREVIEW_STATUS}"
assert_contains "registry preview container" "${TMP_DIR}/reg_preview.html" "${CONTAINER_NUM}"
assert_contains "registry preview duplicate row" "${TMP_DIR}/reg_preview.html" "Дубль"
assert_contains "registry preview error row" "${TMP_DIR}/reg_preview.html" "Ошибка"

REG_BATCH_ID="$(sed -n 's/.*name="batch_id"[^>]*value="\([0-9][0-9]*\)".*/\1/p' "${TMP_DIR}/reg_preview.html" | head -n 1)"
if [[ -z "${REG_BATCH_ID}" ]]; then
  echo "FAIL: missing batch_id in registry preview" >&2
  exit 1
fi

{
  printf 'csrf_token=%s\n' "${DISP_CSRF}"
  printf 'batch_id=%s\n' "${REG_BATCH_ID}"
  sed -n 's/.*name="row_id"[^>]*value="\([0-9][0-9]*\)".*/row_id=\1/p' "${TMP_DIR}/reg_preview.html"
} | paste -sd '&' - > "${TMP_DIR}/reg_confirm_body.txt"

CONFIRM_STATUS="$(curl -sS -o "${TMP_DIR}/reg_confirm.html" -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -X POST "${BASE_URL}/imports/registry/confirm" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  --data-binary "@${TMP_DIR}/reg_confirm_body.txt")"
assert_status "POST /imports/registry/confirm" "200" "${CONFIRM_STATUS}"
assert_contains "registry confirm created" "${TMP_DIR}/reg_confirm.html" "Создана"

echo "==> 4. Opening inventory (INVENTORY_CONFIRMED) as dispatcher"
assert_status "dispatcher GET /containers/${CONTAINER_NUM}" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_disp.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"

DISP_CSRF="$(extract_csrf "${TMP_DIR}/card_disp.html")"
INV_VER="$(extract_form_field "${TMP_DIR}/card_disp.html" "/containers/${CONTAINER_NUM}/inventory" "operation_version")"
INV_FORM_TOK="$(extract_form_field "${TMP_DIR}/card_disp.html" "/containers/${CONTAINER_NUM}/inventory" "form_token")"
NORTH_FACILITY_ID="$(extract_facility_id "${TMP_DIR}/card_disp.html" "Терминал Северный")"
if [[ -z "${INV_VER}" || -z "${INV_FORM_TOK}" || -z "${NORTH_FACILITY_ID}" ]]; then
  echo "FAIL: missing inventory form fields on container card (ver='${INV_VER}', tok='${INV_FORM_TOK}', fac='${NORTH_FACILITY_ID}')" >&2
  exit 1
fi

INV_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/inventory" \
  --data-urlencode "csrf_token=${DISP_CSRF}" \
  --data-urlencode "operation_version=${INV_VER}" \
  --data-urlencode "form_token=${INV_FORM_TOK}" \
  --data-urlencode "location_mode=at_facility" \
  --data-urlencode "facility_id=${NORTH_FACILITY_ID}" \
  --data-urlencode "last_facility_id=${NORTH_FACILITY_ID}" \
  --data-urlencode "load_status=empty" \
  --data-urlencode "trip_status=none" \
  --data-urlencode "trip_number=" \
  --data-urlencode "tech_condition=ok" \
  --data-urlencode "fact_date=2026-11-30" \
  --data-urlencode "reason=Начальная сверка smoke")"
assert_status "POST /containers/${CONTAINER_NUM}/inventory" "303" "${INV_STATUS}"

curl -fsS -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/containers/${CONTAINER_NUM}" -o "${TMP_DIR}/card_after_inv.html"
assert_contains "card shows Терминал Северный" "${TMP_DIR}/card_after_inv.html" "Терминал Северный"
assert_contains "card shows Исправен" "${TMP_DIR}/card_after_inv.html" "Исправен"

echo "==> 5. Events import (GATE_IN / TRIP_ASSIGNED / TRIP_RELEASED / GATE_IN) as dispatcher"
if [[ ! -f "${EVENTS_XLSX}" ]]; then
  echo "FAIL: events fixture not found at ${EVENTS_XLSX}" >&2
  exit 1
fi
curl -fsS -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/imports/events" -o "${TMP_DIR}/evt_form.html"
DISP_EVT_CSRF="$(extract_csrf "${TMP_DIR}/evt_form.html")"
EVT_PREVIEW_STATUS="$(curl -sS -o "${TMP_DIR}/evt_preview.html" -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -H "X-CSRF-Token: ${DISP_EVT_CSRF}" \
  -X POST "${BASE_URL}/imports/events/preview" \
  -F "file=@${EVENTS_XLSX}")"
assert_status "POST /imports/events/preview" "200" "${EVT_PREVIEW_STATUS}"

EVT_BATCH_ID="$(sed -n 's/.*name="batch_id"[^>]*value="\([0-9][0-9]*\)".*/\1/p' "${TMP_DIR}/evt_preview.html" | head -n 1)"
if [[ -z "${EVT_BATCH_ID}" ]]; then
  echo "FAIL: missing batch_id in events preview" >&2
  exit 1
fi

{
  printf 'csrf_token=%s\n' "${DISP_EVT_CSRF}"
  printf 'batch_id=%s\n' "${EVT_BATCH_ID}"
  sed -n 's/.*name="row_ids"[^>]*value="\([0-9][0-9]*\)".*/row_ids=\1/p' "${TMP_DIR}/evt_preview.html"
} | paste -sd '&' - > "${TMP_DIR}/evt_confirm_body.txt"

EVT_CONFIRM_STATUS="$(curl -sS -o "${TMP_DIR}/evt_confirm.html" -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -X POST "${BASE_URL}/imports/events/confirm" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  --data-binary "@${TMP_DIR}/evt_confirm_body.txt")"
assert_status "POST /imports/events/confirm" "200" "${EVT_CONFIRM_STATUS}"
assert_contains "events confirm created" "${TMP_DIR}/evt_confirm.html" "Создана"
if grep -Fq 'data-status="conflict"' "${TMP_DIR}/evt_confirm.html"; then
  echo "FAIL: unexpected conflict during demo_events.xlsx import" >&2
  exit 1
fi

echo "==> 6. Issue lease as lease_mgr"
assert_status "lease_mgr GET /containers/${CONTAINER_NUM}" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_lm.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"

LM_CSRF="$(extract_csrf "${TMP_DIR}/card_lm.html")"
LEASE_VER="$(extract_form_field "${TMP_DIR}/card_lm.html" "/containers/${CONTAINER_NUM}/lease/issue" "operation_version")"
LEASE_FORM_TOK="$(extract_form_field "${TMP_DIR}/card_lm.html" "/containers/${CONTAINER_NUM}/lease/issue" "form_token")"
if [[ -z "${LM_CSRF}" || -z "${LEASE_VER}" || -z "${LEASE_FORM_TOK}" ]]; then
  echo "FAIL: missing lease/issue form tokens" >&2
  exit 1
fi

ISSUE_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_lease_mgr.txt" \
  -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
  --data-urlencode "csrf_token=${LM_CSRF}" \
  --data-urlencode "operation_version=${LEASE_VER}" \
  --data-urlencode "form_token=${LEASE_FORM_TOK}" \
  --data-urlencode "lessee=ООО Демо" \
  --data-urlencode "issued_on=2026-12-03" \
  --data-urlencode "free_days=2" \
  --data-urlencode "rate_minor=120000")"
assert_status "POST /containers/${CONTAINER_NUM}/lease/issue" "303" "${ISSUE_STATUS}"

curl -fsS -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/containers/${CONTAINER_NUM}" -o "${TMP_DIR}/card_after_issue.html"
assert_contains "card shows lessee ООО Демо" "${TMP_DIR}/card_after_issue.html" "ООО Демо"

echo "==> 7. RBAC negative checks across roles (403)"
assert_status "dispatcher denied GET /accruals" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/accruals")"
assert_status "terminal denied GET /accruals" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/accruals")"
assert_status "terminal denied GET /imports/registry" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/imports/registry")"
assert_status "lease_mgr denied GET /imports/registry" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/imports/registry")"
assert_status "accountant denied GET /imports/registry" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/imports/registry")"

assert_status "lease_mgr denied POST /imports/registry/preview" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' \
    -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -H "X-CSRF-Token: ${LM_CSRF}" \
    -X POST "${BASE_URL}/imports/registry/preview" \
    -F "file=@${REGISTRY_XLSX}")"

assert_status "lease_mgr denied POST inventory" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/inventory" \
    --data-urlencode "csrf_token=${LM_CSRF}")"

assert_status "dispatcher denied POST lease/issue" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
    --data-urlencode "csrf_token=${DISP_CSRF}")"

curl -fsS -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/containers/${CONTAINER_NUM}" -o "${TMP_DIR}/card_acc.html"
ACC_CARD_CSRF="$(extract_csrf "${TMP_DIR}/card_acc.html")"
assert_status "accountant denied POST lease/issue" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
    --data-urlencode "csrf_token=${ACC_CARD_CSRF}")"

assert_status "missing CSRF denied POST lease/issue" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
    --data-urlencode "lessee=NoCSRF")"
assert_status "invalid CSRF denied POST lease/issue" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
    --data-urlencode "csrf_token=invalid-csrf-token" \
    --data-urlencode "lessee=BadCSRF")"

echo "==> 8. Return lease as terminal & verify accrual"
assert_status "terminal GET /containers/${CONTAINER_NUM}" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_term.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"

assert_not_contains "terminal card hides rate 1200,00 ₽" "${TMP_DIR}/card_term.html" "1200,00 ₽"
assert_not_contains "terminal card hides lessee ООО Демо" "${TMP_DIR}/card_term.html" "ООО Демо"
assert_not_contains "terminal card hides Финансы block" "${TMP_DIR}/card_term.html" "Финансы"

TERM_CSRF="$(extract_csrf "${TMP_DIR}/card_term.html")"
LEASE_ID="$(sed -n 's/.*action="\/leases\/\([0-9][0-9]*\)\/return".*/\1/p' "${TMP_DIR}/card_term.html" | head -n 1)"
if [[ -z "${LEASE_ID}" || -z "${TERM_CSRF}" ]]; then
  echo "FAIL: missing active lease return form for terminal (lease_id='${LEASE_ID}', csrf='${TERM_CSRF}')" >&2
  exit 1
fi

assert_status "lease_mgr denied POST leases/${LEASE_ID}/return" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -X POST "${BASE_URL}/leases/${LEASE_ID}/return" \
    --data-urlencode "csrf_token=${LM_CSRF}")"

RET_VER="$(extract_form_field "${TMP_DIR}/card_term.html" "/leases/${LEASE_ID}/return" "operation_version")"
RET_FORM_TOK="$(extract_form_field "${TMP_DIR}/card_term.html" "/leases/${LEASE_ID}/return" "form_token")"
RET_FACILITY_ID="$(extract_facility_id "${TMP_DIR}/card_term.html" "Терминал Северный")"

assert_status "terminal denied POST lease/issue" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
    --data-urlencode "csrf_token=${TERM_CSRF}" \
    --data-urlencode "lessee=Denied" \
    --data-urlencode "issued_on=2026-12-03" \
    --data-urlencode "free_days=2" \
    --data-urlencode "rate_minor=120000")"
assert_status "terminal denied POST inventory" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/inventory" \
    --data-urlencode "csrf_token=${TERM_CSRF}")"

RETURN_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_terminal.txt" \
  -X POST "${BASE_URL}/leases/${LEASE_ID}/return" \
  --data-urlencode "csrf_token=${TERM_CSRF}" \
  --data-urlencode "operation_version=${RET_VER}" \
  --data-urlencode "form_token=${RET_FORM_TOK}" \
  --data-urlencode "returned_on=2026-12-10" \
  --data-urlencode "facility_id=${RET_FACILITY_ID}" \
  --data-urlencode "load_status=empty")"
assert_status "POST /leases/${LEASE_ID}/return" "303" "${RETURN_STATUS}"

echo "==> 9. Accruals & 1C mock exchange (send + refresh) as accountant"
assert_status "lease_mgr allowed GET /accruals" "200" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/accruals?container=${CONTAINER_NUM}")"
assert_status "accountant allowed GET /accruals" "200" \
  "$(curl -sS -o "${TMP_DIR}/accruals_init.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/accruals?container=${CONTAINER_NUM}")"

assert_contains "accruals page shows mock mode badge" "${TMP_DIR}/accruals_init.html" "data-integration-mode=\"mock\""
assert_contains "accrual shows 7320,00 ₽ (6000 + 22% VAT)" "${TMP_DIR}/accruals_init.html" "7320,00 ₽"

ACCRUAL_ID="$(sed -n 's/.*action="\/accruals\/\([0-9][0-9]*\)\/exchange\/send".*/\1/p' "${TMP_DIR}/accruals_init.html" | tail -n 1)"
if [[ -z "${ACCRUAL_ID}" ]]; then
  echo "FAIL: could not locate accrual send form for ${CONTAINER_NUM}" >&2
  exit 1
fi

assert_status "lease_mgr denied POST exchange/send" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -X POST "${BASE_URL}/accruals/${ACCRUAL_ID}/exchange/send" \
    --data-urlencode "csrf_token=${LM_CSRF}")"
assert_status "terminal denied POST exchange/send" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" \
    -X POST "${BASE_URL}/accruals/${ACCRUAL_ID}/exchange/send" \
    --data-urlencode "csrf_token=${TERM_CSRF}")"

ACC_CSRF="$(extract_csrf "${TMP_DIR}/accruals_init.html")"
SEND_VER="$(extract_form_field "${TMP_DIR}/accruals_init.html" "/accruals/${ACCRUAL_ID}/exchange/send" "operation_version")"
SEND_TOK="$(extract_form_field "${TMP_DIR}/accruals_init.html" "/accruals/${ACCRUAL_ID}/exchange/send" "form_token")"
if [[ -z "${ACC_CSRF}" || -z "${SEND_VER}" || -z "${SEND_TOK}" ]]; then
  echo "FAIL: missing exchange/send form tokens for accrual ${ACCRUAL_ID}" >&2
  exit 1
fi

SEND_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_accountant.txt" \
  -X POST "${BASE_URL}/accruals/${ACCRUAL_ID}/exchange/send" \
  --data-urlencode "csrf_token=${ACC_CSRF}" \
  --data-urlencode "operation_version=${SEND_VER}" \
  --data-urlencode "form_token=${SEND_TOK}")"
assert_status "POST /accruals/${ACCRUAL_ID}/exchange/send" "303" "${SEND_STATUS}"

curl -fsS -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/accruals?container=${CONTAINER_NUM}" -o "${TMP_DIR}/accruals_after_send.html"
REF_VER="$(extract_form_field "${TMP_DIR}/accruals_after_send.html" "/accruals/${ACCRUAL_ID}/exchange/refresh" "operation_version")"
REF_TOK="$(extract_form_field "${TMP_DIR}/accruals_after_send.html" "/accruals/${ACCRUAL_ID}/exchange/refresh" "form_token")"
if [[ -z "${REF_VER}" || -z "${REF_TOK}" ]]; then
  echo "FAIL: missing exchange/refresh form tokens for accrual ${ACCRUAL_ID}" >&2
  exit 1
fi

REFRESH_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_accountant.txt" \
  -X POST "${BASE_URL}/accruals/${ACCRUAL_ID}/exchange/refresh" \
  --data-urlencode "csrf_token=${ACC_CSRF}" \
  --data-urlencode "operation_version=${REF_VER}" \
  --data-urlencode "form_token=${REF_TOK}")"
assert_status "POST /accruals/${ACCRUAL_ID}/exchange/refresh" "303" "${REFRESH_STATUS}"

curl -fsS -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/accruals?container=${CONTAINER_NUM}" -o "${TMP_DIR}/accruals_final.html"
assert_contains "invoice status Выставлен" "${TMP_DIR}/accruals_final.html" "Выставлен"
assert_contains "invoice number DEMO-" "${TMP_DIR}/accruals_final.html" "DEMO-"

echo "SMOKE CHECK COMPLETED: ${CONTAINER_NUM} -> lease ${LEASE_ID} -> accrual ${ACCRUAL_ID} -> invoice issued"
