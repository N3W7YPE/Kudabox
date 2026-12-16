#!/usr/bin/env bash
# End-to-end smoke check for Kudabox MVP (T14c / T15).
# Exercises health/readiness, 4-role login, registry import (+ repeat import),
# second untouched container, INVENTORY_CONFIRMED, events import, lease issue/return,
# RBAC denials (403), accruals, 1C mock exchange, T11 survey + photo access,
# T12 repair dispatch/complete/confirm-share + fleet summary, and optional
# post-restart persistence verification (--verify-persistence).
#
# Intended to run against a clean seeded database (4 demo users, 4 facilities,
# empty container registry) with INTEGRATION_MODE=mock and mock-1c running.
#
# Usage:
#   BASE_URL=http://127.0.0.1:8080 DEMO_PASSWORD=<demo-pass> ./scripts/smoke.sh
#   PERSISTENCE_STATE_FILE=/tmp/kudabox_smoke.state DEMO_PASSWORD=<demo-pass> ./scripts/smoke.sh
#   PERSISTENCE_STATE_FILE=/tmp/kudabox_smoke.state DEMO_PASSWORD=<demo-pass> ./scripts/smoke.sh --verify-persistence

set -euo pipefail

VERIFY_PERSISTENCE=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --verify-persistence)
      VERIFY_PERSISTENCE=1
      shift
      ;;
    *)
      echo "ERROR: unknown argument '$1'" >&2
      exit 2
      ;;
  esac
done

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
MOCK1C_URL="${MOCK1C_URL:-http://127.0.0.1:8081}"
DEMO_PASSWORD="${DEMO_PASSWORD:-}"
REGISTRY_XLSX="${REGISTRY_XLSX:-testdata/demo_registry.xlsx}"
EVENTS_XLSX="${EVENTS_XLSX:-testdata/demo_events.xlsx}"
SAMPLE_JPG="${SAMPLE_JPG:-testdata/sample.jpg}"
CONTAINER_NUM="${CONTAINER_NUM:-CSQU3054383}"
SECOND_CONTAINER="${SECOND_CONTAINER:-CSQU3054399}"
PERSISTENCE_STATE_FILE="${PERSISTENCE_STATE_FILE:-}"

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

verify_photo_fetch() {
  local label="$1"
  local cookie_jar="$2"
  local photo_path="$3"
  local out_file="${TMP_DIR}/photo_${label}.jpg"
  local hdr_file="${TMP_DIR}/photo_${label}.hdr"
  local status

  status="$(curl -sS -D "${hdr_file}" -o "${out_file}" -w '%{http_code}' \
    -b "${cookie_jar}" "${BASE_URL}${photo_path}")"
  assert_status "${label} GET ${photo_path}" "200" "${status}"
  if [[ ! -s "${out_file}" ]]; then
    echo "FAIL: ${label} GET ${photo_path} returned empty body" >&2
    exit 1
  fi
  if ! grep -qi '^content-type:[[:space:]]*image/jpeg' "${hdr_file}"; then
    echo "FAIL: ${label} GET ${photo_path} did not return image/jpeg Content-Type" >&2
    exit 1
  fi
  echo "OK: ${label} photo body non-empty JPEG ($(wc -c < "${out_file}") bytes)"
}

check_health() {
  assert_status "GET /healthz" "200" "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/healthz")"
  assert_status "GET /readyz" "200" "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}/readyz")"
  if curl -fsS "${MOCK1C_URL}/healthz" >/dev/null 2>&1; then
    echo "OK: mock-1c /healthz (${MOCK1C_URL})"
  else
    echo "INFO: mock-1c not directly reachable from host at ${MOCK1C_URL} (expected when running inside Compose network)"
  fi
}

