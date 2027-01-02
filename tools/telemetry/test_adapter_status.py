"""Storage limits, timer budget, crash recovery and the read-only status CLI."""

import asyncio
from contextlib import redirect_stderr
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import adapter_status as status


class Status(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.root = Path(root.name)
        env = patch.dict(os.environ, {"STREAMBRIDGE_TELEMETRY_STATUS": str(self.root), "STREAMBRIDGE_ASSETS": ""})
        env.start()
        self.addCleanup(env.stop)
        self.path = self.root / ".streambridge-adapter-test.json"

    def observation(self, alias="test"):
        return status.read_status(alias)

    async def test_status_coalesces_and_recovers_write_errors(self):
        # Accelerate the production timer without changing its relative budget.
        with patch.object(status, "MIN_WRITE_SECONDS", 0.05), patch.object(status, "HEARTBEAT_SECONDS", 0.2):
            adapter = status.AdapterStatus("test")
            self.addCleanup(adapter.close)
            adapter.start("notify", "amqp", "output")
            initial = self.observation()["updated_ms"]
            adapter.phase("idle")
            scheduled = adapter.timer
            for _ in range(2000):
                adapter.begin("publish")
                adapter.finish("confirmed")
            self.assertIs(scheduled, adapter.timer)
            self.assertEqual(self.observation()["counts"], {})
            await asyncio.sleep(0.08)
            self.assertEqual(self.observation()["counts"], {"confirmed": 2000})
            self.assertGreater(self.observation()["updated_ms"], initial)
            held = self.path.with_suffix(".saved")
            self.path.rename(held)
            self.path.mkdir()
            output = io.StringIO()
            with redirect_stderr(output):
                adapter.phase("idle")
                await asyncio.sleep(0.09)
                self.assertEqual(self.observation(), {"health": "unavailable"})
                adapter.begin("publish")
                adapter.finish("confirmed")
                self.path.rmdir()
                held.rename(self.path)
                await asyncio.sleep(0.21)
            self.assertEqual(output.getvalue().count("状态快照写入失败"), 1)
            self.assertEqual(self.observation()["counts"], {"confirmed": 2001, "write_errors": 1})
            self.assertGreater(self.observation()["updated_ms"], initial)
            adapter.close()
            self.assertEqual(self.observation()["state"], "stopped")
            self.assertIsNone(adapter.timer)
            self.assertIsNone(adapter.file.directory)
            self.assertIsNone(adapter.file.lock)

    async def test_status_accepts_only_bounded_private_snapshots(self):
        adapter = status.AdapterStatus("test")
        adapter.start("collect", "modbus", "asset")
        adapter.close()
        before = self.path.read_bytes()
        candidate = json.loads(before)
        candidate["counts"] = dict.fromkeys(status.COUNTERS, status.MAX_COUNT)
        candidate.update({key: max(values, key=len) for key, values in status.VALUES.items()})
        candidate.update(dict.fromkeys(status.TIMES, status.MAX_COUNT))
        adapter = status.StatusFile("test", writer=True)
        self.addCleanup(adapter.close)
        adapter.write(candidate)
        self.assertLessEqual(self.path.stat().st_size, status.MAX_BYTES)
        self.assertEqual(adapter.read(), candidate)
        for body in (b"x" * (status.MAX_BYTES + 1), before.replace(b'"schema":1', b'"schema":1,"schema":1'),
                     before.replace(b'"collect"', b'"untrusted text"'), before.replace(b'"counts":{}', b'"counts":{"secret":5}')):
            self.path.write_bytes(body)
            self.assertEqual(self.observation(), {"health": "unavailable"})
        self.path.write_bytes(before)
        if os.name == "posix":
            self.assertEqual(self.path.stat().st_mode & 0o777, 0o600)
            self.path.chmod(0o644)
            self.assertEqual(self.observation(), {"health": "unavailable"})
            self.path.chmod(0o600)
        elsewhere = self.root / "elsewhere"
        self.path.rename(elsewhere)
        try:
            self.path.symlink_to(elsewhere.name)
        except OSError:
            self.skipTest("symlinks unavailable")
        self.assertEqual(self.observation(), {"health": "unavailable"})
        with self.assertRaises(status.StatusError):
            adapter.write(candidate)
        self.path.unlink()
        try:
            os.link(elsewhere, self.path)
        except OSError:
            self.skipTest("hardlinks unavailable")
        self.assertEqual(self.observation(), {"health": "unavailable"})
        self.assertEqual(elsewhere.read_bytes(), before)

    async def test_status_stale_aggregate_and_reacquire_after_kill(self):
        # An idle child is killed between writes. Readers retain no live claim,
        # and the OS closes its lock even though the descriptor file remains.
        code = ("import asyncio, adapter_status\n"
                "async def run():\n"
                "    adapter = adapter_status.AdapterStatus('test')\n"
                "    adapter.start('relay', 'ws', 'input')\n"
                "    adapter.phase('idle')\n"
                "    print('ready', flush=True)\n"
                "    await asyncio.Future()\n"
                "asyncio.run(run())\n")
        here = Path(status.__file__).resolve().parent
        child = await asyncio.create_subprocess_exec(sys.executable, "-c", code, cwd=here,
                                                     stdout=asyncio.subprocess.PIPE)
        try:
            self.assertEqual(await asyncio.wait_for(child.stdout.readline(), 5), b"ready\n")
            with self.assertRaisesRegex(status.StatusError, "别名已被占用"):
                status.StatusFile("test", writer=True)
        finally:
            child.kill()
            await child.wait()
        with patch.object(status, "utc_ms", return_value=status.utc_ms() + status.STALE_MS + 100):
            self.assertEqual(self.observation(), {"health": "stale"})
        replacement = status.AdapterStatus("test")
        replacement.start("collect", "modbus", "asset")
        replacement.close()
        proc = await asyncio.to_thread(subprocess.run, [sys.executable, str(here / "adapter_status.py"), "test", "absent"],
                                       capture_output=True, check=False)
        summary = json.loads(proc.stdout)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(summary["test"]["health"], "stopped")
        self.assertEqual(summary["absent"], {"health": "unavailable"})
        self.assertEqual(proc.stderr, b"")
        too_many = await asyncio.to_thread(subprocess.run, [sys.executable, str(here / "adapter_status.py"),
                                                          *[f"adapter{i}" for i in range(33)]], capture_output=True, check=False)
        self.assertEqual(too_many.returncode, 2)
        self.assertEqual(too_many.stdout, b"")

    async def test_status_deny_failed_configuration_and_asset_directory(self):
        with patch.dict(os.environ, {"STREAMBRIDGE_ASSETS": str(self.root)}):
            with self.assertRaisesRegex(status.StatusError, "素材目录之外"):
                status.StatusFile("test", writer=True)
        self.assertEqual(list(self.root.iterdir()), [])
        self.path.write_bytes(b"{}")
        if os.name == "posix":
            self.path.chmod(0o600)
        with self.assertRaises(status.StatusError):
            status.StatusFile("test", writer=True)
        self.assertEqual(self.path.read_bytes(), b"{}")
        self.path.unlink()
        status.StatusFile("test", writer=True).close()
