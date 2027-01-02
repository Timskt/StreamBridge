"""Read one configured industrial endpoint into a JSON asset or a gateway."""

import asyncio
from contextlib import AsyncExitStack, suppress
import ipaddress
import os
from pathlib import Path
import re
import secrets
import socket
import stat
import struct
import sys
from urllib.parse import urlsplit

from gateway import (Gateway, check_age, cli, dump, http_session, now_ms, number, parse,
                     require, secret, unique_keys, validate_target)


MAX_BYTES = 1024  # internal/overlaydata.MaxBytes
FORMATS = {"u16": "H", "i16": "h", "u32": "I", "i32": "i", "f32": "f",
           "u64": "Q", "i64": "q", "f64": "d"}
CAN_FORMATS = FORMATS | {"u8": "B", "i8": "b"}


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
    body = dump(result)
    require(len(body) <= MAX_BYTES, "snapshot exceeds 1024 bytes")
    return body


def validate_network(url):
    require(url.hostname and url.port, "invalid endpoint")
    try:
        ip = ipaddress.ip_address(url.hostname)
    except ValueError:
        require(re.fullmatch(r"[A-Za-z0-9_.-]+", url.hostname), "invalid hostname")
    else:
        require(not ip.is_multicast and not ip.is_unspecified and str(ip) != "255.255.255.255",
                "a unicast endpoint is required")

def serial_port(url):
    if os.name == "nt":
        require(not url.path and re.fullmatch(r"COM[1-9][0-9]{0,2}", url.netloc), "invalid COM port")
        return url.netloc
    require(not url.netloc and re.fullmatch(
        r"/dev/(?:tty(?:S|AMA|USB|ACM|THS|O|XRUSB)[0-9]+|pts/[0-9]+|cu\.[A-Za-z0-9_-]+)", url.path),
        "invalid serial device")
    return url.path


def validate(cfg):
    require(isinstance(cfg, dict), "expected a configuration object")
    endpoint = cfg["endpoint"]
    require(isinstance(endpoint, str) and not re.search(r"[\x00-\x20\x7f\\?#@]", endpoint), "invalid endpoint")
    url = urlsplit(endpoint)
    allowed = {"endpoint", "points", "interval", "timeout", "max_age"}
    options = {"scale", "offset", "decimals"}
    if url.scheme in ("modbus", "opc.tcp"):
        validate_network(url)
    if url.scheme in ("rtu", "serial"):
        serial_port(url)
        allowed.update(("baudrate", "parity", "stopbits"))
        require(type(cfg["baudrate"]) is int and 300 <= cfg["baudrate"] <= 1000000 and
                cfg.setdefault("parity", "N") in ("N", "E", "O") and
                type(cfg.setdefault("stopbits", 1)) is int and cfg["stopbits"] in (1, 2),
                "invalid serial configuration")
    if url.scheme in ("modbus", "rtu"):
        require((url.scheme == "rtu" or url.path in ("", "/")) and
                type(cfg["unit"]) is int and 1 <= cfg["unit"] <= 247, "invalid Modbus endpoint or unit")
        allowed.add("unit")
        options.update(("table", "address", "type", "word_order"))
    elif url.scheme == "opc.tcp":
        options.add("node")
        allowed.add("secure")
        require(type(cfg.get("secure", False)) is bool, "invalid OPC UA security mode")
    elif url.scheme == "serial":
        options.add("key")
    else:
        require(url.scheme == "can" and not url.path and re.fullmatch(r"[A-Za-z0-9_-]{1,15}", url.netloc),
                "invalid interface or protocol")
        allowed.update(("can_id", "extended"))
        require(type(cfg.setdefault("extended", False)) is bool and type(cfg["can_id"]) is int and
                0 <= cfg["can_id"] <= (0x1FFFFFFF if cfg["extended"] else 0x7FF), "invalid CAN id")
        options.update(("byte", "type", "byte_order"))
    if "gateway" in cfg:
        allowed.update(("gateway", "graph", "variable", "ttl_seconds"))
        validate_target(cfg)
    else:
        allowed.add("file")
        require(isinstance(cfg["file"], str) and re.fullmatch(r"[A-Za-z0-9_-][A-Za-z0-9_.-]{0,122}\.json", cfg["file"]),
                "expected a plain .json asset filename")
    if "max_age" in cfg:
        require(number(cfg["max_age"]) and 1 <= cfg["max_age"] <= 86400, "invalid maximum age")
    require(cfg.keys() <= allowed, "unknown configuration key")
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
        if url.scheme in ("modbus", "rtu"):
            require(spec["table"] in ("holding", "input") and spec["type"] in FORMATS and
                    spec.get("word_order", "big") in ("big", "little"), "invalid register format")
            count = struct.calcsize(">" + FORMATS[spec["type"]]) // 2
            require(type(spec["address"]) is int and 0 <= spec["address"] <= 65536 - count,
                    "invalid register address")
        elif url.scheme == "serial":
            require(re.fullmatch(r"[A-Za-z0-9_-]{1,64}", spec["key"]), "invalid serial JSON key")
        elif url.scheme == "can":
            require(spec["type"] in CAN_FORMATS and spec.get("byte_order", "big") in ("big", "little"),
                    "invalid CAN format")
            size = struct.calcsize(">" + CAN_FORMATS[spec["type"]])
            require(type(spec["byte"]) is int and 0 <= spec["byte"] <= 8 - size, "invalid CAN offset")
        else:
            match = re.fullmatch(r"ns=([0-9]{1,5});(?:i=([0-9]{1,10})|s=[^\x00-\x1f]{1,256})", spec["node"])
            require(match and int(match[1]) <= 65535 and int(match[2] or 0) <= 4294967295,
                    "invalid OPC UA NodeId")
    snapshot(points, [0] * len(points))  # Reject conflicting paths before any connection.
    return url


