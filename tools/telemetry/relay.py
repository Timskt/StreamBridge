"""Bridge one trusted RabbitMQ queue or WebSocket to a graph or web variable."""

import asyncio
from contextlib import asynccontextmanager
import re
import ssl
import sys

from gateway import (GRAPH, MAX_EVENT, NAME, DeliveryRejected, Gateway, GatewayError, InputError,
                     check_age, cli, dump, endpoint, event_id, gateway_failure, gateway_time_ms, http_session,
                     now_ms, number, parse, require, secret, validate_gateway, validate_target)


ACCEPTED = ("accepted", "duplicate", "pending")


def validate_rabbit(cfg, url):
    require(NAME.fullmatch(cfg["queue"]) and re.fullmatch(r"/?[A-Za-z0-9_.-]*", url.path),
            "invalid RabbitMQ queue or virtual host")
    secret("STREAMBRIDGE_RABBIT_USER")
    secret("STREAMBRIDGE_RABBIT_PASSWORD")


def validate(cfg):
    allowed = {"id", "direction", "endpoint", "gateway", "variable", "interval"}
    url = endpoint(cfg["endpoint"], ("ws", "wss", "amqp", "amqps"))
    require(GRAPH.fullmatch(cfg["id"]), "invalid connection id")
    require(number(cfg.setdefault("interval", 1)) and 0.25 <= cfg["interval"] <= 3600,
            "invalid relay interval")
    if cfg["direction"] == "input":
        allowed.update(("max_age", "ttl_seconds", "graph"))
        validate_target(cfg)
        require(type(cfg.setdefault("max_age", 60)) is int and 1 <= cfg["max_age"] <= 600,
                "invalid message maximum age")
    else:
        validate_gateway(cfg)
        require(cfg["direction"] == "output" and NAME.fullmatch(cfg["variable"]), "invalid output variable")
    if url.scheme in ("amqp", "amqps"):
        allowed.add("queue")
        validate_rabbit(cfg, url)
    else:
        secret("STREAMBRIDGE_BROKER_TOKEN")
    require(cfg.keys() <= allowed, "unknown relay option")
    return url


class Rabbit:
    """One channel, one manual-ack delivery or one unconfirmed publish at a time."""

    def __init__(self, cfg, url):
        import pika
        from pika.adapters.asyncio_connection import AsyncioConnection

        self.queue = cfg["queue"]
        self.loop = asyncio.get_running_loop()
        self.closed = self.loop.create_future()
        self.status = None
        self.failed = self.loop.create_future()
        self.channel = None
        self.delivery = self.loop.create_future()
        self.confirmation = None
        self.sequence = 0
        self.ready = self.loop.create_future()
        tls = None
        if url.scheme == "amqps":
            tls = pika.SSLOptions(ssl.create_default_context(), url.hostname)
        params = pika.ConnectionParameters(
            host=url.hostname, port=url.port, virtual_host=url.path.lstrip("/") or "/",
            credentials=pika.PlainCredentials(secret("STREAMBRIDGE_RABBIT_USER"),
                                              secret("STREAMBRIDGE_RABBIT_PASSWORD")),
            client_properties={"connection_name": cfg["id"]}, ssl_options=tls,
            heartbeat=15, socket_timeout=4, stack_timeout=6, blocked_connection_timeout=6,
            frame_max=32768, max_inbound_message_body_size=MAX_EVENT)
        self.connection = AsyncioConnection(params, on_open_callback=self.open,
                                            on_open_error_callback=self.disconnect,
                                            on_close_callback=self.disconnect, custom_ioloop=self.loop)

    def disconnect(self, *_):
        if not self.closed.done():
            if self.status:
                self.status.count("disconnects")
                self.status.schedule(self.status.next_write)
            self.closed.set_result(None)

    def fail(self, *_):
        if not self.failed.done():
            self.failed.set_result(None)

    def returned(self, *_):
        if not self.failed.done():
            self.failed.set_result(DeliveryRejected("unroutable"))

    def open(self, connection):
        connection.channel(on_open_callback=self.ready.set_result)

    async def wait(self, future, timeout=8):
        done, _ = await asyncio.wait((future, self.failed, self.closed), timeout=timeout,
                                     return_when=asyncio.FIRST_COMPLETED)
        if self.failed.done():
            raise self.failed.result() or ConnectionError()
        if self.closed.done():
            raise ConnectionError
        if future not in done:
            raise asyncio.TimeoutError
        return future.result()

    async def pause(self, interval):
        done, _ = await asyncio.wait((self.failed, self.closed), timeout=interval,
                                     return_when=asyncio.FIRST_COMPLETED)
        if done:
            raise ConnectionError

    async def start(self, direction, status=None):
        self.channel = await self.wait(self.ready)
        self.channel.add_on_close_callback(self.fail)
        configured = self.loop.create_future()
        if direction == "input":
            self.channel.add_on_cancel_callback(self.fail)
            self.channel.basic_qos(prefetch_count=1, callback=configured.set_result)
            await self.wait(configured)
            consuming = self.loop.create_future()
            self.channel.basic_consume(self.queue, self.receive, callback=consuming.set_result)
            await self.wait(consuming)
        else:
            self.channel.add_on_return_callback(self.returned)
            self.channel.confirm_delivery(self.confirm, callback=configured.set_result)
            await self.wait(configured)
        # Count only closures observed after setup and before local teardown.
        self.status = status

    def receive(self, channel, method, properties, body):
        if self.delivery.done():
            self.fail()
            return
        self.delivery.set_result((method.delivery_tag, body))

    async def read(self, once):
        return await self.wait(self.delivery, 10 if once else None)

    async def acknowledge(self, tag, identifier, outcome):
        if self.closed.done() or self.failed.done() or not self.channel.is_open:
            raise ConnectionError
        self.delivery = self.loop.create_future()
        if outcome in ACCEPTED:
            self.channel.basic_ack(delivery_tag=tag)
        else:
            self.channel.basic_reject(delivery_tag=tag, requeue=False)

    def confirm(self, frame):
        import pika

        if not self.confirmation or self.confirmation.done():
            return
        method = frame.method
        if method.delivery_tag == self.sequence or method.multiple and method.delivery_tag == 0:
            self.confirmation.set_result(isinstance(method, pika.spec.Basic.Ack))
        else:
            self.fail()

    async def publish(self, identifier, body, ttl_ms):
        import pika

        self.confirmation = self.loop.create_future()
        self.sequence += 1
        properties = pika.BasicProperties(content_type="application/json", delivery_mode=2,
                                          expiration=str(ttl_ms), message_id=identifier)
        self.channel.basic_publish(exchange="", routing_key=self.queue, body=body,
                                   mandatory=True, properties=properties)
        if not await self.wait(self.confirmation):
            raise DeliveryRejected("nack")

    async def close(self):
        self.status = None
        if not self.connection.is_closed and not self.connection.is_closing:
            self.connection.close()
        try:
            await asyncio.wait_for(asyncio.shield(self.closed), 1)
        except asyncio.TimeoutError:
            pass
        finally:
            if not self.connection.is_closed and not self.closed.done():
                # The pinned Pika version offers no public force-close after
                # close() starts. Abort if the peer never acknowledges it.
                self.connection._adapter_disconnect_stream()


