#!/usr/bin/env bash
# Verify that a completed push run of CI (test.yml) on main succeeded with all
# jobs passing (no skipped suites) for the tagged commit SHA.
#
# Required environment variables:
#   GITHUB_REPOSITORY - owner/repo
#   GITHUB_SHA        - tagged commit (or tag object) SHA
#   GH_TOKEN          - GitHub token with actions:read
#
# Optional environment variables:
#   WORKFLOW_FILE                  - workflow filename (default: test.yml)
#   BRANCH                         - target branch (default: main)
#   MAX_WAIT_SECONDS               - max poll duration in seconds (default: 900)
#   INITIAL_DISCOVERY_WAIT_SECONDS - grace window for newly pushed commits (default: 60)
#   POLL_INTERVAL_SECONDS          - seconds between polls (default: 30)
#   MAX_API_ERRORS                 - max consecutive gh api failures (default: 3)
set -euo pipefail

: "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must be set}"
: "${GITHUB_SHA:?GITHUB_SHA must be set}"

WORKFLOW_FILE="${WORKFLOW_FILE:-test.yml}"
BRANCH="${BRANCH:-main}"
MAX_WAIT_SECONDS="${MAX_WAIT_SECONDS:-900}"
INITIAL_DISCOVERY_WAIT_SECONDS="${INITIAL_DISCOVERY_WAIT_SECONDS:-60}"
POLL_INTERVAL_SECONDS="${POLL_INTERVAL_SECONDS:-30}"
MAX_API_ERRORS="${MAX_API_ERRORS:-3}"

commit_sha="$(git rev-parse "${GITHUB_SHA}^{commit}")"
runs_endpoint="repos/${GITHUB_REPOSITORY}/actions/workflows/${WORKFLOW_FILE}/runs?head_sha=${commit_sha}&branch=${BRANCH}&event=push&per_page=20"
SECONDS=0
elapsed=0
api_errors=0

sync_elapsed() {
  if [ "${SECONDS}" -gt "${elapsed}" ]; then
    elapsed="${SECONDS}"
  fi
}

advance_wait() {
  sleep "${POLL_INTERVAL_SECONDS}"
  elapsed=$((elapsed + POLL_INTERVAL_SECONDS))
  sync_elapsed
}

retry_or_fail_api() {
  local detail="$1"
  sync_elapsed
  api_errors=$((api_errors + 1))
  if [ "${api_errors}" -ge "${MAX_API_ERRORS}" ] || [ "${elapsed}" -ge "${MAX_WAIT_SECONDS}" ]; then
    echo "::error title=GitHub API error::${detail} (after ${api_errors} consecutive failure(s))."
    exit 1
  fi
  echo "::warning::${detail} (attempt ${api_errors}/${MAX_API_ERRORS}); retrying in ${POLL_INTERVAL_SECONDS}s..."
  advance_wait
}

