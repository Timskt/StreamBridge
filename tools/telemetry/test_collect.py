"""Real Modbus TCP and OPC UA transactions confined to IPv4 loopback."""

import asyncio
import json
import math
import os
from pathlib import Path
import signal
import stat
import sys
import tempfile
import unittest
from unittest.mock import patch

from asyncua import Server, ua
from pymodbus.datastore import ModbusDeviceContext, ModbusSequentialDataBlock, ModbusServerContext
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

    async def run_cli(self, cfg, expected=0):
        self.config.write_text(json.dumps(cfg), encoding="utf-8")
        proc = await asyncio.create_subprocess_exec(
            sys.executable, str(HERE / "collect.py"), str(self.config), "--once",
            env=dict(os.environ, STREAMBRIDGE_ASSETS=str(self.root)),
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
