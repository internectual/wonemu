#!/usr/bin/env python3
"""Test each client's offline identity panel and a restored daemon proof.

Run from a fresh user/network namespace with a Python that has PySide6:
    unshare -Urn python3 tests/mesh_identity_gui_test.py won-mesh /path/t2launch /path/torch
"""

import argparse
import importlib.util
import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import time
from unittest.mock import patch

from PySide6.QtTest import QTest
from PySide6.QtWidgets import QApplication, QFileDialog, QMessageBox


def panel_module(checkout):
    path = checkout / "third_party/wonemu/python/mesh_identity_gui.py"
    spec = importlib.util.spec_from_file_location(checkout.name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def spin(panel):
    timeout = time.monotonic() + 10
    while time.monotonic() < timeout:
        QTest.qWait(40)
        if panel.actions[0].isEnabled():
            return
    raise AssertionError(panel.status.text())


def archive(panel, path, phrase, restore=False):
    if restore:
        with patch.object(QFileDialog, "getOpenFileName", return_value=(str(path), "")), patch.object(
            QMessageBox, "question", return_value=QMessageBox.StandardButton.Yes,
        ), patch.object(panel, "password", return_value=(phrase, True)):
            panel.actions[3].click()
    else:
        with patch.object(QFileDialog, "getSaveFileName", return_value=(str(path), "")), patch.object(
            panel, "password", return_value=(phrase, True),
        ):
            panel.actions[2].click()
    spin(panel)


def sidecar_proof(sidecar, state, expected_id, transcript):
    env = dict(os.environ, WON_MESH_REQUIRE_IDENTITY="1", WON_MESH_GAME_PORT="", WON_MESH_GAME_RELAY="")
    args = [sidecar, "--state-dir", state, "--listen", "/ip4/127.0.0.1/tcp/0"]
    request = {"op": "mesh_identity_sign", "transcript": transcript, "request_id": "signed"}
    run = subprocess.run(args, input=(json.dumps(request) + "\n").encode(), env=env,
                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=15, check=True)
    rows = [json.loads(line) for line in run.stdout.splitlines()]
    node = next(row for row in rows if row["type"] == "ready")
    proof = next(row for row in rows if row.get("request_id") == "signed")
    assert node["peer_id"] == proof["peer_id"] == expected_id
    assert proof["signature"] and not proof.get("error")
    return proof["signature"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("sidecar", "t2launch", "torch"):
        parser.add_argument(name, type=lambda x: Path(x).resolve())
    for variant in ("retail-sidecar", "torch-sidecar"):
        parser.add_argument("--" + variant, type=lambda x: Path(x).resolve())
    args = parser.parse_args()
    assert [i["ifname"] for i in json.loads(subprocess.check_output(["ip", "-j", "link", "show"]))] == ["lo"], (
        "Use a fresh user/network namespace with unshare -Urn")
    subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
    app = QApplication(["mesh-identity-integration", "-platform", "offscreen"])
    left, right = [panel_module(path) for path in (args.t2launch, args.torch)]
    with tempfile.TemporaryDirectory(prefix="wonmesh-identity-test.") as work:
        root = Path(work)
        source, target, other = root / "install-a/mesh", root / "install-b/mesh", root / "unused/mesh"
        backup = root / "fixture.wonmesh"
        phrase = "synthetic fixture phrase only"
        one = left.create_panel(left.parse_args(["--sidecar", str(args.retail_sidecar or args.sidecar), "--state-dir", str(source)], "t2launch"))
        two = right.create_panel(right.parse_args(["--sidecar", str(args.torch_sidecar or args.sidecar), "--state-dir", str(target)], "torch"))
        try:
            one.show()
            two.show()
            one.actions[0].click()
            spin(one)
            assert not source.exists() and not one.peer_id
            one.actions[1].click()
            spin(one)
            peer = one.peer_id
            assert peer.startswith("12D3"), one.status.text()
            key = source / "mesh-identity.key"
            encoded = key.read_bytes()
            assert stat.S_IMODE(key.stat().st_mode) == 0o600
            one.actions[1].click()
            spin(one)
            assert "already has" in one.status.text()
            assert key.read_bytes() == encoded

            archive(one, backup, phrase)
            assert one.peer_id == peer, one.status.text()
            encrypted = backup.read_bytes()
            assert encrypted.startswith(b"WONMESH-IDENTITY\x01")
            assert stat.S_IMODE(backup.stat().st_mode) == 0o600
            assert encoded not in encrypted and phrase.encode() not in encrypted
            archive(one, backup, phrase)
            assert "nothing was overwritten" in one.status.text()
            assert backup.read_bytes() == encrypted

            archive(two, backup, "wrong synthetic phrase", restore=True)
            assert "incorrect or" in two.status.text() and not target.exists()
            corrupted = root / "tampered.wonmesh"
            corrupted.write_bytes(encrypted[:-1] + bytes([encrypted[-1] ^ 1]))
            archive(two, corrupted, phrase, restore=True)
            assert "incorrect or" in two.status.text() and not target.exists()
            archive(two, backup, phrase, restore=True)
            assert two.peer_id == peer, two.status.text()
            recovered = target / "mesh-identity.key"
            assert recovered.read_bytes() == encoded
            assert stat.S_IMODE(recovered.stat().st_mode) == 0o600
            archive(two, backup, phrase, restore=True)
            assert "already has" in two.status.text()
            assert recovered.read_bytes() == encoded

            strict = subprocess.run([args.sidecar, "--state-dir", other, "--require-identity"], input=b"",
                                     capture_output=True, timeout=10)
            assert strict.returncode and not other.exists()
            transcript = "wonemu-game-connection-v1\n" + peer + "\n" + "a" * 64 + "\n" + peer
            original_sig = sidecar_proof(args.sidecar, source, peer, transcript)
            recovered_sig = sidecar_proof(args.sidecar, target, peer, transcript)
            assert original_sig == recovered_sig

            target.rename(root / "restored")
            target.mkdir()
            (target / "mesh-identity.key").symlink_to(key)
            two.actions[0].click()
            spin(two)
            assert "symlink" in two.status.text() and not two.peer_id
            key.chmod(0o644)
            one.actions[0].click()
            spin(one)
            assert "owner-only" in one.status.text() and not one.peer_id
        finally:
            one.close()
            two.close()
    print("PASS: T2Launch created and encrypted a mesh identity; Torch restored the same peer ID on a second install")
    print("PASS: the restored daemon produced the same game proof; wrong password, tampering, and overwrites were refused")
    app.quit()


if __name__ == "__main__":
    main()
