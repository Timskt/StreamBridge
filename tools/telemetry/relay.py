"""Bridge one trusted RabbitMQ queue or WebSocket to a graph or web variable."""

import asyncio
from contextlib import asynccontextmanager, suppress
from datetime import datetime
import re
import ssl
import sys

from gateway import (GRAPH, MAX_EVENT, NAME, Gateway, GatewayError, check_age, cli, dump,
                     endpoint, event_id, http_session, now_ms, number, parse, require,
                     secret, validate_gateway, validate_target)


ACCEPTED = ("accepted", "duplicate", "pending")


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
        require(NAME.fullmatch(cfg["queue"]) and re.fullmatch(r"/?[A-Za-z0-9_.-]*", url.path),
                "invalid RabbitMQ queue or virtual host")
        secret("STREAMBRIDGE_RABBIT_USER")
        secret("STREAMBRIDGE_RABBIT_PASSWORD")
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
            self.closed.set_result(None)

    def open(self, connection):
        connection.channel(on_open_callback=self.ready.set_result)

    async def wait(self, future, timeout=8):
        done, _ = await asyncio.wait((future, self.closed), timeout=timeout, return_when=asyncio.FIRST_COMPLETED)
        if future not in done or self.closed.done():
            raise ConnectionError
        return future.result()

    async def start(self, direction):
        self.channel = await self.wait(self.ready)
        self.channel.add_on_close_callback(self.disconnect)
        configured = self.loop.create_future()
        if direction == "input":
            self.channel.add_on_cancel_callback(self.disconnect)
            self.channel.basic_qos(prefetch_count=1, callback=configured.set_result)
            await self.wait(configured)
            self.channel.basic_consume(self.queue, self.receive)
        else:
            self.channel.add_on_return_callback(self.disconnect)
            self.channel.confirm_delivery(self.confirm, callback=configured.set_result)
            await self.wait(configured)

    def receive(self, channel, method, properties, body):
        if self.delivery.done():
            self.disconnect()
            return
        self.delivery.set_result((method.delivery_tag, body))

    async def read(self, once):
        return await self.wait(self.delivery, 10 if once else None)

    async def acknowledge(self, tag, identifier, outcome):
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
        accepted = isinstance(method, pika.spec.Basic.Ack) and (
            method.delivery_tag == self.sequence or method.multiple and method.delivery_tag == 0)
        self.confirmation.set_result(accepted)

    async def publish(self, identifier, body, ttl_ms):
        import pika

        self.confirmation = self.loop.create_future()
        self.sequence += 1
        properties = pika.BasicProperties(content_type="application/json", delivery_mode=2,
                                          expiration=str(ttl_ms), message_id=identifier)
        self.channel.basic_publish(exchange="", routing_key=self.queue, body=body,
                                   mandatory=True, properties=properties)
        if not await self.wait(self.confirmation):
            raise ConnectionError

    async def close(self):
        if not self.connection.is_closed and not self.connection.is_closing:
            self.connection.close()
        with suppress(asyncio.TimeoutError):
            await asyncio.wait_for(asyncio.shield(self.closed), 2)


class WebSocket:
    def __init__(self, ws):
        self.ws = ws

    async def read(self, once):
        message = await self.ws.receive_str(timeout=10 if once else None)
        return None, message.encode()

    async def acknowledge(self, tag, identifier, outcome):
        await asyncio.wait_for(self.ws.send_json({"id": identifier, "status": outcome}), 5)

    async def publish(self, identifier, body, ttl_ms):
        await asyncio.wait_for(self.ws.send_str(body.decode()), 5)
        _, reply = await self.read(True)
        receipt = parse(reply)
        require(receipt["id"] == identifier and receipt["status"] in ACCEPTED, "unconfirmed websocket event")


@asynccontextmanager
async def connect(cfg, session, url):
    if url.scheme in ("amqp", "amqps"):
        broker = Rabbit(cfg, url)
        try:
            await broker.start(cfg["direction"])
            yield broker
        finally:
            await broker.close()
    else:
        headers = {"Authorization": "Bearer " + secret("STREAMBRIDGE_BROKER_TOKEN"),
                   "X-Connection-Id": cfg["id"]}
        async with session.ws_connect(cfg["endpoint"], headers=headers, max_msg_size=MAX_EVENT + 1,
                                      compress=0, heartbeat=15) as ws:
            yield WebSocket(ws)


async def forward(cfg, gateway, message):
    identifier = event_id(cfg["id"], message["id"])
    for delay in (1, 2, 0):
        check_age(message["sampled_at_ms"], cfg["max_age"])
        try:
            return await gateway.event(cfg, identifier, message["value"])
        except GatewayError as exc:
            if exc.status != 429 and exc.status < 500:
                return "rejected"
        except (OSError, asyncio.TimeoutError):
            pass
        if delay:
            await asyncio.sleep(delay)
    return "rejected"


async def ingest(cfg, broker, gateway, once):
    tag, raw = await broker.read(once)
    identifier = ""
    try:
        require(len(raw) <= MAX_EVENT, "event too large")
        message = parse(raw)
        require(isinstance(message, dict) and message.keys() == {"id", "sampled_at_ms", "value"} and
                NAME.fullmatch(message["id"]), "invalid event envelope")
        identifier = message["id"]
        outcome = await forward(cfg, gateway, message)
    except (ValueError, TypeError, OverflowError, RecursionError):
        outcome = "rejected"
    await broker.acknowledge(tag, identifier, outcome)
    return outcome


async def export(cfg, broker, gateway, previous):
    current = await gateway.variable(cfg["variable"])
    if current is None:
        return previous
    expiry_text = current["expires_at"].replace("Z", "+00:00")
    # Python 3.10 accepts at most six fractional digits, while Go's RFC3339Nano
    # JSON timestamps contain up to nine. Truncate only sub-microsecond precision.
    expiry_text = re.sub(r"(\.\d{6})\d+(?=[+-]\d{2}:\d{2}$)", r"\1", expiry_text)
    expiry = datetime.fromisoformat(expiry_text)
    sampled = now_ms()
    remaining = int(expiry.timestamp() * 1000) - sampled
    identifier = event_id(cfg["id"], [cfg["variable"], current["revision"], current["expires_at"]])
    if identifier == previous or remaining <= 0:
        return previous
    body = dump({"id": identifier, "sampled_at_ms": sampled, "value": current["value"]})
    require(len(body) <= MAX_EVENT, "variable message exceeds 16 KiB")
    await broker.publish(identifier, body, remaining)
    return identifier


async def run(cfg, config, once):
    url = validate(cfg)
    async with http_session() as session:
        gateway = Gateway(cfg, session)
        previous = None
        failures = 0
        last = ""
        while True:
            try:
                async with connect(cfg, session, url) as broker:
                    while True:
                        if cfg["direction"] == "input":
                            outcome = await ingest(cfg, broker, gateway, once)
                        else:
                            sent = await export(cfg, broker, gateway, previous)
                            outcome = "confirmed" if previous != sent else "idle"
                            previous = sent
                        if outcome != last and outcome != "idle":
                            print(f"投递状态 {outcome}", file=sys.stderr)
                            last = outcome
                        failures = 0
                        if once:
                            return int(outcome in ("rejected", "idle"))
                        await asyncio.sleep(cfg["interval"])
            except Exception as exc:
                if not failures:
                    print(f"消息通道异常 ({type(exc).__name__})", file=sys.stderr)
                if once:
                    return 1
                failures = min(5, failures + 1)
                last = ""
                await asyncio.sleep(2 ** failures)


if __name__ == "__main__":
    cli(__doc__, run)
