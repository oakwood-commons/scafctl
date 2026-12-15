#!/usr/bin/env bash
# Fixture-based tests for .github/workflows/scripts/verify-release-ci.sh.
# Exercises the real script with stubbed gh, git, and sleep commands so all
# exit codes, polling loops, job-skip checks, and retry paths run fast and
# deterministically without network access.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VERIFY_SCRIPT="${SCRIPT_DIR}/../scripts/verify-release-ci.sh"
TMP_ROOT="$(mktemp -d)"
trap 'rm -rf "${TMP_ROOT}"' EXIT

PASS=0
FAIL=0

ALL_PASS_JOBS='{"jobs":[{"name":"Build & Smoke","status":"completed","conclusion":"success"},{"name":"Unit Tests","status":"completed","conclusion":"success"},{"name":"Race Detector Tests","status":"completed","conclusion":"success"}]}'
SKIPPED_JOBS='{"jobs":[{"name":"Build & Smoke","status":"completed","conclusion":"success"},{"name":"Unit Tests","status":"completed","conclusion":"skipped"}]}'
FAILED_JOB='{"jobs":[{"name":"Build & Smoke","status":"completed","conclusion":"success"},{"name":"Unit Tests","status":"completed","conclusion":"failure"}]}'
EMPTY_JOBS='{"jobs":[]}'
PARTIAL_RERUN_SKIPPED_JOBS='{"jobs":[{"id":1,"name":"Build & Smoke","run_attempt":1,"status":"completed","conclusion":"success"},{"id":2,"name":"Unit Tests","run_attempt":1,"status":"completed","conclusion":"skipped"},{"id":3,"name":"Build & Smoke","run_attempt":2,"status":"completed","conclusion":"success"}]}'
PARTIAL_RERUN_RECOVERED_JOBS='{"jobs":[{"id":1,"name":"Build & Smoke","run_attempt":1,"status":"completed","conclusion":"success"},{"id":2,"name":"Unit Tests","run_attempt":1,"status":"completed","conclusion":"failure"},{"id":3,"name":"Unit Tests","run_attempt":2,"status":"completed","conclusion":"success"}]}'
PAGINATED_JOBS_PAGE1='{"jobs":[{"id":1,"name":"Build & Smoke","run_attempt":1,"status":"completed","conclusion":"success"}]}'
PAGINATED_JOBS_PAGE2='{"jobs":[{"id":2,"name":"Unit Tests","run_attempt":1,"status":"completed","conclusion":"skipped"}]}'

# run_case <name> <expect_rc> <expect_substr> <max_wait> <discovery_wait> <poll_interval> <max_api_errors> <plan_json> [expect_endpoint_substr]
run_case() {
  local test_name="$1"
  local expect_rc="$2"
  local expect_substr="$3"
  local max_wait="$4"
  local discovery_wait="$5"
  local poll_interval="$6"
  local max_api_errors="$7"
  local plan_json="$8"
  local expect_endpoint="${9:-}"

  local workdir
  workdir="$(mktemp -d "${TMP_ROOT}/case.XXXXXX")"

  printf '%s\n' "${plan_json}" > "${workdir}/plan.json"
  printf '0\n' > "${workdir}/idx"
  : > "${workdir}/calls.log"

  cat > "${workdir}/git" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = "rev-parse" ]; then
  echo "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  exit 0
fi
exit 1
EOF
  chmod +x "${workdir}/git"

  cat > "${workdir}/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
  chmod +x "${workdir}/sleep"

  cat > "${workdir}/gh" <<EOF
#!/usr/bin/env bash
set -euo pipefail
if [ "\${1:-}" != "api" ]; then
  echo "unexpected gh subcommand: \${1:-}" >&2
  exit 1
fi
shift
while [ "\$#" -gt 0 ] && [[ "\$1" == -* ]]; do
  shift
done
printf '%s\n' "\${1:-}" >> "${workdir}/calls.log"
idx="\$(cat "${workdir}/idx")"
len="\$(jq -r 'length' "${workdir}/plan.json")"
if [ "\${idx}" -ge "\${len}" ]; then
  sel=\$((len - 1))
else
  sel="\${idx}"
fi
printf '%s\n' \$((idx + 1)) > "${workdir}/idx"
fail="\$(jq -r ".[\${sel}].fail // false" "${workdir}/plan.json")"
if [ "\${fail}" = "true" ]; then
  echo "HTTP 502 Bad Gateway" >&2
  exit 1
