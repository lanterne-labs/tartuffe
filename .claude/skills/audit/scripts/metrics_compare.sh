#!/bin/sh
# The application metrics of the monitoring (Prometheus, read through Grafana)
# over the audit window against the period of the same length before it.
# Usage: metrics_compare.sh <monitoring service id> <window start, RFC 3339>
# Each line: metric {labels} | window | before | ratio | flag (« !! »: a ratio
# under 0.5 or over 2 on a value of 5 or more). The last block says whether
# the monitoring itself scraped: 1 is every scrape answered.
# HOST_CLI names the host's command line when it is not installed as `host`.
set -eu
svc="$1"; since="$2"
host() { command "${HOST_CLI:-host}" "$@"; }
vars="$(host variables --service "$svc" --kv)"
get() { printf '%s\n' "$vars" | grep "^$1=" | cut -d= -f2-; }
GF_URL="https://$(printf '%s\n' "$vars" | grep '_PUBLIC_DOMAIN=' | head -1 | cut -d= -f2-)" GF_USER="$(get GF_SECURITY_ADMIN_USER)" GF_PASS="$(get GF_SECURITY_ADMIN_PASSWORD)" SINCE="$since" python3 - <<'PY'
import base64, datetime, json, os, urllib.parse, urllib.request

url, auth = os.environ["GF_URL"], base64.b64encode(f'{os.environ["GF_USER"]}:{os.environ["GF_PASS"]}'.encode()).decode()

def api(path):
    req = urllib.request.Request(url + path, headers={"Authorization": "Basic " + auth})
    with urllib.request.urlopen(req, timeout=60) as r:
        return json.load(r)

prom = next(d["uid"] for d in api("/api/datasources") if d["type"] == "prometheus")
now = datetime.datetime.now(datetime.timezone.utc)
start = datetime.datetime.fromisoformat(os.environ["SINCE"].replace("Z", "+00:00"))
span = max(int((now - start).total_seconds()), 3600)

def query(q, at):
    path = f"/api/datasources/proxy/uid/{prom}/api/v1/query?" + urllib.parse.urlencode({"query": q.replace("[R]", f"[{span}s]"), "time": at.timestamp()})
    out = {}
    for s in api(path)["data"]["result"]:
        key = ",".join(f"{k}={v}" for k, v in sorted(s["metric"].items()))
        out[key] = float(s["value"][1])
    return out

P = "digital_mirror_"
QUERIES = [
    ("http requests by status", f"sum by (status)(increase({P}http_requests_total[R]))"),
    ("http p95 seconds", f"histogram_quantile(0.95, sum by (le)(rate({P}http_request_duration_seconds_bucket[R])))"),
    ("http slowest paths p95 seconds", f"topk(5, histogram_quantile(0.95, sum by (le, path)(rate({P}http_request_duration_seconds_bucket[R]))))"),
    ("sign-ins", f"sum(increase({P}auth_signins_total[R]))"),
    ("likes", f"sum(increase({P}feed_likes_total[R]))"),
    ("live connections (avg)", f"avg_over_time({P}sse_connections_active[R])"),
    ("llm requests", f"sum by (model, status)(increase({P}llm_requests_total[R]))"),
    ("llm retries", f"sum by (type, reason)(increase({P}llm_retries_total[R]))"),
    ("llm p95 seconds", f"histogram_quantile(0.95, sum by (le, type)(rate({P}llm_request_duration_seconds_bucket[R])))"),
    ("facts extracted", f"sum by (source_type)(increase({P}facts_extracted_total[R]))"),
    ("facts skipped as duplicates", f"sum(increase({P}facts_skipped_dedup_total[R]))"),
    ("facts without a stance", f"sum(increase({P}facts_without_stance_total[R]))"),
    ("task attempts", f"sum by (plugin, outcome)(increase({P}collection_task_attempts_total[R]))"),
    ("contradiction checks", f"sum by (result)(increase({P}contradiction_checks_total[R]))"),
    ("contradictions detected", f"sum(increase({P}contradictions_detected_total[R]))"),
    ("decisions", f"sum by (stage, outcome)(increase({P}decisions_total[R]))"),
    ("db query p95 seconds", f"histogram_quantile(0.95, sum by (le)(rate({P}db_query_duration_seconds_bucket[R])))"),
    ("scrapes answered (1 = all)", "avg by (job)(avg_over_time(up[R]))"),
]
before_at = now - datetime.timedelta(seconds=span)
print(f"window: {span / 3600:.1f} h, against the {span / 3600:.1f} h before it")
for name, q in QUERIES:
    try:
        win, bef = query(q, now), query(q, before_at)
    except Exception as e:  # a metric the build does not have, or a query Prometheus refuses
        print(f"{name} | query failed: {e}")
        continue
    for key in sorted(set(win) | set(bef), key=lambda k: -max(win.get(k, 0), bef.get(k, 0))):
        w, b = win.get(key, 0.0), bef.get(key, 0.0)
        if w != w: w = 0.0
        if b != b: b = 0.0
        if max(w, b) == 0:
            continue
        ratio = "new" if b == 0 else f"{w / b:.2f}"
        flag = "!!" if max(w, b) >= 5 and (b == 0 or w / b < 0.5 or w / b > 2) else ""
        print(f"{name} {{{key}}} | {w:.2f} | {b:.2f} | {ratio} | {flag}")
PY
