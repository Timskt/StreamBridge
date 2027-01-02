"""Local AMQP peer, WebSockets, inference endpoint and optional real gateway."""

import asyncio
from datetime import datetime, timedelta, timezone
import hmac
import os
from pathlib import Path
import re
import secrets
import socket
import sys
import tempfile
import time
import unittest
from unittest.mock import AsyncMock, patch

from aiohttp import ClientSession, WSMsgType, web
from aiohttp.test_utils import make_mocked_request
import pika
from pika import frame, spec
from pymodbus.datastore import ModbusDeviceContext, ModbusSequentialDataBlock, ModbusServerContext
from pymodbus.server import ModbusTcpServer

import detect
import gateway
import notify
import relay
import adapter_status


HERE = Path(__file__).resolve().parent
EXECUTABLE = os.getenv("STREAMBRIDGE_TEST_GATEWAY")
BOX = {"label": "人员", "score": 0.9, "x": 0.25, "y": 0.5, "width": 0.25, "height": 0.25}


class Peer:
    """A single loopback AMQP 0-9-1 exchange using Pika's wire frames."""

    def __init__(self, body=None, ack=True, close_ack=True, disconnect_first_ack=False, disconnect_after_confirm=None):
        self.body = body
        self.ack = ack
        self.close_ack = close_ack
        self.disconnect_first_ack = disconnect_first_ack
        self.disconnect_after_confirm = disconnect_after_confirm
        self.done = asyncio.get_running_loop().create_future()
        self.published = asyncio.Queue()
        self.settled = asyncio.Queue()
        self.messages = []
        self.connections = 0
        self.active = 0

    async def serve(self, reader, writer):
        def send(channel, method):
            writer.write(frame.Method(channel, method).marshal())

        async def read():
            head = await reader.readexactly(7)
            size = int.from_bytes(head[3:], "big")
            data = head + await reader.readexactly(size + 1)
            return frame.decode_frame(data)[1]

        try:
            self.connections += 1
            connection = self.connections
            self.active += 1
            await reader.readexactly(8)
            send(0, spec.Connection.Start(server_properties={
                "capabilities": {"basic.nack": True, "publisher_confirms": True}}))
            await read()  # Never store or print client authentication frames.
            send(0, spec.Connection.Tune(frame_max=32768, heartbeat=15))
            await read()
            await read()
            send(0, spec.Connection.OpenOk())
            sequence = 0
            while True:
                item = await read()
                if isinstance(item, frame.Heartbeat):
                    writer.write(frame.Heartbeat().marshal())
                    continue
                method = item.method
                channel = item.channel_number
                if isinstance(method, spec.Channel.Open):
                    send(channel, spec.Channel.OpenOk())
                elif isinstance(method, spec.Basic.Qos):
                    self.prefetch = method.prefetch_count
                    send(channel, spec.Basic.QosOk())
                elif isinstance(method, spec.Basic.Consume):
                    self.manual = not method.no_ack
                    send(channel, spec.Basic.ConsumeOk(method.consumer_tag))
                    redelivered = self.disconnect_first_ack and connection > 1
                    send(channel, spec.Basic.Deliver(method.consumer_tag, 1, redelivered, "", method.queue))
                    writer.write(frame.Header(channel, len(self.body), pika.BasicProperties()).marshal())
                    writer.write(frame.Body(channel, self.body).marshal())
                elif isinstance(method, (spec.Basic.Ack, spec.Basic.Reject)):
                    self.messages.append(method)
                    self.settled.put_nowait(method)
                    if self.disconnect_first_ack and connection == 1 and isinstance(method, spec.Basic.Ack):
                        return
                elif isinstance(method, spec.Confirm.Select):
                    self.confirms = True
                    send(channel, spec.Confirm.SelectOk())
                elif isinstance(method, spec.Basic.Publish):
                    header = await read()
                    content = await read()
                    message = (method, header.properties, content.fragment)
                    self.messages.append(message)
                    self.published.put_nowait(message)
                    sequence += 1
                    ack = await self.ack() if callable(self.ack) else self.ack
                    if ack == "return":
                        send(channel, spec.Basic.Return(312, "NO_ROUTE", method.exchange, method.routing_key))
                        writer.write(header.marshal())
                        writer.write(content.marshal())
                    if ack is not None:
                        send(channel, spec.Basic.Ack(sequence) if ack else spec.Basic.Nack(sequence))
                    if self.disconnect_after_confirm is not None and connection == 1:
                        await writer.drain()
                        await self.disconnect_after_confirm.wait()
                        return
                elif isinstance(method, spec.Basic.Cancel):
                    send(channel, spec.Basic.CancelOk(method.consumer_tag))
                elif isinstance(method, spec.Channel.Close):
                    if self.close_ack:
                        send(channel, spec.Channel.CloseOk())
                elif isinstance(method, spec.Connection.Close):
                    send(0, spec.Connection.CloseOk())
                    await writer.drain()
                    return
                else:
                    raise RuntimeError(type(method).__name__)
        except asyncio.IncompleteReadError:
            pass
        except Exception as exc:
            if not self.done.done():
                self.done.set_exception(exc)
        finally:
            self.active -= 1
            writer.close()
            await writer.wait_closed()
            if not self.done.done():
                self.done.set_result(True)