fi
jq -c "if .[\${sel}] | has(\"pages\") then .[\${sel}].pages[] else .[\${sel}].body end" "${workdir}/plan.json"
EOF
  chmod +x "${workdir}/gh"

  local output rc
  set +e
  output="$(
    PATH="${workdir}:${PATH}" \
    GH_TOKEN="test-token" \
    GITHUB_REPOSITORY="oakwood-commons/scafctl" \
    GITHUB_SHA="tag-object-sha" \
    WORKFLOW_FILE="test.yml" \
    BRANCH="main" \
    MAX_WAIT_SECONDS="${max_wait}" \
    INITIAL_DISCOVERY_WAIT_SECONDS="${discovery_wait}" \
    POLL_INTERVAL_SECONDS="${poll_interval}" \
    MAX_API_ERRORS="${max_api_errors}" \
    bash "${VERIFY_SCRIPT}" 2>&1
  )"
  rc=$?
  set -e

  local calls
  calls="$(cat "${workdir}/calls.log")"
  rm -rf "${workdir}"

  local ok=1
  if [ "${rc}" -ne "${expect_rc}" ]; then
    ok=0
    echo "FAIL: ${test_name} (expected rc=${expect_rc}, got rc=${rc})"
    echo "  output: ${output}"
  elif [[ "${output}" != *"${expect_substr}"* ]]; then
    ok=0
    echo "FAIL: ${test_name} (missing expected substring: ${expect_substr})"
    echo "  output: ${output}"
  elif [ -n "${expect_endpoint}" ] && [[ "${calls}" != *"${expect_endpoint}"* ]]; then
    ok=0
    echo "FAIL: ${test_name} (missing expected gh api endpoint: ${expect_endpoint})"
    echo "  calls: ${calls}"
  fi

  if [ "${ok}" -eq 1 ]; then
    echo "PASS: ${test_name}"
    PASS=$((PASS + 1))
  else
    FAIL=$((FAIL + 1))
  fi
}

# ---- Test 1: immediate completed success with all jobs passing + endpoint format ----
run_case \
  "immediate full CI success" \
  0 \
  "3 jobs passed): https://example.test/runs/101" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":101,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/101\"}]}},{\"body\":${ALL_PASS_JOBS}}]" \
  "repos/oakwood-commons/scafctl/actions/workflows/test.yml/runs?head_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&branch=main&event=push&per_page=20"

# ---- Test 2: smoke-only run with skipped jobs is rejected ----
run_case \
  "rejects smoke-only run with skipped jobs" \
  1 \
  "CI_FULL=true" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":102,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/102\"}]}},{\"body\":${SKIPPED_JOBS}}]"

# ---- Test 3: completed workflow run with empty jobs array is rejected ----
run_case \
  "rejects completed run reporting 0 jobs" \
  1 \
  "reported 0 jobs" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":103,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/103\"}]}},{\"body\":${EMPTY_JOBS}}]"

# ---- Test 4: completed workflow run containing a failed job is rejected ----
run_case \
  "rejects completed run with non-success job" \
  1 \
  "Unit Tests (completed/failure)" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":104,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/104\"}]}},{\"body\":${FAILED_JOB}}]"

# ---- Test 5: skipped run followed by complete passing run succeeds ----
run_case \
  "selects complete passing run when earlier run had skipped jobs" \
  0 \
  "https://example.test/runs/106" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":105,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/105\"},{\"id\":106,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/106\"}]}},{\"body\":${SKIPPED_JOBS}},{\"body\":${ALL_PASS_JOBS}}]"

# ---- Test 6: active run polls until completion and succeeds ----
run_case \
  "polls active in_progress run until full success" \
  0 \
  "https://example.test/runs/107" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":107,\"status\":\"queued\",\"conclusion\":null,\"html_url\":\"https://example.test/runs/107\"}]}},{\"body\":{\"workflow_runs\":[{\"id\":107,\"status\":\"in_progress\",\"conclusion\":null,\"html_url\":\"https://example.test/runs/107\"}]}},{\"body\":{\"workflow_runs\":[{\"id\":107,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/107\"}]}},{\"body\":${ALL_PASS_JOBS}}]"

