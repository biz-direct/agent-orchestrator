#!/usr/bin/env bash
# Full local proof for the fork. Run it before every push: the fork's GitHub
# workflows are manual-only, so this is where tests, typecheck and lint run.
#
#   scripts/fork-proof.sh            everything
#   scripts/fork-proof.sh backend    Go build, vet, tests, lint
#   scripts/fork-proof.sh frontend   typecheck, unit tests
#   scripts/fork-proof.sh guards     workflow and script guard tests, worker host installer, server setup script, linger
#
# The fork's own tests (pipelines, crews, work gates, Prompts and worker rules,
# telemetry off, archive keeps artifacts) are part of the Go and vitest suites.
# FORK_PROOF_SKIP_LINT=1 skips golangci-lint.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# An AO session exports these; they leak into tests and change their results.
for name in $(env | sed -n 's/^\(AO_[A-Z0-9_]*\)=.*/\1/p'); do unset "$name"; done

FAILED=()
step() {
  local label="$1"; shift
  printf '\n==> %s\n' "$label"
  if "$@"; then printf 'ok: %s\n' "$label"; else printf 'FAILED: %s\n' "$label"; FAILED+=("$label"); fi
}

guards() {
  step "guard tests (workflows manual-only, CI lanes)" node --test scripts/fork-ci-manual-only.test.mjs scripts/ci-lanes.test.mjs
  step "worker host installer (install-worker-host.sh)" bash scripts/install-worker-host.test.sh
  step "server setup script (provision-worker-host.sh)" bash scripts/provision-worker-host.test.sh
  step "shellcheck (provision-worker-host.sh)" shellcheck scripts/provision-worker-host.sh scripts/provision-worker-host.test.sh
  step "server install turns on linger (setup-self-hosted.sh)" bash scripts/setup-self-hosted.test.sh linger
  step "server install with Orchestrator Cloud off skips sign-in (setup-self-hosted.sh)" bash scripts/setup-self-hosted.test.sh tunnel-cloud-off
}

# A few upstream adapter tests use 1-3 second timeouts and fail when the whole
# suite runs in parallel. Packages that fail are run once more on their own;
# a package that fails twice fails the proof.
backend_tests() {
  local log failed
  log="$(mktemp)"
  if (cd backend && go test ./... 2>&1 | tee "$log"; exit "${PIPESTATUS[0]}"); then rm -f "$log"; return 0; fi
  failed="$(awk '$1 == "FAIL" && $2 ~ /\// {print $2}' "$log" | sort -u)"
  rm -f "$log"
  [ -n "$failed" ] || return 1
  printf '\nre-running failed packages on their own:\n%s\n' "$failed"
  # shellcheck disable=SC2086
  (cd backend && go test -count=1 -p 1 $failed)
}

backend() {
  # An upstream tmux integration test leaves its own session behind and then
  # fails on the next run. Only sessions named after that test are removed.
  if command -v tmux >/dev/null 2>&1; then
    tmux ls -F '#{session_name}' 2>/dev/null | grep '^TestRuntimeIntegration' | while read -r name; do tmux kill-session -t "=$name" 2>/dev/null; done
  fi
  step "backend format" bash -c 'cd backend && test -z "$(gofmt -l .)"'
  step "backend build" bash -c 'cd backend && go build ./...'
  step "backend vet" bash -c 'cd backend && go vet ./...'
  step "backend tests" backend_tests
  if [ "${FORK_PROOF_SKIP_LINT:-}" != "1" ]; then
    # GOOS=linux matches the upstream CI lint target, so the result does not
    # depend on the machine the proof runs on.
    step "backend lint" bash -c 'set -e; cd backend; bin="$(go env GOCACHE)/fork-proof-bin"; mkdir -p "$bin"; [ -x "$bin/golangci-lint" ] || GOBIN="$bin" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0; GOOS=linux "$bin/golangci-lint" run --path-mode=abs --timeout=20m'
  fi
}

# better-sqlite3 is built for Node 22. On another Node the two suites that load
# it run under a Node 22 binary when one is found.
NATIVE_TESTS=(src/main/browser-profile-import.test.ts src/main/browser-cookie-repair.test.ts)
find_node22() {
  local candidate
  for candidate in "${FORK_PROOF_NODE22:-}" /opt/homebrew/opt/node@22/bin/node /usr/local/opt/node@22/bin/node "$HOME"/.nvm/versions/node/v22.*/bin/node; do
    if [ -n "$candidate" ] && [ -x "$candidate" ]; then echo "$candidate"; return 0; fi
  done
  return 1
}

# The frontend tsconfig maps @aoagents/product-ui to its source, whose imports
# resolve from packages/product-ui/node_modules, so a fresh clone needs both.
npm_deps_current() {
  [ -d "$1/node_modules" ] && npm ls --prefix "$1" >/dev/null 2>&1
}

install_product_ui() {
  npm_deps_current packages/product-ui && return 0
  npm ci --prefix packages/product-ui
}

check_frontend_deps() {
  npm_deps_current frontend && return 0
  printf 'frontend/node_modules is missing or does not match package-lock.json; run npm ci (or npm run dev:warm) in frontend/\n'
  return 1
}

frontend() {
  step "frontend dependencies installed" check_frontend_deps
  step "product UI dependencies (packages/product-ui)" install_product_ui
  step "frontend typecheck" npm --prefix frontend run typecheck
  if [ "$(node -p 'process.versions.node.split(".")[0]')" = "22" ]; then
    step "frontend unit tests" bash -c 'cd frontend && npx vitest run --config vite.renderer.config.ts'
    return
  fi
  step "frontend unit tests" bash -c 'cd frontend && npx vitest run --config vite.renderer.config.ts --exclude "$0" --exclude "$1"' "${NATIVE_TESTS[@]}"
  local node22
  if node22="$(find_node22)"; then
    step "frontend native-module tests (Node 22)" bash -c 'cd frontend && PATH="$(dirname "$0"):$PATH" "$0" node_modules/vitest/vitest.mjs run --config vite.renderer.config.ts "$1" "$2"' "$node22" "${NATIVE_TESTS[@]}"
  else
    printf 'FAILED: no Node 22 found for the native-module tests (set FORK_PROOF_NODE22)\n'; FAILED+=("frontend native-module tests")
  fi
}

case "${1:-all}" in
  guards) guards ;;
  backend) backend ;;
  frontend) frontend ;;
  all) guards; backend; frontend ;;
  *) echo "usage: scripts/fork-proof.sh [all|guards|backend|frontend]" >&2; exit 2 ;;
esac

printf '\n'
if [ "${#FAILED[@]}" -gt 0 ]; then
  printf 'fork proof FAILED:\n'; printf '  - %s\n' "${FAILED[@]}"; exit 1
fi
printf 'fork proof passed\n'
