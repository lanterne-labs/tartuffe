#!/bin/sh
# The warnings and errors of one service of the host over its latest
# deployments, grouped by message. It reads any service: the API, the worker,
# the frontend, the vote's ledger and authority, the monitoring.
# Usage: service_errors.sh <service id> <out dir> [lines per deployment]
# The log command returns the last N lines of ONE deployment, so every recent
# deployment is read. The lines of a seat at its limit (« LLM unavailable »,
# about 2 000 in 3 minutes) are left out on the server.
# HOST_CLI names the host's command line when it is not installed as `host`.
set -eu
svc="$1"; out="$2"; n="${3:-5000}"
host() { command "${HOST_CLI:-host}" "$@"; }
mkdir -p "$out"
host deployment list --service "$svc" | awk '/SUCCESS|REMOVED|CRASHED|FAILED/ {print $1, $NF}' | head -6 > "$out/deployments.txt"
echo "== deployments read (id, state)"; cat "$out/deployments.txt"
: > "$out/errors.log"; : > "$out/all.count"
while read -r d _; do
  host logs "$d" --service "$svc" -n "$n" --filter='-"LLM unavailable"' 2>&1 | grep -v 'sk-ant' > "$out/dep.log" || true
  wc -l < "$out/dep.log" >> "$out/all.count"
  grep -iE '(^|[^a-z])(warn|warning|error|err|fatal|panic|exception|unhandled|traceback|crash|oom|killed)([^a-z]|$)' "$out/dep.log" >> "$out/errors.log" || true
done < "$out/deployments.txt"
rm -f "$out/dep.log"
echo "== lines read per deployment: $(tr '\n' ' ' < "$out/all.count")"
echo "== warnings and errors by message (numbers and URLs folded)"
sed -E 's/^[0-9T:.Z+-]{19,} ?//; s/[0-9]{2,}/N/g; s#https?://[^ "]+#URL#g' "$out/errors.log" | cut -c1-240 | sort | uniq -c | sort -rn | head -40
echo "== per hour"
grep -oE '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}' "$out/errors.log" | sort | uniq -c | tail -40
