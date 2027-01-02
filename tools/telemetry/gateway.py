"""Shared limits, authentication and gateway protocol for optional adapters."""

import argparse
import asyncio
from contextlib import asynccontextmanager
from datetime import datetime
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
GATEWAY_TIME = re.compile(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})"
                          r"(?:[.]([0-9]{1,9}))?(Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])")


class InputError(ValueError):
    """Only constant, credential-free diagnostics can be shown to the user."""


class GatewayError(Exception):
    def __init__(self, status, reason=None):
        self.status = status
        self.reason = reason


class DeliveryRejected(ConnectionError):
    """An explicit rejection from the transport, without peer details."""


def gateway_failure(exc):
    return exc.reason or {401: "unauthorized", 403: "forbidden", 429: "rate_limited"}.get(
        exc.status, "gateway_unavailable" if exc.status >= 500 else "gateway_refused")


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


def gateway_time_ms(value, *, utc_only=False):
    # RFC3339Nano trims trailing zeros. Python 3.10 only parses 3 or 6
    # fractional digits, so convert the fraction to integer milliseconds.
    match = GATEWAY_TIME.fullmatch(value)
    require(match and (not utc_only or match[3] == "Z"), "invalid gateway timestamp")
    offset = "+00:00" if match[3] == "Z" else match[3]
    seconds = datetime.fromisoformat(match[1] + offset)
    fraction = (match[2] or "")[:3].ljust(3, "0")
    return int(seconds.timestamp()) * 1000 + int(fraction)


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
                reason = None
                if path == "/api/workflow/input" and r.status == 409:
                    reasons = r.headers.getall("X-Workflow-Reason", [])
                    workflow_reason = reasons[0] if len(reasons) == 1 else None
                    if workflow_reason == "duplicate":
                        yield r
                        return
                    if workflow_reason in ("paused", "cooldown", "revision"):
                        reason = workflow_reason
                raise GatewayError(r.status, reason)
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
                # The event ID is reserved before execution. A duplicate can
                # still be running, rejected, or belong to a different input.
                states = response.headers.getall("X-Workflow-Delivery", [])
                delivery = states[0] if len(states) == 1 else None
                if delivery == "succeeded":
                    return "duplicate"
                if delivery == "pending":
                    return "pending"
                if delivery in ("processing", "failed", "superseded", "canceled", "conflict", "uncertain"):
                    raise GatewayError(409, delivery)
                raise GatewayError(409, "receipt_unconfirmed")
            pending = response.status == 202
            try:
                result = parse(await response_body(response, MAX_EVENT, "application/json"))
                require(isinstance(result, dict), "unexpected gateway response")
                if "execution" in result:
                    execution = result["execution"]
                    accepted = (isinstance(execution, dict) and execution.get("pending", False) is pending
                                and (pending or execution.get("success") is True))
                else:
                    accepted = result.get("accepted") is True and result.get("pending") is pending
                require(accepted, "unexpected gateway response")
            except (ValueError, RecursionError) as exc:
                # The action may have run. Let the relay retry the same event
                # ID instead of classifying a damaged reply as a bad message.
                raise GatewayError(502) from exc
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
    parser.add_argument("--status-id", help="public alias in STREAMBRIDGE_TELEMETRY_STATUS (optional)")
    args = parser.parse_args()
    logging.disable(logging.CRITICAL)  # Libraries can log endpoint URLs and payloads.
    with args.config.open("rb") as file:
        raw = file.read(MAX_CONFIG + 1)
    require(len(raw) <= MAX_CONFIG, "configuration exceeds 64 KiB")
    cfg = parse(raw)
    require(isinstance(cfg, dict), "expected a configuration object")
    task = asyncio.current_task()
    loop = asyncio.get_running_loop()
    installed = []
    for sig in (signal.SIGINT, signal.SIGTERM):
        try:
            loop.add_signal_handler(sig, task.cancel)
        except NotImplementedError:
            if sig == signal.SIGINT:
                previous = signal.signal(sig, lambda *_: loop.call_soon_threadsafe(task.cancel))
                installed.append((sig, previous))
        else:
            installed.append((sig, None))
    try:
        if args.status_id is None:
            return await run(cfg, args.config, args.once)
        from adapter_status import AdapterStatus, StatusError

        status = None
        failed = True
        try:
            status = AdapterStatus(args.status_id)
            result = await run(cfg, args.config, args.once, status=status)
            failed = result != 0
            return result
        except StatusError as exc:
            raise InputError(str(exc)) from exc
        except asyncio.CancelledError:
            failed = False
            raise
        finally:
            if status is not None:
                status.close(failed)
    except asyncio.CancelledError:
        return 0
    finally:
        for sig, previous in installed:
            if previous is None:
                loop.remove_signal_handler(sig)
            else:
                signal.signal(sig, previous)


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
