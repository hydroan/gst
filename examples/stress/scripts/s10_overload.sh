#!/bin/bash
# Scenario 10: overload and steadiness. The filtered list under 50, 200, 500
# and 1000 concurrent connections (one round each) and at fixed arrival rates
# from 1000/s up (open loop, 30s a step), the server holding the requests it
# answers at once to its default server.max_in_flight_requests; three of the
# arrival rates again with the limit lifted, which is the server taking every
# request it is sent; then 30 minutes of mixed load at 50 users with the
# server's memory, goroutines and MySQL connections sampled every 30s.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ROWS=${ROWS:-100000}
: > "$OUT/results.tsv"; : > "$OUT/allocs.tsv"
bash "$SCRIPTS/seed.sh" products "$ROWS" | tee -a "$LOG"
measure_baseline

# ladder puts the filtered list under each arrival rate for 30s (open loop)
# on the server running, and writes a line a rate to rate<tag>.tsv: the
# requests k6 got answered a second, the ones answered 200 a second with
# their p50, p99 and max, the ones refused with 503 a second with their p99,
# the failures that are neither, the iterations k6 dropped to hold the rate,
# the most users it needed, and the cores the server used. A second is one
# of the time k6 ran for, the 30s and what the requests then in flight took
# to be answered.
ladder() { # tag rate...
  local tag=$1 rate c0 c1 line session; shift
  : > "$OUT/rate$tag.tsv"
  session=$(UA='Grafana k6/2.3.0' login root)
  for rate in "$@"; do
    c0=$(cputime_s "$SERVER_PID")
    k6 run --quiet --no-usage-report --summary-export "$OUT/rate$tag-$rate.json" -e BASE="$BASE" -e SESSION="$session" -e RATE="$rate" -e DUR=30s "$K6/rate.js" > "$OUT/rate$tag-$rate.txt" 2>&1
    c1=$(cputime_s "$SERVER_PID")
    line=$(python3 - "$OUT/rate$tag-$rate.json" "$c0" "$c1" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))["metrics"]
by = lambda name, status: m.get("%s{status:%d}" % (name, status), {})
ok, refused = by("http_req_duration", 200), by("http_req_duration", 503)
n_ok, n_refused = by("http_reqs", 200).get("count", 0), by("http_reqs", 503).get("count", 0)
rate = m["http_reqs"].get("rate", 0)
ran = m["http_reqs"].get("count", 0) / rate if rate else 30
dropped = m.get("dropped_iterations", {}).get("count", 0); vus = m.get("vus_max", {}).get("max", m.get("vus_max", {}).get("value", 0))
failed = m.get("http_req_failed", {}).get("passes", 0)
cpu = float(sys.argv[3]) - float(sys.argv[2])
print(f"{rate:.0f}\t{n_ok/ran:.0f}\t{ok.get('med', 0):.1f}\t{ok.get('p(99)', 0):.1f}\t{ok.get('max', 0):.0f}\t{n_refused/ran:.0f}\t{refused.get('p(99)', 0):.1f}\t{failed - n_refused:.0f}\t{dropped:.0f}\t{vus:.0f}\t{cpu/ran:.2f}")
PY
)
    log "RATE$tag $rate/s -> answered/200 per s/200 p50/200 p99/200 max/503 per s/503 p99/other failures/dropped/vus_max/cores: $line"
    printf '%s\t%s\n' "$rate" "$line" >> "$OUT/rate$tag.tsv"
    cooldown 15
  done
}

# PART picks a half: sweep (connections and arrival rates) or soak; all when empty.
if [ "${PART:-all}" != soak ]; then
start_server s10
ROOT=$(login root); C=(-H "Cookie: session_id=$ROOT")
ROUNDS=1; ALLOCS=0
for c in 50 200 500 1000; do
  CONC=$c run_case "s10-list-c$c" 20 "$BASE/api/products?category=cat-07&_size=20&_sort_by=created_at" "${C[@]}"
  log "after c=$c: rss $(rss_mb "$SERVER_PID")MB goroutines $(curl -s "$PPROF/debug/pprof/goroutine?debug=1" | head -1) mysql threads $($MYSQL -N -e "SHOW STATUS LIKE 'Threads_connected';" 2>/dev/null | awk '{print $2}')"
done
ladder "" 1000 2000 4000 8000 12000
log "refused by the limit: $(curl -s "$BASE/metrics" | awk '$1 ~ /^gst_requests_rejected_total/ {printf "%s=%s ", $1, $2}')"
stop_server
# The arrival rates on a server that refuses none.
start_server s10-nolimit SERVER_MAX_IN_FLIGHT_REQUESTS=0
ladder -nolimit 1000 4000 12000
stop_server
fi
# The soak.
if [ "${PART:-all}" != sweep ]; then
start_server s10-soak
SESSION=$(UA='Grafana k6/2.3.0' login root)
: > "$OUT/soak-samples.tsv"
( while :; do printf '%s\t%s\t%s\t%s\n' "$(date +%H:%M:%S)" "$(rss_mb "$SERVER_PID")" "$(curl -s "$PPROF/debug/pprof/goroutine?debug=1" | head -1 | awk '{print $4}')" "$($MYSQL -N -e "SHOW STATUS LIKE 'Threads_connected';" 2>/dev/null | awk '{print $2}')" >> "$OUT/soak-samples.tsv"; sleep 30; done ) & SAMP=$!
c0=$(cputime_s "$SERVER_PID")
k6 run --quiet --no-usage-report --summary-export "$OUT/soak.json" --summary-trend-stats "min,avg,med,p(90),p(99),max" --vus 50 --duration "${SOAK:-30m}" -e BASE="$BASE" -e SESSION="$SESSION" -e ROWS="$ROWS" -e VUS=50 "$K6/soak.js" > "$OUT/soak.txt" 2>&1
c1=$(cputime_s "$SERVER_PID")
kill $SAMP 2>/dev/null; wait $SAMP 2>/dev/null
log "SOAK done: server cpu seconds $(awk -v a="$c0" -v b="$c1" 'BEGIN{printf "%.0f", b-a}')"
python3 - "$OUT/soak.json" "$OUT/soak-samples.tsv" <<'PY' | tee -a "$LOG"
import json, sys
j = json.load(open(sys.argv[1])); m = j["metrics"]
d = m["http_req_duration"]; it = m["iterations"]; reqs = m["http_reqs"]
fails = m.get("http_req_failed", {}).get("passes", 0)
print(f"SOAK requests={reqs.get('count',0):.0f} rate={reqs.get('rate',0):.0f}/s iterations/s={it.get('rate',0):.0f} p50={d['med']:.1f}ms p90={d['p(90)']:.1f}ms p99={d['p(99)']:.1f}ms max={d['max']:.0f}ms failed={fails}")
rows = [l.split("\t") for l in open(sys.argv[2]).read().strip().split("\n") if l]
rss = [int(r[1]) for r in rows if r[1].isdigit()]; gor = [int(r[2]) for r in rows if len(r) > 2 and r[2].isdigit()]; thr = [int(r[3]) for r in rows if len(r) > 3 and r[3].strip().isdigit()]
print(f"SOAK rss MB first/max/last={rss[0]}/{max(rss)}/{rss[-1]} goroutines first/max/last={gor[0]}/{max(gor)}/{gor[-1]} mysql threads first/max/last={thr[0]}/{max(thr)}/{thr[-1]}")
PY
stop_server
fi
log "s10 done: products=$(rows products)"