run_verify_persistence() {
  if [[ -z "${PERSISTENCE_STATE_FILE}" || ! -f "${PERSISTENCE_STATE_FILE}" ]]; then
    echo "ERROR: --verify-persistence requires existing PERSISTENCE_STATE_FILE" >&2
    exit 1
  fi

  local state_photo_path="" state_accrual_id="" state_lease_id="" state_container_num="" state_invoice_num=""
  while IFS='=' read -r key val; do
    case "${key}" in
      PHOTO_PATH) state_photo_path="${val}" ;;
      ACCRUAL_ID) state_accrual_id="${val}" ;;
      LEASE_ID) state_lease_id="${val}" ;;
      CONTAINER_NUM) state_container_num="${val}" ;;
      INVOICE_NUM) state_invoice_num="${val}" ;;
    esac
  done < "${PERSISTENCE_STATE_FILE}"

  if [[ -z "${state_photo_path}" || -z "${state_accrual_id}" || -z "${state_lease_id}" || -z "${state_container_num}" ]]; then
    echo "FAIL: incomplete state file ${PERSISTENCE_STATE_FILE}" >&2
    exit 1
  fi

  echo "==> Verify persistence after restart (${state_container_num}, lease=${state_lease_id}, accrual=${state_accrual_id})"
  check_health
  login_role "terminal"
  login_role "accountant"

  assert_status "unauthenticated GET ${state_photo_path}" "403" \
    "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}${state_photo_path}")"
  verify_photo_fetch "persist_terminal" "${TMP_DIR}/cookie_terminal.txt" "${state_photo_path}"

  assert_status "accountant GET /accruals?container=${state_container_num}" "200" \
    "$(curl -sS -o "${TMP_DIR}/persist_accruals.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/accruals?container=${state_container_num}")"
  assert_contains "persisted accrual status Выставлен" "${TMP_DIR}/persist_accruals.html" "Выставлен"
  assert_contains "persisted accrual invoice prefix DEMO-" "${TMP_DIR}/persist_accruals.html" "DEMO-"
  if [[ -n "${state_invoice_num}" ]]; then
    assert_contains "persisted exact invoice ${state_invoice_num}" "${TMP_DIR}/persist_accruals.html" "${state_invoice_num}"
  fi

  local acc_csrf ref_ver ref_tok refresh_status
  acc_csrf="$(extract_csrf "${TMP_DIR}/persist_accruals.html")"
  ref_ver="$(extract_form_field "${TMP_DIR}/persist_accruals.html" "/accruals/${state_accrual_id}/exchange/refresh" "operation_version")"
  ref_tok="$(extract_form_field "${TMP_DIR}/persist_accruals.html" "/accruals/${state_accrual_id}/exchange/refresh" "form_token")"
  if [[ -z "${acc_csrf}" || -z "${ref_ver}" || -z "${ref_tok}" ]]; then
    echo "FAIL: missing exchange/refresh tokens after restart for accrual ${state_accrual_id}" >&2
    exit 1
  fi

  refresh_status="$(curl -sS -o /dev/null -w '%{http_code}' \
    -b "${TMP_DIR}/cookie_accountant.txt" \
    -X POST "${BASE_URL}/accruals/${state_accrual_id}/exchange/refresh" \
    --data-urlencode "csrf_token=${acc_csrf}" \
    --data-urlencode "operation_version=${ref_ver}" \
    --data-urlencode "form_token=${ref_tok}")"
  assert_status "post-restart POST /accruals/${state_accrual_id}/exchange/refresh" "303" "${refresh_status}"

  curl -fsS -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/accruals?container=${state_container_num}" -o "${TMP_DIR}/persist_accruals_after.html"
  assert_contains "post-refresh status Выставлен" "${TMP_DIR}/persist_accruals_after.html" "Выставлен"
  if [[ -n "${state_invoice_num}" ]]; then
    assert_contains "post-refresh keeps same invoice ${state_invoice_num}" "${TMP_DIR}/persist_accruals_after.html" "${state_invoice_num}"
  else
    assert_contains "post-refresh invoice DEMO-" "${TMP_DIR}/persist_accruals_after.html" "DEMO-"
  fi

  assert_status "post-restart accountant GET /summary" "200" \
    "$(curl -sS -o "${TMP_DIR}/persist_summary.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/summary")"
  assert_contains "post-restart summary confirmed repair spend" "${TMP_DIR}/persist_summary.html" 'data-repair-expense-total="480000"'
  assert_contains "post-restart summary formatted repair spend" "${TMP_DIR}/persist_summary.html" "4 800,00 ₽"

  echo "PERSISTENCE VERIFICATION COMPLETED: ${state_container_num} -> ${state_photo_path} -> accrual ${state_accrual_id} (${state_invoice_num:-DEMO-})"
}

