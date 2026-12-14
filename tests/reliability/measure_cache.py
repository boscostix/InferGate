"""Measure cache benefit using the reliability runner's isolated infrastructure."""

import contextlib
import json
import os
import platform
import secrets
import statistics
import subprocess
import tempfile
import threading
import time
from pathlib import Path

from run import (
    BASE_ENV,
    ROOT,
    ThreadingHTTPServer,
    Upstream,
    api,
    dependency,
    execute,
    http,
    port,
    wait_for,
)


def main():
    output = Path(
        os.environ.get(
            "INFERGATE_CACHE_BENCH_OUTPUT", str(ROOT / "tmp/cache-measurement.json")
        )
    )
    with tempfile.TemporaryDirectory() as temporary:
        work = Path(temporary)
        binary = work / "gateway"
        subprocess.run(
            ["go", "build", "-trimpath", "-o", str(binary), "./cmd/gateway"],
            cwd=ROOT,
            check=True,
        )
        password, admin = secrets.token_hex(24), secrets.token_hex(32)
        with (
            dependency("redis:7.4-alpine", 6379) as (_, redis_address),
            dependency("postgres:17-alpine", 5432, POSTGRES_PASSWORD=password) as (
                postgres,
                pg_address,
            ),
            contextlib.ExitStack() as cleanup,
        ):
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
            upstream = ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
            Upstream.mode = "slow"
            Upstream.calls = 0
            upstream.daemon_threads = True
            cleanup.callback(upstream.server_close)
            cleanup.callback(upstream.shutdown)
            threading.Thread(target=upstream.serve_forever, daemon=True).start()
            config = {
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
                "telemetry": {"log_level": "info"},
                "limits": {"max_request_body_bytes": 1048576, "max_output_tokens": 32},
                "providers": [
                    {
                        "id": "mock",
                        "type": "mock",
                        "base_url": f"http://127.0.0.1:{upstream.server_port}",
                        "enabled": True,
                        "weight": 1,
                        "max_concurrency": 8,
                    }
                ],
                "models": [
                    {
                        "alias": "auto",
                        "endpoints": [
                            {"provider": "mock", "model": "controlled-model"}
                        ],
                    }
                ],
                "routing": {"health_check_interval": "0s"},
                "cache": {"enabled": True, "ttl": "5m"},
            }
            config_file = work / "config.json"
            config_file.write_text(json.dumps(config))
            address = f"127.0.0.1:{port()}"
            log = cleanup.enter_context(open(work / "gateway.log", "w"))
            process = subprocess.Popen(
                [str(binary)],
                env=dict(
                    BASE_ENV,
                    INFERGATE_SERVER_PORT=address.split(":")[1],
                    INFERGATE_CONFIG=str(config_file),
                    DATABASE_URL=f"postgres://postgres:{password}@{pg_address}/postgres?sslmode=disable",
                    INFERGATE_TENANCY_ENABLED="true",
                    INFERGATE_ADMIN_KEY=admin,
                    INFERGATE_REDIS_ADDRESS=redis_address,
                ),
                stdout=log,
                stderr=log,
            )

            def stop():
                process.terminate()
                process.wait(timeout=10)

            cleanup.callback(stop)
            wait_for(
                lambda: api(address, "/healthz", "")[0] == 200, "Gateway never ready"
            )
            status, tenant = api(
                address,
                "/admin/v1/tenants",
                admin,
                {
                    "name": "cache-measurement",
                    "allowed_models": ["auto"],
                    "requests_per_minute": 10000,
                    "tokens_per_minute": 100000,
                },
            )
            assert status == 201
            status, credential = api(
                address, f"/admin/v1/tenants/{tenant['id']}/keys", admin, {}
            )
            assert status == 201
            payload = json.dumps(
                {
                    "model": "auto",
                    "messages": [{"role": "user", "content": "x"}],
                    "max_tokens": 1,
                },
                separators=(",", ":"),
            )

            def sample(allow):
                connection = http.client.HTTPConnection(address, timeout=5)
                headers = {
                    "Content-Type": "application/json",
                    "Authorization": "Bearer " + credential["key"],
                }
                headers["X-InferGate-Cache"] = "allow" if allow else "bypass"
                started = time.perf_counter()
                connection.request("POST", "/v1/chat/completions", payload, headers)
                response = connection.getresponse()
                result = json.loads(response.read())
                elapsed = time.perf_counter() - started
                cache = response.getheader("X-InferGate-Cache")
                connection.close()
                assert (
                    response.status == 200
                    and result["choices"][0]["finish_reason"] == "stop"
                )
                return {"duration_ms": elapsed * 1000, "cache": cache}

            start = time.monotonic()
            sample(False)
            sample(True)
            warmup = time.monotonic() - start
            rounds = []
            for repeat in range(3):
                result = {"repeat": repeat + 1, "modes": {}}
                for mode in ("bypass", "allow"):
                    before = Upstream.calls
                    started = time.monotonic()
                    observations = [sample(mode == "allow") for _ in range(30)]
                    elapsed = time.monotonic() - started
                    values = sorted(x["duration_ms"] for x in observations)
                    assert all(
                        x["cache"] == ("hit" if mode == "allow" else "bypass")
                        for x in observations
                    )
                    calls = Upstream.calls - before
                    assert calls == (0 if mode == "allow" else 30)
                    result["modes"][mode] = {
                        "attempted": 30,
                        "completed": 30,
                        "errors": 0,
                        "rejections": 0,
                        "duration_seconds": elapsed,
                        "provider_calls": calls,
                        "median_ms": statistics.median(values),
                        "p95_ms": values[28],
                        "samples": observations,
                    }
                rounds.append(result)
            usage = api(address, "/admin/v1/usage?tenant_id=" + tenant["id"], admin)[1][
                "data"
            ][0]
            assert (
                usage["requests"] == 182
                and usage["provider_attempts"] == 92
                and usage["cache_hits"] == 90
            )
            report = {
                "commit": execute("git", "rev-parse", "HEAD"),
                "os": platform.platform(),
                "cpu": execute("sysctl", "-n", "machdep.cpu.brand_string")
                if platform.system() == "Darwin"
                else platform.processor(),
                "cores": os.cpu_count(),
                "memory_bytes": execute("sysctl", "-n", "hw.memsize")
                if platform.system() == "Darwin"
                else None,
                "go": execute("go", "version"),
                "gateway_replicas": 1,
                "concurrency": 1,
                "arrival": "closed loop serial, new HTTP connection per call",
                "payload_bytes": len(payload),
                "streaming": False,
                "warmup_calls": 2,
                "warmup_seconds": warmup,
                "upstream_latency_seconds": 0.18,
                "upstream_tokens": 2,
                "middleware": [
                    "tenant authentication",
                    "quotas",
                    "PostgreSQL accounting",
                    "metrics",
                    "exact cache",
                ],
                "redis_image": "redis:7.4-alpine",
                "postgres_image": "postgres:17-alpine",
                "database_settings": "default server settings, fresh ephemeral storage, loopback published ports",
                "rounds": rounds,
                "usage": usage,
            }
            output.parent.mkdir(parents=True, exist_ok=True)
            output.write_text(json.dumps(report, indent=2) + "\n")
            print(
                json.dumps(
                    {
                        "output": str(output),
                        "rounds": [
                            {
                                m: {k: v for k, v in d.items() if k != "samples"}
                                for m, d in r["modes"].items()
                            }
                            for r in rounds
                        ],
                    },
                    indent=2,
                )
            )


if __name__ == "__main__":
    main()