class Modbus:
    def __init__(self, cfg, url):
        from pymodbus.client import AsyncModbusTcpClient, AsyncModbusSerialClient

        options = dict(timeout=cfg["timeout"], reconnect_delay=0, retries=0)
        if url.scheme == "rtu":
            self.client = AsyncModbusSerialClient(serial_port(url), baudrate=cfg["baudrate"],
                                                  parity=cfg["parity"], stopbits=cfg["stopbits"], **options)
        else:
            self.client = AsyncModbusTcpClient(url.hostname, port=url.port, **options)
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


class SerialJSON:
    def __init__(self, cfg, url):
        import serial

        self.port = serial.Serial(serial_port(url), baudrate=cfg["baudrate"], parity=cfg["parity"],
                                  stopbits=cfg["stopbits"], timeout=cfg["timeout"], exclusive=True)
        self.points = cfg["points"]
        self.max_age = cfg.get("max_age")

    async def read(self):
        self.port.reset_input_buffer()
        line = await asyncio.to_thread(self.port.read_until, b"\n", MAX_BYTES + 1)
        require(line.endswith(b"\n") and len(line) <= MAX_BYTES, "invalid serial frame")
        obj = parse(line)
        if self.max_age:
            check_age(obj["sampled_at_ms"], self.max_age)
            self.sample_ms = obj["sampled_at_ms"]
        return [obj[point["key"]] for point in self.points.values()]

    async def close(self):
        if hasattr(self.port, "cancel_read"):
            self.port.cancel_read()
        self.port.close()


class SocketCAN:
    def __init__(self, cfg, url):
        self.name = url.netloc
        self.frame_id = cfg["can_id"] | (0x80000000 if cfg["extended"] else 0)
        self.points = cfg["points"]

    def decode(self, frame):
        frame_id, length, data = struct.unpack("=IB3x8s", frame)
        require(frame_id == self.frame_id and 1 <= length <= 8, "unexpected CAN frame")
        values = []
        for point in self.points.values():
            order = "<" if point.get("byte_order") == "little" else ">"
            fmt = order + CAN_FORMATS[point["type"]]
            values.append(struct.unpack_from(fmt, data[:length], point["byte"])[0])
        return values

    async def read(self):
        # No open socket between samples: queued frames cannot age during sleep.
        with socket.socket(socket.AF_CAN, socket.SOCK_RAW, socket.CAN_RAW) as sock:
            sock.setblocking(False)
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096)
            # Match EFF/RTR and the identifier. CAN_ERR_FLAG belongs only in error filters.
            mask = 0xDFFFFFFF if self.frame_id & 0x80000000 else 0xC00007FF
            sock.setsockopt(socket.SOL_CAN_RAW, socket.CAN_RAW_FILTER, struct.pack("=II", self.frame_id, mask))
            sock.bind((self.name,))
            frame = await asyncio.get_running_loop().sock_recv(sock, 17)
            self.sample_ms = now_ms()
            return self.decode(frame)

    async def close(self):
        pass