if [[ "${VERIFY_PERSISTENCE}" -eq 1 ]]; then
  run_verify_persistence
  exit 0
fi

echo "==> 1. Health & readiness"
check_health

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

echo "==> 3b. Repeat registry import check (0 created, duplicates only) & second container baseline"
curl -fsS -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/imports/registry" -o "${TMP_DIR}/reg2_form.html"
DISP_CSRF2="$(extract_csrf "${TMP_DIR}/reg2_form.html")"
PREVIEW2_STATUS="$(curl -sS -o "${TMP_DIR}/reg2_preview.html" -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -H "X-CSRF-Token: ${DISP_CSRF2}" \
  -X POST "${BASE_URL}/imports/registry/preview" \
  -F "file=@${REGISTRY_XLSX}")"
assert_status "repeat POST /imports/registry/preview" "200" "${PREVIEW2_STATUS}"
assert_contains "repeat preview shows duplicates" "${TMP_DIR}/reg2_preview.html" "Дубль"
assert_not_contains "repeat preview has no ok/ready rows" "${TMP_DIR}/reg2_preview.html" 'data-status="ok"'

REG2_BATCH_ID="$(sed -n 's/.*name="batch_id"[^>]*value="\([0-9][0-9]*\)".*/\1/p' "${TMP_DIR}/reg2_preview.html" | head -n 1)"
if [[ -z "${REG2_BATCH_ID}" ]]; then
  echo "FAIL: missing batch_id in repeat registry preview" >&2
  exit 1
fi
{
  printf 'csrf_token=%s\n' "${DISP_CSRF2}"
  printf 'batch_id=%s\n' "${REG2_BATCH_ID}"
  sed -n 's/.*name="row_id"[^>]*value="\([0-9][0-9]*\)".*/row_id=\1/p' "${TMP_DIR}/reg2_preview.html"
} | paste -sd '&' - > "${TMP_DIR}/reg2_confirm_body.txt"

CONFIRM2_STATUS="$(curl -sS -o "${TMP_DIR}/reg2_confirm.html" -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_dispatcher.txt" \
  -X POST "${BASE_URL}/imports/registry/confirm" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  --data-binary "@${TMP_DIR}/reg2_confirm_body.txt")"
assert_status "repeat POST /imports/registry/confirm" "200" "${CONFIRM2_STATUS}"
assert_contains "repeat confirm shows duplicate outcomes" "${TMP_DIR}/reg2_confirm.html" "Дубль"
assert_not_contains "repeat confirm creates 0 containers" "${TMP_DIR}/reg2_confirm.html" 'data-status="created"'
assert_not_contains "repeat confirm absent Создана" "${TMP_DIR}/reg2_confirm.html" "Создана"

assert_status "dispatcher GET /summary after repeat import" "200" \
  "$(curl -sS -o "${TMP_DIR}/summary_after_reg.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/summary")"
assert_contains "fleet total remains 1000 after repeat import" "${TMP_DIR}/summary_after_reg.html" 'data-fleet-total="1000"'

assert_status "dispatcher GET /containers/${SECOND_CONTAINER} baseline" "200" \
  "$(curl -sS -o "${TMP_DIR}/second_before.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/containers/${SECOND_CONTAINER}")"
