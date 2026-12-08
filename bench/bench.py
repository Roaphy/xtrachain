#!/usr/bin/env python3
"""Load one xtrachain UI with a fixed request mix and print the numbers.

Usage: bench.py PORT SEQUENTIAL CONCURRENCY PER_THREAD

A client opens a new connection per request, which is what the Perl server
expects (it answers Connection: close), so both versions pay the same cost.
"""

import base64
import http.client
import json
import statistics
import sys
import threading
import time

PORT = int(sys.argv[1])
SEQUENTIAL = int(sys.argv[2])
CONCURRENCY = int(sys.argv[3])
PER_THREAD = int(sys.argv[4])

AUTH = "Basic " + base64.b64encode(b"admin:Xtra-Bench-2026").decode()
LOGIN_BODY = '{"user":"admin","password":"definitely-wrong"}'
LOGIN_HEADERS = {
    "X-Requested-With": "xtrachain",
    "Origin": "http://127.0.0.1:%d" % PORT,
    "Content-Type": "application/json",
}


def state_once():
    started = time.perf_counter()
    conn = http.client.HTTPConnection("127.0.0.1", PORT, timeout=60)
    try:
        conn.request("GET", "/api/state", headers={"Authorization": AUTH})
        response = conn.getresponse()
        body = response.read()
        return (time.perf_counter() - started) * 1000.0, response.status, len(body)
    finally:
        conn.close()


def login_once():
    started = time.perf_counter()
    conn = http.client.HTTPConnection("127.0.0.1", PORT, timeout=60)
    try:
        conn.request("POST", "/login", body=LOGIN_BODY, headers=LOGIN_HEADERS)
        response = conn.getresponse()
        response.read()
        return (time.perf_counter() - started) * 1000.0, response.status
    finally:
        conn.close()


def percentile(values, fraction):
    ordered = sorted(values)
    if not ordered:
        return 0.0
    index = min(len(ordered) - 1, int(round(fraction * (len(ordered) - 1))))
    return ordered[index]


result = {}

# Warm up the caches (auth, xtrabackup --version), so the numbers measure work.
latency, status, size = state_once()
result["state_status"] = status
result["state_bytes"] = size

latencies = []
for _ in range(SEQUENTIAL):
    milliseconds, status, _ = state_once()
    latencies.append(milliseconds)
    if status != 200:
        result.setdefault("bad_status", []).append(status)

result["seq_mean_ms"] = round(statistics.mean(latencies), 2)
result["seq_p50_ms"] = round(percentile(latencies, 0.50), 2)
result["seq_p95_ms"] = round(percentile(latencies, 0.95), 2)
result["seq_max_ms"] = round(max(latencies), 2)

thread_latencies = []
thread_errors = []
lock = threading.Lock()


def worker():
    local = []
    errors = 0
    for _ in range(PER_THREAD):
        milliseconds, status, _ = state_once()
        local.append(milliseconds)
        if status != 200:
            errors += 1
    with lock:
        thread_latencies.extend(local)
        thread_errors.append(errors)


started = time.perf_counter()
threads = [threading.Thread(target=worker) for _ in range(CONCURRENCY)]
for thread in threads:
    thread.start()
for thread in threads:
    thread.join()
elapsed = time.perf_counter() - started

requests = CONCURRENCY * PER_THREAD
result["conc_requests"] = requests
result["conc_seconds"] = round(elapsed, 3)
result["conc_rps"] = round(requests / elapsed, 1)
result["conc_mean_ms"] = round(statistics.mean(thread_latencies), 2)
result["conc_p95_ms"] = round(percentile(thread_latencies, 0.95), 2)
result["conc_errors"] = sum(thread_errors)

# A wrong password is never cached, so this is the cost of one PBKDF2 check.
logins = []
for _ in range(10):
    milliseconds, status = login_once()
    logins.append(milliseconds)
    if status not in (401, 200):
        result.setdefault("login_status", []).append(status)
result["login_mean_ms"] = round(statistics.mean(logins), 2)

print(json.dumps(result))
