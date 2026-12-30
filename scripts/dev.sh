#!/usr/bin/env bash
# Onlyboxes 本地开发编排：tmux 托管应用进程，Docker/OrbStack 托管公共预览组件。
# 所有命令立即返回，日志可通过统一的 logs 子命令查看。
set -euo pipefail

SESSION="${ONLYBOXES_DEV_SESSION:-onlyboxes-dev}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
LOG_DIR="$SCRIPT_DIR/.dev"
CREDS_FILE="$LOG_DIR/console-creds.json"
# tmux server 不继承调用方的自定义环境变量，因此额外配置统一走这个文件
ENV_FILE="${ONLYBOXES_DEV_ENV:-$SCRIPT_DIR/dev.env}"
PUBLIC_ENV="$SCRIPT_DIR/public-preview.env"
WORKER_ENV="$LOG_DIR/worker-docker.env"
WORKER_SPEC="$LOG_DIR/worker-docker.spec"
WORKER_BINARY="$LOG_DIR/worker-docker-linux"
NGINX_CONFIG="$LOG_DIR/public-preview-nginx.conf"
NGINX_SPEC="$LOG_DIR/public-preview-nginx.spec"
NGINX_EXAMPLE="$ROOT_DIR/docs/nginx/public-preview.conf.example"
COOKIE_FILE="$LOG_DIR/public-preview-console-cookie.txt"

# shellcheck source=/dev/null
[ -f "$PUBLIC_ENV" ] && . "$PUBLIC_ENV"

HTTP_PORT="${PUBLIC_PREVIEW_HTTP_PORT:-80}"
DOCKER_NETWORK="${PUBLIC_PREVIEW_DOCKER_NETWORK:-onlyboxes-preview-dev}"
DOCKER_SUBNET="${PUBLIC_PREVIEW_DOCKER_SUBNET:-172.30.250.0/24}"
DOCKER_GATEWAY="${PUBLIC_PREVIEW_DOCKER_GATEWAY:-172.30.250.1}"
NGINX_IMAGE="${PUBLIC_PREVIEW_NGINX_IMAGE:-nginx:1.26-alpine}"
WORKER_IMAGE="${PUBLIC_PREVIEW_WORKER_IMAGE:-docker:29-cli}"
WORKER_LEASE_MAX_SEC="${PUBLIC_PREVIEW_WORKER_LEASE_MAX_SEC:-2147483647}"
NGINX_CONTAINER="onlyboxes-public-preview-nginx"
WORKER_CONTAINER="onlyboxes-public-preview-worker"

DEFAULT_SERVICES=(console web website)
ALL_SERVICES=(console web website worker-docker nginx)

die() { echo "错误：$*" >&2; exit 1; }
require_cmd() { command -v "$1" >/dev/null 2>&1 || die "${2:-未找到 $1}"; }
require_tmux() { require_cmd tmux "未找到 tmux，请先安装（brew install tmux）"; }
docker_ready() { command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; }
require_docker() { require_cmd docker; docker info >/dev/null 2>&1 || die "Docker/OrbStack 未启动或当前用户无法访问 Docker API"; }

svc_dir() {
    case "$1" in
        console) echo "$ROOT_DIR/console" ;;
        web) echo "$ROOT_DIR/web" ;;
        website) echo "$ROOT_DIR/website" ;;
        worker-docker) echo "$ROOT_DIR/worker/worker-docker" ;;
        *) return 1 ;;
    esac
}

svc_cmd() {
    case "$1" in
        # console 默认 JSON 日志，无需处理 ANSI；两个前端关闭彩色输出，避免日志混入转义序列
        console) echo "go run ./cmd/console" ;;
        web | website) echo "NO_COLOR=1 yarn dev" ;;
        worker-docker) echo "go run ./cmd/worker-docker" ;;
        *) return 1 ;;
    esac
}

# 读取指定 env 文件中某个变量的值，不影响当前 shell 环境
env_value() {
    local file="$1" key="$2"
    [ -f "$file" ] || return 0
    sed -n "s/^[[:space:]]*${key}=//p" "$file" |
        tail -n 1 |
        sed -e 's/^["'\'']//' -e 's/["'\'']$//'
}

# 监听地址可被 dev.env 覆盖，端口必须跟着走，否则 status 与端口回收都会看错地方
configured_port() {
    local addr
    addr="$(env_value "$ENV_FILE" "$1")"
    printf '%s' "${addr:+${addr##*:}}"
    [ -n "$addr" ] || printf '%s' "$2"
}

svc_port() {
    case "$1" in
        console) configured_port CONSOLE_HTTP_ADDR 8089 ;;
        web) echo 5178 ;;
        website) echo 5173 ;;
        worker-docker) echo 8091 ;;
        nginx) printf '%s' "$HTTP_PORT" ;;
        *) echo "" ;;
    esac
}

svc_extra_ports() {
    case "$1" in
        console) configured_port CONSOLE_GRPC_ADDR 50051 ;;
        *) echo "" ;;
    esac
}

