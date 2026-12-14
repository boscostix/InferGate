#!/usr/bin/env python3
"""Run isolated native gateways and mocks, recording reproducible JSON artifacts."""

import argparse
import hashlib
import json
import os
import platform
import secrets
import socket
import subprocess
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ENV = {
    k: v
    for k, v in os.environ.items()
    if not k.startswith(("INFERGATE_", "OTEL_"))
    and k not in ("DATABASE_URL", "PGPASSWORD")
}


def command(*args, **kw):
    return subprocess.check_output(args, text=True, **kw).strip()


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def fetch(url):
    return urllib.request.urlopen(url, timeout=3).read().decode()


class Lab:
    def __init__(self, folder):
        self.folder = folder
        self.processes = []
        self.files = []
        self.mocks = []
        self.mock_processes = {}

    def start(self, binary, settings):
        log = open(self.folder / f"process-{len(self.processes)}.log", "w")
        p = subprocess.Popen(
            [str(ROOT / "bin" / binary)],
            env=dict(ENV, **settings),
            stdout=log,
            stderr=subprocess.STDOUT,
        )
        self.processes.append(p)
        self.files.append(log)
        return p

    def ready(self, port, p):
        for _ in range(200):
            if p.poll() is not None:
                raise RuntimeError("service exited, inspect process logs")
            try:
                fetch(f"http://127.0.0.1:{port}/healthz")
                return
            except OSError:
                time.sleep(0.05)
        raise RuntimeError("service did not become ready")

    def mock(self, latency=0, rate=10000, tokens=1, failure=0, seed=42):
        port = free_port()
        cfg = {
            "mock": {
                "seed": seed,
                "latency_ms": 0,
                "time_to_first_token_ms": latency,
                "tokens_per_second": rate,
                "output_tokens": tokens,
                "failure_probability": failure,
                "rate_limit_probability": 0,
                "unavailable_probability": 0,
                "timeout_probability": 0,
                "timeout_ms": 1000,
                "disconnect_probability": 0,
                "slow_probability": 0,
                "slow_tokens_per_second": 1,
            }
        }
        path = self.folder / f"mock-{port}.json"
        path.write_text(json.dumps(cfg))
        p = self.start(
            "mock-provider",
            {
                "INFERGATE_MOCK_ADDR": f"127.0.0.1:{port}",
                "INFERGATE_MOCK_CONFIG": str(path),
            },
        )
        self.ready(port, p)
        self.mocks.append((port, cfg))
        self.mock_processes[port] = (p, path)
        return port

    def change_mock(self, port, latency):
        old, path = self.mock_processes[port]
        old.terminate()
        old.wait(10)
        cfg = json.loads(path.read_text())
        cfg["mock"]["time_to_first_token_ms"] = latency
        path.write_text(json.dumps(cfg))
        p = self.start(
            "mock-provider",
            {
                "INFERGATE_MOCK_ADDR": f"127.0.0.1:{port}",
                "INFERGATE_MOCK_CONFIG": str(path),
            },
        )
        self.ready(port, p)
        self.mock_processes[port] = (p, path)
        return cfg

    def gateway(
        self,
        providers,
        policy="adaptive",
        redis=None,
        quota=(1000000, 1000000000),
        tenant=None,
    ):
        port = free_port()
        cfg = {
            "server": {
                "host": "127.0.0.1",
                "port": port,
                "request_timeout": "15s",
                "shutdown_timeout": "5s",
                "write_timeout": "1s",
                "max_concurrent_requests": 2000,
                "max_queue_size": 100,
                "queue_timeout": "1s",
            },
            "telemetry": {"log_level": "error", "prometheus_enabled": True},
            "limits": {"max_request_body_bytes": 1048576, "max_output_tokens": 64},
            "providers": [],
            "models": [{"alias": "auto", "endpoints": []}],
            "routing": {
                "default_strategy": policy,
                "health_check_interval": "0s",
                "exploration_interval": 10,
            },
        }
        for i, (endpoint, capacity) in enumerate(providers):
            id = f"mock-{i}"
            cfg["providers"].append(
                {
                    "id": id,
                    "type": "mock",
                    "base_url": f"http://127.0.0.1:{endpoint}",
                    "enabled": True,
                    "weight": [5, 3, 2][i % 3],
                    "max_concurrency": capacity,
                    "estimated_cost": i + 1,
                    "input_microusd_per_million": 1000000 * (i + 1),
                    "output_microusd_per_million": 2000000 * (i + 1),
                }
            )
            cfg["models"][0]["endpoints"].append(
                {"provider": id, "model": f"model-{i}"}
            )
        if redis:
            cfg.update(
                redis={"address": redis, "timeout": "2s"},
                rate_limiting={
                    "enabled": True,
                    "tenant_id": tenant or secrets.token_hex(12),
                    "default_rpm": quota[0],
                    "default_tpm": quota[1],
                    "fail_closed": True,
                },
            )
        path = self.folder / f"gateway-{port}.json"
        path.write_text(json.dumps(cfg))
        p = self.start("gateway", {"INFERGATE_CONFIG": str(path)})
        self.ready(port, p)
        return port, p, cfg

    def close(self):
        for p in self.processes:
            if p.poll() is None:
                p.terminate()
        for p in self.processes:
            try:
                p.wait(10)
            except subprocess.TimeoutExpired:
                p.kill()
                p.wait()
        for f in self.files:
            f.close()


