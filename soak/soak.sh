#!/usr/bin/env bash
# usage: soak.sh single|cluster DURATION_SECONDS RATE OUTDIR
set -uo pipefail
mode=$1; dur=$2; rate=$3; out=$4
bin="$PWD/dist/classload"; mkdir -p "$out"; export CLASSLOAD_HOME="$out/home"; mkdir -p "$CLASSLOAD_HOME"
cat > "$out/test.yaml" <<YAML
name: soak-$mode
target:
  base_url: http://127.0.0.1:8787
scenarios:
  - name: browse
    workload: {model: open, rate: $rate, duration: ${dur}s, prealloc_vus: 100, vu_pool: 600}
    steps:
      - name: home
        http: {path: /}
        checks: [{kind: status, value: "200"}]
thresholds:
  - {metric: http_req_failed, agg: rate, op: "<", value: 0.01}
YAML
"$bin" mock --latency 20ms >"$out/mock.log" 2>&1 & mockpid=$!
sleep 1
pids=(); names=()
if [ "$mode" = single ]; then
  "$bin" run "$out/test.yaml" --pprof 127.0.0.1:6060 --summary-json "$out/summary.json" >"$out/run.out" 2>&1 & runpid=$!
  names=(run mock); pids=($runpid $mockpid); pports=(6060 0)
else
  "$bin" worker gen --dir "$out/cluster" >/dev/null
  for i in 1 2 3; do
    "$bin" worker --listen 127.0.0.1:707$i --token-file "$out/cluster/token" >"$out/worker$i.log" 2>&1 & wp[$i]=$!
  done
  sleep 2
  "$bin" run "$out/test.yaml" --workers http://127.0.0.1:7071,http://127.0.0.1:7072,http://127.0.0.1:7073 --token-file "$out/cluster/token" --pprof 127.0.0.1:6060 --summary-json "$out/summary.json" >"$out/run.out" 2>&1 & runpid=$!
  names=(coordinator worker1 worker2 worker3 mock); pids=($runpid ${wp[1]} ${wp[2]} ${wp[3]} $mockpid); pports=(6060 0 0 0 0)
fi
echo "t_s,proc,rss_mb,fds,heap_alloc_mb,heap_inuse_mb,goroutines" > "$out/samples.csv"
start=$(date +%s)
while kill -0 $runpid 2>/dev/null; do
  t=$(( $(date +%s) - start ))
  for i in "${!pids[@]}"; do
    p=${pids[$i]}; [ -d /proc/$p ] || continue
    rss=$(awk '/VmRSS/{printf "%.1f",$2/1024}' /proc/$p/status); fds=$(ls /proc/$p/fd 2>/dev/null | wc -l)
    ha=""; hi=""; gr=""
    if [ "${pports[$i]}" != 0 ]; then
      h=$(curl -s -m 5 "http://127.0.0.1:${pports[$i]}/debug/pprof/heap?gc=1&debug=1" || true)
      ha=$(echo "$h" | awk '/^# HeapAlloc =/{printf "%.1f",$4/1048576}'); hi=$(echo "$h" | awk '/^# HeapInuse =/{printf "%.1f",$4/1048576}')
      gr=$(curl -s -m 5 "http://127.0.0.1:${pports[$i]}/debug/pprof/goroutine?debug=1" | head -1 | awk '{print $4}')
    fi
    echo "$t,${names[$i]},$rss,$fds,$ha,$hi,$gr" >> "$out/samples.csv"
  done
  if [ $t -ge 120 ] && [ ! -f "$out/heap-120s.pb.gz" ]; then curl -s -m 20 "http://127.0.0.1:6060/debug/pprof/heap?gc=1" -o "$out/heap-120s.pb.gz"; fi
  if [ $t -ge $((dur-45)) ] && [ ! -f "$out/heap-final.pb.gz" ]; then curl -s -m 20 "http://127.0.0.1:6060/debug/pprof/heap?gc=1" -o "$out/heap-final.pb.gz"; fi
  sleep 30
done
wait $runpid; echo "run exit code: $?" | tee "$out/exit.txt"
kill $mockpid ${wp[@]:-} 2>/dev/null || true
tail -40 "$out/run.out"
