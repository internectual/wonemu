#!/usr/bin/env python3
"""End-to-end read-only Mesh Profiles UI test; run under unshare -Urn."""

import argparse
from contextlib import ExitStack
import importlib.util
import json
import os
from pathlib import Path
import socket
import struct
import subprocess
import tempfile
import time

from PySide6.QtTest import QTest
from PySide6.QtWidgets import QApplication


def load(checkout):
    path = checkout / "third_party/wonemu/python/mesh_profiles_gui.py"
    spec = importlib.util.spec_from_file_location("profiles_" + checkout.name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def receive_exact(sock, count):
    data = bytearray()
    while len(data) < count:
        block = sock.recv(count - len(data))
        if not block:
            raise OSError("short response")
        data.extend(block)
    return data


def identity(port):
    with socket.create_connection(("127.0.0.1", port), 0.4) as sock:
        payload = b"T2LAUNCH-WONEMU/1"
        sock.sendall(struct.pack("<I", len(payload) + 4) + payload)
        size, = struct.unpack("<I", receive_exact(sock, 4))
        if not 5 <= size <= 32768:
            raise ValueError("bad identity frame")
        return json.loads(receive_exact(sock, size - 4))


def wait(check, reason, limit=8):
    deadline = time.monotonic() + limit
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        QTest.qWait(30)
    raise AssertionError(reason)


def terminate(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=6)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for label in ("wonemu", "sidecar", "retail", "t2launch", "torch"):
        parser.add_argument(label, type=lambda value: Path(value).resolve())
    args = parser.parse_args()
    links = json.loads(subprocess.check_output(["ip", "-j", "link", "show"]))
    mapping = Path("/proc/self/uid_map").read_text().split()
    if os.getuid() != 0 or len(mapping) != 3 or mapping[2] != "1" or [x["ifname"] for x in links] != ["lo"]:
        parser.error("use a fresh root-mapped network namespace (unshare -Urn)")
    subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
    app = QApplication(["mesh-profiles-test", "-platform", "offscreen"])
    with tempfile.TemporaryDirectory(prefix="mesh-public-card-gui.") as tmp, ExitStack() as stack:
        base = Path(tmp)
        def start(name, port, community, publish=False, bootstrap=None):
            directory = base / name
            env = {**os.environ, "WON_MESH_COMMUNITY_PROFILES": str(int(publish))}
            mode = "mesh" if community else "native"
            command = [str(args.wonemu), "--log-dir", str(directory), "--client-binary", str(args.retail),
                       "--base-port", str(port), "--bind-address", "127.0.0.1", "--backends",
                       json.dumps([{"kind": mode, "auth": True, "master": False, "irc": True}])]
            if community:
                command += ["--mesh-sidecar", str(args.sidecar), "--mesh-listen", "/ip4/127.0.0.1/tcp/0"]
            if bootstrap:
                command += ["--mesh-bootstrap", bootstrap]
            proc = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, env=env)
            stack.callback(terminate, proc)
            def running():
                if proc.poll() is not None:
                    raise AssertionError(f"{name} exited with {proc.returncode}")
                try:
                    health = identity(port)
                    return health if not community or health["mesh_node"]["addresses"] else None
                except OSError:
                    return None
            return directory, wait(running, name + " not ready")

        owner, health = start("owner", 24104, True, publish=True)
        addr = health["mesh_node"]["addresses"][0]
        peer = addr.split("/")[-1]
        start("reader", 24204, True, bootstrap=addr)
        start("native", 24304, False)
        path = owner / "mesh" / "mesh-public-profile.json"

        def write_card():
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "w") as output:
                json.dump({"peer_id": peer, "display_name": "Fixture Pilot", "bio": "Cross-peer card."}, output)

        for checkout in (args.t2launch, args.torch):
            module = load(checkout)
            panel = module.create_window(24204)
            panel.show()
            def lookup(text, port=24204):
                panel.port.setValue(port)
                panel.peer.setText(text)
                panel.find_button.click()
                assert wait(lambda: panel.pending is None, "lookup did not finish")
                return panel.status.text()

            try:
                assert "full Mesh peer ID" in lookup("Fixture Pilot")
                assert "Mesh Community is disabled" in lookup(peer, 24304)
                assert "No public card" in lookup(peer)
                write_card()
                deadline = time.monotonic() + 8
                while "Public card from" not in lookup(peer):
                    assert time.monotonic() < deadline, panel.status.text()
                    QTest.qWait(150)
                assert panel.card.toPlainText() == "Fixture Pilot\n\nCross-peer card."
                path.unlink()
                assert "No public card" in lookup(peer)
                assert not panel.card.toPlainText()
                assert "No local WON service" in lookup(peer, 24404)
                print(f"PASS {checkout.name}: valid card, withdrawal, invalid ID, disabled and stopped service")
            finally:
                panel.close()


if __name__ == "__main__":
    main()