assert_contains "second container initial unknown state" "${TMP_DIR}/second_before.html" 'data-value="unknown"'
assert_contains "second container has no confirming event" "${TMP_DIR}/second_before.html" "Нет подтверждающего события"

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
INVOICE_NUM="$(sed -n 's/.*Счёт: \(DEMO-[^< (]*\).*/\1/p' "${TMP_DIR}/accruals_final.html" | head -n 1)"

echo "==> 10. T11 Mobile survey & photo as terminal"
if [[ ! -f "${SAMPLE_JPG}" ]]; then
  echo "FAIL: sample photo fixture not found at ${SAMPLE_JPG}" >&2
  exit 1
fi

assert_status "accountant denied GET /containers/${CONTAINER_NUM}/survey" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/containers/${CONTAINER_NUM}/survey")"
assert_status "lease_mgr denied GET /containers/${CONTAINER_NUM}/survey" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/containers/${CONTAINER_NUM}/survey")"
assert_status "accountant denied POST /containers/${CONTAINER_NUM}/survey" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' \
    -b "${TMP_DIR}/cookie_accountant.txt" \
    -H "X-CSRF-Token: ${ACC_CARD_CSRF}" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/survey" \
    -F "verdict=damage" \
    -F "photo=@${SAMPLE_JPG};type=image/jpeg")"
assert_status "lease_mgr denied POST /containers/${CONTAINER_NUM}/survey" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' \
    -b "${TMP_DIR}/cookie_lease_mgr.txt" \
    -H "X-CSRF-Token: ${LM_CSRF}" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/survey" \
    -F "verdict=damage" \
    -F "photo=@${SAMPLE_JPG};type=image/jpeg")"

assert_status "terminal GET /containers/${CONTAINER_NUM}/survey" "200" \
  "$(curl -sS -o "${TMP_DIR}/survey_form.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/containers/${CONTAINER_NUM}/survey")"

SURVEY_CSRF="$(extract_csrf "${TMP_DIR}/survey_form.html")"
SURVEY_VER="$(extract_form_field "${TMP_DIR}/survey_form.html" "/containers/${CONTAINER_NUM}/survey" "operation_version")"
SURVEY_FORM_TOK="$(extract_form_field "${TMP_DIR}/survey_form.html" "/containers/${CONTAINER_NUM}/survey" "form_token")"
SURVEY_RETURN_ID="$(extract_form_field "${TMP_DIR}/survey_form.html" "/containers/${CONTAINER_NUM}/survey" "return_event_id")"
if [[ -z "${SURVEY_CSRF}" || -z "${SURVEY_VER}" || -z "${SURVEY_FORM_TOK}" || -z "${SURVEY_RETURN_ID}" || "${SURVEY_RETURN_ID}" == "0" ]]; then
  echo "FAIL: missing survey form tokens (csrf='${SURVEY_CSRF}', ver='${SURVEY_VER}', tok='${SURVEY_FORM_TOK}', ret='${SURVEY_RETURN_ID}')" >&2
  exit 1
fi

SURVEY_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_terminal.txt" \
  -H "X-CSRF-Token: ${SURVEY_CSRF}" \
  -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/survey" \
  -F "csrf_token=${SURVEY_CSRF}" \
  -F "operation_version=${SURVEY_VER}" \
  -F "form_token=${SURVEY_FORM_TOK}" \
  -F "return_event_id=${SURVEY_RETURN_ID}" \
  -F "verdict=damage" \
  -F "damage_type=SCF-10" \
  -F "cedex_code=CEDEX-42" \
  -F "description=Повреждение при возврате smoke" \
  -F "photo=@${SAMPLE_JPG};type=image/jpeg")"
assert_status "POST /containers/${CONTAINER_NUM}/survey" "303" "${SURVEY_STATUS}"