worker_runner() {
    local configured="${ONLYBOXES_WORKER_DOCKER_RUNNER:-}"
    if [ -n "$configured" ]; then
        case "$configured" in
            orb | native) printf '%s' "$configured" ;;
            *) die "ONLYBOXES_WORKER_DOCKER_RUNNER 只能是 orb 或 native" ;;
        esac
        return
    fi
    if [ "$(uname -s)" = "Darwin" ]; then printf 'orb'; else printf 'native'; fi
}

svc_container() {
    case "$1" in
        nginx) printf '%s' "$NGINX_CONTAINER" ;;
        worker-docker) [ "$(worker_runner)" = "orb" ] && printf '%s' "$WORKER_CONTAINER" || return 1 ;;
        *) return 1 ;;
    esac
}

is_container_service() { svc_container "$1" >/dev/null; }

WRAPPED_CMD=()

# 服务命令包一层 tee：面板显示与日志落盘同源。直接传 argv 给 tmux，跳过默认 shell 解析，避免路径含特殊字符时转义失效。
build_wrapped_cmd() {
    local svc="$1" worker_env=""
    if [ "$svc" = "worker-docker" ]; then
        worker_env="$WORKER_ENV"
    fi
    WRAPPED_CMD=(
        bash -c
        'set -o pipefail; set -a; [ -f "$1" ] && . "$1"; [ -n "$2" ] && [ -f "$2" ] && . "$2"; set +a; eval "$4" 2>&1 | tee "$3"'
        bash
        "$ENV_FILE"
        "$worker_env"
        "$LOG_DIR/$svc.log"
        "$(svc_cmd "$svc")"
    )
}

is_valid_service() {
    local svc="$1" s
    for s in "${ALL_SERVICES[@]}"; do [ "$svc" = "$s" ] && return 0; done
    return 1
}

RESOLVED_SERVICES=()

# public-preview 是 console / worker-docker / nginx 的组合别名。
resolve_services() {
    local empty_set="$1" svc s selected
    local requested=() expanded=()
    shift
    if [ "$#" -eq 0 ]; then
        if [ "$empty_set" = "all" ]; then
            requested=("${ALL_SERVICES[@]}")
        else
            requested=("${DEFAULT_SERVICES[@]}")
        fi
    else
        requested=("$@")
    fi
    for svc in "${requested[@]}"; do
        if [ -z "$svc" ] || [ -z "${svc//[[:space:]]/}" ]; then
            die "未知服务 '$svc'（可选：${ALL_SERVICES[*]} public-preview）"
        fi
        if [ "$svc" = "public-preview" ]; then
            expanded+=(console worker-docker nginx)
            continue
        fi
        is_valid_service "$svc" || die "未知服务 '$svc'（可选：${ALL_SERVICES[*]} public-preview）"
        expanded+=("$svc")
    done
    RESOLVED_SERVICES=()
    for svc in "${ALL_SERVICES[@]}"; do
        selected=0
        for s in "${expanded[@]}"; do
            if [ "$s" = "$svc" ]; then
                selected=1
                break
            fi
        done
        if [ "$selected" -eq 1 ]; then
            RESOLVED_SERVICES+=("$svc")
        fi
    done
}

session_exists() { tmux has-session -t "=$SESSION" 2>/dev/null; }
window_exists() { tmux list-windows -t "=$SESSION" -F '#{window_name}' 2>/dev/null | grep -qx "$1"; }
port_listening() { [ -n "${1:-}" ] && lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1; }
container_running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null || true)" = "true" ]; }

descendant_pids() {
    local pid="$1" child
    [ -n "$pid" ] || return 0
    echo "$pid"
    for child in $(pgrep -P "$pid" 2>/dev/null || true); do descendant_pids "$child"; done
}

snapshot_pids() {
    local pane_pid
    pane_pid="$(tmux list-panes -t "=$SESSION:$1" -F '#{pane_pid}' 2>/dev/null | head -n 1 || true)"
    [ -n "$pane_pid" ] || return 0
    descendant_pids "$pane_pid"
}

reclaim_ports() {
    local svc="$1" owned_pids="$2" port port_pids targets
    [ -n "$owned_pids" ] || return 0
    for port in $(svc_port "$svc") $(svc_extra_ports "$svc"); do
        port_listening "$port" || continue
        port_pids="$(lsof -ti tcp:"$port" -sTCP:LISTEN 2>/dev/null || true)"
        [ -n "$port_pids" ] || continue
        targets="$(comm -12 <(printf '%s\n' "$port_pids" | sort -u) <(printf '%s\n' "$owned_pids" | sort -u))"
        if [ -z "$targets" ]; then
            echo "• 端口 $port 被本脚本之外的进程占用，未做处理（lsof -i tcp:${port}）"
            continue
        fi
        # shellcheck disable=SC2086
        kill $targets 2>/dev/null || true
        for _ in 1 2 3 4 5 6 7 8 9 10; do
            # shellcheck disable=SC2086
            kill -0 $targets 2>/dev/null || break
            sleep 0.3
        done
        # shellcheck disable=SC2086
        kill -9 $targets 2>/dev/null || true
        echo "• 已回收 $svc 在端口 $port 的残留进程"
    done
}

