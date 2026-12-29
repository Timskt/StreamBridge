"""Local AMQP peer, WebSockets, inference endpoint and optional real gateway."""

import asyncio
import os
from pathlib import Path
import re
import secrets
import socket
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

from aiohttp import web
import pika
from pika import frame, spec
from pymodbus.datastore import ModbusDeviceContext, ModbusSequentialDataBlock, ModbusServerContext
from pymodbus.server import ModbusTcpServer

import detect
import gateway
import relay


HERE = Path(__file__).resolve().parent
EXECUTABLE = os.getenv("STREAMBRIDGE_TEST_GATEWAY")
BOX = {"label": "人员", "score": 0.9, "x": 0.25, "y": 0.5, "width": 0.25, "height": 0.25}


class Peer:
    """A single loopback AMQP 0-9-1 exchange using Pika's wire frames."""

    def __init__(self, body=None, ack=True):
        self.body = body
        self.ack = ack
        self.done = asyncio.get_running_loop().create_future()
        self.messages = []

    async def serve(self, reader, writer):
        def send(channel, method):
            writer.write(frame.Method(channel, method).marshal())

        async def read():
            head = await reader.readexactly(7)
            size = int.from_bytes(head[3:], "big")
            data = head + await reader.readexactly(size + 1)
            return frame.decode_frame(data)[1]

        try:
            await reader.readexactly(8)
            send(0, spec.Connection.Start(server_properties={
                "capabilities": {"basic.nack": True, "publisher_confirms": True}}))
            await read()  # Never store or print client authentication frames.
            send(0, spec.Connection.Tune(frame_max=32768, heartbeat=15))
            await read()
            await read()
            send(0, spec.Connection.OpenOk())
            while True:
                item = await read()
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
                    send(channel, spec.Basic.Deliver(method.consumer_tag, 1, False, "", method.queue))
                    writer.write(frame.Header(channel, len(self.body), pika.BasicProperties()).marshal())
                    writer.write(frame.Body(channel, self.body).marshal())
                elif isinstance(method, (spec.Basic.Ack, spec.Basic.Reject)):
                    self.messages.append(method)
                elif isinstance(method, spec.Confirm.Select):
                    self.confirms = True
                    send(channel, spec.Confirm.SelectOk())
                elif isinstance(method, spec.Basic.Publish):
                    header = await read()
                    content = await read()
                    self.messages.append((method, header.properties, content.fragment))
                    send(channel, spec.Basic.Ack(1) if self.ack else spec.Basic.Nack(1))
                elif isinstance(method, spec.Basic.Cancel):
                    send(channel, spec.Basic.CancelOk(method.consumer_tag))
                elif isinstance(method, spec.Channel.Close):
                    send(channel, spec.Channel.CloseOk())
                elif isinstance(method, spec.Connection.Close):
                    send(0, spec.Connection.CloseOk())
                    await writer.drain()
                    self.done.set_result(True)
                    return
                else:
                    raise RuntimeError(type(method).__name__)
        except Exception as exc:
            self.done.set_exception(exc)
        finally:
            writer.close()
            await writer.wait_closed()


