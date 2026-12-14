#!/usr/bin/env python3
"""Measure shared quotas and exact cache with disposable Redis/PostgreSQL."""

import importlib.util
import contextlib
import json
import os
import secrets
import subprocess
import time
import urllib.request
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "runner", Path(__file__).with_name("run-benchmarks.py")
)
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)


@contextlib.contextmanager
def dependency(image, port, **values):
    args = ["docker", "run", "-d", "--rm", "-p", f"127.0.0.1::{port}"]
    for key in values:
        args.extend(["-e", key])
    identity = runner.command(*args, image, env=dict(runner.ENV, **values))
    try:
        address = runner.command("docker", "port", identity, f"{port}/tcp")
        yield address, identity
    finally:
        runner.command("docker", "stop", identity)


def post(port, path, key, data):
    request = urllib.request.Request(
        f"http://127.0.0.1:{port}{path}",
        data=json.dumps(data).encode(),
        headers={"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(request, timeout=10) as response:
        return json.load(response)


def run(folder):
    folder.mkdir(parents=True, exist_ok=False)
    report = runner.metadata()
    password = secrets.token_hex(24)
    with (
        dependency("redis:7.4-alpine", 6379) as (redis, _),
        dependency("postgres:17.6-alpine", 5432, POSTGRES_PASSWORD=password) as (
            postgres,
            identity,
        ),
    ):
        for _ in range(100):
            ready = subprocess.run(
                ["docker", "exec", identity, "pg_isready", "-U", "postgres"],
                stdout=subprocess.DEVNULL,
            )
            if ready.returncode == 0:
                break
            time.sleep(0.1)
        lab = runner.Lab(folder)
        records = []
        try:
            upstream = lab.mock(tokens=1)
            for repeat in range(3):
                tenant = secrets.token_hex(12)
                endpoints = [
                    lab.gateway(
                        [(upstream, 100)], redis=redis, quota=(10, 20), tenant=tenant
                    )[0]
                    for _ in range(2)
                ]
                result = runner.run_load(endpoints, duration=1, concurrency=40)
                assert result["completed"] == 10, result
                assert result["failed_or_rejected"] == result["statuses"].get(
                    "429", 0
                ), result
                records.append(
                    dict(
                        scenario="shared_quotas",
                        repeat=repeat,
                        replicas=2,
                        rpm=10,
                        tpm=20,
                        result=result,
                    )
                )
            lab.close()
            upstream = lab.mock(tokens=4, latency=100, rate=80)
            port = runner.free_port()
            admin = secrets.token_hex(32)
            # Generate the normal config through Lab, then restart in tenant mode.
            original, process, config = lab.gateway([(upstream, 100)], redis=redis)
            process.terminate()
            process.wait(10)
            config["server"]["port"] = port
            path = folder / "tenant-gateway.json"
            path.write_text(json.dumps(config))
            process = lab.start(
                "gateway",
                {
                    "INFERGATE_CONFIG": str(path),
                    "INFERGATE_TENANCY_ENABLED": "true",
                    "DATABASE_URL": f"postgres://postgres:{password}@{postgres}/postgres?sslmode=disable",
                    "INFERGATE_ADMIN_KEY": admin,
                    "INFERGATE_CACHE_ENABLED": "true",
                },
            )
            lab.ready(port, process)
            tenant = post(
                port,
                "/admin/v1/tenants",
                admin,
                {
                    "name": "cache measurement",
                    "allowed_models": ["auto"],
                    "requests_per_minute": 1000000,
                    "tokens_per_minute": 1000000000,
                },
            )
            credential = post(port, f"/admin/v1/tenants/{tenant['id']}/keys", admin, {})
            os.environ["INFERGATE_BENCH_KEY"] = credential["key"]
            for cache in [False, True]:
                args, payload = runner.load([port], duration=2, concurrency=8, tokens=8)
                if cache:
                    args.append("-cache")
                warmup = json.loads(runner.command(*args))
                for repeat in range(3):
                    args, payload = runner.load(
                        [port], duration=5, concurrency=16, tokens=8
                    )
                    if cache:
                        args.append("-cache")
                    _, before = runner.sample(port)
                    result = json.loads(runner.command(*args))
                    _, after = runner.sample(port)
                    records.append(
                        dict(
                            scenario="cache",
                            cache=cache,
                            repeat=repeat,
                            warmup=warmup,
                            result=result,
                            metrics_before=before,
                            metrics_after=after,
                            payload_bytes=len(payload),
                        )
                    )
            request = urllib.request.Request(
                f"http://127.0.0.1:{port}/admin/v1/usage",
                headers={"Authorization": f"Bearer {admin}"},
            )
            with urllib.request.urlopen(request, timeout=5) as response:
                report["usage"] = json.load(response)
            report.update(
                redis="Redis 7.4-alpine, default, standalone, no persistence; unique tenant per repeat",
                postgres="PostgreSQL17.6-alpine, default, fresh database",
                results=records,
                streaming=False,
                authentication="PostgreSQL tenant for cache, shared namespace without key for quota",
                mocks=lab.mocks,
            )
            runner.write(folder / "report.json", report)
        finally:
            os.environ.pop("INFERGATE_BENCH_KEY", None)
            lab.close()


if __name__ == "__main__":
    import argparse

    parser = argparse.ArgumentParser()
    parser.add_argument("--output", required=True, type=Path)
    options = parser.parse_args()
    os.chdir(runner.ROOT)
    run(options.output.resolve())
