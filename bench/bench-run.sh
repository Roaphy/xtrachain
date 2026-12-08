#!/bin/bash
# Compare the Perl and Go builds on one host, with one config and one state.
#
# Usage: bench/bench-run.sh [WORKDIR]
#
# WORKDIR must already hold a config (xtrabackup.json), a backup root, and the
# UI password Xtra-Bench-2026 in the state directory. The numbers measure the
# manager: xtrabackup is replaced by t/mock/xtrabackup, and a real backup run is
# I/O-bound, so this does not predict backup throughput.
set -u

WORK=${1:-/tmp/bench}
cd "$WORK" || exit 1

PERL_CMD=(perl -Iperl/lib perl/bin/xtrachain -c xtrabackup.json)
GO_CMD=(./xtrachain-go -c xtrabackup.json)

millis() { echo $(( $(date +%s%N) / 1000000 )); }

run_many() { # $1 = count, rest = command
    local count=$1
    shift
    local start end
    start=$(millis)
    for _ in $(seq "$count"); do
        "$@" >/dev/null 2>&1
    done
    end=$(millis)
    echo $((end - start))
}

wait_port() {
    local port=$1
    for _ in $(seq 1 100); do
        if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
            exec 3<&-
            exec 3>&-
            return 0
        fi
        sleep 0.1
    done
    return 1
}

echo "== startup (--version, 200 runs) =="
echo "perl_total_ms $(run_many 200 "${PERL_CMD[@]}" --version)"
echo "go_total_ms $(run_many 200 "${GO_CMD[@]}" --version)"

echo "== status with 200 backups (20 runs) =="
echo "perl_total_ms $(run_many 20 "${PERL_CMD[@]}" status)"
echo "go_total_ms $(run_many 20 "${GO_CMD[@]}" status)"

echo "== footprint =="
echo "go_binary_bytes $(stat -c %s ./xtrachain-go)"
echo "perl_tree_kib $(du -sk perl/lib perl/bin | awk '{sum += $1} END {print sum}')"

echo "== perl server =="
"${PERL_CMD[@]}" gui --port 18766 --no-schedule > "$WORK/perl-server.log" 2>&1 &
PERL_PID=$!
if wait_port 18766; then
    sleep 1
    echo "perl_idle_rss_kib $(ps -o rss= -p "$PERL_PID" | tr -d ' ')"
    python3 "$(dirname "$0")/bench.py" 18766 150 8 60
    echo "perl_load_rss_kib $(ps -o rss= -p "$PERL_PID" | tr -d ' ')"
else
    echo "perl server did not start"
    tail -5 "$WORK/perl-server.log"
fi
kill "$PERL_PID" 2>/dev/null
wait "$PERL_PID" 2>/dev/null

echo "== go server =="
"${GO_CMD[@]}" gui --port 18767 --no-schedule > "$WORK/go-server.log" 2>&1 &
GO_PID=$!
if wait_port 18767; then
    sleep 1
    echo "go_idle_rss_kib $(ps -o rss= -p "$GO_PID" | tr -d ' ')"
    python3 "$(dirname "$0")/bench.py" 18767 150 8 60
    echo "go_load_rss_kib $(ps -o rss= -p "$GO_PID" | tr -d ' ')"
else
    echo "go server did not start"
    tail -5 "$WORK/go-server.log"
fi
kill "$GO_PID" 2>/dev/null
wait "$GO_PID" 2>/dev/null

echo "== done =="