assert_status "terminal GET /containers/${CONTAINER_NUM} after survey" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_after_survey.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"
assert_contains "card shows damaged state" "${TMP_DIR}/card_after_survey.html" 'data-value="damaged"'
assert_contains "card shows Повреждён" "${TMP_DIR}/card_after_survey.html" "Повреждён"

PHOTO_PATH="$(sed -n 's/.*href="\(\/photos\/[0-9][0-9]*\)".*/\1/p' "${TMP_DIR}/card_after_survey.html" | head -n 1)"
if [[ -z "${PHOTO_PATH}" ]]; then
  echo "FAIL: missing /photos/{id} link on card after survey" >&2
  exit 1
fi

assert_status "unauthenticated GET ${PHOTO_PATH}" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' "${BASE_URL}${PHOTO_PATH}")"
assert_status "lease_mgr denied GET ${PHOTO_PATH}" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}${PHOTO_PATH}")"
verify_photo_fetch "terminal" "${TMP_DIR}/cookie_terminal.txt" "${PHOTO_PATH}"
verify_photo_fetch "dispatcher" "${TMP_DIR}/cookie_dispatcher.txt" "${PHOTO_PATH}"
verify_photo_fetch "accountant" "${TMP_DIR}/cookie_accountant.txt" "${PHOTO_PATH}"

assert_status "lease_mgr GET /containers/${CONTAINER_NUM} while damaged" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_lm_damaged.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_lease_mgr.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"
assert_not_contains "lease_mgr card hides /photos/ link" "${TMP_DIR}/card_lm_damaged.html" "/photos/"

DMG_LEASE_VER="$(extract_form_field "${TMP_DIR}/card_lm_damaged.html" "/containers/${CONTAINER_NUM}/lease/issue" "operation_version")"
DMG_LEASE_TOK="$(extract_form_field "${TMP_DIR}/card_lm_damaged.html" "/containers/${CONTAINER_NUM}/lease/issue" "form_token")"
DMG_ISSUE_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_lease_mgr.txt" \
  -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/lease/issue" \
  --data-urlencode "csrf_token=${LM_CSRF}" \
  --data-urlencode "operation_version=${DMG_LEASE_VER}" \
  --data-urlencode "form_token=${DMG_LEASE_TOK}" \
  --data-urlencode "lessee=ООО Блок" \
  --data-urlencode "issued_on=2026-12-11" \
  --data-urlencode "free_days=2" \
  --data-urlencode "rate_minor=120000")"
assert_status "lease_mgr blocked from issuing lease while damaged" "409" "${DMG_ISSUE_STATUS}"

echo "==> 11. T12 Repair workflow, accountant share confirmation & fleet summary"
CONTRACTOR_FACILITY_ID="$(extract_facility_id "${TMP_DIR}/card_after_survey.html" "Ремонтный подрядчик Северный")"
DISP_REP_VER="$(extract_form_field "${TMP_DIR}/card_after_survey.html" "/containers/${CONTAINER_NUM}/repair/dispatch" "operation_version")"
DISP_REP_TOK="$(extract_form_field "${TMP_DIR}/card_after_survey.html" "/containers/${CONTAINER_NUM}/repair/dispatch" "form_token")"
if [[ -z "${CONTRACTOR_FACILITY_ID}" || -z "${DISP_REP_VER}" || -z "${DISP_REP_TOK}" ]]; then
  echo "FAIL: missing repair/dispatch form fields (contractor='${CONTRACTOR_FACILITY_ID}', ver='${DISP_REP_VER}', tok='${DISP_REP_TOK}')" >&2
  exit 1
fi

assert_status "dispatcher denied POST /containers/${CONTAINER_NUM}/repair/dispatch" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/repair/dispatch" \
    --data-urlencode "csrf_token=${DISP_CSRF}" \
    --data-urlencode "operation_version=${DISP_REP_VER}" \
    --data-urlencode "form_token=${DISP_REP_TOK}" \
    --data-urlencode "contractor_facility_id=${CONTRACTOR_FACILITY_ID}")"
