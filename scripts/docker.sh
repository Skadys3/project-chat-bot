#!/usr/bin/env bash
# Convenience wrapper around docker compose for the repository.
#
# Works with Docker Engine running inside WSL2 or on Linux; Docker Desktop is
# not required. Run it from the repository root or from the scripts directory.
#
# Usage:
#   scripts/docker.sh up            # build if needed and start in background
#   scripts/docker.sh up --build    # force a rebuild
#   scripts/docker.sh stop          # stop the container, keep it
#   scripts/docker.sh down          # remove container and network
#   scripts/docker.sh restart       # stop and start again
#   scripts/docker.sh ps            # container state
#   scripts/docker.sh logs [-f]     # container logs
#   scripts/docker.sh health        # /healthz and /readyz through the host port
#   scripts/docker.sh shell         # sh inside the container
#   scripts/docker.sh db            # database files mounted into the container
#
# Environment:
#   EHO_PORT     host port bound on 127.0.0.1 (default 3000)
#   EHO_VERSION  image tag (default local)
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
EHO_PORT="${EHO_PORT:-3000}"

compose() {
    ( cd -- "$ROOT_DIR" && docker compose "$@" )
}

die() {
    echo "docker: $*" >&2
    exit 1
}

require_docker() {
    command -v docker >/dev/null 2>&1 || die "docker CLI not found; install Docker Engine in WSL2 or on Linux"
    docker compose version >/dev/null 2>&1 || die "docker compose plugin not found; install docker-compose-plugin"
    docker info >/dev/null 2>&1 || die "cannot reach the docker daemon; start it with 'sudo systemctl start docker'"
}

require_env() {
    [ -f "$ROOT_DIR/.env" ] || die "missing $ROOT_DIR/.env; copy .env.example and fill in MAX_BOT_TOKEN and DB_PASSWORD"
}

show_health() {
    local url="http://127.0.0.1:$EHO_PORT"
    local attempts="${HEALTH_ATTEMPTS:-15}"
    local i
    for ((i = 1; i <= attempts; i++)); do
        if curl -fsS --max-time 5 "$url/healthz" 2>/dev/null; then
            echo
            curl -fsS --max-time 5 "$url/readyz" 2>/dev/null || true
            echo
            return 0
        fi
        sleep 2
    done
    echo "docker: $url/healthz did not become ready" >&2
    return 1
}

case "${1:-}" in
    up)
        require_docker
        require_env
        shift || true
        build=""
        for arg in "$@"; do
            case "$arg" in
                --build) build="--build" ;;
                *) die "unknown option for 'up': $arg" ;;
            esac
        done
        EHO_PORT="$EHO_PORT" compose up -d $build
        show_health
        ;;
    stop)
        require_docker
        compose stop
        ;;
    down)
        require_docker
        compose down
        ;;
    restart)
        require_docker
        require_env
        compose stop
        EHO_PORT="$EHO_PORT" compose up -d
        show_health
        ;;
    ps|status)
        require_docker
        compose ps
        ;;
    logs)
        require_docker
        shift || true
        compose logs "$@"
        ;;
    health)
        show_health
        ;;
    shell)
        require_docker
        compose exec eho-center sh
        ;;
    db)
        ls -la "$ROOT_DIR/db" 2>/dev/null || die "no local db directory; run 'scripts/docker.sh up' first"
        ;;
    ""|-h|--help|help)
        awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "${BASH_SOURCE[0]}"
        ;;
    *)
        die "unknown command '$1'; run 'scripts/docker.sh help'"
        ;;
esac