# --- Docker / OrbStack 公共预览组件 ---

ensure_network() {
    require_docker
    if docker network inspect "$DOCKER_NETWORK" >/dev/null 2>&1; then
        local subnet gateway
        subnet="$(docker network inspect "$DOCKER_NETWORK" --format '{{(index .IPAM.Config 0).Subnet}}')"
        gateway="$(docker network inspect "$DOCKER_NETWORK" --format '{{(index .IPAM.Config 0).Gateway}}')"
        [ "$subnet" = "$DOCKER_SUBNET" ] || die "Docker 网络 ${DOCKER_NETWORK} 的 subnet 是 ${subnet}，期望 $DOCKER_SUBNET"
        [ "$gateway" = "$DOCKER_GATEWAY" ] || die "Docker 网络 ${DOCKER_NETWORK} 的 gateway 是 ${gateway}，期望 $DOCKER_GATEWAY"
        return
    fi
    docker network create --driver bridge --subnet "$DOCKER_SUBNET" --gateway "$DOCKER_GATEWAY" "$DOCKER_NETWORK" >/dev/null
    echo "• 已创建公共预览网络 ${DOCKER_NETWORK}（${DOCKER_SUBNET}）"
}

wait_console() {
    require_cmd curl
    local port code
    port="$(configured_port CONSOLE_HTTP_ADDR 8089)"
    for _ in $(seq 1 60); do
        code="$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port}/api/v1/auth/session" 2>/dev/null || true)"
        [ "$code" != "000" ] && return
        sleep 0.5
    done
    die "Console 未就绪（http://127.0.0.1:${port}）"
}

log_field() {
    local line="$1" key="$2" value
    value="$(printf '%s' "$line" | sed -n "s/.*\"$key\":\"\([^\"]*\)\".*/\1/p")"
    [ -n "$value" ] || value="$(printf '%s' "$line" | sed -n "s/.*[[:space:]]$key=\"\([^\"]*\)\".*/\1/p")"
    [ -n "$value" ] || value="$(printf '%s' "$line" | sed -n "s/.*[[:space:]]$key=\([^[:space:]]*\).*/\1/p")"
    printf '%s' "$value"
}

atomic_write_secret() {
    local dest="$1" prefix="$2" tmp
    shift 2
    mkdir -p "$LOG_DIR" "$(dirname "$dest")"
    tmp="$( (umask 077 && mktemp "$LOG_DIR/.${prefix}.XXXXXX") )"
    if ! (umask 077 && "$@" >"$tmp") || ! chmod 600 "$tmp" || ! mv "$tmp" "$dest"; then
        rm -f "$tmp"
        return 1
    fi
}

sync_creds_cache() {
    local log="$LOG_DIR/console.log" log_line="" cached_line="" username password
    [ -f "$log" ] && log_line="$(grep -F 'console admin account initialized' "$log" | tail -n 1 || true)"
    [ -f "$CREDS_FILE" ] && cached_line="$(cat "$CREDS_FILE")"
    if [ -n "$log_line" ] && [ "$log_line" != "$cached_line" ]; then
        username="$(log_field "$log_line" username)"
        password="$(log_field "$log_line" password)"
        if [ -n "$username" ] && [ -n "$password" ]; then
            atomic_write_secret "$CREDS_FILE" console-creds printf '%s\n' "$log_line" || die "写入管理员凭据失败"
        fi
    fi
}

credential_field() {
    local key="$1" value line
    [ -f "$CREDS_FILE" ] || return 0
    value="$(jq -r --arg key "$key" '.[$key] // empty' "$CREDS_FILE" 2>/dev/null || true)"
    if [ -z "$value" ]; then
        line="$(cat "$CREDS_FILE")"
        value="$(log_field "$line" "$key")"
    fi
    printf '%s' "$value"
}

AUTH_KIND=""
AUTH_VALUE=""

authenticate_console() {
    require_cmd curl
    require_cmd jq
    wait_console

    local port candidate username password body
    port="$(configured_port CONSOLE_HTTP_ADDR 8089)"
    for candidate in "${ONLYBOXES_DEV_CONSOLE_API_KEY:-}" "$(env_value "$ENV_FILE" CONSOLE_INITIAL_ADMIN_API_KEY)"; do
        [ -n "$candidate" ] || continue
        if curl -fsS -H "Authorization: Bearer $candidate" "http://127.0.0.1:${port}/api/v1/auth/session" >/dev/null 2>&1; then
            AUTH_KIND="bearer"; AUTH_VALUE="$candidate"; return
        fi
    done

    sync_creds_cache
    username="$(credential_field username)"
    password="$(credential_field password)"
    [ -n "$username" ] && [ -n "$password" ] || die "没有可用的 Console API Key 或管理员凭据；先执行 scripts/dev.sh creds"
    mkdir -p "$LOG_DIR"
    body="$(jq -nc --arg username "$username" --arg password "$password" '{username:$username,password:$password}')"
    (
        umask 077
        rm -f "$COOKIE_FILE"
        curl -fsS -c "$COOKIE_FILE" -H 'Content-Type: application/json' -d "$body" "http://127.0.0.1:${port}/api/v1/auth/login" >/dev/null
    ) || { rm -f "$COOKIE_FILE"; die "Console 管理员登录失败"; }
    chmod 600 "$COOKIE_FILE"
    AUTH_KIND="cookie"; AUTH_VALUE="$COOKIE_FILE"
}