# ---- Test 7: active run transitions to failure ----
run_case \
  "polls active run and fails on failure conclusion" \
  1 \
  "completed/failure (https://example.test/runs/108)" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":108,\"status\":\"in_progress\",\"conclusion\":null,\"html_url\":\"https://example.test/runs/108\"}]}},{\"body\":{\"workflow_runs\":[{\"id\":108,\"status\":\"completed\",\"conclusion\":\"failure\",\"html_url\":\"https://example.test/runs/108\"}]}}]"

# ---- Test 8: cancelled run fails immediately ----
run_case \
  "fails on cancelled CI run" \
  1 \
  "completed/cancelled (https://example.test/runs/109)" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":109,\"status\":\"completed\",\"conclusion\":\"cancelled\",\"html_url\":\"https://example.test/runs/109\"}]}}]"

# ---- Test 9: non-active non-completed status (stale) fails fast ----
run_case \
  "fails fast on stale non-active status" \
  1 \
  "stale/none (https://example.test/runs/110)" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":110,\"status\":\"stale\",\"conclusion\":null,\"html_url\":\"https://example.test/runs/110\"}]}}]"

# ---- Test 10: active run exceeds MAX_WAIT_SECONDS and times out ----
run_case \
  "times out when active run exceeds MAX_WAIT_SECONDS" \
  1 \
  "title=CI pre-flight timed out::" \
  60 30 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":111,\"status\":\"in_progress\",\"conclusion\":null,\"html_url\":\"https://example.test/runs/111\"}]}}]"

# ---- Test 11: missing run appears within discovery window and succeeds ----
run_case \
  "waits for newly pushed run during initial discovery window" \
  0 \
  "https://example.test/runs/112" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[]}},{\"body\":{\"workflow_runs\":[{\"id\":112,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/112\"}]}},{\"body\":${ALL_PASS_JOBS}}]"

# ---- Test 12: missing run fails after discovery window expires ----
run_case \
  "fails when no push run exists after discovery window" \
  1 \
  "title=Missing CI run::" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[]}}]"

# ---- Test 13: transient runs API error recovers ----
run_case \
  "recovers from transient runs API error" \
  0 \
  "https://example.test/runs/113" \
  900 60 30 3 \
  "[{\"fail\":true},{\"body\":{\"workflow_runs\":[{\"id\":113,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/113\"}]}},{\"body\":${ALL_PASS_JOBS}}]"

# ---- Test 14: transient jobs API error recovers ----
run_case \
  "recovers from transient jobs API error" \
  0 \
  "https://example.test/runs/114" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":114,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/114\"}]}},{\"fail\":true},{\"body\":{\"workflow_runs\":[{\"id\":114,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/114\"}]}},{\"body\":${ALL_PASS_JOBS}}]"

# ---- Test 15: persistent API errors exhaust MAX_API_ERRORS ----
run_case \
  "fails when consecutive API errors exhaust MAX_API_ERRORS" \
  1 \
  "after 3 consecutive failure(s)" \
  900 60 30 3 \
  "[{\"fail\":true}]"

# ---- Test 16: partial rerun of passing job does not mask earlier skipped job ----
run_case \
  "rejects partial rerun when earlier attempt skipped jobs" \
  1 \
  "Unit Tests (completed/skipped)" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":115,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/115\"}]}},{\"body\":${PARTIAL_RERUN_SKIPPED_JOBS}}]" \
  "repos/oakwood-commons/scafctl/actions/runs/115/jobs?filter=all&per_page=100"

# ---- Test 17: partial rerun of previously failed job succeeds once latest attempt passes ----
run_case \
  "accepts partial rerun when previously failed job passes on later attempt" \
  0 \
  "2 jobs passed): https://example.test/runs/116" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":116,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/116\"}]}},{\"body\":${PARTIAL_RERUN_RECOVERED_JOBS}}]"

# ---- Test 18: multi-page paginated jobs response catches skipped job on page 2 ----
run_case \
  "rejects multi-page jobs response with skipped job on page 2" \
  1 \
  "Unit Tests (completed/skipped)" \
  900 60 30 3 \
  "[{\"body\":{\"workflow_runs\":[{\"id\":117,\"status\":\"completed\",\"conclusion\":\"success\",\"html_url\":\"https://example.test/runs/117\"}]}},{\"pages\":[${PAGINATED_JOBS_PAGE1},${PAGINATED_JOBS_PAGE2}]}]"

# ---- Summary ----
echo ""
echo "Results: ${PASS} passed, ${FAIL} failed"
if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
