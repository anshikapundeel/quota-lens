#!/usr/bin/env bash
set -euo pipefail

project="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$project/results/local-$(date +%Y%m%d-%H%M%S)}"
image="${IMAGE:-nginx:1.27-alpine}"
trials="${TRIALS:-1}"
rounds="${ROUNDS:-12000}"
if [[ ! "$trials" =~ ^[1-5]$ || ! "$rounds" =~ ^[1-9][0-9]*$ ]]; then
  printf '%s\n' 'TRIALS must be 1–5 and ROUNDS must be a positive integer.' >&2
  exit 2
fi
mkdir -p "$out"
out="$(cd "$out" && pwd)"
if [[ -e "$out/environment.txt" ]]; then
  printf 'Choose a new result directory. %s already has a run.\n' "$out" >&2
  exit 2
fi
build="$(mktemp -d "$out/.build.XXXXXX")"
tag="quota-lens-${build##*.}"
server=""
driver=""
observer=""
cleanup() {
  for name in "$observer" "$driver" "$server"; do
    if [[ -n "$name" ]]; then
      docker rm -f "$name" >/dev/null 2>&1 || true
    fi
  done
  rm -rf "$build"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

engine="$(docker info --format '{{.OSType}}/{{.Architecture}} cgroup={{.CgroupVersion}} cpus={{.NCPU}} driver={{.CgroupDriver}}')"
case "$engine" in
  linux/aarch64\ cgroup=2*|linux/arm64\ cgroup=2*) arch=arm64 ;;
  linux/x86_64\ cgroup=2*|linux/amd64\ cgroup=2*) arch=amd64 ;;
  *) printf 'Need a Linux cgroup v2 Docker engine on arm64 or amd64. Got %s\n' "$engine" >&2; exit 1 ;;
esac
image_id="$(docker image inspect --format '{{.Id}}' "$image")"
{
  printf 'Host %s\n' "$(uname -sm)"
  printf 'Docker engine %s (kernel %s)\n' "$engine" "$(docker info --format '{{.KernelVersion}}')"
  printf 'Cached image %s %s\n' "$image" "$image_id"
  printf 'Source compiler %s\n' "$(go version)"
  printf 'Trials %s; SHA-256 rounds %s; 24 requests every 400ms; 20s offered traffic\n' "$trials" "$rounds"
  printf 'Capture 12s at 2s intervals; 80ms p99 objective; 100 successes per window\n'
  printf 'Quota 250m and unbounded; GOMAXPROCS=4 in both conditions\n'
} > "$out/environment.txt"
cd "$project"
GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0 go build -trimpath -o "$build/quotactl" ./cmd/quotactl
export GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0
GOOS=linux GOARCH="$arch" go build -trimpath -o "$build/quotactl-linux" ./cmd/quotactl
GOOS=linux GOARCH="$arch" go build -trimpath -o "$build/workload-linux" ./bench/workload
docker_opts=(--rm --pull never --read-only --cap-drop ALL --security-opt no-new-privileges
  --mount "type=bind,src=$build,dst=/tools,readonly" --label quota-lens.local-test=true)

run_case() {
  local case_name="$1" quota="$2" delay="$3" collect="$4" driver_pid group
  if [[ "$quota" == unlimited ]]; then quota=0; fi
  printf 'Running %s\n' "$case_name"
  server="$tag-server"
  driver="$tag-driver"
  docker run "${docker_opts[@]}" --cpus "$quota" --name "$server" -d --network none --cgroupns host \
    --env GOMAXPROCS=4 --entrypoint /tools/workload-linux "$image" \
    serve --rounds "$rounds" --delay "$delay" > "$out/$case_name.container"
  docker run "${docker_opts[@]}" --name "$driver" --network "container:$server" \
    --entrypoint /tools/workload-linux "$image" drive > "$out/$case_name.requests.ndjson" &
  driver_pid=$!
  if [[ "$collect" == yes ]]; then
    observer="$tag-observer"
    group="$(docker exec "$server" cat /proc/1/cgroup)"
    if [[ "$group" != 0::/* || "$group" == 0::/ ]]; then
      printf 'Could not resolve server cgroup from %s\n' "$group" >&2
      exit 1
    fi
    sleep 3
    docker run "${docker_opts[@]}" --name "$observer" --network none --cgroupns host \
      --mount "type=bind,src=$out,dst=/results" --entrypoint /usr/bin/time "$image" \
      -v /tools/quotactl-linux capture --host-hierarchy --workload bench-http \
      --cgroup "/sys/fs/cgroup${group#0::}" --duration 12s --interval 2s \
      --out "/results/$case_name.cpu.json" 2> "$out/$case_name.collector-time.txt"
    observer=""
  fi
  wait "$driver_pid"
  driver=""
  docker rm -f "$server" >/dev/null
  server=""
  if [[ "$collect" == yes ]]; then
    "$build/quotactl" bucket --capture "$out/$case_name.cpu.json" --requests "$out/$case_name.requests.ndjson" \
      --profile "burst24-every400ms-sha$rounds" --out "$out/$case_name.latency.json"
    "$build/quotactl" report --capture "$out/$case_name.cpu.json" --latency "$out/$case_name.latency.json" \
      --slo-ms 80 > "$out/$case_name.report.txt"
    "$build/quotactl" report --capture "$out/$case_name.cpu.json" --latency "$out/$case_name.latency.json" \
      --slo-ms 80 --format json > "$out/$case_name.report.json"
  fi
}

for ((n=1; n<=trials; n++)); do
  if (( n % 2 )); then
    run_case "quota-$n" 0.25 0s yes
    run_case "unlimited-$n" unlimited 0s yes
  else
    run_case "unlimited-$n" unlimited 0s yes
    run_case "quota-$n" 0.25 0s yes
  fi
  "$build/quotactl" compare --before "$out/quota-$n.cpu.json" --before-latency "$out/quota-$n.latency.json" \
    --after "$out/unlimited-$n.cpu.json" --after-latency "$out/unlimited-$n.latency.json" \
    --slo-ms 80 --format json > "$out/comparison-$n.json"
done
run_case delayed-control unlimited 120ms yes
run_case observer-off unlimited 0s no
python3 "$project/bench/verify.py" "$out" "$trials"
printf 'Results saved under %s\n' "$out"