class Adapters(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.creds = {name: secrets.token_hex(16) for name in (
            "STREAMBRIDGE_ADAPTER_CODE", "STREAMBRIDGE_MODEL_TOKEN", "STREAMBRIDGE_BROKER_TOKEN",
            "STREAMBRIDGE_RABBIT_USER", "STREAMBRIDGE_RABBIT_PASSWORD")}
        self.origin = "http://127.0.0.1:18080"

    async def http(self, routes):
        app = web.Application(client_max_size=8 << 20)
        app.add_routes(routes)
        runner = web.AppRunner(app, access_log=None)
        await runner.setup()
        self.addAsyncCleanup(runner.cleanup)
        site = web.TCPSite(runner, "127.0.0.1", 0)
        await site.start()
        return "http://127.0.0.1:" + str(runner.addresses[0][1])

    async def cli(self, name, cfg, success=True):
        config = self.root / (name + ".json")
        config.write_bytes(gateway.dump(cfg))
        proc = await asyncio.create_subprocess_exec(sys.executable, str(HERE / (name + ".py")), str(config), "--once",
                                                    env=os.environ | self.creds, stdout=asyncio.subprocess.PIPE,
                                                    stderr=asyncio.subprocess.PIPE)
        try:
            out, err = await asyncio.wait_for(proc.communicate(), timeout=22)
        finally:
            if proc.returncode is None:
                proc.kill()
                await proc.wait()
        self.assertFalse(any(value.encode() in out + err for value in self.creds.values()), "credential in logs")
        self.assertFalse(out)
        self.assertEqual(proc.returncode, 0 if success else 1, err.decode())
        return err

    async def amqp(self, **options):
        peer = Peer(**options)
        server = await asyncio.start_server(peer.serve, "127.0.0.1", 0)
        self.addAsyncCleanup(server.wait_closed)
        self.addCleanup(server.close)
        cfg = {"id": "local", "gateway": self.origin, "queue": "sample", "direction": "input",
               "endpoint": f"amqp://127.0.0.1:{server.sockets[0].getsockname()[1]}"}
        return cfg, peer

    def check_gateway(self, request):
        if (request.headers.get("Origin") != self.origin or
                request.headers.get("Authorization") != "Bearer " + self.creds["STREAMBRIDGE_ADAPTER_CODE"]):
            raise web.HTTPForbidden()

    async def test_amqp_retry_ack_reject_confirm(self):
        inputs = []

        async def receive(request):
            self.check_gateway(request)
            inputs.append(await request.json())
            if len(inputs) == 1:
                raise web.HTTPTooManyRequests()
            if len(inputs) == 2:
                return web.json_response({"execution": {"pending": True}}, status=202)
            if len(inputs) == 3:
                raise web.HTTPConflict(headers={"X-Workflow-Reason": "duplicate"})
            raise web.HTTPConflict(headers={"X-Workflow-Reason": "paused"})

        async def variable(request):
            self.check_gateway(request)
            return web.json_response({"variable": {"revision": 23, "value": 9007199254740995,
                                                    "expires_at": "2099-01-01T00:00:00Z"}})

        self.origin = await self.http([web.post("/api/workflow/input", receive), web.get("/api/variables", variable)])
        envelope = {"id": "m1", "sampled_at_ms": gateway.now_ms(), "value": {"rpm": 100}}
        message = gateway.dump(envelope)
        for raw, ok in ((message, True), (message, True), (message, False),
                        (gateway.dump(envelope | {"sampled_at_ms": 0}), False),
                        (gateway.dump(envelope | {"node_id": "recording_trigger"}), False), (b"{", False)):
            cfg, peer = await self.amqp(body=raw)
            await self.cli("relay", cfg | {"graph": "line"}, ok)
            await asyncio.wait_for(peer.done, 3)
            self.assertEqual(peer.prefetch, 1)
            self.assertTrue(peer.manual)
            self.assertEqual(len(peer.messages), 1)
            self.assertIsInstance(peer.messages[0], spec.Basic.Ack if ok else spec.Basic.Reject)
            if not ok:
                self.assertFalse(peer.messages[0].requeue)
        self.assertEqual(len(inputs), 4)
        self.assertEqual(inputs, [inputs[0]] * 4)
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
            stderr=asyncio.subprocess.DEVNULL, env=os.environ | (extra or {}))

        async def stop():
            if proc.returncode is None:
                proc.terminate()
                try:
                    await asyncio.wait_for(proc.wait(), 5)
                except asyncio.TimeoutError:
                    proc.kill()
                    await proc.wait()
                    self.fail("loopback test process did not terminate")

        self.addAsyncCleanup(stop)
        return proc

    async def start_gateway(self, on_demand=False):
        camera = await self.process("test-source", "--listen", "127.0.0.1:0", "--rtsp-listen", "127.0.0.1:0")
        await asyncio.wait_for(camera.stdout.readline(), 5)
        token = (await asyncio.wait_for(camera.stdout.readline(), 5)).split()[-1].decode()
        line = await asyncio.wait_for(camera.stdout.readline(), 5)
        stream = re.search(rb"rtsp://(127\.0\.0\.1:\d+/test/live)", line)[1].decode()
        with socket.socket() as port:
            port.bind(("127.0.0.1", 0))
            rtsp_port = port.getsockname()[1]
        cfg = self.root / "gateway.yaml"
        code = self.root / "web-code"
        cfg.write_text("""schema_version: 1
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
           .replace("$VIEW_PASSWORD", "$" + "{VIEW_PASSWORD}"), encoding="utf-8")
        proc = await self.process("run", "--web", "--web-port", "0", "--config", str(cfg),
                                  "--web-code-file", str(code),
                                  extra={"SOURCE_URL": f"rtsp://streambridge-test:{token}@{stream}",
                                         "VIEW_PASSWORD": secrets.token_hex(12)})
        await asyncio.wait_for(proc.stdout.readline(), 8)
        self.origin = (await asyncio.wait_for(proc.stdout.readline(), 8)).decode().strip()
        self.assertRegex(self.origin, r"^http://127\.0\.0\.1:\d+$")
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
