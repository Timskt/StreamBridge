"""Shared limits, authentication and gateway protocol for optional adapters."""

import argparse
import asyncio
from contextlib import asynccontextmanager, suppress
import hashlib
import ipaddress
import json
import logging
import math
import os
from pathlib import Path
import re
import signal
import sys
import time
from urllib.parse import urlsplit


MAX_EVENT = 16 * 1024
MAX_CONFIG = 64 * 1024
GRAPH = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,47}")
NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}")


class InputError(ValueError):
    """Only constant, credential-free diagnostics can be shown to the user."""


class GatewayError(Exception):
    def __init__(self, status):
        self.status = status


def require(condition, message):
    if not condition:
        raise InputError(message)


def number(value):
    return type(value) in (float, int) and math.isfinite(value)


def unique_keys(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs), "duplicate JSON key")
    return result


def dump(value):
    return json.dumps(value, separators=(",", ":"), allow_nan=False, ensure_ascii=False).encode()


def parse(body):
    return json.loads(body.decode("utf-8"), object_pairs_hook=unique_keys)


def now_ms():
    return time.time_ns() // 1_000_000


def check_age(sample_ms, age):
    require(type(sample_ms) is int and -1000 <= now_ms() - sample_ms < age * 1000,
            "invalid or expired sample timestamp")


def secret(name):
    value = os.environ.get(name, "")
    require(0 < len(value) <= 1024 and all(c >= " " and c != "\x7f" for c in value),
            "missing or invalid credential environment variable")
    return value


def endpoint(value, schemes):
    """Only fixed local addresses or an independently approved TLS endpoint."""
    require(isinstance(value, str) and len(value) <= 512 and value.isascii() and
            not re.search(r"[\x00-\x20\x7f\\?#@%]", value), "invalid connector endpoint")
    url = urlsplit(value)
    require(url.scheme in schemes and url.hostname and url.port and
            re.fullmatch(r"[a-zA-Z0-9.-]+", url.hostname) and
            re.fullmatch(r"[a-zA-Z0-9._/-]*", url.path) and
            not {".", ".."}.intersection(url.path.split("/")), "invalid connector endpoint")
    try:
        host = ipaddress.IPv4Address(url.hostname)
    except ipaddress.AddressValueError:
        local = False
    else:
        local = host.is_loopback
    if not local:
        require(url.scheme in ("https", "wss", "amqps") and
                os.getenv("STREAMBRIDGE_ADAPTER_ENDPOINT") == value,
                "remote endpoint needs TLS and an exact endpoint allowlist entry")
    return url


def validate_gateway(cfg):
    url = endpoint(cfg["gateway"], ("http", "https"))
    require(not url.path and url.hostname == "127.0.0.1" and url.port not in (80, 443),
            "gateway must be a loopback origin with explicit non-default port")


def validate_target(cfg):
    validate_gateway(cfg)
    if "graph" in cfg:
        require(GRAPH.fullmatch(cfg["graph"]) and "variable" not in cfg and "ttl_seconds" not in cfg,
                "select one graph or one variable")
    else:
        require(NAME.fullmatch(cfg["variable"]) and type(cfg["ttl_seconds"]) is int and
                1 <= cfg["ttl_seconds"] <= 86400, "invalid variable name or TTL")


def event_id(source, identifier):
    # Stable across reconnections, distinct even for e.g. (a.b, c) and (a, b.c).
    return "relay-" + hashlib.sha256(dump([source, identifier])).hexdigest()


@asynccontextmanager
async def http_session():
    import aiohttp

    async def reject_redirect(*_):
        raise InputError("redirect refused")

    trace = aiohttp.TraceConfig()
    trace.on_request_redirect.append(reject_redirect)
    async with aiohttp.ClientSession(
        auto_decompress=False, cookie_jar=aiohttp.DummyCookieJar(), trust_env=False,
        connector=aiohttp.TCPConnector(limit=2), trace_configs=[trace],
        timeout=aiohttp.ClientTimeout(total=6, sock_connect=3),
        headers={"Accept-Encoding": "identity"},
    ) as session:
        yield session