class OPCUA:
    def __init__(self, cfg, url):
        from asyncua import Client

        self.client = Client(cfg["endpoint"], timeout=cfg["timeout"])
        self.secure = cfg.get("secure")
        self.max_age = cfg.get("max_age")
        self.nodes = [self.client.get_node(point["node"]) for point in cfg["points"].values()]
        self.connected = False

    async def authenticate(self):
        from asyncua.crypto.uacrypto import CertProperties
        from asyncua.crypto.security_policies import SecurityPolicyBasic256Sha256
        from asyncua.crypto.validator import CertificateValidator, CertificateValidatorOptions

        root = Path(os.environ["STREAMBRIDGE_OPCUA_CERTS"])
        require(root.is_absolute() and root.is_dir() and not root.is_symlink(), "invalid OPC UA certificate directory")
        self.client.application_uri = os.environ["STREAMBRIDGE_OPCUA_URI"]
        self.client.certificate_validator = CertificateValidator(
            CertificateValidatorOptions.EXT_VALIDATION | CertificateValidatorOptions.PEER_SERVER)
        directory = asset_directory(root)

        def read_cert(name):
            path = name if directory is not None else root / name
            info = os.stat(path, dir_fd=directory, follow_symlinks=False)
            require(stat.S_ISREG(info.st_mode) and info.st_size <= 65536, "invalid certificate file")
            if name == "client.pem" and os.name == "posix":
                require(not info.st_mode & 0o077, "client private key must be owner-only")
            flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
            with os.fdopen(os.open(path, flags, dir_fd=directory), "rb") as file:
                require(os.path.samestat(info, os.fstat(file.fileno())), "certificate file was replaced")
                data = file.read(65537)
                require(len(data) <= 65536, "certificate too large")
                return data

        try:
            await self.client.set_security(SecurityPolicyBasic256Sha256, read_cert("client.der"),
                                           CertProperties(read_cert("client.pem"), extension="pem"),
                                           server_certificate=read_cert("server.der"))
        finally:
            if directory is not None:
                os.close(directory)
        if "STREAMBRIDGE_OPCUA_USER" in os.environ or "STREAMBRIDGE_OPCUA_PASSWORD" in os.environ:
            self.client.set_user(secret("STREAMBRIDGE_OPCUA_USER"))
            self.client.set_password(secret("STREAMBRIDGE_OPCUA_PASSWORD"))

    async def read(self):
        if not self.connected:
            if self.secure:
                await self.authenticate()
            await self.client.connect()
            self.connected = True
        values = await self.client.read_attributes(self.nodes)
        for item in values:
            item.StatusCode.check()
        if self.max_age:
            timestamps = [int(item.SourceTimestamp.timestamp() * 1000) for item in values]
            for timestamp in timestamps:
                check_age(timestamp, self.max_age)
            self.sample_ms = min(timestamps)
        return [item.Value.Value for item in values]

    async def close(self):
        await self.client.disconnect()


def asset_directory(root):
    if os.name == "nt":
        return None
    return os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)


def replace(path, body, directory=None):
    """Write beside the destination so readers only see complete snapshots."""
    require(len(body) <= MAX_BYTES, "snapshot exceeds 1024 bytes")
    name = path if directory is None else path.name
    try:
        info = os.stat(name, dir_fd=directory, follow_symlinks=False)
    except FileNotFoundError:
        pass
    else:
        require(stat.S_ISREG(info.st_mode) and info.st_size <= MAX_BYTES, "invalid destination")
        if os.name == "nt" or not info.st_mode & 0o077:
            # Limit flash writes for unchanged sensor values. Do not follow
            # symlinks if a different writer replaces the file after lstat.
            flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
            with os.fdopen(os.open(name, flags, dir_fd=directory), "rb") as current:
                if os.path.samestat(info, os.fstat(current.fileno())) and current.read(MAX_BYTES + 1) == body:
                    return
    tmp = ".telemetry-" + secrets.token_hex(12)
    if directory is None:
        tmp = path.parent / tmp
    flags = os.O_CREAT | os.O_WRONLY | os.O_EXCL | getattr(os, "O_BINARY", 0)
    fd = os.open(tmp, flags, 0o600, dir_fd=directory)
    try:
        with os.fdopen(fd, "wb") as out:
            out.write(body)
        os.replace(tmp, name, src_dir_fd=directory, dst_dir_fd=directory)
    finally:
        with suppress(FileNotFoundError):
            os.unlink(tmp, dir_fd=directory)


