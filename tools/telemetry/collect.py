"""Poll one explicitly configured endpoint into a StreamBridge JSON asset."""

import argparse
import asyncio
from contextlib import suppress
import ipaddress
import json
import logging
import math
import os
from pathlib import Path
import re
import signal
import stat
import struct
import sys
import tempfile
from urllib.parse import urlsplit


MAX_BYTES = 1024  # internal/overlaydata.MaxBytes
FORMATS = {"u16": "H", "i16": "h", "u32": "I", "i32": "i", "f32": "f",
           "u64": "Q", "i64": "q", "f64": "d"}


class InputError(ValueError):
    """Only constant, credential-free diagnostics can be shown to the user."""


def require(condition, message):
    if not condition:
        raise InputError(message)


def number(value):
    return type(value) in (float, int) and math.isfinite(value)


def unique_keys(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs), "duplicate configuration key")
    return result


def snapshot(points, values):
    result = {}
    for (field, spec), value in zip(points.items(), values, strict=True):
        require(number(value), "expected a finite numeric scalar")
        value = value * spec.get("scale", 1) + spec.get("offset", 0)
        require(number(value), "non-finite scaled value")
        if "decimals" in spec:
            value = round(value, spec["decimals"])
        keys = field.split(".")
        obj = result
        for key in keys[:-1]:
            obj = obj.setdefault(key, {})
            require(isinstance(obj, dict), "conflicting field paths")
        require(keys[-1] not in obj, "conflicting field paths")
        obj[keys[-1]] = value
    body = json.dumps(result, separators=(",", ":"), allow_nan=False, ensure_ascii=False).encode()
    require(len(body) <= MAX_BYTES, "snapshot exceeds 1024 bytes")
    return body


def validate(cfg):
    require(isinstance(cfg, dict), "expected a configuration object")
    endpoint = cfg["endpoint"]
    require(isinstance(endpoint, str) and not any(c.isspace() for c in endpoint), "invalid endpoint")
    url = urlsplit(endpoint)
    require(url.scheme in ("modbus", "opc.tcp") and url.hostname and url.port and
            url.username is None and not url.query and not url.fragment, "invalid endpoint")
    try:
        ip = ipaddress.ip_address(url.hostname)
    except ValueError:
        require(re.fullmatch(r"[A-Za-z0-9_.-]+", url.hostname), "invalid hostname")
    else:
        require(not ip.is_multicast and not ip.is_unspecified and str(ip) != "255.255.255.255",
                "a unicast endpoint is required")
    allowed = {"endpoint", "file", "points", "interval", "timeout"}
    options = {"scale", "offset", "decimals"}
    if url.scheme == "modbus":
        require(url.path in ("", "/") and type(cfg["unit"]) is int and 1 <= cfg["unit"] <= 247,
                "invalid Modbus endpoint or unit")
        allowed.add("unit")
        options.update(("table", "address", "type", "word_order"))
    else:
        options.add("node")
    require(cfg.keys() <= allowed, "unknown configuration key")
    require(isinstance(cfg["file"], str) and re.fullmatch(r"[A-Za-z0-9_-][A-Za-z0-9_.-]{0,122}\.json", cfg["file"]),
            "expected a plain .json asset filename")
    for key, default, upper in (("interval", 1, 3600), ("timeout", 5, 60)):
        value = cfg.setdefault(key, default)
        require(number(value) and 0.25 <= value <= upper, "invalid poll interval or timeout")
    points = cfg["points"]
    require(isinstance(points, dict) and 1 <= len(points) <= 32, "expected 1 to 32 points")
    for field, spec in points.items():
        require(len(field.encode()) <= 128 and field.count(".") < 8 and all(field.split(".")) and
                "\x00" not in field, "invalid overlay field")
        require(isinstance(spec, dict) and spec.keys() <= options, "unknown point option")
        require(number(spec.get("scale", 1)) and number(spec.get("offset", 0)), "invalid scaling")
        decimals = spec.get("decimals", 0)
        require(type(decimals) is int and 0 <= decimals <= 12, "invalid decimal precision")
        if url.scheme == "modbus":
            require(spec["table"] in ("holding", "input") and spec["type"] in FORMATS and
                    spec.get("word_order", "big") in ("big", "little"), "invalid register format")
            count = struct.calcsize(">" + FORMATS[spec["type"]]) // 2
            require(type(spec["address"]) is int and 0 <= spec["address"] <= 65536 - count,
                    "invalid register address")
        else:
            match = re.fullmatch(r"ns=([0-9]{1,5});(?:i=([0-9]{1,10})|s=[^\x00-\x1f]{1,256})", spec["node"])
            require(match and int(match[1]) <= 65535 and int(match[2] or 0) <= 4294967295,
                    "invalid OPC UA NodeId")
    snapshot(points, [0] * len(points))  # Reject conflicting paths before any connection.
    return url