console_api() {
    local port path arg_count="$#"
    port="$(configured_port CONSOLE_HTTP_ADDR 8089)"
    [ "$arg_count" -gt 0 ] || die "Console API 缺少路径"
    path="${!arg_count}"
    set -- "${@:1:$((arg_count - 1))}"
    if [ "$AUTH_KIND" = "bearer" ]; then
        curl -fsS -H "Authorization: Bearer $AUTH_VALUE" "$@" "http://127.0.0.1:${port}${path}"
    else
        curl -fsS -b "$AUTH_VALUE" "$@" "http://127.0.0.1:${port}${path}"
    fi
}

upsert_env() {
    local file="$1"
    shift
    printf '%s\n' "$@" | atomic_write_secret "$file" worker-env awk '
        NR == FNR {
            idx = index($0, "=")
            k = substr($0, 1, idx - 1)
            order[++n] = k
            vals[k] = substr($0, idx + 1)
            next
        }
        {
            idx = index($0, "=")
            k = idx > 0 ? substr($0, 1, idx - 1) : ""
            if (k in vals) {
                if (!seen[k]) { print k "=" vals[k]; seen[k] = 1 }
                next
            }
            print
        }
        END {
            for (i = 1; i <= n; i++) if (!seen[order[i]]) print order[i] "=" vals[order[i]]
        }
    ' - "$file"
}

sync_worker_env() {
    local target grpc_port
    grpc_port="$(configured_port CONSOLE_GRPC_ADDR 50051)"
    if [ "$(worker_runner)" = "orb" ]; then target="0.250.250.254:${grpc_port}"; else target="127.0.0.1:${grpc_port}"; fi
    upsert_env "$WORKER_ENV" \
        "WORKER_CONSOLE_GRPC_TARGET=$target" \
        "WORKER_TERMINAL_LEASE_MAX_SEC=$WORKER_LEASE_MAX_SEC" \
        "WORKER_PROXY_ENABLED=true" \
        "WORKER_PROXY_LISTEN_ADDR=:8091" \
        "WORKER_PROXY_ADVERTISE_ADDR=${DOCKER_GATEWAY}:8091"
}

write_worker_env() {
    local node_id="$1" secret="$2"
    atomic_write_secret "$WORKER_ENV" worker-env printf '%s\n' \
        "WORKER_ID=$node_id" \
        "WORKER_SECRET=$secret" \
        "WORKER_CONSOLE_INSECURE=true" \
        "WORKER_NODE_NAME=local-proxy-docker" \
        "WORKER_HEARTBEAT_INTERVAL_SEC=5" \
        "WORKER_HEARTBEAT_JITTER_PCT=20" \
        "WORKER_LOG_LEVEL=info" \
        "WORKER_LOG_FORMAT=json"
    sync_worker_env
}

provision_worker() {
    mkdir -p "$LOG_DIR"
    authenticate_console

    local node_id response secret
    node_id="$(env_value "$WORKER_ENV" WORKER_ID)"
    if [ -n "$node_id" ]; then
        if console_api "/api/v1/workers?status=all&page=1&page_size=100" |
            jq -e --arg node_id "$node_id" '.items[]? | select(.node_id == $node_id)' >/dev/null; then
            sync_worker_env
            echo "• worker-docker 凭据有效，继续复用"
            return
        fi
        echo "• 本机 Worker 凭据已不属于当前 Console，正在重新创建"
    fi

    response="$(console_api -X POST -H 'Content-Type: application/json' -d '{"type":"normal"}' /api/v1/workers)"
    node_id="$(printf '%s' "$response" | jq -r '.node_id // empty')"
    secret="$(printf '%s' "$response" | jq -r '.worker_secret // empty')"
    [ -n "$node_id" ] && [ -n "$secret" ] || die "Console 返回了无效的 Worker 凭据"
    write_worker_env "$node_id" "$secret"
    echo "• 已创建 worker-docker 凭据（scripts/.dev/worker-docker.env）"
}

build_worker_linux() {
    require_cmd go
    local docker_arch go_arch rebuild=0
    docker_arch="$(docker info --format '{{.Architecture}}')"
    case "$docker_arch" in
        aarch64 | arm64) go_arch="arm64" ;;
        x86_64 | amd64) go_arch="amd64" ;;
        *) die "不支持的 Docker 架构：$docker_arch" ;;
    esac
    if [ ! -x "$WORKER_BINARY" ] ||
        find "$ROOT_DIR/worker/worker-docker" "$ROOT_DIR/pkg" "$ROOT_DIR/api" -type f \( -name '*.go' -o -name 'go.mod' -o -name 'go.sum' -o -name '*.tar.gz' \) -newer "$WORKER_BINARY" -print -quit | grep -q .; then
        rebuild=1
    fi
    if [ "$rebuild" -eq 1 ]; then
        echo "• 正在编译 Linux/$go_arch worker-docker"
        mkdir -p "$(dirname "$WORKER_BINARY")"
        (cd "$ROOT_DIR/worker/worker-docker" && CGO_ENABLED=0 GOOS=linux GOARCH="$go_arch" go build -trimpath -o "$WORKER_BINARY" ./cmd/worker-docker)
    fi
}

