"""Exercise dependency outages and replica loss using real processes and stores."""

import concurrent.futures
import contextlib
import http.client
import json
import os
import secrets
import socket
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
BASE_ENV = {
    k: v
    for k, v in os.environ.items()
    if not k.startswith("INFERGATE_") and k not in ("DATABASE_URL", "PGPASSWORD")
}


def execute(*args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


def port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


@contextlib.contextmanager
def dependency(image, internal, **environment):
    args = ["docker", "run", "--rm", "-d", "-p", f"127.0.0.1::{internal}"]
    for key in environment:
        args += ["-e", key]
    identifier = execute(*args, image, env=dict(BASE_ENV, **environment))
    try:
        yield identifier, execute("docker", "port", identifier, f"{internal}/tcp")
    finally:
        subprocess.run(
            ["docker", "unpause", identifier],
            check=False,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        subprocess.run(
            ["docker", "stop", identifier], check=True, stdout=subprocess.DEVNULL
        )


class Upstream(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    mode = "success"
    calls = 0
    lock = threading.Lock()

    def log_message(self, *_):
        pass

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        with self.lock:
            type(self).calls += 1
            mode = self.mode
        if mode in ("500", "429"):
            self.send_response(int(mode))
            if mode == "429":
                self.send_header("Retry-After", "1")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if mode == "slow":
            time.sleep(0.18)
        result = {
            "model": request["model"],
            "choices": [
                {
                    "index": 0,
                    "message": {"role": "assistant", "content": "x"},
                    "finish_reason": "stop",
                }
            ],
            "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
        }
        data = json.dumps(result).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass


def api(address, path, key, body=None):
    connection = http.client.HTTPConnection(address, timeout=5)
    try:
        connection.request(
            "POST" if body is not None else "GET",
            path,
            None if body is None else json.dumps(body),
            {"Content-Type": "application/json", "Authorization": "Bearer " + key},
        )
        response = connection.getresponse()
        data = response.read()
        return response.status, json.loads(data) if data else None
    finally:
        connection.close()


def wait_for(check, message):
    for _ in range(100):
        try:
            if check():
                return
        except (OSError, subprocess.CalledProcessError):
            pass
        time.sleep(0.1)
    raise AssertionError(message)


def run():
    with tempfile.TemporaryDirectory(prefix="infergate-reliability-") as temporary:
        work = Path(temporary)
        binary = work / "gateway"
        subprocess.run(
            ["go", "build", "-race", "-o", str(binary), "./cmd/gateway"],
            cwd=ROOT,
            check=True,
        )
        password = secrets.token_hex(24)
        admin = secrets.token_hex(32)
        with (
            dependency("redis:7.4-alpine", 6379) as (redis, redis_address),
            dependency("postgres:17-alpine", 5432, POSTGRES_PASSWORD=password) as (
                postgres,
                pg_address,
            ),
            contextlib.ExitStack() as cleanup,
        ):
            wait_for(
                lambda: execute("docker", "exec", redis, "redis-cli", "ping") == "PONG",
                "Redis never ready",
            )
            wait_for(
                lambda: (
                    subprocess.run(
                        ["docker", "exec", postgres, "pg_isready", "-U", "postgres"],
                        check=False,
                        stdout=subprocess.DEVNULL,
                    ).returncode
                    == 0
                ),
                "PostgreSQL never ready",
            )
            upstreams = []
            for name in ("primary", "backup"):
                handler = type(name, (Upstream,), {"mode": "success", "calls": 0})
                server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
                server.daemon_threads = True
                cleanup.callback(server.server_close)
                cleanup.callback(server.shutdown)
                threading.Thread(target=server.serve_forever, daemon=True).start()
                upstreams.append((server, handler))
            providers = [
                {
                    "id": name,
                    "type": "mock",
                    "base_url": f"http://127.0.0.1:{server.server_port}",
                    "enabled": True,
                    "weight": 1,
                    "max_concurrency": 8,
                }
                for name, (server, _) in zip(("primary", "backup"), upstreams)
            ]
            config = {
                "telemetry": {"log_level": "info"},
                "server": {
                    "host": "127.0.0.1",
                    "port": 8080,
                    "request_timeout": "3s",
                    "write_timeout": "500ms",
                    "shutdown_timeout": "2s",
                    "max_concurrent_requests": 8,
                    "max_queue_size": 4,
                    "queue_timeout": "100ms",
                },
                "limits": {"max_request_body_bytes": 1048576, "max_output_tokens": 32},
                "providers": providers,
                "models": [
                    {
                        "alias": "auto",
                        "endpoints": [
                            {"provider": p["id"], "model": p["id"]} for p in providers
                        ],
                    }
                ],
                "routing": {
                    "default_strategy": "round_robin",
                    "health_check_interval": "0s",
                    "unavailable_duration": "100ms",
                },
                "resilience": {"initial_backoff": "1ms"},
            }
            config_file = work / "gateway.json"
            config_file.write_text(json.dumps(config))
            processes = []

            def start_gateway():
                address = f"127.0.0.1:{port()}"
                log = cleanup.enter_context(open(work / f"{len(processes)}.log", "w"))
                env = dict(
                    BASE_ENV,
                    INFERGATE_SERVER_PORT=address.split(":")[1],
                    INFERGATE_CONFIG=str(config_file),
                    INFERGATE_TENANCY_ENABLED="true",
                    INFERGATE_ADMIN_KEY=admin,
                    DATABASE_URL=f"postgres://postgres:{password}@{pg_address}/postgres?sslmode=disable",
                    INFERGATE_REDIS_ADDRESS=redis_address,
                    INFERGATE_REDIS_TIMEOUT="200ms",
                )
                process = subprocess.Popen(
                    [str(binary)], env=env, cwd=ROOT, stdout=log, stderr=log
                )
                processes.append(process)

                def stop():
                    if process.poll() is None:
                        process.terminate()
                        process.wait(timeout=10)

                cleanup.callback(stop)
                wait_for(
                    lambda: (
                        process.poll() is None
                        and api(address, "/healthz", "")[0] == 200
                    ),
                    "Gateway never ready",
                )
                return address, process

            first, process = start_gateway()
            second, _ = start_gateway()
            status, tenant = api(
                first,
                "/admin/v1/tenants",
                admin,
                {
                    "name": "reliability",
                    "allowed_models": ["auto"],
                    "requests_per_minute": 100000,
                    "tokens_per_minute": 1000000,
                },
            )
            assert status == 201
            status, credential = api(
                first, f"/admin/v1/tenants/{tenant['id']}/keys", admin, {}
            )
            assert status == 201
            key = credential["key"]
            body = {
                "model": "auto",
                "messages": [{"role": "user", "content": "x"}],
                "max_tokens": 1,
            }
            complete = lambda address: api(address, "/v1/chat/completions", key, body)
            assert complete(first)[0] == 200 and complete(second)[0] == 200
            subprocess.run(
                [
                    "go",
                    "test",
                    "-race",
                    "-count=1",
                    "./internal/ratelimit",
                    "-run",
                    "Test(ConcurrentBuckets|AtomicDebitsAndDuplicateRefund|UnknownAndExpiredReservations)$",
                ],
                cwd=ROOT,
                env=dict(BASE_ENV, INFERGATE_TEST_REDIS_ADDRESS=redis_address),
                check=True,
            )
            # Real process termination proves the surviving replica continues to authenticate and serve.
            process.terminate()
            process.wait(timeout=10)
            with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
                results = list(pool.map(lambda _: complete(second)[0], range(24)))
            assert results == [200] * 24
            print(
                "PASS gateway replica termination: 24/24 survivor completions",
                flush=True,
            )
            for identifier, category in (
                (redis, "quota_unavailable"),
                (postgres, "storage_unavailable"),
            ):
                before = sum(handler.calls for _, handler in upstreams)
                subprocess.run(
                    ["docker", "pause", identifier],
                    check=True,
                    stdout=subprocess.DEVNULL,
                )
                try:
                    status, result = complete(second)
                    assert status == 503 and result["error"]["type"] == category, (
                        status,
                        result,
                    )
                    assert sum(handler.calls for _, handler in upstreams) == before
                finally:
                    subprocess.run(
                        ["docker", "unpause", identifier],
                        check=True,
                        stdout=subprocess.DEVNULL,
                    )
                wait_for(
                    lambda: complete(second)[0] == 200, "Dependency recovery failed"
                )
                print(
                    f"PASS {category}: zero upstream calls during dependency outage, recovery successful",
                    flush=True,
                )
            # Explicit failure responses must fail over without replaying the primary.
            for mode in ("500", "429"):
                server, handler = upstreams[0]
                handler.mode = mode
                before = handler.calls
                results = [complete(second) for _ in range(4)]
                assert all(status == 200 for status, _ in results)
                assert any(result["model"] == "backup" for _, result in results)
                if mode == "429":
                    assert handler.calls - before <= 1
                handler.mode = "success"
                time.sleep(0.12 if mode == "500" else 1.05)
                print(
                    f"PASS upstream {mode}: compatible failover and provider suppression",
                    flush=True,
                )
            # Each performance direction receives the same exploration budget.
            config["routing"].update(
                default_strategy="latency_aware",
                ewma_alpha=1,
                exploration_interval=4,
                default_latency="1ms",
            )
            config_file.write_text(json.dumps(config))
            adaptive, _ = start_gateway()
            connection = http.client.HTTPConnection(adaptive, timeout=5)
            connection.request(
                "PATCH",
                f"/admin/v1/tenants/{tenant['id']}",
                json.dumps({"routing_policy": "latency_aware"}),
                {
                    "Content-Type": "application/json",
                    "Authorization": "Bearer " + admin,
                },
            )
            response = connection.getresponse()
            response.read()
            assert response.status == 200
            connection.close()
            for slower, faster in ((0, 1), (1, 0)):
                for i, (_, handler) in enumerate(upstreams):
                    handler.mode = "slow" if i == slower else "success"
                observed = [complete(adaptive) for _ in range(40)]
                assert all(status == 200 for status, _ in observed)
                fast_name = providers[faster]["id"]
                preferred = sum(
                    result["model"] == fast_name for _, result in observed[-24:]
                )
                assert preferred >= 16, (fast_name, preferred)
            print(
                "PASS latency reversal: traffic shifts to each newly faster provider",
                flush=True,
            )
            for _, handler in upstreams:
                handler.mode = "success"
            # A response exceeding the budget must time out and open the circuit.
            config["models"][0]["endpoints"] = config["models"][0]["endpoints"][:1]
            config["server"]["request_timeout"] = "70ms"
            config["resilience"]["circuit_breaker"] = {
                "failure_threshold": 1,
                "cooldown": "5s",
            }
            config_file.write_text(json.dumps(config))
            timed, _ = start_gateway()
            upstreams[0][1].mode = "slow"
            assert complete(timed)[0] == 504
            before = upstreams[0][1].calls
            assert complete(timed)[0] == 503
            assert upstreams[0][1].calls == before
            upstreams[0][1].mode = "success"
            print(
                "PASS provider timeout: original deadline and open-circuit exclusion",
                flush=True,
            )
            # Closing a live listener is distinct from returning an HTTP error.
            upstreams[0][0].shutdown()
            upstreams[0][0].server_close()
            assert all(complete(second)[0] == 200 for _ in range(4))
            print(
                "PASS unreachable provider: survivor handles new requests", flush=True
            )
        for path in work.glob("*.log"):
            text = path.read_text()
            assert "DATA RACE" not in text
            assert key not in text and admin not in text and password not in text
        print("PASS race-enabled process logs exclude credentials", flush=True)


if __name__ == "__main__":
    run()
