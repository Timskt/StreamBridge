"""Publish signed StreamBridge workflow notifications to one RabbitMQ queue."""

import asyncio
from contextlib import suppress
import hmac
import re

from aiohttp import web
from aiohttp.web_protocol import RequestHandler

from gateway import GRAPH, MAX_EVENT, cli, endpoint, gateway_time_ms, now_ms, parse, require, secret
from relay import Rabbit, validate_rabbit


PATH = "/workflow"
RECEIPT = re.compile(r"[A-Za-z0-9_.-]{26,64}")
NODE = re.compile(r"[A-Za-z0-9_.-]{1,48}")
SIGNATURE = re.compile(r"sha256=[0-9a-f]{64}")
IDLE_SECONDS = 30


def validate(cfg):
    require(cfg.keys() <= {"id", "endpoint", "queue", "receiver", "listen_port", "ttl_seconds"},
            "unknown notification option")
    url = endpoint(cfg["endpoint"], ("amqp", "amqps"))
    validate_rabbit(cfg, url)
    require(GRAPH.fullmatch(cfg["id"]) and GRAPH.fullmatch(cfg["receiver"]), "invalid connection or receiver id")
    port = cfg["listen_port"]
    require(type(port) is int and 1024 <= port <= 65535, "invalid loopback listen port")
    ttl = cfg.setdefault("ttl_seconds", 300)
    require(type(ttl) is int and 1 <= ttl <= 86400, "invalid notification TTL")
    return url


def notice_deadline(body, receipt, receiver, ttl_seconds):
    envelope = parse(body)
    require(isinstance(envelope, dict) and envelope.keys() == {"type", "time", "workflow"} and
            envelope["type"] == "streambridge.workflow", "expected a workflow notification")
    notice = envelope["workflow"]
    fields = {"receiver", "level", "graph", "revision", "node", "origin", "receipt"}
    require(isinstance(notice, dict) and notice.keys() == fields and
            notice["receiver"] == receiver and notice["receipt"] == receipt and
            notice["level"] in ("info", "warning", "critical") and
            notice["origin"] in ("manual", "http", "mqtt", "interval", "calendar", "calendar_interval", "alert") and
            GRAPH.fullmatch(notice["graph"]) and NODE.fullmatch(notice["node"]) and notice["node"] not in (".", "..") and
            type(notice["revision"]) is int and 0 <= notice["revision"] < 1 << 64,
            "invalid workflow notification")
    sent_ms = gateway_time_ms(envelope["time"], utc_only=True)
    received_ms = now_ms()
    require(sent_ms <= received_ms + 5000, "notification UTC time is in the future")
    # Clock skew is an admission tolerance, not extra broker lifetime.
    return min(sent_ms, received_ms) + ttl_seconds * 1000