def metadata():
    def safe(*args):
        try:
            return command(*args)
        except (OSError, subprocess.CalledProcessError):
            return "unavailable"

    return {
        "commit": safe("git", "rev-parse", "HEAD"),
        "binary_sha256": {
            name: hashlib.sha256((ROOT / "bin" / name).read_bytes()).hexdigest()
            for name in ("gateway", "mock-provider", "benchload")
        },
        "cpu": safe("sysctl", "-n", "machdep.cpu.brand_string"),
        "cores": os.cpu_count(),
        "memory_bytes": safe("sysctl", "-n", "hw.memsize"),
        "available_memory": safe("vm_stat"),
        "os": platform.platform(),
        "go": safe("go", "version"),
        "docker": safe("docker", "version", "--format", "{{.Server.Version}}"),
        "timestamp_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "postgres": "disabled",
        "redis": "disabled",
        "middleware": "validation, routing, concurrency, retries, metrics; error-level logs; no tracing or cache unless stated",
    }


def load(urls, duration=5, concurrency=16, rate=0, stream=False, tokens=1):
    payload = json.dumps(
        {
            "model": "auto",
            "messages": [{"role": "user", "content": "x"}],
            "max_tokens": tokens,
            "stream": stream,
        },
        separators=(",", ":"),
    )
    args = [
        str(ROOT / "bin/benchload"),
        "-urls",
        ",".join(f"http://127.0.0.1:{p}/v1/chat/completions" for p in urls),
        "-duration",
        f"{duration}s",
        "-concurrency",
        str(concurrency),
        "-rate",
        str(rate),
        "-payload",
        payload,
    ]
    return args, payload


def run_load(urls, **kw):
    args, payload = load(urls, **kw)
    observations = []
    before = {}
    for port in urls:
        try:
            _, before[str(port)] = sample(port)
        except OSError:
            pass
    job = subprocess.Popen(
        args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True
    )
    while job.poll() is None:
        for port in urls:
            try:
                values, metrics = sample(port)
                for line in metrics.splitlines():
                    if line.startswith("infergate_provider_inflight_requests{"):
                        label, value = line.split()
                        values[label] = float(value)
                observations.append(dict(port=port, **values))
            except OSError:
                pass
        time.sleep(0.2)
    output, error = job.communicate()
    if job.returncode:
        raise RuntimeError(error)
    result = json.loads(output)
    result["resource_samples"] = observations
    result["metrics_before"] = before
    result["metrics_after"] = {}
    for port in urls:
        try:
            _, metrics = sample(port)
            result["metrics_after"][str(port)] = metrics
        except OSError:
            pass
    return result


def sample(port):
    text = fetch(f"http://127.0.0.1:{port}/metrics")
    values = {}
    for line in text.splitlines():
        if line.startswith(
            (
                "process_resident_memory_bytes ",
                "process_cpu_seconds_total ",
                "go_goroutines ",
                "infergate_active_streams ",
            )
        ):
            k, v = line.split()
            values[k] = float(v)
    return values, text


