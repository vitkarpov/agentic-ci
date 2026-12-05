#!/usr/bin/env bash
# End to end, against the current kubectl context (make cluster-up deploy
# first): a signed pull_request webhook goes in through the Service, a Job
# runs the checks of a real repo, and the run ends succeeded.
#
# Exactly what GitHub sends, minus GitHub: the same headers, the same HMAC,
# the same fields the handler reads. The repo is public and pinned to a
# commit, so the result doesn't depend on anyone's next push.
set -euo pipefail

NS=${HELM_NAMESPACE:-agentic-ci}
RELEASE=${HELM_RELEASE:-agentic-ci}
SVC=svc/${RELEASE}-control-plane
REPO=${E2E_REPO:-https://github.com/google/uuid.git}
SHA=${E2E_COMMIT:-0f11ee6918f41a04c201eceeadf612a377bc7fbc}
TIMEOUT=${E2E_TIMEOUT:-300}
PORT=${E2E_PORT:-18080}
BASE=http://127.0.0.1:$PORT

for cmd in kubectl curl openssl jq; do
	command -v "$cmd" >/dev/null || { echo "e2e: $cmd not found" >&2; exit 1; }
done

dump() {
	echo "::group::diagnostics" >&2
	kubectl -n "$NS" get pods -o wide >&2 || true
	kubectl -n "$NS" logs "deploy/${RELEASE}-control-plane" -c control-plane --tail=200 >&2 || true
	local runs_ns
	runs_ns=$(kubectl -n "$NS" get deploy "${RELEASE}-control-plane" \
		-o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="JOB_NAMESPACE")].value}' 2>/dev/null || true)
	runs_ns=${runs_ns:-agentic-ci-runs}
	kubectl -n "$runs_ns" get jobs,pods >&2 || true
	kubectl -n "$runs_ns" describe jobs >&2 || true
	kubectl -n "$runs_ns" logs -l job-name --tail=200 --prefix >&2 || true
	echo "::endgroup::" >&2
}
fail() { echo "e2e: FAIL: $*" >&2; dump; exit 1; }

kubectl -n "$NS" port-forward "$SVC" "$PORT:80" >/dev/null 2>&1 &
pf=$!
trap 'kill $pf 2>/dev/null || true' EXIT
for _ in $(seq 30); do
	curl -fsS "$BASE/healthz" >/dev/null 2>&1 && break
	sleep 1
done
curl -fsS "$BASE/healthz" >/dev/null || fail "control plane not reachable through the Service"

# The chart names the Secret; find it by its key rather than by a guess.
name=$(kubectl -n "$NS" get secret -o json | jq -r '.items[] | select(.data.GITHUB_WEBHOOK_SECRET) | .metadata.name' | head -1)
[ -n "$name" ] || fail "no Secret with GITHUB_WEBHOOK_SECRET in $NS"
secret=$(kubectl -n "$NS" get secret "$name" -o jsonpath='{.data.GITHUB_WEBHOOK_SECRET}' | base64 -d)

payload=$(jq -cn --arg sha "$SHA" --arg url "$REPO" \
	'{action: "opened", pull_request: {head: {sha: $sha}}, repository: {clone_url: $url}}')
sig=sha256=$(printf '%s' "$payload" | openssl dgst -sha256 -hmac "$secret" -hex | sed 's/^.* //')
delivery=$(uuidgen 2>/dev/null || cat /proc/sys/kernel/random/uuid)

send() {
	curl -sS -o /tmp/e2e-response -w '%{http_code}' -X POST "$BASE/webhooks/github" \
		-H "X-GitHub-Event: pull_request" -H "X-GitHub-Delivery: $delivery" \
		-H "X-Hub-Signature-256: $sig" -H 'Content-Type: application/json' -d "$payload"
}

code=$(send)
[ "$code" = 201 ] || fail "webhook: HTTP $code, want 201: $(cat /tmp/e2e-response)"
id=$(jq -r .id /tmp/e2e-response)
echo "e2e: run $id queued"

# GitHub redelivers on timeouts: the same delivery must not queue a second run.
code=$(send)
[ "$code" = 200 ] || fail "redelivery: HTTP $code, want 200"
[ "$(jq -r .id /tmp/e2e-response)" = "$id" ] || fail "redelivery created another run"

# A forged signature is rejected.
code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$BASE/webhooks/github" \
	-H "X-GitHub-Event: pull_request" -H "X-GitHub-Delivery: forged-$delivery" \
	-H "X-Hub-Signature-256: sha256=$(printf '0%.0s' $(seq 64))" -d "$payload")
[ "$code" = 401 ] || fail "forged signature: HTTP $code, want 401"

deadline=$((SECONDS + TIMEOUT))
last=
while :; do
	body=$(curl -fsS "$BASE/runs/$id") || fail "GET /runs/$id"
	status=$(jq -r .status <<<"$body")
	[ "$status" = "$last" ] || { echo "e2e: run $id: $status"; last=$status; }
	case $status in
	succeeded) break ;;
	failed | cancelled | timed_out) jq . <<<"$body" >&2; fail "run ended $status" ;;
	esac
	[ $SECONDS -lt $deadline ] || fail "run still $status after ${TIMEOUT}s"
	sleep 2
done

n=$(jq '.checks | length' <<<"$body")
[ "$n" -gt 0 ] || fail "run succeeded without any checks"
bad=$(jq -r '.checks[] | select(.status != "succeeded") | .name' <<<"$body")
[ -z "$bad" ] || fail "checks not succeeded: $bad"
echo "e2e: OK: run $id succeeded, checks: $(jq -r '[.checks[].name] | join(", ")' <<<"$body")"