class WebSocket:
    def __init__(self, ws, direction):
        self.ws = ws
        self.direction = direction
        self.pending = None

    async def read(self, once):
        message, self.pending = self.pending, None
        if message is None:
            if once:
                message = await asyncio.wait_for(self.ws.receive_str(), 10)
            else:
                message = await self.ws.receive_str()
        return None, message.encode()

    async def watch_control_frames(self):
        if self.direction == "input":
            self.pending = await self.ws.receive_str()
        # Keep reading control frames even after one event is waiting for
        # its slot. A second data frame before the receipt violates the protocol.
        await self.ws.receive_str()
        raise ConnectionError

    async def pause(self, interval):
        # Bound the whole pause so pings cannot starve polls.
        try:
            await asyncio.wait_for(self.watch_control_frames(), interval)
        except asyncio.TimeoutError:
            return

    async def acknowledge(self, tag, identifier, outcome):
        await asyncio.wait_for(self.ws.send_json({"id": identifier, "status": outcome}), 5)

    async def publish(self, identifier, body, ttl_ms):
        await asyncio.wait_for(self.ws.send_str(body.decode()), 5)
        _, reply = await self.read(True)
        receipt = parse(reply)
        require(isinstance(receipt, dict) and receipt.get("id") == identifier, "unconfirmed websocket event")
        state = receipt.get("status")
        if state == "rejected":
            raise DeliveryRejected("peer_rejected")
        require(state in ACCEPTED, "unconfirmed websocket event")


@asynccontextmanager
async def connect(cfg, session, url, status=None):
    if url.scheme in ("amqp", "amqps"):
        broker = Rabbit(cfg, url)
        try:
            await broker.start(cfg["direction"], status)
            yield broker
        finally:
            await broker.close()
    else:
        from aiohttp import ClientWSTimeout

        headers = {"Authorization": "Bearer " + secret("STREAMBRIDGE_BROKER_TOKEN"),
                   "X-Connection-Id": cfg["id"]}
        async with session.ws_connect(cfg["endpoint"], headers=headers, max_msg_size=MAX_EVENT + 1,
                                      compress=0, heartbeat=15, timeout=ClientWSTimeout(ws_close=1)) as ws:
            try:
                yield WebSocket(ws, cfg["direction"])
            finally:
                if status and ws.closed:
                    status.count("disconnects")