assert_status "accountant denied POST /containers/${CONTAINER_NUM}/repair/dispatch" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" \
    -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/repair/dispatch" \
    --data-urlencode "csrf_token=${ACC_CARD_CSRF}" \
    --data-urlencode "operation_version=${DISP_REP_VER}" \
    --data-urlencode "form_token=${DISP_REP_TOK}" \
    --data-urlencode "contractor_facility_id=${CONTRACTOR_FACILITY_ID}")"

DISPATCH_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_terminal.txt" \
  -X POST "${BASE_URL}/containers/${CONTAINER_NUM}/repair/dispatch" \
  --data-urlencode "csrf_token=${TERM_CSRF}" \
  --data-urlencode "operation_version=${DISP_REP_VER}" \
  --data-urlencode "form_token=${DISP_REP_TOK}" \
  --data-urlencode "contractor_facility_id=${CONTRACTOR_FACILITY_ID}" \
  --data-urlencode "dispatched_at=")"
assert_status "POST /containers/${CONTAINER_NUM}/repair/dispatch" "303" "${DISPATCH_STATUS}"

assert_status "terminal GET /containers/${CONTAINER_NUM} after dispatch" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_after_dispatch.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"
assert_contains "card shows in_repair" "${TMP_DIR}/card_after_dispatch.html" 'data-value="in_repair"'
assert_contains "card shows В ремонте" "${TMP_DIR}/card_after_dispatch.html" "В ремонте"

REPAIR_JOB_ID="$(sed -n 's/.*action="\/repair\/\([0-9][0-9]*\)\/complete".*/\1/p' "${TMP_DIR}/card_after_dispatch.html" | head -n 1)"
if [[ -z "${REPAIR_JOB_ID}" ]]; then
  echo "FAIL: missing /repair/{id}/complete form for terminal" >&2
  exit 1
fi
COMP_REP_VER="$(extract_form_field "${TMP_DIR}/card_after_dispatch.html" "/repair/${REPAIR_JOB_ID}/complete" "operation_version")"
COMP_REP_TOK="$(extract_form_field "${TMP_DIR}/card_after_dispatch.html" "/repair/${REPAIR_JOB_ID}/complete" "form_token")"
if [[ -z "${COMP_REP_VER}" || -z "${COMP_REP_TOK}" ]]; then
  echo "FAIL: missing repair/complete form tokens for job ${REPAIR_JOB_ID}" >&2
  exit 1
fi

assert_status "dispatcher denied POST /repair/${REPAIR_JOB_ID}/complete" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" \
    -X POST "${BASE_URL}/repair/${REPAIR_JOB_ID}/complete" \
    --data-urlencode "csrf_token=${DISP_CSRF}")"
assert_status "accountant denied POST /repair/${REPAIR_JOB_ID}/complete" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" \
    -X POST "${BASE_URL}/repair/${REPAIR_JOB_ID}/complete" \
    --data-urlencode "csrf_token=${ACC_CARD_CSRF}")"

COMPLETE_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_terminal.txt" \
  -X POST "${BASE_URL}/repair/${REPAIR_JOB_ID}/complete" \
  --data-urlencode "csrf_token=${TERM_CSRF}" \
  --data-urlencode "operation_version=${COMP_REP_VER}" \
  --data-urlencode "form_token=${COMP_REP_TOK}" \
  --data-urlencode "result_condition=ok" \
  --data-urlencode "completed_at=" \
  --data-urlencode "cost_minor=600000" \
  --data-urlencode "payer=ООО Компания" \
  --data-urlencode "company_share_minor=")"
assert_status "POST /repair/${REPAIR_JOB_ID}/complete" "303" "${COMPLETE_STATUS}"

assert_status "terminal GET /containers/${CONTAINER_NUM} after repair complete" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_term_after_complete.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"
assert_contains "card restored to tech ok" "${TMP_DIR}/card_term_after_complete.html" 'data-value="ok"'
assert_not_contains "terminal card hides repair cost 6 000,00 ₽" "${TMP_DIR}/card_term_after_complete.html" "6 000,00 ₽"