worker_spec() {
    local runner="$1"
    if [ "$runner" = "orb" ]; then
        printf 'runner=%s\nenv=%s\nnetwork=%s\nimage=%s\n' \
            "$runner" "$(cksum "$WORKER_ENV")" "$DOCKER_NETWORK" "$WORKER_IMAGE"
    else
        printf 'runner=%s\nenv=%s\n' \
            "$runner" "$(cksum "$WORKER_ENV")"
    fi
}

start_worker_orb() {
    local spec_changed="${1:-0}" next_spec="${2:-}"
    require_cmd orb
    require_docker
    ensure_network
    if container_running "$WORKER_CONTAINER"; then
        if [ "$spec_changed" -eq 0 ]; then
            if [ -n "$next_spec" ] && [ ! -f "$WORKER_SPEC" ]; then
                printf '%s\n' "$next_spec" >"$WORKER_SPEC"
            fi
            echo "• worker-docker 已在 OrbStack 中运行，跳过"
            return
        fi
        echo "• worker-docker 配置或运行参数已更新，正在重启容器"
    fi
    docker rm -f "$WORKER_CONTAINER" >/dev/null 2>&1 || true
    build_worker_linux
    docker run -d --name "$WORKER_CONTAINER" \
        --privileged --pid host --security-opt label=disable \
        --network "$DOCKER_NETWORK" \
        --env-file "$WORKER_ENV" \
        -v "$WORKER_BINARY:/worker-docker:ro" \
        -v /var/run/docker.sock:/var/run/docker.sock \
        "$WORKER_IMAGE" nsenter -t 1 -n /worker-docker >/dev/null
    if [ -n "$next_spec" ]; then
        printf '%s\n' "$next_spec" >"$WORKER_SPEC"
    fi
    echo "• worker-docker 已在 OrbStack Linux VM 中启动（端口 8091）"
}

stop_container() {
    local label="$1" container="$2"
    if ! docker_ready; then
        echo "• ${label} 跳过停止（Docker 不可用）"
        return
    fi
    if docker rm -f "$container" >/dev/null 2>&1; then
        echo "• ${label} 已停止"
    else
        echo "• ${label} 未在运行"
    fi
}

render_nginx_config() {
    local domain token domain_regex http_port rendered placeholder
    domain="$(env_value "$ENV_FILE" CONSOLE_PROXY_PUBLIC_BASE_DOMAIN)"
    token="$(env_value "$ENV_FILE" CONSOLE_PROXY_INTERNAL_AUTH_TOKEN)"
    [ -n "$domain" ] || die "scripts/dev.env 缺少 CONSOLE_PROXY_PUBLIC_BASE_DOMAIN"
    [ -n "$token" ] || die "scripts/dev.env 缺少 CONSOLE_PROXY_INTERNAL_AUTH_TOKEN"
    [ -f "$NGINX_EXAMPLE" ] || die "缺少 Nginx 配置模板：$NGINX_EXAMPLE"
    for placeholder in \
        'public-preview\.example\.com' \
        'public-preview.example.com' \
        'http://127.0.0.1:8089/internal/v1/proxy/resolve' \
        'replace-with-console-proxy-internal-token'; do
        grep -qF "$placeholder" "$NGINX_EXAMPLE" || die "Nginx 配置模板缺少预期占位符：$placeholder"
    done
    case "$domain" in *[!A-Za-z0-9.-]*) die "公共预览域名包含不支持的字符：$domain" ;; esac
    case "$token" in *$'\n'* | *'"'* | *'#'* | *'&'* | *'\'* | *'$'*) die "CONSOLE_PROXY_INTERNAL_AUTH_TOKEN 包含不支持的字符" ;; esac
    domain_regex="$(printf '%s' "$domain" | sed 's/\./\\\\./g')"
    http_port="$(configured_port CONSOLE_HTTP_ADDR 8089)"
    rendered="$({
        printf 'events {}\n\nhttp {\n'
        sed \
            -e 's/listen 443 ssl;/listen 80;/' \
            -e '/^[[:space:]]*http2 on;/d' \
            -e '/^[[:space:]]*ssl_certificate/d' \
            -e "s#public-preview\\\\\\.example\\\\\\.com#${domain_regex}#g" \
            -e "s#public-preview\\.example\\.com#${domain}#g" \
            -e 's#resolver .*;#resolver 127.0.0.11 valid=30s ipv6=off;#' \
            -e "s#http://127\\.0\\.0\\.1:8089/internal/v1/proxy/resolve#http://host.docker.internal:${http_port}/internal/v1/proxy/resolve#" \
            -e "s#replace-with-console-proxy-internal-token#${token}#g" \
            "$NGINX_EXAMPLE" | sed 's/^/    /'
        printf '}\n'
    })" || die "渲染 Nginx 配置失败"
    if printf '%s\n' "$rendered" | grep -qF 'replace-with-console-proxy-internal-token' ||
        printf '%s\n' "$rendered" | grep -qF 'http://127.0.0.1:8089/internal/v1/proxy/resolve' ||
        { [ "$domain" != "public-preview.example.com" ] && { printf '%s\n' "$rendered" | grep -qF 'public-preview.example.com' || printf '%s\n' "$rendered" | grep -qF 'public-preview\.example\.com'; }; }; then
        die "渲染后的 Nginx 配置仍包含未替换的占位符"
    fi
    atomic_write_secret "$NGINX_CONFIG" public-preview-nginx printf '%s\n' "$rendered" || die "写入 Nginx 配置失败"
}

