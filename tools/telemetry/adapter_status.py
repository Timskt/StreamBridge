"""Read bounded, private status snapshots from named local StreamBridge adapters."""

import argparse
import asyncio
import json
import os
from pathlib import Path
import re
import stat
import sys
import time

from gateway import DeliveryRejected, GatewayError, gateway_failure, unique_keys


ALIAS = re.compile(r"[a-z][a-z0-9_-]{0,47}")
MAX_BYTES = 2048
MAX_COUNT = (1 << 63) - 1
MIN_WRITE_SECONDS = 5
HEARTBEAT_SECONDS = 15
STALE_MS = 3 * HEARTBEAT_SECONDS * 1000

# Nothing from exception messages, business payloads or connector destinations
# is permitted in an observation, including a snapshot read from disk.
STAGES = {"", "connect", "receive", "sample", "model", "gateway", "asset", "publish", "ack", "validate"}
VALUES = {
    "adapter": {"relay", "notify", "collect", "detect"},
    "protocol": {"amqp", "amqps", "ws", "wss", "modbus", "rtu", "serial", "can", "opc.tcp", "http", "https"},
    "direction": {"input", "output", "asset", "gateway", "inference"},
    "state": {"starting", "connecting", "ready", "busy", "idle", "backoff", "stopped", "failed"},
    "stage": STAGES,
    "last_error_stage": STAGES,
    "last_result": {"", "idle", "accepted", "pending", "duplicate", "applied", "confirmed", "rejected", "failed", "canceled"},
    "last_error": {"", "connect", "receive", "sample", "model", "gateway", "asset", "publish", "ack", "runtime",
                   "failed", "processing", "superseded", "canceled", "conflict", "uncertain", "receipt_unconfirmed", "paused",
                   "cooldown", "revision", "unauthorized", "forbidden", "rate_limited", "gateway_unavailable",
                   "gateway_refused", "invalid_message", "sample_timestamp", "retry_exhausted", "expired", "timeout",
                   "nack", "unroutable", "peer_rejected"},
}
TIMES = {"started_ms", "updated_ms", "last_success_ms", "last_error_ms", "last_duration_ms", "retry_at_ms"}
COUNTERS = {"connections", "reconnects", "disconnects", "retries", "received", "ack_sent", "reject_sent", "unconfirmed",
            "negative_acks", "overloaded", "idle_closes", "write_errors"} | (VALUES["last_result"] - {""})


class StatusError(Exception):
    """Only fixed diagnostic messages can reach stderr."""


def utc_ms():
    return time.time_ns() // 1_000_000


def valid_snapshot(value):
    if not isinstance(value, dict) or value.keys() != TIMES | VALUES.keys() | {"schema", "inflight", "peak", "counts"}:
        return False
    counts = value["counts"]
    return (type(value["schema"]) is int and value["schema"] == 1 and
            all(type(value[key]) is str and value[key] in options for key, options in VALUES.items()) and
            all(type(value[key]) is int and 0 <= value[key] <= MAX_COUNT for key in TIMES) and
            type(value["inflight"]) is int and type(value["peak"]) is int and 0 <= value["inflight"] <= value["peak"] <= 1 and
            type(counts) is dict and counts.keys() <= COUNTERS and
            all(type(count) is int and 0 <= count <= MAX_COUNT for count in counts.values()))


def private(info):
    if os.name == "nt":
        return not info.st_file_attributes & stat.FILE_ATTRIBUTE_REPARSE_POINT
    return info.st_uid == os.geteuid() and not info.st_mode & 0o077