class Modbus:
    def __init__(self, cfg, url):
        from pymodbus.client import AsyncModbusTcpClient

        self.client = AsyncModbusTcpClient(url.hostname, port=url.port, timeout=cfg["timeout"],
                                            reconnect_delay=0, retries=0)
        self.unit = cfg["unit"]
        self.points = cfg["points"]

    async def read(self):
        if not self.client.connected and not await self.client.connect():
            raise ConnectionError
        values = []
        for point in self.points.values():
            read = (self.client.read_input_registers if point["table"] == "input" else
                    self.client.read_holding_registers)
            fmt = ">" + FORMATS[point["type"]]
            count = struct.calcsize(fmt) // 2
            result = await read(point["address"], count=count, device_id=self.unit)
            if result.isError() or len(result.registers) != count:
                raise ValueError("Modbus read failed")
            words = result.registers
            if point.get("word_order") == "little":
                words = reversed(words)
            raw = b"".join(word.to_bytes(2, "big") for word in words)
            values.append(struct.unpack(fmt, raw)[0])
        return values

    async def close(self):
        self.client.close()


class OPCUA:
    def __init__(self, cfg):
        from asyncua import Client

        self.client = Client(cfg["endpoint"], timeout=cfg["timeout"])
        self.nodes = [self.client.get_node(point["node"]) for point in cfg["points"].values()]
        self.connected = False

    async def read(self):
        if not self.connected:
            await self.client.connect()
            self.connected = True
        values = await self.client.read_attributes(self.nodes)
        for item in values:
            item.StatusCode.check()
        return [item.Value.Value for item in values]

    async def close(self):
        await self.client.disconnect()


def replace(path, body):
    """Write beside the destination so readers only see complete snapshots."""
    require(len(body) <= MAX_BYTES, "snapshot exceeds 1024 bytes")
    try:
        info = path.lstat()
    except FileNotFoundError:
        pass
    else:
        require(stat.S_ISREG(info.st_mode) and info.st_size <= MAX_BYTES, "invalid destination")
        if os.name == "nt" or not info.st_mode & 0o077:
            # Limit flash writes for unchanged sensor values. Do not follow
            # symlinks if a different writer replaces the file after lstat.
            flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
            with os.fdopen(os.open(path, flags), "rb") as current:
                if os.path.samestat(info, os.fstat(current.fileno())) and current.read(MAX_BYTES + 1) == body:
                    return
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=".telemetry-")
    try:
        with os.fdopen(fd, "wb") as out:
            out.write(body)
        os.replace(tmp, path)
    finally:
        with suppress(FileNotFoundError):
            os.unlink(tmp)


async def collect(cfg, path, url, once, stop):
    reader = None
    failed = False

    async def close():
        nonlocal reader
        if reader is not None:
            with suppress(Exception):
                await asyncio.wait_for(reader.close(), timeout=cfg["timeout"])
            reader = None

    try:
        while not stop.is_set():
            if reader is None:
                reader = Modbus(cfg, url) if url.scheme == "modbus" else OPCUA(cfg)
            try:
                values = await asyncio.wait_for(reader.read(), timeout=cfg["timeout"])
                body = snapshot(cfg["points"], values)
            except Exception as err:
                replace(path, b"{}")
                if not failed:
                    print(f"采集失败，已清空数值 ({type(err).__name__})", file=sys.stderr)
                failed = True
                await close()
            else:
                replace(path, body)
                if failed:
                    print("采集恢复", file=sys.stderr)
                failed = False
            if once:
                return int(failed)
            with suppress(asyncio.TimeoutError):
                await asyncio.wait_for(stop.wait(), timeout=cfg["interval"])
        return 0
    finally:
        await close()
        if not once:
            replace(path, b"{}")


async def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("config", type=Path)
    parser.add_argument("--once", action="store_true", help="read once and leave the snapshot in place")
    args = parser.parse_args()
    logging.disable(logging.CRITICAL)  # Libraries can log endpoint URLs and payloads.
    with args.config.open("rb") as file:
        raw = file.read(65537)
    require(len(raw) <= 65536, "configuration exceeds 64 KiB")
    cfg = json.loads(raw, object_pairs_hook=unique_keys)
    url = validate(cfg)
    root = Path(os.environ["STREAMBRIDGE_ASSETS"])
    require(root.is_absolute() and root.is_dir(), "expected an absolute asset directory")
    path = root / cfg["file"]
    require(path.resolve() != args.config.resolve(), "configuration and output must differ")
    stop = asyncio.Event()
    for sig in (signal.SIGINT, signal.SIGTERM):
        with suppress(NotImplementedError):
            asyncio.get_running_loop().add_signal_handler(sig, stop.set)
    return await collect(cfg, path, url, args.once, stop)


if __name__ == "__main__":
    try:
        sys.exit(asyncio.run(main()))
    except KeyboardInterrupt:
        sys.exit(130)
    except InputError as exc:
        print(f"配置或素材错误 ({exc})", file=sys.stderr)
        sys.exit(2)
    except Exception as exc:
        print(f"请检查配置、依赖和素材目录 ({type(exc).__name__})", file=sys.stderr)
        sys.exit(2)