nginx_spec() {
    printf 'config=%s\nhttp_port=%s\nnetwork=%s\nimage=%s\n' \
        "$(cksum "$NGINX_CONFIG")" "$HTTP_PORT" "$DOCKER_NETWORK" "$NGINX_IMAGE"
}

start_nginx() {
    local prev_spec="" next_spec=""
    require_docker
    wait_console
    ensure_network
    [ -f "$NGINX_SPEC" ] && prev_spec="$(cat "$NGINX_SPEC")"
    render_nginx_config
    next_spec="$(nginx_spec)"
    if container_running "$NGINX_CONTAINER"; then
        if [ "$prev_spec" = "$next_spec" ]; then
            echo "• nginx 已在运行，跳过"
            return
        fi
        echo "• nginx 配置或运行参数已更新，正在重启容器"
    fi
    docker rm -f "$NGINX_CONTAINER" >/dev/null 2>&1 || true
    docker run -d --name "$NGINX_CONTAINER" \
        --network "$DOCKER_NETWORK" \
        --add-host host.docker.internal:host-gateway \
        -p "$HTTP_PORT:80" \
        -v "$NGINX_CONFIG:/etc/nginx/nginx.conf:ro" \
        "$NGINX_IMAGE" >/dev/null
    printf '%s\n' "$next_spec" >"$NGINX_SPEC"
    echo "• nginx 已启动（http://*.$(env_value "$ENV_FILE" CONSOLE_PROXY_PUBLIC_BASE_DOMAIN):${HTTP_PORT}）"
}

status_container() {
    local component="$1" container port state docker_status image listen="-"
    container="$(svc_container "$component")"
    port="$(svc_port "$component")"
    port_listening "$port" && listen="LISTEN"
    if ! docker_ready; then
        printf '%-14s %-14s %-8s %s\n' "$component" "$port" "$listen" "未运行（Docker 不可用）"
        return
    fi
    docker_status="$(docker ps -a --filter "name=^/${container}$" --format '{{.Status}}' | head -n 1)"
    image="$(docker inspect -f '{{.Config.Image}}' "$container" 2>/dev/null || true)"
    if [ -n "$docker_status" ]; then state="${docker_status}${image:+（${image}）}"; else state="未创建"; fi
    printf '%-14s %-14s %-8s %s\n' "$component" "$port" "$listen" "$state"
}

# --- tmux 编排 ---

start_service() {
    local svc="$1" dir log port runner
    local prev_env_cksum="" next_env_cksum="" prev_spec="" next_spec="" spec_changed=0
    if [ "$svc" = "nginx" ]; then start_nginx; return; fi
    if [ "$svc" = "worker-docker" ]; then
        runner="$(worker_runner)"
        if [ "$runner" = "orb" ]; then
            require_cmd orb
        fi
        require_docker
        [ -f "$WORKER_ENV" ] && prev_env_cksum="$(cksum "$WORKER_ENV")"
        [ -f "$WORKER_SPEC" ] && prev_spec="$(cat "$WORKER_SPEC")"
        provision_worker
        next_env_cksum="$(cksum "$WORKER_ENV")"
        next_spec="$(worker_spec "$runner")"
        if [ -n "$prev_spec" ]; then
            if [ "$prev_spec" != "$next_spec" ]; then
                spec_changed=1
            fi
        elif [ "$prev_env_cksum" != "$next_env_cksum" ]; then
            spec_changed=1
        fi
        if [ "$runner" = "orb" ]; then
            start_worker_orb "$spec_changed" "$next_spec"
            return
        fi
    fi

    dir="$(svc_dir "$svc")"
    log="$LOG_DIR/$svc.log"

    if window_exists "$svc"; then
        if tmux list-panes -t "=$SESSION:$svc" -F '#{pane_dead}' 2>/dev/null | grep -qx 1; then
            : >"$log"
            build_wrapped_cmd "$svc"
            tmux respawn-window -k -t "=$SESSION:$svc" -c "$dir" "${WRAPPED_CMD[@]}"
            if [ "$svc" = "worker-docker" ] && [ -n "$next_spec" ]; then
                printf '%s\n' "$next_spec" >"$WORKER_SPEC"
            fi
            echo "• $svc 进程已退出，已在原窗口重启（端口 $(svc_port "$svc")，日志 scripts/.dev/$svc.log）"
            return
        elif [ "$svc" = "worker-docker" ] && [ "$spec_changed" -eq 1 ]; then
            echo "• worker-docker 配置已更新，正在重启"
            stop_service "$svc"
        else
            if [ "$svc" = "worker-docker" ] && [ -n "$next_spec" ] && [ ! -f "$WORKER_SPEC" ]; then
                printf '%s\n' "$next_spec" >"$WORKER_SPEC"
            fi
            echo "• $svc 已在运行，跳过"
            return
        fi
    fi

    port="$(svc_port "$svc")"
    if port_listening "$port"; then
        echo "• 警告：端口 $port 已被其他进程占用，$svc 可能启动失败" >&2
    fi

    mkdir -p "$LOG_DIR"
    : >"$log"
    build_wrapped_cmd "$svc"
    if session_exists; then
        tmux new-window -t "=$SESSION" -n "$svc" -c "$dir" "${WRAPPED_CMD[@]}"
    else
        tmux new-session -d -s "$SESSION" -n "$svc" -c "$dir" "${WRAPPED_CMD[@]}"
    fi
    tmux set-window-option -t "=$SESSION:$svc" remain-on-exit on
    if [ "$svc" = "worker-docker" ] && [ -n "$next_spec" ]; then
        printf '%s\n' "$next_spec" >"$WORKER_SPEC"
    fi
    echo "• ${svc} 启动中（端口 ${port}，日志 scripts/.dev/$svc.log）"
}