class StatusFile:
    """One lock and one pinned private directory per active writer."""

    def __init__(self, alias, writer=False):
        if not ALIAS.fullmatch(alias):
            raise StatusError("状态别名须为 1–48 位小写字母、数字、短横线或下划线，首位为字母")
        self.root = Path(os.getenv("STREAMBRIDGE_TELEMETRY_STATUS", ""))
        self.directory = self.lock = None
        self.root_info = None
        self.name = ".streambridge-adapter-" + alias + ".json"
        try:
            if not self.root.is_absolute():
                raise StatusError("请设置 STREAMBRIDGE_TELEMETRY_STATUS 为独立私有目录的绝对路径")
            info = self.root.lstat()
            if not stat.S_ISDIR(info.st_mode) or not private(info):
                raise StatusError("请检查状态目录权限，目录须私有且不能为链接")
            self.root_info = info
            if os.name == "posix":
                self.directory = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
                if not os.path.samestat(info, os.fstat(self.directory)):
                    raise StatusError("状态目录已更换")
            if writer:
                assets = os.getenv("STREAMBRIDGE_ASSETS")
                if assets and self.root.resolve().is_relative_to(Path(assets).resolve()):
                    raise StatusError("状态目录须位于素材目录之外")
                self.acquire()
        except OSError as exc:
            self.close()
            raise StatusError("无法访问私有状态目录，请检查目录、文件和权限") from exc
        except BaseException:
            self.close()
            raise

    def path(self, suffix=""):
        name = self.name + suffix
        return name if self.directory is not None else self.root / name

    def entry(self, suffix=""):
        if self.directory is None:
            current = self.root.lstat()
            if not private(current) or not os.path.samestat(current, self.root_info):
                raise StatusError("状态目录已更换")
        try:
            info = os.stat(self.path(suffix), dir_fd=self.directory, follow_symlinks=False)
        except FileNotFoundError:
            return None
        limit = 0 if suffix == ".lock" else MAX_BYTES
        if not stat.S_ISREG(info.st_mode) or not private(info) or info.st_nlink != 1 or info.st_size > limit:
            raise StatusError("状态文件须为受限普通文件")
        return info

    def acquire(self):
        before = self.entry(".lock")
        flags = os.O_RDWR | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
        if before is None:
            flags |= os.O_CREAT
        self.lock = os.open(self.path(".lock"), flags, 0o600, dir_fd=self.directory)
        try:
            if os.name == "nt":
                import msvcrt
                msvcrt.locking(self.lock, msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            raise StatusError("状态别名已被占用或目录不支持独占锁，请使用不同别名") from exc
        locked = self.entry(".lock")
        if locked is None or not os.path.samestat(locked, os.fstat(self.lock)):
            raise StatusError("状态锁已更换")
        if self.entry() is not None:
            try:
                self.read()
            except (ValueError, RecursionError) as exc:
                raise StatusError("原状态文件格式无效，请先移出诊断目录") from exc
        if self.entry(".pending") is not None:
            os.unlink(self.path(".pending"), dir_fd=self.directory)

    def read(self):
        flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
        # A live producer can atomically replace the snapshot between stat
        # and open. Retry once, validating the replacement from scratch.
        for _ in range(2):
            info = self.entry()
            if info is None:
                raise StatusError("状态不可用")
            with os.fdopen(os.open(self.path(), flags, dir_fd=self.directory), "rb") as source:
                if os.path.samestat(info, os.fstat(source.fileno())):
                    body = source.read(MAX_BYTES + 1)
                    break
        else:
            raise StatusError("状态已更换")
        if len(body) > MAX_BYTES:
            raise StatusError("状态文件过大")
        value = json.loads(body.decode("ascii"), object_pairs_hook=unique_keys)
        if not valid_snapshot(value):
            raise StatusError("状态格式无效")
        return value

    def write(self, value):
        if not valid_snapshot(value):
            raise StatusError("状态格式无效")
        body = json.dumps(value, separators=(",", ":")).encode("ascii")
        if len(body) > MAX_BYTES:
            raise StatusError("状态文件过大")
        self.entry()
        locked = self.entry(".lock")
        if self.lock is None or locked is None or not os.path.samestat(locked, os.fstat(self.lock)):
            raise StatusError("状态锁已更换")
        tmp = self.path(".pending")
        fd = os.open(tmp, os.O_CREAT | os.O_EXCL | os.O_WRONLY | getattr(os, "O_BINARY", 0), 0o600, dir_fd=self.directory)
        try:
            with os.fdopen(fd, "wb") as target:
                target.write(body)
            os.replace(tmp, self.path(), src_dir_fd=self.directory, dst_dir_fd=self.directory)
        except BaseException:
            os.unlink(tmp, dir_fd=self.directory)
            raise

    def close(self):
        for fd in (self.lock, self.directory):
            if fd is not None:
                os.close(fd)
        self.directory = self.lock = None


class AdapterStatus:
    """Event-loop owned counters. One coalescing timer doubles as the heartbeat."""

    def __init__(self, alias):
        self.loop = asyncio.get_running_loop()
        self.file = StatusFile(alias, writer=True)
        self.timer = None
        self.failed = False
        self.next_write = 0
        self.started = None
        self.value = None

    def start(self, adapter, protocol, direction):
        self.value = dict.fromkeys(TIMES, 0)
        self.value.update(schema=1, adapter=adapter, protocol=protocol, direction=direction,
                          state="starting", stage="", started_ms=utc_ms(), last_result="", last_error="", last_error_stage="",
                          inflight=0, peak=0, counts={})
        self.flush(initial=True)

    def schedule(self, when):
        if self.timer is not None:
            if self.timer.when() <= when:
                return
            self.timer.cancel()
        self.timer = self.loop.call_at(when, self.flush)

    def flush(self, initial=False, final=False):
        self.timer = None
        self.value["updated_ms"] = utc_ms()
        try:
            self.file.write(self.value)
        except (OSError, StatusError) as exc:
            if initial:
                self.value = None
                raise StatusError("无法写入私有状态文件，请检查目录、权限和别名") from exc
            if not self.failed:
                print("状态快照写入失败，业务处理继续", file=sys.stderr)
            self.failed = True
            self.count("write_errors")
        else:
            self.failed = False
        self.next_write = self.loop.time() + (HEARTBEAT_SECONDS if self.failed else MIN_WRITE_SECONDS)
        if not final:
            self.schedule(self.loop.time() + HEARTBEAT_SECONDS)

    def count(self, key):
        counts = self.value["counts"]
        counts[key] = min(MAX_COUNT, counts.get(key, 0) + 1)

    def mark_error(self, reason, stage):
        self.value.update(last_error=reason if reason in VALUES["last_error"] else "runtime",
                          last_error_stage=stage, last_error_ms=utc_ms())

    def reject(self, reason, count="rejected", stage="validate"):
        self.count(count)
        self.mark_error(reason, stage)
        self.schedule(self.next_write)

    def phase(self, state, stage="", delay=0):
        self.value.update(state=state, stage=stage, retry_at_ms=utc_ms() + int(1000 * delay) if delay else 0)
        self.schedule(self.next_write)

    def connected(self, state="ready", stage=""):
        if self.value["adapter"] in ("relay", "notify"):
            # An absent counter on older snapshots means unknown, not zero.
            self.value["counts"].setdefault("disconnects", 0)
        if self.value["counts"].get("connections"):
            self.count("reconnects")
        self.count("connections")
        self.phase(state, stage)

    def begin(self, stage):
        self.started = self.loop.time()
        self.value.update(inflight=1, peak=1)
        self.phase("busy", stage)

    def record_result(self, result, error="", error_stage=None):
        self.count(result)
        self.value["last_result"] = result
        if error:
            self.mark_error(error, error_stage or self.value["stage"])
        elif result not in ("canceled", "idle"):
            self.value["last_success_ms"] = utc_ms()

    def finish(self, result=None, error="", delay=0):
        if result:
            self.record_result(result, error)
        if self.started is not None:
            self.value["last_duration_ms"] = int((self.loop.time() - self.started) * 1000)
            self.started = None
        self.value["inflight"] = 0
        self.phase("backoff" if delay else "ready", delay=delay)

    def failure(self, exc, delay=0, reason=None):
        stage = self.value["stage"] or "runtime"
        if isinstance(exc, DeliveryRejected):
            self.count("negative_acks")
            reason = str(exc)
        elif stage in ("ack", "publish"):
            self.count("unconfirmed")
        if isinstance(exc, GatewayError):
            reason = gateway_failure(exc)
        elif isinstance(exc, asyncio.TimeoutError):
            reason = "timeout"
        self.finish("failed", reason or stage, delay)

    def cancel(self):
        if self.value["inflight"]:
            if self.value["stage"] in ("ack", "publish", "gateway"):
                self.count("unconfirmed")
            self.finish("canceled")

    def close(self, failed=False):
        try:
            if self.value is None:
                return
            if failed and self.value["inflight"]:
                self.failure(None)
            else:
                self.cancel()
            if self.timer is not None:
                self.timer.cancel()
            self.value.update(state="failed" if failed else "stopped", stage="", retry_at_ms=0)
            self.flush(final=True)
        finally:
            self.value = None
            self.file.close()


def read_status(alias):
    try:
        source = StatusFile(alias)
        try:
            value = source.read()
        finally:
            source.close()
    except (OSError, ValueError, RecursionError, StatusError):
        return {"health": "unavailable"}
    if value["state"] in ("stopped", "failed"):
        health = value["state"]
    elif not -5000 <= utc_ms() - value["updated_ms"] <= STALE_MS:
        return {"health": "stale"}
    elif value["state"] == "backoff" or value["last_result"] in ("failed", "rejected"):
        health = "degraded"
    elif value["state"] in ("starting", "connecting"):
        health = "starting"
    else:
        health = "running"
    return {"health": health, **value}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("names", nargs="+")
    names = parser.parse_args().names
    if len(names) > 32 or len(set(names)) != len(names) or not all(ALIAS.fullmatch(name) for name in names):
        parser.error("请提供 1–32 个不同的状态别名")
    summaries = {name: read_status(name) for name in names}
    print(json.dumps(summaries, separators=(",", ":")))
    return int(any(result["health"] != "running" for result in summaries.values()))


if __name__ == "__main__":
    sys.exit(main())