async def response_body(response, limit, kind):
    require(response.content_type == kind and not response.headers.get("Content-Encoding") and
            (response.content_length or 0) <= limit, "unexpected response type or size")
    body = bytearray()
    async for block in response.content.iter_chunked(32768):
        require(len(body) + len(block) <= limit, "response exceeds size limit")
        body.extend(block)
    return body


class Gateway:
    def __init__(self, cfg, session):
        validate_gateway(cfg)
        self.origin = cfg["gateway"]
        self.session = session
        self.headers = {"Authorization": "Bearer " + secret("STREAMBRIDGE_ADAPTER_CODE"),
                        "Origin": self.origin}

    @asynccontextmanager
    async def request(self, path, data=None, params=None, timeout=6):
        headers = self.headers.copy()
        if data is not None:
            require(len(data) <= MAX_EVENT, "gateway request exceeds 16 KiB")
            headers["Content-Type"] = "application/json"
        method = "GET" if data is None else "POST"
        async with self.session.request(method, self.origin + path, params=params, data=data,
                                        headers=headers, allow_redirects=False, timeout=timeout) as r:
            if r.status not in (200, 202):
                if (path == "/api/workflow/input" and r.status == 409 and
                        r.headers.get("X-Workflow-Reason") == "duplicate"):
                    yield r
                    return
                raise GatewayError(r.status)
            yield r

    async def event(self, cfg, identifier, value, ttl=None):
        if "graph" in cfg:
            node = "graph." + cfg["graph"]
            payload = value
        else:
            node = "set_variable"
            kind = {str: "string", bool: "bool", int: "number", float: "number",
                    dict: "object", list: "array", type(None): "null"}[type(value)]
            payload = {"key": cfg["variable"], "type": kind, "value": value,
                       "ttl_seconds": cfg["ttl_seconds"] if ttl is None else ttl}
        body = dump({"event_id": identifier, "node_id": node, "payload": payload})
        async with self.request("/api/workflow/input", body) as response:
            if response.status == 409:
                return "duplicate"
            result = parse(await response_body(response, MAX_EVENT, "application/json"))
            pending = response.status == 202
            require(result["execution"].get("pending" if pending else "success") is True,
                    "gateway did not accept the event")
            return "pending" if pending else "accepted"

    async def variable(self, key):
        try:
            async with self.request("/api/variables", params={"key": key}) as response:
                body = await response_body(response, 64 * 1024, "application/json")
                return parse(body)["variable"]
        except GatewayError as exc:
            if exc.status != 404:
                raise
            return None


async def main(description, run):
    parser = argparse.ArgumentParser(description=description)
    parser.add_argument("config", type=Path)
    parser.add_argument("--once", action="store_true", help="process at most one sample or event")
    args = parser.parse_args()
    logging.disable(logging.CRITICAL)  # Libraries can log endpoint URLs and payloads.
    with args.config.open("rb") as file:
        raw = file.read(MAX_CONFIG + 1)
    require(len(raw) <= MAX_CONFIG, "configuration exceeds 64 KiB")
    cfg = parse(raw)
    require(isinstance(cfg, dict), "expected a configuration object")
    task = asyncio.current_task()
    for sig in (signal.SIGINT, signal.SIGTERM):
        with suppress(NotImplementedError):
            asyncio.get_running_loop().add_signal_handler(sig, task.cancel)
    try:
        return await run(cfg, args.config, args.once)
    except asyncio.CancelledError:
        return 0


def cli(description, run):
    try:
        sys.exit(asyncio.run(main(description, run)))
    except KeyboardInterrupt:
        sys.exit(130)
    except InputError as exc:
        print(f"配置或输入错误 ({exc})", file=sys.stderr)
    except Exception as exc:
        print(f"请检查配置、依赖和运行环境 ({type(exc).__name__})", file=sys.stderr)
    sys.exit(2)