stop_service() {
    local svc="$1" owned container
    if container="$(svc_container "$svc")"; then
        stop_container "$svc" "$container"
        return
    fi
    if ! window_exists "$svc"; then echo "• $svc 未在运行"; return; fi
    owned="$(snapshot_pids "$svc")"
    tmux kill-window -t "=$SESSION:$svc"
    echo "• $svc 已停止"
    reclaim_ports "$svc" "$owned"
}

cmd_start() {
    require_tmux
    local services=() svc
    resolve_services default "$@"
    services=("${RESOLVED_SERVICES[@]}")
    for svc in "${services[@]}"; do
        start_service "$svc"
    done
    echo
    echo "已就绪。状态：scripts/dev.sh status ｜ 日志：scripts/dev.sh logs <svc> ｜ 控制台账号：scripts/dev.sh creds"
}

cmd_stop() {
    require_tmux
    local services=() svc i remove_network=0
    resolve_services all "$@"
    services=("${RESOLVED_SERVICES[@]}")
    for ((i = ${#services[@]} - 1; i >= 0; i--)); do
        svc="${services[$i]}"
        stop_service "$svc"
        case "$svc" in
            worker-docker | nginx) remove_network=1 ;;
        esac
    done

    if [ "$remove_network" -eq 1 ] && docker_ready; then
        docker network rm "$DOCKER_NETWORK" >/dev/null 2>&1 || true
    fi
}

cmd_restart() {
    local services=()
    resolve_services default "$@"
    services=("${RESOLVED_SERVICES[@]}")
    cmd_stop "${services[@]}"
    sleep 1
    cmd_start "${services[@]}"
}

cmd_status() {
    require_tmux
    if session_exists; then echo "会话 ${SESSION}：运行中"; else echo "会话 ${SESSION}：未运行"; fi
    echo "服务           端口           监听     运行状态"
    for svc in "${ALL_SERVICES[@]}"; do
        local port extra ports listen win all_listening
        if is_container_service "$svc"; then status_container "$svc"; continue; fi
        port="$(svc_port "$svc")"
        extra="$(svc_extra_ports "$svc")"
        ports="$port${extra:+/$extra}"

        all_listening=1
        for p in $port $extra; do port_listening "$p" || all_listening=0; done

        if window_exists "$svc"; then
            if tmux list-panes -t "=$SESSION:$svc" -F '#{pane_dead}' 2>/dev/null | grep -qx 1; then win="已退出"; else win="运行中"; fi
        else
            win="未启动"
        fi

        if [ "$all_listening" -eq 1 ]; then
            listen="LISTEN"
            [ "$win" = "运行中" ] || win="${win}（端口被外部进程占用）"
        else
            listen="-"
        fi
        printf '%-14s %-14s %-8s %s\n' "$svc" "$ports" "$listen" "$win"
    done
}

cmd_logs() {
    local svc="${1:-}" container
    [ -n "$svc" ] || die "用法：scripts/dev.sh logs <${ALL_SERVICES[*]}>"
    is_valid_service "$svc" || die "未知服务 '$svc'（可选：${ALL_SERVICES[*]}）"
    if container="$(svc_container "$svc")"; then
        require_docker
        docker logs --tail 200 "$container"
        return
    fi
    local log="$LOG_DIR/$svc.log"
    [ -f "$log" ] || die "暂无 ${svc} 日志（先执行 scripts/dev.sh start ${svc}）"
    tail -n 200 "$log"
}

cmd_creds() {
    local line="" log="$LOG_DIR/console.log" username password api_key_name api_key
    sync_creds_cache
    if [ -f "$CREDS_FILE" ]; then
        username="$(credential_field username)"
        password="$(credential_field password)"
        if [ -n "$username" ] && [ -n "$password" ]; then
            api_key_name="$(credential_field api_key_name)"
            api_key="$(credential_field api_key)"
            echo "console 管理员账号（首次初始化时生成）"
            echo "  用户名：$username"
            echo "  密码：  $password"
            [ -n "$api_key" ] && echo "  API Key（${api_key_name}）：$api_key"
            echo
            echo "登录地址：http://localhost:5178"
            return
        fi
        line="$(cat "$CREDS_FILE")"
    elif [ -f "$log" ]; then
        line="$(grep -F 'console admin account initialized' "$log" | tail -n 1 || true)"
    fi

    if [ -n "$line" ]; then
        echo "无法从下面这行日志中解析出管理员凭据：" >&2
        printf '%s\n' "$line" >&2
        exit 1
    fi

    cat >&2 <<EOF
未找到控制台管理员凭据。

凭据只在 console 首次初始化数据库时打印一次，本次启动读取的是已存在的账号。
如需重置：
  scripts/dev.sh stop console
  rm console/db/onlyboxes-console.db
  scripts/dev.sh start console && scripts/dev.sh creds
EOF
    exit 1
}

cmd_build() {
    [ "${1:-}" = worker-docker ] && [ "$#" -le 2 ] || die "用法：scripts/dev.sh build worker-docker [amd64|arm64]"
    require_cmd go
    local arch="${2:-$(go env GOARCH)}" dest
    case "$arch" in
        amd64 | arm64) ;;
        *) die "不支持的构建目标：$arch" ;;
    esac
    dest="$LOG_DIR/dist/linux-$arch"
    mkdir -p "$dest"
    require_tmux
    local job="$SESSION-build-worker-linux-$arch"
    if tmux has-session -t "=$job" 2>/dev/null; then
        echo "构建进行中（日志 $dest/build.log）"
        return
    fi
    tmux new-session -d -s "$job" -c "$ROOT_DIR/worker/worker-docker" bash -c \
        'CGO_ENABLED=0 GOOS=linux GOARCH="$1" go build -trimpath -o "$2/worker-docker" ./cmd/worker-docker >"$2/build.log" 2>&1 && echo "构建完成" >>"$2/build.log"' \
        bash "$arch" "$dest"
    echo "正在构建 $dest/worker-docker（日志 $dest/build.log）"
}