assert_status "accountant GET /containers/${CONTAINER_NUM} after repair complete" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_acc_after_complete.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"
assert_contains "accountant card shows 6 000,00 ₽" "${TMP_DIR}/card_acc_after_complete.html" "6 000,00 ₽"
assert_contains "accountant card shows pending share" "${TMP_DIR}/card_acc_after_complete.html" "Ожидает подтверждения"

ACC_CARD_CSRF="$(extract_csrf "${TMP_DIR}/card_acc_after_complete.html")"
CONF_SHARE_VER="$(extract_form_field "${TMP_DIR}/card_acc_after_complete.html" "/repair/${REPAIR_JOB_ID}/confirm-share" "operation_version")"
CONF_SHARE_TOK="$(extract_form_field "${TMP_DIR}/card_acc_after_complete.html" "/repair/${REPAIR_JOB_ID}/confirm-share" "form_token")"
if [[ -z "${ACC_CARD_CSRF}" || -z "${CONF_SHARE_VER}" || -z "${CONF_SHARE_TOK}" ]]; then
  echo "FAIL: missing repair/confirm-share form tokens for job ${REPAIR_JOB_ID}" >&2
  exit 1
fi

assert_status "terminal denied POST /repair/${REPAIR_JOB_ID}/confirm-share" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" \
    -X POST "${BASE_URL}/repair/${REPAIR_JOB_ID}/confirm-share" \
    --data-urlencode "csrf_token=${TERM_CSRF}" \
    --data-urlencode "operation_version=${CONF_SHARE_VER}" \
    --data-urlencode "form_token=${CONF_SHARE_TOK}" \
    --data-urlencode "payer=ООО Компания" \
    --data-urlencode "company_share_minor=480000")"
assert_status "dispatcher denied POST /repair/${REPAIR_JOB_ID}/confirm-share" "403" \
  "$(curl -sS -o /dev/null -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" \
    -X POST "${BASE_URL}/repair/${REPAIR_JOB_ID}/confirm-share" \
    --data-urlencode "csrf_token=${DISP_CSRF}" \
    --data-urlencode "operation_version=${CONF_SHARE_VER}" \
    --data-urlencode "form_token=${CONF_SHARE_TOK}" \
    --data-urlencode "payer=ООО Компания" \
    --data-urlencode "company_share_minor=480000")"

CONFIRM_SHARE_STATUS="$(curl -sS -o /dev/null -w '%{http_code}' \
  -b "${TMP_DIR}/cookie_accountant.txt" \
  -X POST "${BASE_URL}/repair/${REPAIR_JOB_ID}/confirm-share" \
  --data-urlencode "csrf_token=${ACC_CARD_CSRF}" \
  --data-urlencode "operation_version=${CONF_SHARE_VER}" \
  --data-urlencode "form_token=${CONF_SHARE_TOK}" \
  --data-urlencode "payer=ООО Компания" \
  --data-urlencode "company_share_minor=480000")"
assert_status "POST /repair/${REPAIR_JOB_ID}/confirm-share" "303" "${CONFIRM_SHARE_STATUS}"

assert_status "accountant GET /containers/${CONTAINER_NUM} after confirm-share" "200" \
  "$(curl -sS -o "${TMP_DIR}/card_acc_confirmed.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/containers/${CONTAINER_NUM}")"
assert_contains "accountant card shows confirmed share 4 800,00 ₽" "${TMP_DIR}/card_acc_confirmed.html" "4 800,00 ₽"

assert_status "dispatcher GET /summary" "200" \
  "$(curl -sS -o "${TMP_DIR}/summary_disp.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/summary")"
