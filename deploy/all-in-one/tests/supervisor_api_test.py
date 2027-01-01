#!/usr/bin/env python3
"""Exercise API restart and shutdown behavior with a real Supervisor process."""
import configparser
import importlib.util
import os
from pathlib import Path
import shlex
import signal
import subprocess
import sys
import tempfile
import time
import unittest


CONFIG = Path(__file__).resolve().parents[1] / "supervisord.conf"


@unittest.skipUnless(importlib.util.find_spec("supervisor"), "requires Supervisor")
class SupervisorAPITest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="blue-mail-api-restart-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.process = None
        self.api = self.root / "api"
        self.api.write_text(f"""#!{sys.executable}
from pathlib import Path
import os
import signal
import sys
import time

root = Path(__file__).resolve().parent
with (root / 'attempts').open('a') as attempts:
    print(time.monotonic(), file=attempts, flush=True)
if (root / 'unavailable').exists():
    print('database unavailable', flush=True)
    sys.exit(1)

def stop(signum, frame):
    (root / 'stopped').write_text(str(os.getpid()))
    sys.exit(0)

signal.signal(signal.SIGTERM, stop)
(root / 'started').write_text(str(os.getpid()))
while True:
    signal.pause()
""")
        self.api.chmod(0o755)

        source = configparser.RawConfigParser()
        source.read(CONFIG)
        api_config = dict(source.items("program:api"))
        api_config["command"] = api_config["command"].replace(
            "/usr/local/bin/blue-mail-api", shlex.quote(str(self.api)))
        config = configparser.RawConfigParser()
        config["supervisord"] = {
            "nodaemon": "true",
            "logfile": "/dev/null",
            "pidfile": str(self.root / "supervisor.pid"),
            "childlogdir": str(self.root),
        }
        config["program:api"] = api_config
        self.config = self.root / "supervisord.conf"
        with self.config.open("w") as output:
            config.write(output)
        self.log_path = self.root / "supervisor.log"
        self.log = self.log_path.open("a")
        self.addCleanup(self.log.close)
        self.addCleanup(self.stop_supervisor)

    def start_supervisor(self):
        self.process = subprocess.Popen(
            [sys.executable, "-m", "supervisor.supervisord", "-c", str(self.config)],
            stdout=self.log, stderr=subprocess.STDOUT)

    def stop_supervisor(self):
        if self.process is not None and self.process.poll() is None:
            self.process.terminate()
            try:
                self.process.wait(timeout=12)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=3)
                self.fail("Supervisor did not stop its API process")

    def attempts(self):
        path = self.root / "attempts"
        return [float(line) for line in path.read_text().splitlines()] if path.exists() else []

    def wait_for(self, predicate, description, timeout=25):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return
            log = self.log_path.read_text()
            if self.process.poll() is not None or "entered FATAL state" in log:
                self.fail(f"{description}: Supervisor stopped retrying\n{log}")
            time.sleep(0.05)
        self.fail(f"Timed out waiting for {description}\n{self.log_path.read_text()}")

    def test_api_recovers_after_prolonged_startup_failure(self):
        unavailable = self.root / "unavailable"
        unavailable.touch()
        self.start_supervisor()
        self.wait_for(lambda: self.log_path.read_text().count("database unavailable") >= 5,
                      "five failed API starts")
        attempts = self.attempts()
        for previous, current in zip(attempts, attempts[1:]):
            self.assertGreaterEqual(current - previous, 1.9, "API retries must remain paced")

        unavailable.unlink()
        started = self.root / "started"
        self.wait_for(started.exists, "API recovery after the database returns")
        self.assertGreaterEqual(len(self.attempts()), 6)
        self.assertNotIn("entered FATAL state", self.log_path.read_text())
        self.assertIn("database unavailable", self.log_path.read_text())

        self.stop_supervisor()
        self.assertEqual((self.root / "stopped").read_text(), started.read_text())

    def test_running_api_restarts_after_exit(self):
        self.start_supervisor()
        started = self.root / "started"
        self.wait_for(started.exists, "initial API start")
        previous_pid = int(started.read_text())
        started.unlink()
        os.kill(previous_pid, signal.SIGKILL)

        self.wait_for(started.exists, "API restart after a running process exits")
        self.assertNotEqual(int(started.read_text()), previous_pid)
        self.assertEqual(len(self.attempts()), 2)
        self.assertGreaterEqual(self.attempts()[1] - self.attempts()[0], 1.9)
        self.stop_supervisor()
        self.assertEqual((self.root / "stopped").read_text(), started.read_text())

    def test_shutdown_during_retry_delay_does_not_start_api(self):
        self.start_supervisor()
        self.wait_for(lambda: "spawned: 'api'" in self.log_path.read_text(),
                      "API retry delay")
        self.stop_supervisor()
        time.sleep(2.1)
        self.assertEqual(self.attempts(), [])
        self.assertFalse((self.root / "started").exists())


if __name__ == "__main__":
    unittest.main()