usage() {
    cat <<EOF
Onlyboxes 本地开发服务编排（tmux + Docker/OrbStack）

用法：scripts/dev.sh <命令> [服务...]

命令：
  build worker-docker [amd64|arm64]  后台构建单文件 Worker
  start   [svc...]   后台启动服务（默认 console web website），终端不阻塞
  stop    [svc...]   停止指定服务；不带参数停止全部服务
  restart [svc...]   重启指定服务
  status             查看 tmux、容器、端口监听与服务状态
  logs    <svc>      查看某服务最近日志（快照，立即返回）
  creds              打印 console 管理员账号（首次初始化时生成）

说明：不提供 attach / logs -f 等阻塞入口；如需实时查看请自行执行 tmux attach -t $SESSION

服务：console（:8089 HTTP，:50051 gRPC）web（:5178）website（:5173）
      worker-docker（:8091）nginx（:80）
组合：public-preview = console + worker-docker + nginx

示例：
  scripts/dev.sh start                # 三个全起
  scripts/dev.sh start console web    # 只起控制节点与前端
  scripts/dev.sh start public-preview # 一键启动本地公共预览栈
  scripts/dev.sh logs console         # 查看控制节点最近日志
  scripts/dev.sh restart web          # 重启前端
  scripts/dev.sh stop                 # 全部停止

环境变量：
  ONLYBOXES_DEV_SESSION           自定义 tmux 会话名（默认 onlyboxes-dev）
  ONLYBOXES_DEV_ENV               自定义配置文件路径（默认 scripts/dev.env）
  ONLYBOXES_WORKER_DOCKER_RUNNER  worker-docker 运行方式（orb 或 native）

配置：tmux 不继承当前 shell 的自定义环境变量，服务所需配置请写入
      scripts/dev.env（参考 scripts/dev.env.example），start 时自动加载。
      公共预览本机覆盖项写入 scripts/public-preview.env。
EOF
}

main() {
    local cmd="${1:-}"
    [ "$#" -gt 0 ] && shift || true
    case "$cmd" in
        "" | -h | --help | help) usage; return ;;
    esac
    worker_runner >/dev/null
    case "$cmd" in
        build) cmd_build "$@" ;;
        start) cmd_start "$@" ;;
        stop) cmd_stop "$@" ;;
        restart) cmd_restart "$@" ;;
        status) cmd_status "$@" ;;
        logs) cmd_logs "$@" ;;
        creds) cmd_creds "$@" ;;
        *) die "未知命令 '$cmd'（执行 scripts/dev.sh --help 查看用法）" ;;
    esac
}

main "$@"