def write(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def soak(lab, args, report):
    upstream = lab.mock(tokens=4, rate=30, latency=30)
    port, p, cfg = lab.gateway([(upstream, 100)])
    warm = run_load([port], duration=3, concurrency=8, rate=20, stream=True, tokens=4)
    cmd, payload = load(
        [port], duration=args.soak, concurrency=8, rate=20, stream=True, tokens=4
    )
    log = open(lab.folder / "soak-load.json", "w")
    job = subprocess.Popen(cmd, stdout=log, stderr=subprocess.PIPE, text=True)
    measurements = []
    try:
        while job.poll() is None:
            v, _ = sample(port)
            v["elapsed_seconds"] = time.monotonic() - start
            measurements.append(v)
            write(lab.folder / "soak-resources.json", measurements)
            time.sleep(10)
        log.close()
        if job.returncode:
            raise RuntimeError(job.stderr.read())
        result = json.loads((lab.folder / "soak-load.json").read_text())
        _, metrics = sample(port)
        (lab.folder / "soak-metrics.prom").write_text(metrics)
        report.update(
            scenario="soak",
            configuration=cfg,
            mocks=lab.mocks,
            warmup=warm,
            streaming=True,
            payload=payload,
            result=result,
            resources=measurements,
        )
        assert result["failed_or_rejected"] == 0, result
    finally:
        if job.poll() is None:
            job.terminate()
            job.wait(35)
        log.close()


def suite(lab, args, report):
    fast = lab.mock()
    gateway, _, cfg = lab.gateway([(fast, 2000)])
    results = []
    for label, ports in [("direct_mock", [fast]), ("gateway", [gateway])]:
        warm = run_load(ports, duration=2)
        for repeat in range(3):
            result = run_load(ports, duration=args.duration, concurrency=32)
            results.append(
                dict(
                    scenario=label,
                    repeat=repeat,
                    result=result,
                    warmup=warm,
                    configuration=cfg,
                )
            )
    lab.close()
    fast = lab.mock()
    for replicas in [1, 2, 3, 5, 10]:
        checkpoint = len(lab.processes)
        endpoints = [lab.gateway([(fast, 2000)])[0] for _ in range(replicas)]
        for repeat in range(3):
            results.append(
                dict(
                    scenario="scaling",
                    replicas=replicas,
                    repeat=repeat,
                    result=run_load(endpoints, duration=args.duration, concurrency=64),
                )
            )
        for process in lab.processes[checkpoint:]:
            process.terminate()
            process.wait(10)
    lab.close()
    for concurrent in [100, 500, 1000]:
        slow = lab.mock(latency=100, rate=20, tokens=4)
        port, _, _ = lab.gateway([(slow, 2000)])
        results.append(
            dict(
                scenario="streams",
                concurrency=concurrent,
                result=run_load(
                    [port],
                    duration=args.duration,
                    concurrency=concurrent,
                    stream=True,
                    tokens=4,
                ),
            )
        )
        lab.close()
    policies = [
        "round_robin",
        "weighted_round_robin",
        "least_outstanding",
        "latency_aware",
        "adaptive",
    ]
    for repeat in range(3):
        for policy in policies:
            mocks = [
                lab.mock(latency=l, rate=80, tokens=4, failure=f, seed=42 + i)
                for i, (l, f) in enumerate([(100, 0.01), (250, 0.02), (500, 0.05)])
            ]
            port, _, cfg = lab.gateway(list(zip(mocks, [100, 200, 300])), policy=policy)
            warm = run_load([port], duration=2, concurrency=16, stream=True, tokens=4)
            value = run_load(
                [port], duration=args.duration, concurrency=16, stream=True, tokens=4
            )
            _, metrics = sample(port)
            (lab.folder / f"routing-{policy}-{repeat}.prom").write_text(metrics)
            results.append(
                dict(
                    scenario="routing_stable",
                    policy=policy,
                    repeat=repeat,
                    warmup=warm,
                    configuration=cfg,
                    result=value,
                )
            )
            changed = [
                lab.change_mock(endpoint, latency)
                for endpoint, latency in zip(mocks, [500, 250, 100])
            ]
            change = run_load(
                [port], duration=args.duration, concurrency=16, stream=True, tokens=4
            )
            _, metrics = sample(port)
            (lab.folder / f"routing-changed-{policy}-{repeat}.prom").write_text(metrics)
            results.append(
                dict(
                    scenario="routing_changed",
                    policy=policy,
                    repeat=repeat,
                    mocks=changed,
                    result=change,
                )
            )
            # Stop the new fast endpoint and measure first successful failover.
            failing, _ = lab.mock_processes[mocks[2]]
            failing.terminate()
            failing.wait(10)
            outage = run_load(
                [port], duration=args.duration, concurrency=16, stream=True, tokens=4
            )
            _, metrics = sample(port)
            (lab.folder / f"routing-outage-{policy}-{repeat}.prom").write_text(metrics)
            results.append(
                dict(
                    scenario="provider_outage",
                    policy=policy,
                    repeat=repeat,
                    result=outage,
                )
            )
            write(lab.folder / "partial-report.json", dict(report, results=results))
            lab.close()
    report.update(scenario="suite", mocks=lab.mocks, results=results)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "--soak", type=int, default=0, help="soak seconds; use 1800 for published run"
    )
    parser.add_argument("--duration", type=int, default=5)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    os.chdir(ROOT)
    args.output = args.output.resolve()
    args.output.mkdir(parents=True, exist_ok=False)
    report = metadata()
    write(args.output / "metadata.json", report)
    lab = Lab(args.output)
    start = time.monotonic()
    try:
        (soak if args.soak else suite)(lab, args, report)
        write(args.output / "report.json", report)
    finally:
        lab.close()
