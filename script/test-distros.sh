#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "::error::$*" >&2
  exit 1
}

check_http() {
  local file=$1 path=$2 expected=$3 status
  status=$(curl --silent --show-error --noproxy '*' --max-time 45 --path-as-is \
    --output "$file" --write-out '%{http_code}' "http://127.0.0.1:18080$path")
  [[ "$status" == "$expected" ]] || fail "预期 HTTP $expected，实际为 $status（$path）"
}

smoke() {
  local file=$1
  [[ $(/usr/local/bin/github-mirror -version) == "$RELEASE_VERSION" ]] || fail "版本与构建版本不一致"
  # 先等服务接受连接，再逐项检查状态码和下载内容。
  curl --silent --show-error --noproxy '*' --retry 10 --retry-delay 1 \
    --retry-connrefused --max-time 5 --output /dev/null http://127.0.0.1:18080/
  check_http /dev/null / 404
  check_http /dev/null /https://api.github.com/ 403
  # 经代理下载一个内容固定的公开文件（Go 发布标签下的 VERSION），只比对首行。
  check_http "$file" /https://raw.githubusercontent.com/golang/go/go1.24.0/VERSION 200
  [[ $(head -n 1 "$file") == go1.24.0 ]] || fail "真实 raw 文件内容不一致"
}

if [[ ${1:-} == --alpine ]]; then
  [[ -f /.dockerenv && -f /etc/alpine-release ]] || fail "OpenRC 验收需要 Alpine 测试容器"
  mkdir -p /run/openrc
  printf 'default\n' > /run/openrc/softlevel
  printf '\nrc_sys="docker"\nrc_cgroup_mode="none"\n' >> /etc/rc.conf
  # Docker 已配置容器网络，在 OpenRC 中登记这个现有的网络。
  cat > /etc/init.d/docker-network <<'SH'
#!/sbin/openrc-run
depend() { provide net; }
start() { test -r /sys/class/net/eth0/operstate; }
SH
  chmod 0755 /etc/init.d/docker-network
  rc-update add docker-network default
  rc-service docker-network start
  addgroup -S github-mirror
  adduser -S -D -H -s /sbin/nologin -G github-mirror github-mirror
  install -m 0755 /test/github-mirror.initd /etc/init.d/github-mirror
  printf 'LISTEN=127.0.0.1:18080\n' > /etc/conf.d/github-mirror
  rc-update add github-mirror default
  rc-service github-mirror start
  trap 'rc-service github-mirror stop' EXIT
  smoke /tmp/raw-version
  # 按进程名精确查找，避开以 root 运行的 supervise-daemon。
  pid=$(pidof github-mirror) || fail "未找到 github-mirror 进程"
  [[ $(stat -c %U "/proc/$pid") == github-mirror ]] || fail "服务未以 github-mirror 用户运行"
  grep -q 'listening on 127.0.0.1:18080' /var/log/github-mirror.log || fail "服务日志未写入 /var/log/github-mirror.log"
  trap - EXIT
  rc-service github-mirror stop
  exit 0
fi

if [[ ${1:-} == --glibc ]]; then
  LISTEN=127.0.0.1:18080 /usr/local/bin/github-mirror &
  pid=$!
  trap 'kill "$pid" 2>/dev/null || true; wait "$pid" || true' EXIT
  smoke /tmp/raw-version
  kill -TERM "$pid"
  wait "$pid"
  trap - EXIT
  exit 0
fi

[[ $# == 3 ]] || fail "用法：test-distros.sh <二进制路径> <发布版本> <验证记录路径>"
binary=$(realpath -- "$1")
version=$2
verified=$3
root=$(cd -- "$(dirname -- "$0")/.." && pwd -P)
mounts=(
  --volume "$binary:/usr/local/bin/github-mirror:ro"
  --volume "$root/script/test-distros.sh:/test/test-distros.sh:ro"
  --volume "$root/deploy/github-mirror.initd:/test/github-mirror.initd:ro"
)

docker run --rm --init --tmpfs /run "${mounts[@]}" --env "RELEASE_VERSION=$version" alpine:3.23 sh -ec '
  apk add --no-cache bash openrc ca-certificates curl
  bash /test/test-distros.sh --alpine
'
echo "Alpine 3.23（musl）：OpenRC 启停、非 root 运行、服务日志、版本、404、403、真实 raw 下载内容" >> "$verified"

docker run --rm --init "${mounts[@]}" --env "RELEASE_VERSION=$version" debian:13-slim sh -ec '
  apt-get update
  apt-get install -y --no-install-recommends ca-certificates curl
  bash /test/test-distros.sh --glibc
'
echo "Debian 13（glibc）：版本、404、403、真实 raw 下载内容" >> "$verified"

rpm_image=rockylinux/rockylinux:10-minimal
if docker pull "$rpm_image"; then
  manager=microdnf
else
  echo "::notice::Rocky Linux 10 镜像不可用，使用 Fedora 验收"
  rpm_image=fedora:latest
  manager=dnf
fi
docker run --rm --init "${mounts[@]}" --env "RELEASE_VERSION=$version" \
  "$rpm_image" sh -ec '
    if command -v curl >/dev/null; then
      "$1" install -y ca-certificates
    else
      "$1" install -y ca-certificates curl-minimal
    fi
    bash /test/test-distros.sh --glibc
  ' sh "$manager"
echo "$rpm_image（glibc）：版本、404、403、真实 raw 下载内容" >> "$verified"
