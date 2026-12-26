"""Local Modbus and OPC UA servers, pseudo-serial devices and SocketCAN fixture."""

import asyncio
import json
import logging
import math
import os
from pathlib import Path
import secrets
import signal
import socket
import stat
import struct
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

from asyncua import Server, ua
from asyncua.crypto.cert_gen import setup_self_signed_certificate
from asyncua.crypto.permission_rules import User, UserRole
from cryptography.x509.oid import ExtendedKeyUsageOID
from pymodbus.datastore import ModbusDeviceContext, ModbusSequentialDataBlock, ModbusServerContext
from pymodbus.framer.rtu import FramerRTU
from pymodbus.server import ModbusTcpServer

import collect


HERE = Path(__file__).resolve().parent


class Telemetry(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.output = self.root / "sensor.json"
        self.config = self.root / "adapter.json"

    async def run_cli(self, cfg, expected=0, extra=None):
        self.config.write_text(json.dumps(cfg), encoding="utf-8")
        proc = await asyncio.create_subprocess_exec(
            sys.executable, str(HERE / "collect.py"), str(self.config), "--once",
            env=dict(os.environ, STREAMBRIDGE_ASSETS=str(self.root)) | (extra or {}),
            stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE)
        try:
            stdout, stderr = await asyncio.wait_for(proc.communicate(), timeout=12)
        finally:
            if proc.returncode is None:
                proc.kill()
                await proc.wait()
        self.assertEqual(proc.returncode, expected, stderr.decode())
        self.assertEqual(stdout, b"")
        self.assertNotIn(cfg["endpoint"].encode(), stderr)
        if expected == 2:
            return
        if os.name == "posix":
            self.assertEqual(stat.S_IMODE(self.output.stat().st_mode), 0o600)
        self.assertLessEqual(self.output.stat().st_size, 1024)
        return json.loads(self.output.read_bytes())

    @unittest.skipUnless(sys.platform.startswith("linux"), "Linux pseudo-terminal")
    async def test_modbus_rtu_and_invalid_crc(self):
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        cfg = {"endpoint": "rtu://" + os.ttyname(slave), "unit": 3, "baudrate": 9600,
               "timeout": 1, "file": self.output.name,
               "points": {"v": {"table": "input", "address": 8, "type": "i16"}}}
        sent = []

        def reply():
            req = os.read(master, 8)
            sent.append(req)
            data = bytes.fromhex("03 04 02 ff fd")
            crc = FramerRTU.compute_CRC(data) ^ (len(sent) - 1)
            os.write(master, data + crc.to_bytes(2, "big"))

        loop = asyncio.get_running_loop()
        loop.add_reader(master, reply)
        self.addCleanup(loop.remove_reader, master)
        self.assertEqual(await self.run_cli(cfg), {"v": -3})
        self.assertEqual(await self.run_cli(cfg, expected=1), {})
        req = bytes.fromhex("03 04 00 08 00 01")
        self.assertEqual(sent, [req + FramerRTU.compute_CRC(req).to_bytes(2, "big")] * 2)

    @unittest.skipUnless(sys.platform.startswith("linux"), "Linux pseudo-terminal")
    async def test_serial_json_freshness(self):
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        cfg = {"endpoint": "serial://" + os.ttyname(slave), "baudrate": 115200, "max_age": 3,
               "timeout": 1, "file": self.output.name, "points": {"speed": {"key": "rpm"}}}

        async def write(line):
            while True:
                await asyncio.sleep(0.06)
                os.write(master, line + b"\n")

        for line, success in ((json.dumps({"rpm": 730, "sampled_at_ms": int(time.time() * 1000)}).encode(), True),
                              (b'{"rpm":900,"sampled_at_ms":0}', False), (b"x" * 1100, False)):
            task = asyncio.create_task(write(line))
            try:
                self.assertEqual(await self.run_cli(cfg, expected=int(not success)), {"speed": 730} if success else {})
            finally:
                task.cancel()
                await asyncio.gather(task, return_exceptions=True)

    @unittest.skipUnless(hasattr(socket, "AF_CAN"), "SocketCAN")
    async def test_can_binary_frame_and_filter(self):
        cfg = {"endpoint": "can://vcan0", "can_id": 0x123, "file": self.output.name,
               "points": {"x": {"byte": 0, "type": "i8"},
                          "count": {"byte": 2, "type": "u16", "byte_order": "little"}}}
        reader = collect.SocketCAN(cfg, collect.validate(cfg))
        data = bytes.fromhex("ff 00 ff 01")
        with patch.object(socket, "socket") as mock:
            sock = mock.return_value.__enter__.return_value
            sock.gettimeout.return_value = 0
            sock.recv.return_value = struct.pack("=IB3x8s", 0x123, 4, data)
            self.assertEqual(await reader.read(), [-1, 511])
            sock.bind.assert_called_once_with(("vcan0",))
            sock.setsockopt.assert_any_call(socket.SOL_CAN_RAW, socket.CAN_RAW_FILTER,
                                            struct.pack("=II", 0x123, 0xC00007FF))
            sock.send.assert_not_called()
        for frame_id in (0x124, 0x40000123, 0x20000123, 0x80000123):
            with self.assertRaises(ValueError):
                reader.decode(struct.pack("=IB3x8s", frame_id, 4, data))
        with self.assertRaises(struct.error):
            reader.decode(struct.pack("=IB3x8s", 0x123, 3, data))
        with self.assertRaises(ValueError):
            collect.validate(cfg | {"can_id": 2048})
        with self.assertRaises(ValueError):
            collect.validate(cfg | {"endpoint": "serial:///tmp/device", "baudrate": 9600})

    async def test_secure_opcua(self):
        client_uri = "urn:streambridge:test-client"
        user, password = secrets.token_hex(8), secrets.token_hex(8)

        class Managed:
            @staticmethod
            def get_user(iserver, username=None, password=None, certificate=None):
                if username == user and password == env["STREAMBRIDGE_OPCUA_PASSWORD"]:
                    return User(role=UserRole.User)

        env = {"STREAMBRIDGE_OPCUA_CERTS": str(self.root), "STREAMBRIDGE_OPCUA_URI": client_uri,
               "STREAMBRIDGE_OPCUA_USER": user, "STREAMBRIDGE_OPCUA_PASSWORD": password}
        server = Server(user_manager=Managed())
        await server.init()
        server.set_endpoint("opc.tcp://127.0.0.1:0/test/")
        server.set_security_policy([ua.SecurityPolicyType.Basic256Sha256_SignAndEncrypt])
        server.set_identity_tokens([ua.UserNameIdentityToken])
        for name, role, uri in (("server", ExtendedKeyUsageOID.SERVER_AUTH, server.get_application_uri()),
                                ("client", ExtendedKeyUsageOID.CLIENT_AUTH, client_uri)):
            key = self.root / (name + ".pem")
            await setup_self_signed_certificate(key, self.root / (name + ".der"), uri, socket.gethostname(), [role], {})
            key.chmod(0o600)
        await server.load_certificate(self.root / "server.der")
        await server.load_private_key(self.root / "server.pem")
        ns = await server.register_namespace("urn:streambridge:demo")
        await server.nodes.objects.add_variable(ua.NodeId(7, ns), "T", 37.5)
        await server.start()
        self.addAsyncCleanup(server.stop)
        cfg = {"endpoint": f"opc.tcp://127.0.0.1:{server.bserver.port}/test/", "file": self.output.name,
               "secure": True, "max_age": 30, "points": {"t": {"node": f"ns={ns};i=7"}}}
        self.assertEqual(await self.run_cli(cfg, extra=env), {"t": 37.5})
        # Purposefully rejected sessions can otherwise fill CI with library tracebacks.
        with patch.object(logging.getLogger("asyncua"), "level", logging.CRITICAL):
            self.assertEqual(await self.run_cli(cfg, expected=1,
                                                 extra=env | {"STREAMBRIDGE_OPCUA_PASSWORD": secrets.token_hex(8)}), {})
            (self.root / "server.der").write_bytes((self.root / "client.der").read_bytes())
            self.assertEqual(await self.run_cli(cfg | {"timeout": 1}, expected=1, extra=env), {})

    async def check_overlay(self, expected):
        if os.getenv("TELEMETRY_TEST_GO") == "1":
            proc = await asyncio.create_subprocess_exec(
                "go", "run", "verify.go", str(self.output), expected, cwd=HERE)
            self.assertEqual(await proc.wait(), 0)

    async def test_modbus(self):
        requests = []

        def trace(sending, pdu):
            if not sending:
                requests.append((pdu.function_code, pdu.address, pdu.count))
            return pdu

        device = ModbusDeviceContext(
            hr=ModbusSequentialDataBlock(1, [0xFF85, 0, 0x4148]),
            ir=ModbusSequentialDataBlock(1, [1, 3]))
        server = ModbusTcpServer(ModbusServerContext(devices={7: device}, single=False),
                                 address=("127.0.0.1", 0), trace_pdu=trace)
        await server.serve_forever(background=True)
        self.addAsyncCleanup(server.shutdown)
        port = server.transport.sockets[0].getsockname()[1]
        cfg = {"endpoint": f"modbus://127.0.0.1:{port}", "unit": 7, "file": self.output.name,
               "points": {
                   "sensor.t": {"table": "holding", "address": 0, "type": "i16", "scale": 0.1,
                                "offset": 1, "decimals": 1},
                   "sensor.pressure": {"table": "holding", "address": 1, "type": "f32", "word_order": "little"},
                   "count": {"table": "input", "address": 0, "type": "u32"}}}
        self.assertEqual(await self.run_cli(cfg), {"sensor": {"t": -11.3, "pressure": 12.5}, "count": 65539})
        self.assertEqual(requests, [(3, 0, 1), (3, 1, 2), (4, 0, 2)])
        await self.check_overlay("温度 -11.3 ℃")
        cfg["points"]["count"]["address"] = 20
        self.assertEqual(await self.run_cli(cfg, expected=1), {})
        await self.check_overlay(" ")
        cfg["points"]["count"]["address"] = 0
        device.setValues(3, 0, [300])
        self.assertEqual((await self.run_cli(cfg))["sensor"]["t"], 31.0)
        await self.check_overlay(" ")  # upper threshold is exclusive

    async def test_opcua(self):
        server = Server()
        await server.init()
        server.set_endpoint("opc.tcp://127.0.0.1:0/test/")
        server.set_security_policy([ua.SecurityPolicyType.NoSecurity])
        server.set_identity_tokens([ua.AnonymousIdentityToken])
        ns = await server.register_namespace("urn:streambridge:demo")
        await server.nodes.objects.add_variable(ua.NodeId("Temp", ns), "T", 23.5)
        await server.nodes.objects.add_variable(ua.NodeId(9, ns), "Count", 9007199254740993)
        await server.nodes.objects.add_variable(ua.NodeId(10, ns), "Bad", "not a number")
        await server.start()
        self.addAsyncCleanup(server.stop)
        cfg = {"endpoint": f"opc.tcp://127.0.0.1:{server.bserver.port}/test/", "file": self.output.name,
               "points": {"sensor.t": {"node": f"ns={ns};s=Temp"}, "counter": {"node": f"ns={ns};i=9"}}}
        self.assertEqual(await self.run_cli(cfg), {"sensor": {"t": 23.5}, "counter": 9007199254740993})
        await self.check_overlay("温度 23.5 ℃")
        for ident in (10, 99999):
            cfg["points"]["counter"]["node"] = f"ns={ns};i={ident}"
            self.assertEqual(await self.run_cli(cfg, expected=1), {})

    @unittest.skipUnless(os.name == "posix", "requires POSIX signal delivery")
    async def test_continuous_recovery(self):
        # A missing register simulates an exception response on the same
        # endpoint. Restore it and make sure the process resumes by itself.
        values = ModbusSequentialDataBlock(1, [20])
        device = ModbusDeviceContext(hr=values)
        server = ModbusTcpServer(ModbusServerContext(devices={1: device}, single=False),
                                 address=("127.0.0.1", 0))
        await server.serve_forever(background=True)
        self.addAsyncCleanup(server.shutdown)
        port = server.transport.sockets[0].getsockname()[1]
        cfg = {"endpoint": f"modbus://127.0.0.1:{port}", "file": self.output.name, "unit": 1,
               "points": {"v": {"table": "holding", "address": 0, "type": "u16"}}, "interval": 0.25}
        self.config.write_text(json.dumps(cfg), encoding="utf-8")
        proc = await asyncio.create_subprocess_exec(
            sys.executable, str(HERE / "collect.py"), str(self.config),
            env=dict(os.environ, STREAMBRIDGE_ASSETS=str(self.root)), stderr=asyncio.subprocess.PIPE)

        async def wait_for(expected):
            async def poll():
                while not self.output.exists() or json.loads(self.output.read_bytes()) != expected:
                    await asyncio.sleep(0.02)
            await asyncio.wait_for(poll(), timeout=6)

        try:
            await wait_for({"v": 20})
            values.values.clear()
            await wait_for({})
            values.values.append(31)
            await wait_for({"v": 31})
            proc.send_signal(signal.SIGTERM)
            _, stderr = await asyncio.wait_for(proc.communicate(), timeout=5)
            self.assertEqual(proc.returncode, 0, stderr.decode())
            self.assertIn("采集恢复", stderr.decode())
            self.assertEqual(self.output.read_bytes(), b"{}")
        finally:
            if proc.returncode is None:
                proc.kill()
                await proc.wait()

    async def test_validation(self):
        cfg = {"endpoint": "opc.tcp://user:secret@127.0.0.1:1/", "file": "sensor.json",
               "points": {"sensor.t": {"node": "ns=2;s=T"}}}
        await self.run_cli(cfg, expected=2)
        self.assertFalse(self.output.exists())
        cfg["endpoint"] = "opc.tcp://127.0.0.1:1/"
        for change in ({"file": "../other.json"}, {"file": "sensor.txt"}, {"interval": 0},
                       {"points": {"a": {"node": "ns=1;i=2"}, "a.b": {"node": "ns=1;i=3"}}},
                       {"points": {"a": {"node": "ns=1;i=3", "scale": math.inf}}},
                       {"points": {"a.b.c.d.e.f.g.h.i": {"node": "ns=1;i=2"}}},
                       {"points": {"a": {"node": "ns=1;i=2", "method": "write"}}},
                       {"endpoint": "modbus://127.0.0.1:1", "unit": 1,
                        "points": {"a": {"table": "holding", "address": 65535, "type": "u32"}}}):
            with self.assertRaises(ValueError):
                collect.validate(cfg | change)
        for value in (math.nan, math.inf, False, "2", [3]):
            with self.assertRaises(ValueError):
                collect.snapshot({"x": {}}, [value])
        with self.assertRaises(ValueError):
            collect.snapshot({"x" * 1024: {}}, [1])
        with self.assertRaises(ValueError):
            json.loads('{"a":1,"a":2}', object_pairs_hook=collect.unique_keys)

    async def test_atomic_replace(self):
        collect.replace(self.output, b'{"x":1}')
        with patch.object(os, "replace", side_effect=OSError):
            collect.replace(self.output, b'{"x":1}')
            with self.assertRaises(OSError):
                collect.replace(self.output, b'{"x":2}')
        self.assertEqual(list(self.root.iterdir()), [self.output])
        self.assertEqual(self.output.read_bytes(), b'{"x":1}')
        other = self.root / "linked.json"
        other.symlink_to(self.output)
        with self.assertRaises(ValueError):
            collect.replace(other, b"{}")
        self.assertEqual(self.output.read_bytes(), b'{"x":1}')


if __name__ == "__main__":
    unittest.main()