assert_contains "dispatcher summary fleet total 1000" "${TMP_DIR}/summary_disp.html" 'data-fleet-total="1000"'
assert_contains "dispatcher summary bucket sum 1000" "${TMP_DIR}/summary_disp.html" 'data-bucket-sum="1000"'
assert_contains "dispatcher summary has idle bucket" "${TMP_DIR}/summary_disp.html" 'data-summary-bucket="idle" data-count="1"'
assert_not_contains "dispatcher summary hides repair expenses" "${TMP_DIR}/summary_disp.html" "Расходы на ремонт"
assert_not_contains "dispatcher summary hides 4 800,00 ₽" "${TMP_DIR}/summary_disp.html" "4 800,00 ₽"

assert_status "terminal GET /summary" "200" \
  "$(curl -sS -o "${TMP_DIR}/summary_term.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_terminal.txt" "${BASE_URL}/summary")"
assert_contains "terminal summary fleet total 1000" "${TMP_DIR}/summary_term.html" 'data-fleet-total="1000"'
assert_not_contains "terminal summary hides repair expense metric" "${TMP_DIR}/summary_term.html" "data-repair-expense-total"
assert_not_contains "terminal summary hides 4 800,00 ₽" "${TMP_DIR}/summary_term.html" "4 800,00 ₽"

assert_status "accountant GET /summary" "200" \
  "$(curl -sS -o "${TMP_DIR}/summary_acc.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_accountant.txt" "${BASE_URL}/summary")"
assert_contains "accountant summary fleet total 1000" "${TMP_DIR}/summary_acc.html" 'data-fleet-total="1000"'
assert_contains "accountant summary confirmed repair minor 480000" "${TMP_DIR}/summary_acc.html" 'data-repair-expense-total="480000"'
assert_contains "accountant summary confirmed repair 4 800,00 ₽" "${TMP_DIR}/summary_acc.html" "4 800,00 ₽"
assert_contains "accountant summary confirmed count 1" "${TMP_DIR}/summary_acc.html" 'data-confirmed-repair-count="1"'
assert_contains "accountant summary pending count 0" "${TMP_DIR}/summary_acc.html" 'data-pending-repair-count="0"'

assert_status "dispatcher GET /containers/${SECOND_CONTAINER} after lifecycle" "200" \
  "$(curl -sS -o "${TMP_DIR}/second_after.html" -w '%{http_code}' -b "${TMP_DIR}/cookie_dispatcher.txt" "${BASE_URL}/containers/${SECOND_CONTAINER}")"
assert_contains "second container still unknown" "${TMP_DIR}/second_after.html" 'data-value="unknown"'
assert_contains "second container still has no confirming event" "${TMP_DIR}/second_after.html" "Нет подтверждающего события"
assert_not_contains "second container untouched by lease" "${TMP_DIR}/second_after.html" "LEASE_ISSUED"
assert_not_contains "second container untouched by survey" "${TMP_DIR}/second_after.html" "SURVEY_COMPLETED"
assert_not_contains "second container untouched by repair" "${TMP_DIR}/second_after.html" "REPAIR_DISPATCHED"

if [[ -n "${PERSISTENCE_STATE_FILE}" ]]; then
  {
    printf 'PHOTO_PATH=%s\n' "${PHOTO_PATH}"
    printf 'ACCRUAL_ID=%s\n' "${ACCRUAL_ID}"
    printf 'LEASE_ID=%s\n' "${LEASE_ID}"
    printf 'CONTAINER_NUM=%s\n' "${CONTAINER_NUM}"
    printf 'INVOICE_NUM=%s\n' "${INVOICE_NUM}"
  } > "${PERSISTENCE_STATE_FILE}"
  echo "OK: saved persistence state to ${PERSISTENCE_STATE_FILE}"
fi

echo "SMOKE CHECK COMPLETED: ${CONTAINER_NUM} -> lease ${LEASE_ID} -> accrual ${ACCRUAL_ID} -> invoice issued -> survey ${PHOTO_PATH} -> repair ${REPAIR_JOB_ID} -> summary 4 800,00 ₽"