async def forward(cfg, gateway, message, status=None):
    from aiohttp import ClientError

    identifier = event_id(cfg["id"], message["id"])
    for attempt, delay in enumerate((1, 2, 0)):
        try:
            check_age(message["sampled_at_ms"], cfg["max_age"])
        except InputError:
            return "rejected", "sample_timestamp"
        if status and attempt:
            status.count("retries")
            status.phase("busy", "gateway")
        try:
            return await gateway.event(cfg, identifier, message["value"]), None
        except GatewayError as exc:
            reason = gateway_failure(exc)
            if exc.reason in ("processing", "receipt_unconfirmed"):
                if not delay:
                    return "rejected", "receipt_unconfirmed"
            elif exc.status != 429 and exc.status < 500:
                return "rejected", reason
        except asyncio.TimeoutError:
            reason = "timeout"
        except (ClientError, OSError):
            reason = "gateway"
        if delay:
            if status:
                status.mark_error(reason, "gateway")
                status.phase("backoff", "gateway", delay)
            await asyncio.sleep(delay)
    return "rejected", "retry_exhausted"


async def ingest(cfg, broker, gateway, once, status=None):
    if status:
        status.phase("ready", "receive")
    tag, raw = await broker.read(once)
    if status:
        status.count("received")
        status.begin("gateway")
    identifier = ""
    try:
        require(len(raw) <= MAX_EVENT, "event too large")
        message = parse(raw)
        require(isinstance(message, dict) and message.keys() == {"id", "sampled_at_ms", "value"} and
                NAME.fullmatch(message["id"]), "invalid event envelope")
        identifier = message["id"]
        outcome, reason = await forward(cfg, gateway, message, status)
    except (ValueError, TypeError, OverflowError, RecursionError):
        outcome, reason = "rejected", "invalid_message"
    if status:
        stage = "validate" if reason in ("invalid_message", "sample_timestamp") else "gateway"
        status.record_result(outcome, reason, stage)
        status.phase("busy", "ack")
    await broker.acknowledge(tag, identifier, outcome)
    if status:
        status.count("ack_sent" if outcome in ACCEPTED else "reject_sent")
        status.finish()
    return outcome, reason


async def export(cfg, broker, gateway, previous, status=None):
    if status:
        status.begin("gateway")
    current = await gateway.variable(cfg["variable"])
    if current is None:
        if status:
            status.finish("idle")
        return previous
    expiry = gateway_time_ms(current["expires_at"])
    sampled = now_ms()
    remaining = expiry - sampled
    identifier = event_id(cfg["id"], [cfg["variable"], current["revision"], current["expires_at"]])
    if identifier == previous or remaining <= 0:
        if status:
            status.finish("idle")
        return previous
    body = dump({"id": identifier, "sampled_at_ms": sampled, "value": current["value"]})
    require(len(body) <= MAX_EVENT, "variable message exceeds 16 KiB")
    if status:
        status.phase("busy", "publish")
    await broker.publish(identifier, body, remaining)
    if status:
        status.finish("confirmed")
    return identifier


async def run(cfg, config, once, status=None):
    url = validate(cfg)
    if status:
        status.start("relay", url.scheme, cfg["direction"])
    async with http_session() as session:
        gateway = Gateway(cfg, session)
        previous = None
        failures = 0
        last = None
        while True:
            try:
                if status:
                    status.phase("connecting", "connect")
                async with connect(cfg, session, url, status) as broker:
                    if status:
                        status.connected()
                    while True:
                        if cfg["direction"] == "input":
                            outcome, reason = await ingest(cfg, broker, gateway, once, status)
                        else:
                            sent = await export(cfg, broker, gateway, previous, status)
                            outcome = "confirmed" if previous != sent else "idle"
                            reason = None
                            previous = sent
                        if (outcome, reason) != last and outcome != "idle":
                            suffix = f" ({reason})" if reason else ""
                            print(f"投递状态 {outcome}{suffix}", file=sys.stderr)
                            last = (outcome, reason)
                        failures = 0
                        if once:
                            return int(outcome in ("rejected", "idle"))
                        if status:
                            status.phase("idle" if outcome == "idle" else "ready", "receive")
                        await broker.pause(cfg["interval"])
            except Exception as exc:
                if not failures:
                    reason = gateway_failure(exc) if isinstance(exc, GatewayError) else type(exc).__name__
                    print(f"消息通道异常 ({reason})", file=sys.stderr)
                failures = min(5, failures + 1)
                if status:
                    status.failure(exc, 0 if once else 2 ** failures)
                if once:
                    return 1
                last = None
                await asyncio.sleep(2 ** failures)


if __name__ == "__main__":
    cli(__doc__, run)