async def publish(cfg, gateway, body, sample_ms):
    values = parse(body)
    if "graph" in cfg:
        payload = {"sampled_at_ms": sample_ms, "points": values}
    else:
        payload = values
        if len(cfg["points"]) == 1:
            for key in next(iter(cfg["points"])).split("."):
                payload = payload[key]
    ttl = cfg.get("ttl_seconds")
    if ttl and "max_age" in cfg:
        ttl = min(ttl, int(cfg["max_age"] - max(0, now_ms() - sample_ms) / 1000))
        require(ttl >= 1, "sample has less than one second left")
    return await gateway.event(cfg, "sample-" + secrets.token_hex(16), payload, ttl)


async def collect(cfg, url, once, gateway, path, directory, status=None):
    factory = {"modbus": Modbus, "rtu": Modbus, "serial": SerialJSON, "can": SocketCAN, "opc.tcp": OPCUA}
    reader = None
    failed = False
    expiry = None

    async def close():
        nonlocal reader
        if reader is not None:
            with suppress(Exception):
                await asyncio.wait_for(reader.close(), timeout=cfg["timeout"])
            reader = None

    def clear():
        try:
            replace(path, b"{}", directory)
        except Exception:
            if status:
                status.reject("asset", count="failed", stage="asset")
            print("清除过期数据失败，请检查素材目录权限", file=sys.stderr)

    try:
        while True:
            try:
                opening = reader is None and url.scheme != "can"
                if status:
                    status.begin("sample")
                    if opening:
                        status.phase("connecting", "connect")
                if reader is None:
                    reader = factory[url.scheme](cfg, url)
                started = now_ms()
                values = await asyncio.wait_for(reader.read(), timeout=cfg["timeout"])
                if status:
                    if opening:
                        status.connected("busy", "sample")
                    status.count("received")
                body = snapshot(cfg["points"], values)
                sample_ms = getattr(reader, "sample_ms", started)
                if "max_age" in cfg:
                    check_age(sample_ms, cfg["max_age"])
                if gateway:
                    if status:
                        status.phase("busy", "gateway")
                    outcome = await publish(cfg, gateway, body, sample_ms)
            except ImportError:
                raise
            except Exception as err:
                if status:
                    status.failure(err, 0 if once else cfg["interval"])
                if path:
                    replace(path, b"{}", directory)
                if not failed:
                    print(f"采集或投递失败 ({type(err).__name__})", file=sys.stderr)
                failed = True
                await close()
            else:
                if path:
                    if status:
                        status.phase("busy", "asset")
                    replace(path, body, directory)
                    outcome = "applied"
                    if not once and "max_age" in cfg:
                        if expiry:
                            expiry.cancel()
                        remaining = cfg["max_age"] - max(0, now_ms() - sample_ms) / 1000
                        expiry = asyncio.get_running_loop().call_later(remaining, clear)
                if status:
                    status.finish(outcome)
                if failed:
                    print("采集恢复", file=sys.stderr)
                failed = False
            if once:
                return int(failed)
            await asyncio.sleep(cfg["interval"])
    finally:
        if expiry:
            expiry.cancel()
        await close()
        if path and not once:
            replace(path, b"{}", directory)


async def run(cfg, config, once, status=None):
    url = validate(cfg)
    if status:
        status.start("collect", url.scheme, "gateway" if "gateway" in cfg else "asset")
    async with AsyncExitStack() as stack:
        gateway = path = directory = None
        if "gateway" in cfg:
            gateway = Gateway(cfg, await stack.enter_async_context(http_session()))
        else:
            root = Path(os.environ["STREAMBRIDGE_ASSETS"])
            require(root.is_absolute() and root.is_dir() and not root.is_symlink(), "invalid asset directory")
            path = root / cfg["file"]
            require(path.resolve() != config.resolve(), "configuration and output must differ")
            directory = asset_directory(root)
            if directory is not None:
                stack.callback(os.close, directory)
        return await collect(cfg, url, once, gateway, path, directory, status)


if __name__ == "__main__":
    cli(__doc__, run)