class Adapters(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.creds = {name: secrets.token_hex(16) for name in (
            "STREAMBRIDGE_ADAPTER_CODE", "STREAMBRIDGE_MODEL_TOKEN", "STREAMBRIDGE_BROKER_TOKEN",
            "STREAMBRIDGE_RABBIT_USER", "STREAMBRIDGE_RABBIT_PASSWORD", "STREAMBRIDGE_WEBHOOK_SECRET")}
        self.origin = "http://127.0.0.1:18080"

    def test_gateway_rfc3339_nano_on_python310(self):
        text = "2027-01-01T12:00:00"
        baseline = 1798804800000
        for width in range(10):
            digits = "123456789"[:width]
            fraction = "." + digits if digits else ""
            millis = int(digits[:3].ljust(3, "0"))
            with self.subTest(width=width):
                self.assertEqual(gateway.gateway_time_ms(text + fraction + "Z", utc_only=True), baseline + millis)
                self.assertEqual(gateway.gateway_time_ms("2027-01-01T17:30:00" + fraction + "+05:30"), baseline + millis)
        for value in (text, text + ".Z", text + ".1234567890Z", text + "+00:60", text + "+24:00"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                gateway.gateway_time_ms(value)
        with self.assertRaises(ValueError):
            gateway.gateway_time_ms(text + "+00:00", utc_only=True)

    async def http(self, routes):
        app = web.Application(client_max_size=8 << 20)
        app.add_routes(routes)
        runner = web.AppRunner(app, access_log=None)
        await runner.setup()
        self.addAsyncCleanup(runner.cleanup)
        site = web.TCPSite(runner, "127.0.0.1", 0)
        await site.start()
        return "http://127.0.0.1:" + str(runner.addresses[0][1])

    async def adapter(self, name, cfg, *, once=False, code=None, status=None, extra=None):
        config = self.root / (name + ".json")
        config.write_bytes(gateway.dump(cfg))
        credentials = self.creds.copy()
        if code is not None:
            credentials["STREAMBRIDGE_ADAPTER_CODE"] = code
        args = ["--once"] if once else []
        if status:
            args.extend(["--status-id", status])
            credentials["STREAMBRIDGE_TELEMETRY_STATUS"] = str(self.root)
        proc = await asyncio.create_subprocess_exec(
            sys.executable, str(HERE / (name + ".py")), str(config), *args,
            env=os.environ | credentials | (extra or {}), stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE)

        async def cleanup():
            if proc.returncode is None:
                proc.kill()
                await proc.wait()

        self.addAsyncCleanup(cleanup)
        return proc

    async def adapter_logs(self, proc, *, code=None, timeout=22):
        try:
            out, err = await asyncio.wait_for(proc.communicate(), timeout=timeout)
        finally:
            if proc.returncode is None:
                proc.kill()
                await proc.wait()
        credentials = [*self.creds.values(), *([code] if code is not None else [])]
        self.assertFalse(any(value.encode() in out + err for value in credentials), "credential in logs")
        self.assertFalse(out)
        return err

    async def cli(self, name, cfg, success=True, *, code=None):
        proc = await self.adapter(name, cfg, once=True, code=code)
        err = await self.adapter_logs(proc, code=code)
        self.assertEqual(proc.returncode, 0 if success else 1, err.decode())
        return err

    def observation(self, alias):
        with patch.dict(os.environ, {"STREAMBRIDGE_TELEMETRY_STATUS": str(self.root)}):
            summary = adapter_status.read_status(alias)
        self.assertNotEqual(summary["health"], "unavailable")
        data = gateway.dump(summary)
        self.assertFalse(any(value.encode() in data for value in self.creds.values()))
        for field in (b"127.0.0.1", b"private-marker", b"sample-variable", b"hidden-graph"):
            self.assertNotIn(field, data)
        return summary

    async def test_status_concurrent_alias_cancel_and_retry(self):
        delivered = asyncio.Event()
        retries = 0

        async def receive(request):
            nonlocal retries
            self.check_gateway(request)
            retries += 1
            if retries == 1:
                raise web.HTTPTooManyRequests()
            if retries == 2:
                return web.json_response({"accepted": True, "pending": False})
            return web.Response(status=409, headers={"X-Workflow-Reason": "duplicate", "X-Workflow-Delivery": "succeeded"})

        async def waiting(request):
            ws = web.WebSocketResponse()
            await ws.prepare(request)
            delivered.set()
            async for _ in ws:
                self.fail("an idle WebSocket unexpectedly sent data")
            return ws

        self.origin = await self.http([web.post("/api/workflow/input", receive)])
        receiver = await self.http([web.get("/messages", waiting)])
        socket_cfg = {"id": "private-marker", "endpoint": receiver.replace("http://", "ws://") + "/messages",
                      "gateway": self.origin, "graph": "hidden-graph", "direction": "input"}
        monitor = await self.adapter("relay", socket_cfg, status="watcher")
        await asyncio.wait_for(delivered.wait(), 6)
        conflict = await self.adapter("relay", socket_cfg, status="watcher", once=True)
        err = await self.adapter_logs(conflict, timeout=4)
        self.assertEqual(conflict.returncode, 2)
        self.assertIn("别名已被占用".encode(), err)
        self.assertIsNone(monitor.returncode)
        envelope = gateway.dump({"id": "private-marker", "sampled_at_ms": gateway.now_ms(), "value": "private-marker"})
        cfg, peer = await self.amqp(body=envelope, disconnect_first_ack=True)
        proc = await self.adapter("relay", cfg | {"graph": "hidden-graph", "interval": 0.25}, status="events")
        for _ in range(2):
            self.assertIsInstance(await asyncio.wait_for(peer.settled.get(), 8), spec.Basic.Ack)
        self.assertEqual(retries, 3)
        await asyncio.sleep(0.3)
        monitor.terminate()
        proc.terminate()
        for process in (monitor, proc):
            await self.adapter_logs(process, timeout=5)
            self.assertEqual(process.returncode, 0)
        summary = self.observation("events")
        self.assertEqual(summary["health"], "stopped")
        self.assertEqual((summary["inflight"], summary["peak"]), (0, 1))
        for key, expected in (("connections", 2), ("reconnects", 1), ("retries", 1), ("ack_sent", 2),
                              ("accepted", 1), ("duplicate", 1), ("received", 2)):
            self.assertEqual(summary["counts"][key], expected)
        self.assertEqual(self.observation("watcher")["peak"], 0)
        with patch.dict(os.environ, {"STREAMBRIDGE_TELEMETRY_STATUS": str(self.root)}):
            # Both names can be reacquired after cancellation, including the idle connection.
            for alias in ("watcher", "events"):
                adapter_status.StatusFile(alias, writer=True).close()
        self.assertEqual(peer.active, 0)

    async def test_status_publication_nack_and_receipt(self):
        async def variable(request):
            self.check_gateway(request)
            return web.json_response({"variable": {"revision": 1, "value": "private-marker",
                                                    "expires_at": "2099-01-01T00:00:00Z"}})

        self.origin = await self.http([web.get("/api/variables", variable)])
        for reply, error in ((True, ""), (False, "nack"), ("return", "unroutable")):
            cfg, peer = await self.amqp(ack=reply)
            proc = await self.adapter("relay", cfg | {"direction": "output", "variable": "sample-variable"},
                                      once=True, status="publish")
            await self.adapter_logs(proc)
            self.assertEqual(proc.returncode, int(bool(error)))
            await asyncio.wait_for(peer.done, 4)
            summary = self.observation("publish")
            self.assertEqual(summary["last_error"], error)
            self.assertEqual(summary["counts"].get("confirmed", 0), int(not error))
            self.assertEqual(summary["counts"].get("negative_acks", 0), int(bool(error)))
            self.assertEqual(summary["counts"].get("unconfirmed", 0), 0)

    async def test_status_gateway_receipt_precedes_lost_ack(self):
        # The gateway accepted the event, but the consumer could not submit
        # its ACK before the peer disconnected. Keep both observations.
        body = gateway.dump({"id": "message-1", "sampled_at_ms": gateway.now_ms(), "value": 42})
        broker, client = AsyncMock(), AsyncMock()
        broker.read.return_value = (1, body)
        broker.acknowledge.side_effect = ConnectionError("private-marker")
        client.event.return_value = "pending"
        with patch.dict(os.environ, {"STREAMBRIDGE_TELEMETRY_STATUS": str(self.root)}):
            status = adapter_status.AdapterStatus("ack-test")
            self.addCleanup(status.close)
            status.start("relay", "amqp", "input")
            with self.assertRaises(ConnectionError) as error:
                await relay.ingest({"id": "events", "max_age": 30}, broker, client, True, status)
            status.failure(error.exception)
            status.close(failed=True)
        summary = self.observation("ack-test")
        self.assertEqual(summary["health"], "failed")
        self.assertEqual(summary["last_error_stage"], "ack")
        self.assertEqual(summary["counts"], {"received": 1, "pending": 1, "failed": 1, "unconfirmed": 1})

    async def test_status_websocket_input_interval_and_output_rejection(self):
        outcomes = asyncio.Queue()
        pongs = asyncio.Queue()

        async def receive(request):
            self.check_gateway(request)
            return web.json_response({"accepted": True, "pending": True}, status=202)

        async def variable(request):
            self.check_gateway(request)
            return web.json_response({"variable": {"revision": 1, "value": 42, "expires_at": "2099-01-01T00:00:00.1Z"}})

        async def events(request):
            ws = web.WebSocketResponse(autoping=False)
            await ws.prepare(request)
            if request.headers["X-Connection-Id"] == "incoming":
                for index in range(2):
                    await ws.send_json({"id": str(index), "sampled_at_ms": gateway.now_ms(), "value": 42})
                    if index == 1:
                        await ws.ping(b"queued-event")
                        pong = await ws.receive(timeout=4)
                        pongs.put_nowait((time.monotonic(), pong.type, pong.data))
                    ack = await ws.receive_json(timeout=4)
                    outcomes.put_nowait((time.monotonic(), ack))
                async for _ in ws:
                    self.fail("unexpected input reply")
            else:
                published = await ws.receive_json(timeout=4)
                await ws.send_json({"id": published["id"], "status": "rejected"})
                await ws.close()
            return ws

        self.origin = await self.http([web.post("/api/workflow/input", receive), web.get("/api/variables", variable)])
        server = await self.http([web.get("/events", events)])
        cfg = {"gateway": self.origin, "endpoint": server.replace("http://", "ws://") + "/events", "interval": 0.5}
        proc = await self.adapter("relay", cfg | {"direction": "input", "id": "incoming", "graph": "hidden-graph"},
                                  status="ws-in")
        first, second = [await asyncio.wait_for(outcomes.get(), 6) for _ in range(2)]
        pong_time, pong_type, pong_data = await asyncio.wait_for(pongs.get(), 4)
        self.assertEqual((pong_type, pong_data), (WSMsgType.PONG, b"queued-event"))
        self.assertGreaterEqual(second[0] - first[0], 0.4)
        self.assertLess(pong_time, second[0] - 0.1)
        self.assertEqual([first[1], second[1]], [{"id": "0", "status": "pending"}, {"id": "1", "status": "pending"}])
        proc.terminate()
        await self.adapter_logs(proc, timeout=5)
        self.assertEqual(self.observation("ws-in")["counts"], {"connections": 1, "disconnects": 0, "received": 2,
                                                           "pending": 2, "ack_sent": 2})
        proc = await self.adapter("relay", cfg | {"direction": "output", "id": "outgoing", "variable": "sample-variable"},
                                  status="ws-out", once=True)
        await self.adapter_logs(proc)
        summary = self.observation("ws-out")
        self.assertEqual((summary["health"], summary["last_error"]), ("failed", "peer_rejected"))
        self.assertEqual(summary["counts"], {"connections": 1, "disconnects": 0, "failed": 1, "negative_acks": 1})

    async def test_status_relay_detects_idle_disconnect(self):
        for protocol in ("amqp", "ws"):
            with self.subTest(protocol=protocol):
                disconnect = asyncio.Event()
                confirmed = asyncio.Event()
                reconnected = asyncio.Event()
                polls = 0

                async def variable(request):
                    nonlocal polls
                    self.check_gateway(request)
                    polls += 1
                    if polls == 2:
                        reconnected.set()
                    return web.json_response({"variable": {"revision": 1, "value": 42,
                                                            "expires_at": "2099-01-01T00:00:00Z"}})

                async def websocket(request):
                    ws = web.WebSocketResponse(autoping=False)
                    await ws.prepare(request)
                    if polls == 0:
                        body = await ws.receive_json(timeout=2)
                        await ws.send_json({"id": body["id"], "status": "accepted"})
                        await disconnect.wait()
                        await ws.ping(b"status-test")
                        reply = await ws.receive(timeout=2)
                        if reply.type == WSMsgType.PONG and reply.data == b"status-test":
                            confirmed.set()
                        await ws.close()
                    else:
                        async for _ in ws:
                            self.fail("reconnect unexpectedly resent a confirmed variable")
                    return ws

                self.origin = await self.http([web.get("/api/variables", variable)])
                if protocol == "amqp":
                    cfg, peer = await self.amqp(disconnect_after_confirm=disconnect)
                else:
                    origin = await self.http([web.get("/events", websocket)])
                    cfg = {"id": "private-marker", "endpoint": origin.replace("http://", "ws://") + "/events",
                           "gateway": self.origin}
                proc = await self.adapter("relay", cfg | {"direction": "output", "variable": "sample-variable",
                                                          "interval": 3600}, status=protocol)
                notice = await asyncio.wait_for(proc.stderr.readline(), 6)
                self.assertTrue(notice.strip() == "投递状态 confirmed".encode())
                self.assertEqual(polls, 1)
                disconnect.set()
                if protocol == "ws":
                    await asyncio.wait_for(confirmed.wait(), 3)
                await asyncio.wait_for(reconnected.wait(), 5)
                proc.terminate()
                await self.adapter_logs(proc, timeout=5)
                snapshot = self.observation(protocol)
                self.assertEqual(snapshot["last_error_stage"], "receive")
                self.assertEqual(snapshot["counts"].get("confirmed"), 1)
                self.assertEqual(snapshot["counts"].get("disconnects"), 1)
                self.assertEqual(snapshot["counts"].get("reconnects"), 1)
                self.assertEqual(snapshot["state"], "stopped")
                if protocol == "amqp":
                    self.assertEqual(len(peer.messages), 1)
                    self.assertEqual(peer.active, 0)

    async def test_status_notify_busy_and_unconfirmed_cancel(self):
        cfg, peer = await self.amqp(ack=None)
        with socket.socket() as port:
            port.bind(("127.0.0.1", 0))
            listen_port = port.getsockname()[1]
        request_cfg = {key: cfg[key] for key in ("id", "queue", "endpoint")}
        request_cfg.update(receiver="operations", listen_port=listen_port)
        proc = await self.adapter("notify", request_cfg, status="notices")
        body, headers = self.notification_request()
        url = f"http://127.0.0.1:{listen_port}/workflow"
        async with ClientSession(trust_env=False) as session:
            for _ in range(100):
                try:
                    _, writer = await asyncio.open_connection("127.0.0.1", listen_port)
                except OSError:
                    await asyncio.sleep(0.05)
                else:
                    writer.close()
                    await writer.wait_closed()
                    break
            else:
                self.fail("notification listener did not start")
            async with session.post(url, data=body, headers={}) as response:
                self.assertEqual(response.status, 401)
            request = asyncio.ensure_future(session.post(url, data=body, headers=headers))
            await asyncio.wait_for(peer.published.get(), 4)
            async with session.post(url, data=body, headers=headers) as response:
                self.assertEqual(response.status, 429)
            request.cancel()
            with self.assertRaises(asyncio.CancelledError):
                await request
            await asyncio.wait_for(peer.done, 4)
        proc.terminate()
        await self.adapter_logs(proc, timeout=5)
        summary = self.observation("notices")
        self.assertEqual((summary["inflight"], summary["peak"]), (0, 1))
        for counter in ("received", "rejected", "overloaded", "unconfirmed", "canceled"):
            self.assertEqual(summary["counts"][counter], 1, counter)
        self.assertNotIn("confirmed", summary["counts"])
        self.assertEqual(peer.active, 0)

    async def test_status_idle_close_during_notice_validation_keeps_busy_slot(self):
        started, release = asyncio.Event(), asyncio.Event()

        class SlowBody:
            async def readexactly(self, length):
                started.set()
                await release.wait()
                return b"x" * length

        cfg = {"id": "notifications", "endpoint": "amqp://127.0.0.1:5672/demo", "queue": "sample",
               "receiver": "operations", "listen_port": 19091}
        env = self.creds | {"STREAMBRIDGE_TELEMETRY_STATUS": str(self.root)}
        with patch.dict(os.environ, env), patch.object(notify, "IDLE_SECONDS", 0):
            status = adapter_status.AdapterStatus("validate")
            self.addCleanup(status.close)
            status.start("notify", "amqp", "output")
            bridge = notify.NotificationBridge(cfg, status)
            broker = bridge.rabbit = AsyncMock()
            body, headers = self.notification_request()
            headers.update({"Host": bridge.host, "Content-Length": str(len(body))})
            request = make_mocked_request("POST", "/workflow", headers=headers, payload=SlowBody())
            pending = asyncio.create_task(bridge.receive(request))
            try:
                await asyncio.wait_for(started.wait(), 2)
                bridge.expiry = asyncio.create_task(bridge.idle_close())
                await bridge.expiry
                self.assertTrue(bridge.busy)
                self.assertEqual(await bridge.receive(request), 429)
                self.assertEqual(status.value["stage"], "validate")
                broker.close.assert_not_awaited()
            finally:
                release.set()
                self.assertEqual(await pending, 401)
                await bridge.close()
            broker.close.assert_awaited_once()
            status.close()
        self.assertFalse(bridge.busy)
        self.assertEqual(self.observation("validate")["counts"], {"idle_closes": 1, "rejected": 1, "overloaded": 1})

    async def test_status_inference_and_collection(self):
        async def snapshot(request):
            return web.Response(body=b"\xff\xd8\xff\xd9", content_type="image/jpeg")

        async def model(request):
            return web.json_response({"detections": [BOX | {"label": "private-marker"}]})

        async def update(request):
            return web.json_response({"ok": True})

        self.origin = await self.http([web.get("/api/snapshot", snapshot), web.post("/api/detections", update)])
        detector = await self.http([web.post("/detect", model)])
        config = {"gateway": self.origin, "model": detector + "/detect", "source": "private-marker",
                  "sample_filter": "masked", "filter": "main", "width": 320, "height": 180}
        proc = await self.adapter("detect", config, status="detector", once=True)
        await self.adapter_logs(proc)
        self.assertEqual(proc.returncode, 0)
        summary = self.observation("detector")
        self.assertEqual(summary["counts"], {"received": 1, "applied": 1})

        data = ModbusSequentialDataBlock(1, [42])
        server = ModbusTcpServer(ModbusServerContext(devices={1: ModbusDeviceContext(hr=data)}, single=False),
                                 address=("127.0.0.1", 0))
        await server.serve_forever(background=True)
        self.addAsyncCleanup(server.shutdown)
        endpoint = "modbus://127.0.0.1:" + str(server.transport.sockets[0].getsockname()[1])
        assets = self.root / "assets"
        assets.mkdir()
        config = {"endpoint": endpoint, "file": "private-marker.json", "unit": 1,
                  "points": {"private-marker": {"table": "holding", "address": 0, "type": "u16"}}}
        proc = await self.adapter("collect", config, status="sensor", once=True,
                                  extra={"STREAMBRIDGE_ASSETS": str(assets)})
        await self.adapter_logs(proc)
        self.assertEqual(proc.returncode, 0)
        self.assertEqual(gateway.parse((assets / config["file"]).read_bytes()), {"private-marker": 42})
        summary = self.observation("sensor")
        self.assertEqual(summary["counts"], {"connections": 1, "received": 1, "applied": 1})

    async def amqp(self, **options):
        peer = Peer(**options)
        server = await asyncio.start_server(peer.serve, "127.0.0.1", 0)
        self.addAsyncCleanup(server.wait_closed)
        self.addCleanup(server.close)
        cfg = {"id": "local", "gateway": self.origin, "queue": "sample", "direction": "input",
               "endpoint": f"amqp://127.0.0.1:{server.sockets[0].getsockname()[1]}"}
        return cfg, peer

    async def notification_bridge(self, rabbit):
        config = self.root / "rabbit-notification.json"
        with socket.socket() as port:
            port.bind(("127.0.0.1", 0))
            listen_port = port.getsockname()[1]
        cfg = {key: rabbit[key] for key in ("id", "endpoint", "queue")}
        config.write_bytes(gateway.dump(cfg | {"receiver": "operations", "listen_port": listen_port}))
        proc = await asyncio.create_subprocess_exec(sys.executable, str(HERE / "notify.py"), str(config),
                                                    env=os.environ | self.creds, stdout=asyncio.subprocess.PIPE,
                                                    stderr=asyncio.subprocess.PIPE)

        async def stop():
            if proc.returncode is None:
                proc.terminate()
            try:
                out, err = await asyncio.wait_for(proc.communicate(), 4)
            finally:
                if proc.returncode is None:
                    proc.kill()
                    await proc.wait()
            self.assertFalse(any(value.encode() in out + err for value in self.creds.values()), "credential in logs")
            self.assertFalse(out or err, "notification process emitted diagnostics")
            self.assertEqual(proc.returncode, 0)

        self.addAsyncCleanup(stop)
        for _ in range(80):
            try:
                _, writer = await asyncio.open_connection("127.0.0.1", listen_port)
            except OSError:
                self.assertIsNone(proc.returncode, "notification listener exited at startup")
                await asyncio.sleep(0.05)
            else:
                writer.close()
                await writer.wait_closed()
                return f"http://127.0.0.1:{listen_port}/workflow"
        self.fail("notification listener did not open")

    def notification_request(self, *, stamp=None, **changes):
        receipt = secrets.token_hex(16)
        when = stamp or datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
        content = {"type": "streambridge.workflow", "time": when,
                   "workflow": {"receiver": "operations", "level": "warning", "graph": "line",
                                "revision": 1, "node": "notify", "origin": "http", "receipt": receipt} | changes}
        body = gateway.dump(content)
        signature = hmac.digest(self.creds["STREAMBRIDGE_WEBHOOK_SECRET"].encode(), body, "sha256").hex()
        headers = {"Content-Type": "application/json", "X-StreamBridge-Event-ID": receipt,
                   "X-StreamBridge-Signature": "sha256=" + signature}
        return body, headers

    def check_gateway(self, request):
        if (request.headers.get("Origin") != self.origin or
                request.headers.get("Authorization") != "Bearer " + self.creds["STREAMBRIDGE_ADAPTER_CODE"]):
            raise web.HTTPForbidden()

    def test_notification_clock_skew_never_extends_ttl(self):
        stamp = "2027-01-02T00:00:00.12Z"
        sent = gateway.gateway_time_ms(stamp)
        body, headers = self.notification_request(stamp=stamp)
        receipt = headers["X-StreamBridge-Event-ID"]
        for age in (-5000, -41, 0, 41, 299999, 300000, 300001):
            received = sent + age
            with self.subTest(age=age), patch.object(notify, "now_ms", return_value=received):
                deadline = notify.notice_deadline(body, receipt, "operations", 300)
                self.assertEqual(deadline - received, 300000 - max(age, 0))
        with patch.object(notify, "now_ms", return_value=sent - 5001), self.assertRaises(ValueError):
            notify.notice_deadline(body, receipt, "operations", 300)

    async def test_notification_clock_step_during_amqp_connection(self):
        rabbit, peer = await self.amqp()
        cfg = {key: rabbit[key] for key in ("id", "endpoint", "queue")}
        cfg.update(receiver="operations", listen_port=18081, ttl_seconds=2)
        body, headers = self.notification_request()
        receipt = headers["X-StreamBridge-Event-ID"]
        with patch.dict(os.environ, self.creds):
            bridge = notify.NotificationBridge(cfg)
            self.addAsyncCleanup(bridge.close)
            deadline = notify.notice_deadline(body, receipt, "operations", cfg["ttl_seconds"])
            for remaining, expected in ((3200, 2000), (97, 97)):
                with patch.object(notify, "now_ms", return_value=deadline - remaining):
                    self.assertEqual(await bridge.deliver(body, receipt, deadline), 204)
                _, properties, _ = await asyncio.wait_for(peer.published.get(), 2)
                self.assertEqual(int(properties.expiration), expected)
            with patch.object(notify, "now_ms", return_value=deadline):
                self.assertEqual(await bridge.deliver(body, receipt, deadline), 410)
            self.assertEqual(len(peer.messages), 2)

    async def test_notification_bridge_auth_confirm_and_recovery(self):
        held = asyncio.Event()
        replies = iter((True, "return", False, None, True))

        async def ack():
            reply = next(replies)
            if reply == "return":
                await held.wait()
            return reply

        # Keep the peer silent during close to exercise bounded socket cleanup.
        rabbit, peer = await self.amqp(ack=ack, close_ack=False)
        url = await self.notification_bridge(rabbit)
        # A sender slightly ahead of this process must still respect the
        # broker TTL. Keep the two-digit RFC3339 fraction on the wire.
        stamp = (datetime.now(timezone.utc) + timedelta(seconds=1)).strftime("%Y-%m-%dT%H:%M:%S") + ".12Z"
        body, headers = self.notification_request(stamp=stamp)
        async with ClientSession(trust_env=False) as session:
            async def send(data=body, fields=headers, endpoint=url):
                async with session.post(endpoint, headers=fields, data=data) as result:
                    return result.status

            old = (datetime.now(timezone.utc) - timedelta(minutes=6)).isoformat().replace("+00:00", "Z")
            self.assertEqual(await send(fields={"Content-Type": "application/json"}), 401)
            self.assertEqual(await send(body + b" "), 401)
            self.assertEqual(await send(fields=headers | {"X-StreamBridge-Event-ID": secrets.token_hex(16)}), 422)
            self.assertEqual(await send(fields=headers | {"Origin": "http://127.0.0.1"}), 403)
            self.assertEqual(await send(fields=headers | {"Host": "alternate.example"}), 404)
            self.assertEqual(await send(fields=headers | {"Content-Encoding": "gzip"}), 415)
            self.assertEqual(await send(endpoint=url + "?route=another"), 404)
            self.assertEqual(await send(b"x" * (gateway.MAX_EVENT + 1)), 413)
            self.assertEqual(await send(*self.notification_request(receiver="elsewhere")), 422)
            self.assertEqual(await send(*self.notification_request(queue="elsewhere")), 422)
            self.assertEqual(await send(*self.notification_request(origin="unknown")), 422)
            self.assertEqual(await send(*self.notification_request(stamp=old)), 410)
            self.assertEqual(peer.connections, 0)

            self.assertEqual(await send(), 204)
            method, properties, actual = await asyncio.wait_for(peer.published.get(), 2)
            self.assertEqual((method.exchange, method.routing_key, method.mandatory), ("", "sample", True))
            self.assertEqual((properties.delivery_mode, properties.content_type), (2, "application/json"))
            self.assertEqual(properties.message_id, headers["X-StreamBridge-Event-ID"])
            self.assertEqual(actual, body)
            self.assertLessEqual(int(properties.expiration), 300000)
            self.assertGreater(int(properties.expiration), 240000)

            second = asyncio.create_task(send())
            try:
                await asyncio.wait_for(peer.published.get(), 2)
                self.assertFalse(second.done(), "HTTP succeeded before broker confirmation")
                self.assertEqual(await send(), 429)
                self.assertEqual(peer.connections, 1)
            finally:
                held.set()
            self.assertEqual(await asyncio.wait_for(second, 3), 503)
            await asyncio.wait_for(peer.done, 1)
            self.assertEqual(peer.active, 0)
            self.assertEqual(await send(), 503)  # Basic.Nack
            self.assertEqual(await send(), 503)  # No confirmation, then no close acknowledgement
            self.assertEqual(await send(), 204)
        self.assertEqual(peer.connections, 4)
        self.assertEqual(len(peer.messages), 5)
        self.assertEqual({message[1].message_id for message in peer.messages}, {headers["X-StreamBridge-Event-ID"]})
        self.assertEqual({message[2] for message in peer.messages}, {body})

    async def test_notification_bridge_bounds_unfinished_http_connections(self):
        rabbit, peer = await self.amqp()
        url = await self.notification_bridge(rabbit)
        listen_port = int(url.removeprefix("http://127.0.0.1:").split("/")[0])
        readers = []
        writers = []
        for _ in range(8):
            reader, writer = await asyncio.open_connection("127.0.0.1", listen_port)
            readers.append(reader)
            writers.append(writer)
        try:
            extra, writer = await asyncio.open_connection("127.0.0.1", listen_port)
            writers.append(writer)
            self.assertEqual(await asyncio.wait_for(extra.read(1), 1), b"")
            # With all slots held by incomplete connections the listener never
            # dials the broker. Every slot must expire without client activity.
            await asyncio.gather(*(asyncio.wait_for(reader.read(1), 11) for reader in readers))
            self.assertTrue(all(reader.at_eof() for reader in readers))
            self.assertEqual(peer.connections, 0)
            body, headers = self.notification_request()
            async with ClientSession() as session:
                async with session.post(url, headers=headers, data=body) as response:
                    self.assertEqual(response.status, 204)
            self.assertEqual(peer.connections, 1)
        finally:
            for writer in writers:
                writer.close()
            await asyncio.gather(*(writer.wait_closed() for writer in writers))

    async def test_notification_bridge_bounds_pipelining_and_cancellation(self):
        rabbit, peer = await self.amqp(ack=None, close_ack=False)
        url = await self.notification_bridge(rabbit)
        host = url.removeprefix("http://").split("/")[0]
        port = int(host.rsplit(":", 1)[1])
        reader, writer = await asyncio.open_connection("127.0.0.1", port)
        writer.write(f"GET /workflow HTTP/1.1\r\nHost: {host}\r\n\r\n".encode() * 512)
        await writer.drain()
        self.assertEqual(await asyncio.wait_for(reader.read(1), 2), b"")
        writer.close()
        await writer.wait_closed()
        self.assertEqual(peer.connections, 0)

        body, headers = self.notification_request()
        request = f"POST /workflow HTTP/1.1\r\nHost: {host}\r\nContent-Length: {len(body)}\r\n"
        request += "".join(f"{name}: {value}\r\n" for name, value in headers.items())
        _, writer = await asyncio.open_connection("127.0.0.1", port)
        writer.write((request + "\r\n").encode() + body)
        await writer.drain()
        await asyncio.wait_for(peer.published.get(), 2)
        writer.close()
        await writer.wait_closed()
        await asyncio.wait_for(peer.done, 3)
        self.assertEqual(peer.active, 0)

    async def test_notification_bridge_idle_release_and_reconnect(self):
        rabbit, peer = await self.amqp()
        url = await self.notification_bridge(rabbit)
        body, headers = self.notification_request()
        async with ClientSession() as session:
            for _ in range(2):
                async with session.post(url, headers=headers, data=body) as response:
                    self.assertEqual(response.status, 204)
            self.assertEqual((peer.connections, peer.active), (1, 1))
            await asyncio.wait_for(peer.done, 33)
            self.assertEqual(peer.active, 0)
            async with session.post(url, headers=headers, data=body) as response:
                self.assertEqual(response.status, 204)
        self.assertEqual((peer.connections, len(peer.messages)), (2, 3))

    async def test_amqp_retry_ack_reject_confirm(self):
        inputs = []
        untrusted_reason = "do-not-log-upstream-header"

        async def receive(request):
            self.check_gateway(request)
            inputs.append(await request.json())
            if len(inputs) == 1:
                raise web.HTTPTooManyRequests()
            if len(inputs) == 2:
                return web.json_response({"execution": {"pending": True}}, status=202)
            if len(inputs) == 3:
                raise web.HTTPConflict(headers={"X-Workflow-Reason": "duplicate", "X-Workflow-Delivery": "succeeded"})
            if len(inputs) == 4:
                raise web.HTTPConflict(headers={"X-Workflow-Reason": "paused"})
            if len(inputs) == 5:
                raise web.HTTPConflict(headers={"X-Workflow-Reason": untrusted_reason})
            if len(inputs) == 6:
                return web.json_response({"accepted": True, "pending": True})
            if len(inputs) == 7:
                raise web.HTTPConflict(headers={"X-Workflow-Reason": "duplicate", "X-Workflow-Delivery": "succeeded"})
            raise web.HTTPServiceUnavailable()

        async def variable(request):
            self.check_gateway(request)
            return web.json_response({"variable": {"revision": 23, "value": 9007199254740995,
                                                    "expires_at": "2099-01-01T00:00:00Z"}})

        self.origin = await self.http([web.post("/api/workflow/input", receive), web.get("/api/variables", variable)])
        envelope = {"id": "m1", "sampled_at_ms": gateway.now_ms(), "value": {"rpm": 100}}
        message = gateway.dump(envelope)
        for raw, ok, diagnostic in (
                (message, True, b"pending"), (message, True, b"duplicate"),
                (message, False, b"paused"), (message, False, b"gateway_refused"),
                (message, True, b"duplicate"),
                (message, False, b"retry_exhausted"),
                (gateway.dump(envelope | {"sampled_at_ms": 0}), False, b"sample_timestamp"),
                (gateway.dump(envelope | {"node_id": "recording_trigger"}), False, b"invalid_message"),
                (b"{", False, b"invalid_message")):
            cfg, peer = await self.amqp(body=raw)
            stderr = await self.cli("relay", cfg | {"graph": "line"}, ok)
            self.assertIn(diagnostic, stderr)
            self.assertNotIn(untrusted_reason.encode(), stderr)
            await asyncio.wait_for(peer.done, 3)
            self.assertEqual(peer.prefetch, 1)
            self.assertTrue(peer.manual)
            self.assertEqual(len(peer.messages), 1)
            self.assertIsInstance(peer.messages[0], spec.Basic.Ack if ok else spec.Basic.Reject)
            if not ok:
                self.assertFalse(peer.messages[0].requeue)
        self.assertEqual(len(inputs), 10)
        self.assertEqual(inputs, [inputs[0]] * 10)
        self.assertEqual(inputs[0]["node_id"], "graph.line")
        for ack in (True, False):
            cfg, peer = await self.amqp(ack=ack)
            await self.cli("relay", cfg | {"direction": "output", "variable": "rpm"}, ack)
            await asyncio.wait_for(peer.done, 3)
            self.assertTrue(peer.confirms)
            method, properties, raw = peer.messages[0]
            self.assertTrue(method.mandatory)
            self.assertEqual(properties.delivery_mode, 2)
            self.assertEqual(gateway.parse(raw)["value"], 9007199254740995)
            self.assertEqual(gateway.parse(raw)["id"], properties.message_id)

    async def test_amqp_duplicate_receipts_and_retry_budget(self):
        requests = []
        marker = "untrusted-receipt-do-not-log"

        async def receive(request):
            self.check_gateway(request)
            requests.append(await request.read())
            headers = [("X-Workflow-Reason", "duplicate")]
            headers.extend(("X-Workflow-Delivery", state) for state in states[len(requests) - 1])
            return web.Response(status=409, headers=headers)

        self.origin = await self.http([web.post("/api/workflow/input", receive)])
        for states, ok, expected in (
                ([["processing"], ["succeeded"]], True, b"duplicate"),
                ([["processing"], ["failed"]], False, b"failed"),
                ([["pending"]], True, b"pending"),
                ([["canceled"]], False, b"canceled"),
                ([["superseded"]], False, b"superseded"),
                ([["conflict"]], False, b"conflict"),
                ([["uncertain"]], False, b"uncertain"),
                ([["processing"]] * 3, False, b"receipt_unconfirmed"),
                ([[], [marker], ["succeeded", "failed"]], False, b"receipt_unconfirmed")):
            requests.clear()
            message = gateway.dump({"id": "sample", "sampled_at_ms": gateway.now_ms(), "value": 4})
            cfg, peer = await self.amqp(body=message)
            log = await self.cli("relay", cfg | {"graph": "line"}, ok)
            self.assertNotIn(marker.encode(), log)
            self.assertIn(expected, log)
            await asyncio.wait_for(peer.done, 3)
            self.assertEqual(len(requests), len(states))
            self.assertTrue(all(raw == requests[0] for raw in requests))
            self.assertEqual(len(peer.messages), 1)
            self.assertIsInstance(peer.messages[0], spec.Basic.Ack if ok else spec.Basic.Reject)
            if not ok:
                self.assertFalse(peer.messages[0].requeue)

    async def test_amqp_oversized_input_closes_connection(self):
        requests = 0

        async def receive(request):
            nonlocal requests
            requests += 1
            raise web.HTTPBadRequest()

        self.origin = await self.http([web.post("/api/workflow/input", receive)])
        cfg, peer = await self.amqp(body=b"x" * (gateway.MAX_EVENT + 1))
        diagnostics = await self.cli("relay", cfg | {"graph": "line"}, False)
        self.assertIn(b"ConnectionError", diagnostics)
        await asyncio.wait_for(peer.done, 3)
        self.assertEqual((peer.connections, peer.active), (1, 0))
        self.assertTrue(peer.settled.empty())
        self.assertEqual(requests, 0)

    async def test_redirect_and_endpoint_boundaries(self):
        hits = []

        async def redirect(request):
            raise web.HTTPFound("/other")

        async def other(request):
            hits.append(True)
            raise web.HTTPForbidden()

        origin = await self.http([web.get("/data", redirect), web.get("/other", other)])
        cfg = {"id": "local", "gateway": self.origin, "direction": "input", "graph": "line",
               "endpoint": origin.replace("http://", "ws://") + "/data"}
        await self.cli("relay", cfg, False)
        self.assertEqual(hits, [])
        with patch.dict(os.environ, self.creds, clear=True):
            relay.validate(cfg)
            for delta in ({"endpoint": "ws://192.0.2.1:8080/a"}, {"endpoint": "wss://example.invalid:443/a"},
                          {"endpoint": "amqp://user@127.0.0.1:5672"}, {"gateway": origin + "/a"},
                          {"endpoint": cfg["endpoint"] + "?to=bad"}, {"variable": "a"}, {"max_age": 601}):
                with self.assertRaises((ValueError, KeyError)):
                    relay.validate(cfg | delta)

    def test_detector_bounds_order_and_threshold(self):
        cfg = {"width": 320, "height": 180, "score": 0.6}
        objects = [BOX, BOX | {"x": 0}, BOX | {"score": 0.3}]
        boxes, payload = detect.result(cfg, {"detections": objects, "measurements": {"reading": 53}})
        self.assertEqual(payload["count"], 2)
        self.assertEqual(boxes[1], {"x": 80, "y": 90, "width": 80, "height": 45})
        self.assertEqual(boxes[0]["x"], 0)
        self.assertEqual(detect.result(cfg, {"detections": objects[::-1]})[0], boxes)
        self.assertEqual(len(detect.result(cfg, {"detections": [BOX] * 20})[0]), 8)
        tracked, _ = detect.result(cfg | {"preview_tracking": True}, {"detections": [BOX | {"track_id": "id-1"}]})
        self.assertEqual(tracked[0]["track_id"], "id-1")
        for response in ({"detections": [BOX] * 65}, {"detections": [BOX | {"x": 0.99}]},
                         {"detections": [], "measurements": {"rpm": float("inf")}},
                         {"detections": [BOX | {"score": True}]}, {"detections": [], "source": "other"},
                         {"detections": [BOX | {"track_id": "a/b"}]},
                         {"detections": [BOX | {"track_id": "repeat"}] * 2}):
            with self.assertRaises(ValueError):
                detect.result(cfg, response)

    async def test_fail_closed_model_path(self):
        requests = []
        mode = "failure"

        async def snapshot(request):
            self.check_gateway(request)
            requests.append(request.query.get("source"))
            if mode == "failure":
                raise web.HTTPServiceUnavailable()
            return web.Response(body=b"\xff\xd8\xff\xd9", content_type="image/jpeg")

        async def model(request):
            requests.append("model")
            if mode == "timeout":
                await asyncio.sleep(0.6)
                return web.json_response({"detections": [BOX]})
            return web.Response(body=b"x" * (gateway.MAX_EVENT + 1), content_type="application/json")

        async def update(request):
            requests.append("update")
            return web.json_response({"ok": True})

        self.origin = await self.http([web.get("/api/snapshot", snapshot), web.post("/api/detections", update)])
        detector = await self.http([web.post("/detect", model)])
        cfg = {"gateway": self.origin, "model": detector + "/detect", "source": "cam", "sample_filter": "masked",
               "filter": "main", "width": 320, "height": 180, "timeout": 0.25}
        for mode in ("failure", "timeout", "too_large"):
            await self.cli("detect", cfg, False)
        self.assertEqual(requests, ["cam/masked", "cam/masked", "model", "cam/masked", "model"])

    async def process(self, *args, extra=None):
        proc = await asyncio.create_subprocess_exec(
            EXECUTABLE, *args, cwd=self.root, stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE, env=os.environ | (extra or {}))

        async def error_category():
            # Drain continuously so a noisy child cannot stall. Keep only a
            # fixed category, never the child's paths, URLs or credentials.
            category = "no diagnostic"
            while chunk := await proc.stderr.read(4096):
                if b"address already in use" in chunk:
                    category = "listener conflict"
                elif b"command failed" in chunk and category == "no diagnostic":
                    category = "startup failure"
            return category

        diagnostic = asyncio.create_task(error_category())

        async def stop():
            if proc.returncode is None:
                proc.terminate()
                try:
                    await asyncio.wait_for(proc.wait(), 5)
                except asyncio.TimeoutError:
                    proc.kill()
                    await proc.wait()
                    self.fail("loopback test process did not terminate")
            await diagnostic

        self.addAsyncCleanup(stop)
        return proc, diagnostic

    async def start_gateway(self, on_demand=False, *, webhook=None, accounts=None):
        camera, _ = await self.process("test-source", "--listen", "127.0.0.1:0", "--rtsp-listen", "127.0.0.1:0")
        await asyncio.wait_for(camera.stdout.readline(), 5)
        token_line = await asyncio.wait_for(camera.stdout.readline(), 5)
        token = re.fullmatch(rb"test source token (\S+)", token_line.strip())
        if token is None:
            self.fail("loopback test source did not announce its generated token")
        token = token[1].decode("ascii")
        line = await asyncio.wait_for(camera.stdout.readline(), 5)
        # Current builds print the address and path separately. Older builds used a URI.
        endpoint = re.match(rb"test RTSP source (?:rtsp://)?(127\.0\.0\.1:\d+) ?(/test/live)(?:\s|$)", line)
        if endpoint is None:
            self.fail("loopback test source did not announce its RTSP endpoint")
        stream = (endpoint[1] + endpoint[2]).decode("ascii")
        with socket.socket() as port:
            port.bind(("127.0.0.1", 0))
            rtsp_port = port.getsockname()[1]
        cfg = self.root / "gateway.yaml"
        code = self.root / "web-code"
        config = """schema_version: 1
log_level: error
rtsp_listen: 127.0.0.1:PORT
filters:
  - id: masked
    fps: 10
    gop: 10
    layers:
      - {type: mask, x: 0, y: 0, width: 48, height: 48, color: '#000000'}
      - {type: mask, x: 70, y: 80, width: 100, height: 68, color: '#000000'}
sources:
  - id: test
    url: $SOURCE_URL
    on_demand: ON_DEMAND
    idle_timeout_seconds: 1
    rtsp_transport: tcp
    rtsp_outputs:
      - path: /live
        username: reader
        password: $VIEW_PASSWORD
        filter: masked
""".replace("PORT", str(rtsp_port)).replace("ON_DEMAND", "true" if on_demand else "false").replace("$SOURCE_URL", "$" + "{SOURCE_URL}")
        config = config.replace("$VIEW_PASSWORD", "$" + "{VIEW_PASSWORD}")
        if webhook:
            signing_reference = "$" + "{STREAMBRIDGE_WEBHOOK_SECRET}"
            config += f"""webhook:
  id: operations
  endpoint: {webhook}
  secret: {signing_reference}
  workflow_events: true
  max_retries: 1
  timeout_seconds: 9
  queue_size: 4
"""
        cfg.write_text(config, encoding="utf-8")
        args = []
        if accounts is not None:
            path = self.root / "accounts.json"
            with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as file:
                file.write(gateway.dump(accounts))
            args.extend(("--web-accounts-file", str(path)))
        proc, diagnostic = await self.process(
            "run", "--web", "--web-port", "0", "--config", str(cfg), "--web-code-file", str(code), *args,
            extra={"SOURCE_URL": f"rtsp://streambridge-test:{token}@{stream}",
                   "VIEW_PASSWORD": secrets.token_hex(12),
                   "STREAMBRIDGE_WEBHOOK_SECRET": self.creds["STREAMBRIDGE_WEBHOOK_SECRET"]})
        await asyncio.wait_for(proc.stdout.readline(), 8)
        self.origin = (await asyncio.wait_for(proc.stdout.readline(), 8)).decode().strip()
        if not re.fullmatch(r"http://127\.0\.0\.1:\d+", self.origin) or not code.is_file():
            if not diagnostic.done():
                await asyncio.wait([diagnostic], timeout=1)
            reason = diagnostic.result() if diagnostic.done() else "incomplete startup"
            self.fail(f"local gateway did not provide a usable login ({reason}, exit={proc.returncode})")
        self.creds["STREAMBRIDGE_ADAPTER_CODE"] = code.read_text(encoding="utf-8").strip()
        context = gateway.http_session()
        session = await context.__aenter__()
        self.addAsyncCleanup(context.__aexit__, None, None, None)
        with patch.dict(os.environ, self.creds):
            client = gateway.Gateway({"gateway": self.origin}, session)
        for _ in range(80):
            try:
                async with client.request("/api/status") as response:
                    status = await response.json()
                    if status.get("sources") and (on_demand or status["sources"][0].get("video_frames", 0) > 0):
                        return client
            except OSError:
                pass
            await asyncio.sleep(0.1)
        self.fail("local virtual RTSP camera did not stream")

    async def save_graph(self, client, path):
        graph = {"id": "line", "entry": "read", "paused": False,
                 "nodes": [{"id": "read", "action": "set_variable", "value_path": path,
                            "payload": {"key": "observed", "type": "number", "ttl_seconds": 60}}]}
        command = {"operation": "save", "revision": 0, "graph": graph}
        async with client.request("/api/workflow/graphs", gateway.dump(command)) as response:
            self.assertEqual(response.status, 200)

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_status_workbench_read_only(self):
        aliases = ["events", "notices", "sensor", "model"]
        directory = self.root.resolve() / "private-status"
        directory.mkdir(mode=0o700)
        reader_code = secrets.token_hex(16)
        account = {"id": "adapter", "role": "integration", "code": reader_code, "read": ["web:observed"]}
        with patch.dict(os.environ, {"STREAMBRIDGE_TELEMETRY_STATUS": str(directory),
                                     "STREAMBRIDGE_TELEMETRY_ALIASES": ",".join(aliases)}):
            client = await self.start_gateway(on_demand=True, accounts=[account])
            modes = [("relay", "ws", "input"), ("notify", "amqp", "output"),
                     ("collect", "modbus", "gateway"), ("detect", "https", "inference")]
            for alias, mode in zip(aliases, modes):
                writer = adapter_status.AdapterStatus(alias)
                try:
                    writer.start(*mode)
                    if mode[0] in ("relay", "notify"):
                        writer.connected()
                    writer.begin("gateway")
                    writer.count("received")
                    writer.finish("accepted")
                    writer.value["counts"]["received"] = adapter_status.MAX_COUNT
                finally:
                    writer.close()
            path = "/api/workflow/adapters"
            with patch.dict(os.environ, {"STREAMBRIDGE_ADAPTER_CODE": reader_code}):
                restricted = gateway.Gateway({"gateway": self.origin}, client.session)
            with self.assertRaises(gateway.GatewayError) as denied:
                async with restricted.request(path):
                    self.fail("integration account read adapter snapshots")
            self.assertEqual(denied.exception.status, 403)
            async with client.request(path) as reply:
                result = await reply.json()
            self.assertEqual([item["alias"] for item in result["adapters"]], aliases)
            for item in result["adapters"]:
                alias = item.pop("alias")
                item["counts"] = {key: int(count) for key, count in item["counts"].items()}
                self.assertEqual(item, adapter_status.read_status(alias))

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_rabbitmq_restricted_input_output_and_reconnect(self):
        receiver_code, publisher_code = secrets.token_hex(16), secrets.token_hex(16)
        client = await self.start_gateway(on_demand=True, accounts=[
            {"id": "receiver", "role": "integration", "code": receiver_code,
             "workflows": ["line", "delayed", "outside"], "write": ["web:observed", "web:delayed"]},
            {"id": "publisher", "role": "integration", "code": publisher_code, "read": ["web:observed"]},
        ])
        for revision, (identifier, key, debounce) in enumerate((
                ("line", "observed", 0), ("delayed", "delayed", 750), ("outside", "protected", 0))):
            graph = {"id": identifier, "entry": "write", "paused": False, "debounce_ms": debounce,
                     "nodes": [{"id": "write", "action": "set_variable", "value_path": "/value",
                                "payload": {"key": key, "type": "number", "ttl_seconds": 60}}]}
            async with client.request("/api/workflow/graphs", gateway.dump({
                    "operation": "save", "revision": revision, "graph": graph})):
                pass
        async with client.request("/api/variables", gateway.dump({
                "operation": "set", "key": "protected", "type": "number", "value": 17, "ttl_seconds": 60})):
            pass
        value = 9007199254740995

        def message(identifier):
            return gateway.dump({"id": identifier, "sampled_at_ms": gateway.now_ms(), "value": {"value": value}})

        cfg, receiver = await self.amqp(body=message("redelivery"), disconnect_first_ack=True)
        proc = await self.adapter("relay", cfg | {"graph": "line", "interval": 0.25}, code=receiver_code)
        self.assertIsInstance(await asyncio.wait_for(receiver.settled.get(), 6), spec.Basic.Ack)
        first = await client.variable("observed")
        self.assertEqual(first["value"], value)
        self.assertIsInstance(await asyncio.wait_for(receiver.settled.get(), 6), spec.Basic.Ack)
        self.assertEqual(receiver.connections, 2)
        self.assertEqual(receiver.prefetch, 1)
        self.assertTrue(receiver.manual)
        self.assertEqual((await client.variable("observed"))["revision"], first["revision"])
        proc.terminate()
        diagnostics = await self.adapter_logs(proc, code=receiver_code, timeout=4)
        self.assertEqual(proc.returncode, 0)
        self.assertIn(b"accepted", diagnostics)
        self.assertIn(b"duplicate", diagnostics)
        self.assertEqual(receiver.active, 0)

        cfg, receiver = await self.amqp(body=message("debounced"))
        diagnostics = await self.cli("relay", cfg | {"graph": "delayed"}, code=receiver_code)
        self.assertIn(b"pending", diagnostics)
        self.assertIsInstance(await asyncio.wait_for(receiver.settled.get(), 3), spec.Basic.Ack)
        for _ in range(40):
            delayed = await client.variable("delayed")
            if delayed is not None:
                break
            await asyncio.sleep(0.05)
        self.assertIsNotNone(delayed)
        self.assertEqual(delayed["value"], value)

        cfg, receiver = await self.amqp(body=message("outside"))
        diagnostics = await self.cli("relay", cfg | {"graph": "outside"}, False, code=receiver_code)
        self.assertIn(b"forbidden", diagnostics)
        rejection = await asyncio.wait_for(receiver.settled.get(), 3)
        self.assertIsInstance(rejection, spec.Basic.Reject)
        self.assertFalse(rejection.requeue)
        self.assertEqual((await client.variable("protected"))["value"], 17)

        cfg, publisher = await self.amqp()
        diagnostics = await self.cli("relay", cfg | {"direction": "output", "variable": "protected"}, False,
                                     code=publisher_code)
        self.assertIn(b"forbidden", diagnostics)
        self.assertTrue(publisher.published.empty())

        async def confirm():
            return publisher.connections > 1

        cfg, publisher = await self.amqp(ack=confirm)
        proc = await self.adapter("relay", cfg | {"direction": "output", "variable": "observed", "interval": 0.25},
                                  code=publisher_code)
        original, resent = [await asyncio.wait_for(publisher.published.get(), 6) for _ in range(2)]
        self.assertEqual(publisher.connections, 2)
        for method, properties, body in (original, resent):
            event = gateway.parse(body)
            self.assertEqual((method.exchange, method.routing_key, method.mandatory), ("", "sample", True))
            self.assertEqual((properties.delivery_mode, properties.content_type), (2, "application/json"))
            self.assertEqual((properties.message_id, event["id"], event["value"]),
                             (original[1].message_id, original[1].message_id, value))
        self.assertGreater(int(original[1].expiration), int(resent[1].expiration))
        self.assertGreater(int(resent[1].expiration), 0)
        self.assertLessEqual(int(original[1].expiration), 60000)
        with self.assertRaises(asyncio.TimeoutError):
            await asyncio.wait_for(publisher.published.get(), 0.8)
        proc.terminate()
        diagnostics = await self.adapter_logs(proc, code=publisher_code, timeout=4)
        self.assertEqual(proc.returncode, 0)
        self.assertIn(b"confirmed", diagnostics)
        self.assertEqual(publisher.active, 0)

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_redelivery_after_lost_workflow_reply(self):
        receiver = secrets.token_hex(16)
        client = await self.start_gateway(on_demand=True, accounts=[
            {"id": "receiver", "role": "integration", "code": receiver,
             "workflows": ["line"], "write": ["web:observed"]},
        ])
        await self.save_graph(client, "/value")
        deliveries = []
        marker = secrets.token_hex(10)

        async def interrupt(request):
            if request.headers.get("Authorization") != "Bearer " + receiver:
                raise web.HTTPForbidden()
            headers = {"Origin": self.origin, "Authorization": "Bearer " + receiver, "Content-Type": "application/json"}
            async with client.session.post(self.origin + "/api/workflow/input", data=await request.read(),
                                           headers=headers, allow_redirects=False) as response:
                deliveries.append((response.status, response.headers.get("X-Workflow-Delivery")))
                if response.status != 409:
                    # The gateway has finished the actual action, but its first
                    # response never reaches the adapter intact.
                    return web.Response(body=b"{", content_type="application/json")
                reply = {name: response.headers[name] for name in ("X-Workflow-Reason", "X-Workflow-Delivery")}
                return web.Response(status=409, headers=reply)

        proxy = await self.http([web.post("/api/workflow/input", interrupt)])
        for identifier, value, success in (("bad", {"wrong": marker}, False), ("good", {"value": 75}, True)):
            message = gateway.dump({"id": identifier, "sampled_at_ms": gateway.now_ms(),
                                    "value": value | {"private": marker}})
            cfg, peer = await self.amqp(body=message)
            log = await self.cli("relay", cfg | {"graph": "line", "gateway": proxy}, success, code=receiver)
            await asyncio.wait_for(peer.done, 3)
            self.assertIn(b"duplicate" if success else b"failed", log)
            self.assertNotIn(marker.encode(), log)
            self.assertEqual(len(peer.messages), 1)
            self.assertIsInstance(peer.messages[0], spec.Basic.Ack if success else spec.Basic.Reject)
            if not success:
                self.assertFalse(peer.messages[0].requeue)
                self.assertIsNone(await client.variable("observed"))
        self.assertEqual(deliveries, [(422, None), (409, "failed"), (200, None), (409, "succeeded")])

        # The same adapter connection ID on WebSocket uses the same event ID.
        # Changing the payload must not inherit the previous acknowledgement.
        receipts = []

        async def exchange(request):
            if request.headers.get("Authorization") != "Bearer " + self.creds["STREAMBRIDGE_BROKER_TOKEN"]:
                raise web.HTTPForbidden()
            ws = web.WebSocketResponse()
            await ws.prepare(request)
            await ws.send_json({"id": "good", "sampled_at_ms": gateway.now_ms(),
                                "value": {"value": 76, "private": marker}})
            receipts.append(await ws.receive_json())
            await ws.close()
            return ws

        origin = await self.http([web.get("/event", exchange)])
        ws_cfg = {"gateway": self.origin, "endpoint": origin.replace("http://", "ws://") + "/event",
                  "id": "local", "direction": "input", "graph": "line"}
        log = await self.cli("relay", ws_cfg, False, code=receiver)
        self.assertIn(b"conflict", log)
        self.assertNotIn(marker.encode(), log)
        self.assertEqual(receipts, [{"id": "good", "status": "rejected"}])
        self.assertEqual((await client.variable("observed"))["value"], 75)
        async with client.request("/api/workflow") as response:
            history = (await response.json())["history"]
        self.assertEqual([entry["success"] for entry in history], [False, True])
        self.assertNotIn(marker.encode(), gateway.dump(history))
        async with client.request("/api/status") as response:
            self.assertEqual((await response.json())["sources"][0]["state"], "idle")

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_workflow_notification_amqp_retry(self):
        replies = iter((False, True))

        async def ack():
            return next(replies)

        rabbit, peer = await self.amqp(ack=ack)
        webhook = await self.notification_bridge(rabbit)
        client = await self.start_gateway(on_demand=True, webhook=webhook)
        graph = {"id": "line", "entry": "notify", "paused": False,
                 "nodes": [{"id": "notify", "action": "webhook",
                            "payload": {"receiver": "operations", "level": "warning"}}]}
        command = {"operation": "save", "revision": 0, "graph": graph}
        async with client.request("/api/workflow/graphs", gateway.dump(command)):
            pass
        marker = "local-payload-does-not-leave-gateway"
        outcome = await client.event({"graph": "line"}, "fake-workflow-event", {"private": marker, "queue": "other"})
        self.assertEqual(outcome, "accepted")
        first, second = [await asyncio.wait_for(peer.published.get(), 8) for _ in range(2)]
        receipt = first[1].message_id
        for method, properties, body in (first, second):
            self.assertEqual((method.exchange, method.routing_key, method.mandatory), ("", "sample", True))
            self.assertEqual(properties.message_id, receipt)
            self.assertEqual(body, first[2])
            self.assertNotIn(marker.encode(), body)
            self.assertNotIn(b"fake-workflow-event", body)
            self.assertEqual(gateway.parse(body)["workflow"]["receipt"], receipt)
        self.assertEqual(peer.connections, 2)
        for _ in range(20):
            async with client.request("/api/status") as response:
                webhook = (await response.json())["webhook"]
                if webhook["sent"]:
                    break
            await asyncio.sleep(0.05)
        self.assertEqual((webhook["sent"], webhook["failed"], webhook["retried"]), (1, 0, 1))
        recent = webhook["recent"][0]
        self.assertEqual((recent["receipt"], recent["http_status"], recent["attempts"]), (receipt, 204, 2))

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_calendar_interval_notification_amqp(self):
        rabbit, peer = await self.amqp()
        webhook = await self.notification_bridge(rabbit)
        client = await self.start_gateway(on_demand=True, webhook=webhook)
        now = datetime.now(timezone.utc)
        schedule = {"time_zone": "UTC", "start": (now - timedelta(minutes=30)).strftime("%H:%M"),
                    "end": (now + timedelta(minutes=30)).strftime("%H:%M"),
                    "days": ["mon", "tue", "wed", "thu", "fri", "sat", "sun"]}
        graph = {"id": "line", "entry": "notify", "interval_seconds": 5, "schedule": schedule,
                 "nodes": [{"id": "notify", "action": "webhook",
                            "payload": {"receiver": "operations", "level": "warning"}}]}
        command = {"operation": "save", "revision": 0, "graph": graph}
        async with client.request("/api/workflow/graphs", gateway.dump(command)) as response:
            revision = (await response.json())["current"]["revision"]

        receipts = set()
        for _ in range(2):
            method, properties, body = await asyncio.wait_for(peer.published.get(), 10)
            receipt = properties.message_id
            self.assertIsNotNone(receipt)
            self.assertNotIn(receipt, receipts)
            self.assertEqual((method.exchange, method.routing_key, method.mandatory), ("", rabbit["queue"], True))
            self.assertTrue(peer.confirms)
            envelope = gateway.parse(body)
            self.assertEqual(set(envelope), {"type", "time", "workflow"})
            self.assertEqual(envelope["type"], "streambridge.workflow")
            self.assertEqual(envelope["workflow"], {
                "receiver": "operations", "level": "warning", "graph": "line", "revision": revision,
                "node": "notify", "origin": "calendar_interval", "receipt": receipt})
            receipts.add(receipt)

        command = {"operation": "pause", "revision": revision, "id": "line"}
        async with client.request("/api/workflow/graphs", gateway.dump(command)) as response:
            self.assertTrue((await response.json())["current"]["graphs"][0]["paused"])
        for _ in range(20):
            async with client.request("/api/status") as response:
                state = await response.json()
            deliveries = {item["receipt"]: (item["http_status"], item["attempts"])
                          for item in state["webhook"]["recent"] if item.get("receipt") in receipts}
            if deliveries == dict.fromkeys(receipts, (204, 1)):
                break
            await asyncio.sleep(0.05)
        self.assertEqual(deliveries, dict.fromkeys(receipts, (204, 1)))
        self.assertEqual(state["sources"][0]["state"], "idle")
        await asyncio.wait_for(peer.done, 33)
        self.assertEqual((peer.connections, peer.active, len(peer.messages)), (1, 0, 2))

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_modbus_graph_amqp_websocket_roundtrip(self):
        client = await self.start_gateway()
        await self.save_graph(client, "/points/rpm")
        device = ModbusDeviceContext(hr=ModbusSequentialDataBlock(1, [735]))
        server = ModbusTcpServer(ModbusServerContext(devices={1: device}, single=False), address=("127.0.0.1", 0))
        await server.serve_forever(background=True)
        self.addAsyncCleanup(server.shutdown)
        port = server.transport.sockets[0].getsockname()[1]
        cfg = {"endpoint": f"modbus://127.0.0.1:{port}", "unit": 1, "gateway": self.origin,
               "points": {"rpm": {"table": "holding", "address": 0, "type": "u16"}}}
        await self.cli("collect", cfg | {"graph": "line"})
        self.assertEqual((await client.variable("observed"))["value"], 735)
        await self.cli("collect", cfg | {"variable": "rpm", "ttl_seconds": 2})
        self.assertEqual((await client.variable("rpm"))["value"], 735)

        published = []
        receipts = []

        async def exchange(request):
            if request.headers.get("Authorization") != "Bearer " + self.creds["STREAMBRIDGE_BROKER_TOKEN"]:
                raise web.HTTPForbidden()
            ws = web.WebSocketResponse()
            await ws.prepare(request)
            if request.headers.get("X-Connection-Id") == "sender":
                body = await ws.receive_json()
                published.append(body)
                await ws.send_json({"status": "accepted", "id": body["id"]})
            else:
                await ws.send_json(published[0] | {"value": {"points": {"rpm": 750}}})
                receipts.append(await ws.receive_json())
            await ws.close()
            return ws

        url = await self.http([web.get("/data", exchange)])
        ws = {"gateway": self.origin, "endpoint": url.replace("http://", "ws://") + "/data"}
        await self.cli("relay", ws | {"id": "sender", "direction": "output", "variable": "observed"})
        self.assertEqual(published[0]["value"], 735)
        for _ in range(2):
            await self.cli("relay", ws | {"id": "receiver", "direction": "input", "graph": "line"})
        self.assertEqual([r["status"] for r in receipts], ["accepted", "duplicate"])
        self.assertEqual((await client.variable("observed"))["value"], 750)
        rabbit, peer = await self.amqp()
        await self.cli("relay", rabbit | {"direction": "output", "variable": "observed"})
        await asyncio.wait_for(peer.done, 3)
        body = peer.messages[0][2]
        rabbit, peer = await self.amqp(body=body)
        await self.cli("relay", rabbit | {"variable": "relayed", "ttl_seconds": 60})
        await asyncio.wait_for(peer.done, 3)
        self.assertIsInstance(peer.messages[0], spec.Basic.Ack)
        self.assertEqual((await client.variable("relayed"))["value"], 750)
        await asyncio.sleep(2)
        self.assertIsNone(await client.variable("rpm"))

    async def decode(self, image):
        proc = await asyncio.create_subprocess_exec(
            "ffmpeg", "-v", "error", "-nostdin", "-threads", "1", "-f", "mjpeg", "-i", "pipe:0",
            "-frames:v", "1", "-threads", "1", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1",
            stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE)
        pixels, _ = await asyncio.wait_for(proc.communicate(image), 5)
        self.assertEqual(len(pixels), 320 * 180 * 3)
        return pixels

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_preview_tracking_masks_ttl_and_recovery(self):
        client = await self.start_gateway(on_demand=True)
        source = {"source": "test/masked"}
        sample = source | {"detection_sample": "1"}
        start_geometry = {"x": 0.50, "y": 0.46, "width": 0.28, "height": 0.30}
        motion = []
        model_frames = []

        async def model(request):
            self.assertEqual(request.headers.get("Authorization"), "Bearer " + self.creds["STREAMBRIDGE_MODEL_TOKEN"])
            model_frames.append(await request.read())
            return web.json_response({"detections": [BOX | {"track_id": "masked"}, BOX | start_geometry | {
                "x": start_geometry["x"] + 0.06 * len(model_frames), "track_id": "person.1"}]})

        async def status():
            async with client.request("/api/detections/status", params=source) as response:
                return await response.json()

        async def gateway_status():
            async with client.request("/api/status") as response:
                return await response.json()

        async def take_sample():
            async with client.request("/api/snapshot", params=sample, timeout=10) as image:
                self.assertEqual(image.headers["X-StreamBridge-Detection-Width"], "320")
                self.assertEqual(image.headers["X-StreamBridge-Detection-Height"], "180")
                return image.headers["X-StreamBridge-Detection-Sample"], await image.read()

        async def rejects(command, code):
            with self.assertRaises(gateway.GatewayError) as rejected:
                async with client.request("/api/detections", gateway.dump(command)):
                    self.fail("unexpected detection accepted")
            self.assertEqual(rejected.exception.status, code)

        async def start_preview(response, samples):
            previous = None
            while len(samples) < 150:
                header = await response.content.readexactly(10)
                payload = await response.content.readexactly(int.from_bytes(header[:4], "big"))
                if payload != previous:
                    samples.append((time.monotonic(), int.from_bytes(header[6:], "big")))
                previous = payload

        model_url = await self.http([web.post("/detect", model)])
        cfg = {"source": "test", "gateway": self.origin, "model": model_url + "/detect", "preview_tracking": True,
               "sample_filter": "masked", "filter": "masked", "ttl_seconds": 2}
        with self.assertRaises(gateway.GatewayError) as idle:
            async with client.request("/api/snapshot", params=sample):
                self.fail("detection sampling should not wake an idle encoder")
        self.assertEqual(idle.exception.status, 409)
        self.assertEqual((await gateway_status())["sources"][0]["state"], "idle")

        async with client.session.get(self.origin + "/api/preview", params=source, headers=client.headers, timeout=20) as response:
            self.assertEqual(response.status, 200)
            consume = asyncio.create_task(start_preview(response, motion))
            try:
                for _ in range(50):
                    if (await status())["state"] == "empty":
                        break
                    await asyncio.sleep(0.1)
                else:
                    self.fail("preview branch never began encoding")
                await self.cli("detect", cfg)
                first = await status()
                self.assertEqual(first["state"], "ready")
                self.assertEqual([box["track_id"] for box in first["boxes"]], ["person.1"])
                self.assertAlmostEqual(first["boxes"][0]["x"], 0.56, places=2)
                self.assertGreater(first["expires_in_ms"], 0)
                await asyncio.sleep(1.1)
                await self.cli("detect", cfg)
                second = await status()
                self.assertEqual(first["generation"], second["generation"])
                self.assertGreater(second["boxes"][0]["x"], first["boxes"][0]["x"])
                self.assertEqual(second["boxes"][0]["track_id"], "person.1")
                self.assertEqual(len(model_frames), 2)
                before, after = [await self.decode(image) for image in model_frames]
                self.assertGreater(sum(abs(x - y) > 25 for x, y in zip(before, after)), 300)
                for pixels in (before, after):
                    protected = pixels[3 * (320 * 100 + 90):3 * (320 * 100 + 145)]
                    self.assertLess(max(protected), 36)
                await asyncio.sleep(2.05)
                self.assertEqual((await status())["boxes"], [])
                old_token, _ = await take_sample()
                self.assertGreater(len(motion), 30)
                self.assertTrue(all(a[1] < b[1] for a, b in zip(motion, motion[1:])))
                max_gap = max((b[0] - a[0]) for a, b in zip(motion, motion[1:]))
                self.assertLess(max_gap, 0.65)
            finally:
                consume.cancel()
                await asyncio.gather(consume, return_exceptions=True)

        for _ in range(50):
            current = await gateway_status()
            if current["sources"][0]["state"] == "idle" and current["sources"][0]["sessions"] == 0 and not current["filter_limit"].get("active"):
                break
            await asyncio.sleep(0.1)
        else:
            self.fail("closed preview did not release source and filter")
        self.assertEqual((await status())["state"], "unavailable")
        async with client.session.get(self.origin + "/api/preview", params=source, headers=client.headers, timeout=20) as response:
            self.assertEqual(response.status, 200)
            await asyncio.wait_for(response.content.readexactly(10), 6)
            current = await status()
            self.assertEqual(current["state"], "empty")
            self.assertNotEqual(current["generation"], first["generation"])
            command = {"source": "test", "filter_id": "masked", "sample_token": old_token, "boxes": []}
            await rejects(command, 409)
            command["sample_token"], _ = await take_sample()
            box = {"x": 184, "y": 164, "width": 16, "height": 16, "track_id": "test"}
            await rejects(command | {"boxes": [box, box]}, 422)
            await rejects(command | {"boxes": [box | {"height": 17}]}, 422)
            await rejects(command | {"filter_id": "wrong"}, 409)
            async with client.request("/api/detections", gateway.dump(command | {"boxes": [box]})):
                pass
            self.assertEqual((await status())["state"], "ready")
            await rejects(command, 409)
            await asyncio.sleep(1.05)
            command["sample_token"], _ = await take_sample()

            async with client.request("/api/config") as reply:
                document = await reply.json()
            document["config"]["filters"][0]["layers"].append({"type": "mask", "x": 180, "y": 160, "width": 60, "height": 20})
            async with client.request("/api/save", gateway.dump(document)) as reply:
                revision = (await reply.json())["revision"]
            async with client.request("/api/reload", gateway.dump({"revision": revision})):
                pass
            await rejects(command, 409)
            after_reload = await status()
            self.assertEqual(after_reload["boxes"], [])
            self.assertNotEqual(after_reload.get("generation"), current["generation"])
            await asyncio.sleep(1.05)
            command["sample_token"], image = await take_sample()
            async with client.request("/api/detections", gateway.dump(command | {"boxes": [box]})):
                pass
            self.assertEqual((await status())["state"], "empty")
            pixels = await self.decode(image)
            self.assertLess(max(pixels[3 * (320 * 167 + 185):3 * (320 * 167 + 198)]), 36)
        print("preview tracking: %d distinct video units, max input interval %.1f ms" % (len(motion), max_gap * 1000))

    @unittest.skipUnless(EXECUTABLE, "set STREAMBRIDGE_TEST_GATEWAY to a Standard binary")
    async def test_live_filtered_jpeg_boxes_variable_and_idle(self):
        client = await self.start_gateway()
        await self.save_graph(client, "/count")
        images = []

        async def model(request):
            if request.headers.get("Authorization") != "Bearer " + self.creds["STREAMBRIDGE_MODEL_TOKEN"]:
                raise web.HTTPForbidden()
            images.append(await request.read())
            return web.json_response({"detections": [BOX], "measurements": {"rpm": 730}})

        model_url = await self.http([web.post("/detect", model)])
        cfg = {"source": "test", "gateway": self.origin, "model": model_url + "/detect", "graph": "line",
               "sample_filter": "masked", "filter": "masked", "width": 320, "height": 180, "ttl_seconds": 15}
        start = time.monotonic()
        await self.cli("detect", cfg)
        first = time.monotonic()
        self.assertEqual((await client.variable("observed"))["value"], 1)
        self.assertEqual(len(images), 1)
        unmarked = await self.decode(images[0])
        self.assertLess(max(unmarked[3 * (320 * 91 + 100):3 * (320 * 91 + 120)]), 36)
        frames = []
        times = [first]
        for _ in range(3):
            async with client.request("/api/snapshot", params={"source": "test/masked"}, timeout=10) as response:
                pixels = await self.decode(await response.read())
            times.append(time.monotonic())
            border = pixels[3 * (320 * 91 + 100):3 * (320 * 91 + 120)]
            self.assertGreater(sum(border[0::3]) / 20, 170)
            self.assertLess(sum(border[1::3]) / 20, 65)
            frames.append(pixels)
        for pixels in [unmarked, *frames]:
            privacy = pixels[3 * (320 * 20 + 10):3 * (320 * 20 + 32)]
            self.assertLess(max(privacy), 36)
        changes = [sum(abs(x - y) > 25 for x, y in zip(a, b)) for a, b in zip(frames, frames[1:])]
        self.assertGreater(max(changes), 300)
        for _ in range(60):
            async with client.request("/api/status") as response:
                status = await response.json()
            if status["sources"][0]["sessions"] == 0 and not status["filter_limit"].get("active"):
                break
            await asyncio.sleep(0.1)
        else:
            self.fail("filter resources still in use")
        print("local JPEG first event %.2fs, max snapshot interval %.2fs, changed components %s" %
              (first - start, max(b - a for a, b in zip(times, times[1:])), changes))


if __name__ == "__main__":
    unittest.main()