while true; do
  sync_elapsed

  if ! response="$(gh api "${runs_endpoint}")"; then
    retry_or_fail_api "Failed to query ${WORKFLOW_FILE} workflow runs for ${commit_sha} on ${BRANCH}"
    continue
  fi

  incomplete_summary=""
  jobs_api_failed=0
  while IFS=$'\t' read -r run_id run_url; do
    [ -n "${run_id}" ] || continue
    if ! jobs_response="$(gh api --paginate "repos/${GITHUB_REPOSITORY}/actions/runs/${run_id}/jobs?filter=all&per_page=100")"; then
      retry_or_fail_api "Failed to query jobs for ${WORKFLOW_FILE} run ${run_id}"
      jobs_api_failed=1
      break
    fi

    # Merge all paginated pages and pick the latest attempt per job name so
    # partial reruns cannot hide skipped or failed jobs from earlier attempts.
    latest_jobs="$(jq -sc '[.[] | (.jobs // [])[]] | group_by(.name) | map(max_by([(.run_attempt // 0), (.id // 0)]))' <<< "${jobs_response}")"
    total_jobs="$(jq -r 'length' <<< "${latest_jobs}")"
    non_success_jobs="$(jq -r '[.[] | select(.status != "completed" or .conclusion != "success") | "\(.name) (\(.status)/\(.conclusion // "none"))"] | join(", ")' <<< "${latest_jobs}")"
    if [ "${total_jobs}" -gt 0 ] && [ -z "${non_success_jobs}" ]; then
      echo "Verified complete successful CI (${WORKFLOW_FILE}) push run on ${BRANCH} for ${commit_sha} (${total_jobs} jobs passed): ${run_url}"
      exit 0
    fi
    if [ -z "${incomplete_summary}" ]; then
      if [ "${total_jobs}" -eq 0 ]; then
        incomplete_summary="${run_url} reported 0 jobs"
      else
        incomplete_summary="${run_url} had non-passing or skipped jobs: ${non_success_jobs}"
      fi
    fi
  done < <(jq -r '(.workflow_runs // []) | map(select(.status == "completed" and .conclusion == "success"))[] | "\(.id)\t\(.html_url // "unknown")"' <<< "${response}")

  if [ "${jobs_api_failed}" -eq 1 ]; then
    continue
  fi
  api_errors=0

  active_runs="$(jq -r '(.workflow_runs // []) | map(select(.status == "queued" or .status == "in_progress" or .status == "waiting" or .status == "requested" or .status == "pending")) | length' <<< "${response}")"
  total_runs="$(jq -r '(.workflow_runs // []) | length' <<< "${response}")"

  if [ "${active_runs}" -gt 0 ]; then
    sync_elapsed
    if [ "${elapsed}" -ge "${MAX_WAIT_SECONDS}" ]; then
      echo "::error title=CI pre-flight timed out::CI (${WORKFLOW_FILE}) push run on ${BRANCH} for ${commit_sha} did not complete within ${MAX_WAIT_SECONDS}s."
      exit 1
    fi
    echo "CI (${WORKFLOW_FILE}) push run on ${BRANCH} for ${commit_sha} is still in progress (${active_runs} active); waiting ${POLL_INTERVAL_SECONDS}s (${elapsed}/${MAX_WAIT_SECONDS}s elapsed)..."
    advance_wait
    continue
  fi

  if [ -n "${incomplete_summary}" ]; then
    echo "::error title=Incomplete CI run::CI (${WORKFLOW_FILE}) push run on ${BRANCH} for ${commit_sha} did not run all required jobs (${incomplete_summary}). On forks or mirrors, set repository variable CI_FULL=true so all CI suites run on main."
    exit 1
  fi

  if [ "${total_runs}" -eq 0 ]; then
    sync_elapsed
    if [ "${elapsed}" -lt "${INITIAL_DISCOVERY_WAIT_SECONDS}" ]; then
      echo "No ${WORKFLOW_FILE} push run on ${BRANCH} found yet for ${commit_sha}; waiting ${POLL_INTERVAL_SECONDS}s for GitHub Actions to register it (${elapsed}/${INITIAL_DISCOVERY_WAIT_SECONDS}s elapsed)..."
      advance_wait
      continue
    fi
    echo "::error title=Missing CI run::No push run of ${WORKFLOW_FILE} on ${BRANCH} found for commit ${commit_sha}. Wait for main CI to complete or verify the commit was pushed to ${BRANCH}."
    exit 1
  fi

  latest_summary="$(jq -r '(.workflow_runs // []) | .[0] | if . == null then "none" else "\(.status)/\(.conclusion // "none") (\(.html_url // "unknown"))" end' <<< "${response}")"
  echo "::error title=CI pre-flight failed::No successful push run of ${WORKFLOW_FILE} on ${BRANCH} found for commit ${commit_sha}. Latest run: ${latest_summary}"
  exit 1
done