class NotificationBridge:
    def __init__(self, cfg, status=None):
        self.cfg = cfg
        self.url = validate(cfg)
        self.signing_key = secret("STREAMBRIDGE_WEBHOOK_SECRET").encode()
        self.host = f"127.0.0.1:{cfg['listen_port']}"
        self.rabbit = None
        self.expiry = None
        self.busy = False
        self.status = status

    async def retire(self):
        rabbit, self.rabbit = self.rabbit, None
        if rabbit is not None:
            await rabbit.close()

    async def close(self):
        if self.expiry is not None:
            with suppress(asyncio.CancelledError):
                self.expiry.cancel()
                await self.expiry
        await self.retire()

    async def idle_close(self):
        await asyncio.sleep(IDLE_SECONDS)
        # The timeout may fire while the next request body is still being
        # authenticated. That request owns the slot and will retire or reuse
        # the connection when validation finishes.
        if not self.busy:
            await self.retire_idle()

    async def retire_idle(self):
        self.busy = True
        try:
            await self.retire()
        finally:
            self.busy = False
            self.expiry = None
            if self.status:
                self.status.count("idle_closes")
                self.status.phase("idle")

    async def deliver(self, body, receipt, deadline):
        if self.rabbit is None or self.rabbit.closed.done() or self.rabbit.failed.done():
            if self.status:
                self.status.phase("connecting", "connect")
            await self.retire()
            self.rabbit = Rabbit(self.cfg, self.url)
            await self.rabbit.start("output", self.status)
            if self.status:
                self.status.connected()
        # The receiver's wall clock can step back while AMQP connects.
        remaining = min(deadline - now_ms(), self.cfg["ttl_seconds"] * 1000)
        if remaining <= 0:
            return 410
        if self.status:
            self.status.phase("busy", "publish")
        await self.rabbit.publish(receipt, body, remaining)
        return 204

    async def receive(self, request):
        if request.rel_url.raw_path_qs != PATH or request.host != self.host:
            return 404
        if request.method != "POST":
            return 405
        if "Origin" in request.headers:
            return self.reject(403, "forbidden")
        signatures = request.headers.getall("X-StreamBridge-Signature", [])
        if len(signatures) != 1 or not SIGNATURE.fullmatch(signatures[0]):
            return self.reject(401, "unauthorized")
        receipts = request.headers.getall("X-StreamBridge-Event-ID", [])
        if len(receipts) != 1 or not RECEIPT.fullmatch(receipts[0]):
            return self.reject(400, "invalid_message")
        if request.content_type != "application/json" or "Content-Encoding" in request.headers:
            return self.reject(415, "invalid_message")
        length = request.content_length
        if length is None or length <= 0:
            return self.reject(411, "invalid_message")
        if length > MAX_EVENT:
            return self.reject(413, "invalid_message")
        if self.busy:
            return self.reject(429, "rate_limited", "overloaded")
        self.busy = True
        if self.status:
            self.status.begin("validate")
        try:
            return await self.process_notice(request, length, signatures[0], receipts[0])
        except asyncio.CancelledError:
            if self.status:
                self.status.cancel()
            raise
        finally:
            self.busy = False
            if self.expiry is not None and self.expiry.done():
                await self.retire_idle()

    def reject(self, outcome, reason, count="rejected"):
        if self.status:
            self.status.reject(reason, count)
        return outcome

    def finish(self, outcome, result, reason=""):
        if self.status:
            self.status.finish(result, reason)
        return outcome

    async def process_notice(self, request, length, signature, receipt):
        try:
            body = await asyncio.wait_for(request.content.readexactly(length), 2)
        except asyncio.TimeoutError:
            return self.finish(408, "rejected", "timeout")
        except (asyncio.IncompleteReadError, ConnectionError):
            return self.finish(400, "rejected", "invalid_message")
        digest = hmac.digest(self.signing_key, body, "sha256").hex()
        if not hmac.compare_digest(signature[7:], digest):
            return self.finish(401, "rejected", "unauthorized")
        try:
            deadline = notice_deadline(body, receipt, self.cfg["receiver"], self.cfg["ttl_seconds"])
        except (ValueError, TypeError, OverflowError, RecursionError):
            return self.finish(422, "rejected", "invalid_message")
        if self.status:
            self.status.count("received")
        if deadline <= now_ms():
            return self.finish(410, "rejected", "expired")
        if self.expiry is not None:
            self.expiry.cancel()
            self.expiry = None
        try:
            outcome = await asyncio.wait_for(self.deliver(body, receipt, deadline), 5)
        except asyncio.CancelledError:
            await self.retire()
            raise
        except Exception as exc:
            # Pika exception details may contain endpoints or broker metadata.
            await self.retire()
            if self.status:
                self.status.failure(exc)
            return 503
        finally:
            if self.rabbit is not None:
                self.expiry = asyncio.create_task(self.idle_close())
        if outcome == 204:
            return self.finish(204, "confirmed")
        return self.finish(410, "rejected", "expired")

    async def handle(self, request):
        response = web.Response(status=await self.receive(request))
        response.force_close()
        return response


class BoundedRequestHandler(RequestHandler):
    """Limit bytes before aiohttp queues pipelined requests."""

    def __init__(self, server):
        super().__init__(server, loop=asyncio.get_running_loop(), access_log=None, max_headers=32,
                         max_line_size=1024, max_field_size=1024, lingering_time=0, auto_decompress=False)
        self.received = 0

    def data_received(self, data):
        self.received += len(data)
        if self.received > MAX_EVENT + 4096:
            if self.transport is not None:
                self.transport.abort()
            return
        super().data_received(data)


class LoopbackServer(web.Server):
    """Bound open sockets, including peers that never send an HTTP request."""

    def __init__(self, handler):
        super().__init__(handler, handler_cancellation=True)
        self.deadlines = {}

    def __call__(self):
        return BoundedRequestHandler(self)

    def connection_made(self, handler, transport):
        if len(self.deadlines) >= 8:
            transport.abort()
            return
        self.deadlines[handler] = asyncio.get_running_loop().call_later(10, transport.abort)
        super().connection_made(handler, transport)

    def connection_lost(self, handler, exc=None):
        timer = self.deadlines.pop(handler, None)
        if timer is not None:
            timer.cancel()
        super().connection_lost(handler, exc)


async def run(cfg, _file, once, status=None):
    require(not once, "the notification bridge runs as a service")
    bridge = NotificationBridge(cfg, status)
    if status:
        status.start("notify", bridge.url.scheme, "output")
    runner = web.ServerRunner(LoopbackServer(bridge.handle), shutdown_timeout=1)
    await runner.setup()
    try:
        await web.TCPSite(runner, "127.0.0.1", cfg["listen_port"], backlog=8).start()
        if status:
            status.phase("idle")
        await asyncio.Future()
    finally:
        try:
            await runner.cleanup()
        finally:
            await bridge.close()


if __name__ == "__main__":
    cli("Publish signed workflow notifications to RabbitMQ", run)
