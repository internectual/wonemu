#!/usr/bin/env python3
"""Run both bundled Mesh Files panels over isolated loopback.

Run using a Python with PySide6: unshare -Urn /path/to/python tests/mesh_files_gui_test.py \
    /path/to/won-mesh /path/to/t2launch /path/to/torch
"""

import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import time
from unittest.mock import patch

from PySide6.QtTest import QTest
from PySide6.QtWidgets import QApplication, QFileDialog, QMessageBox


def load_panel(checkout, label):
    script = checkout / "third_party/wonemu/python/mesh_files_gui.py"
    spec = importlib.util.spec_from_file_location(label, script)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def wait(check, label, timeout=45):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if check():
            return
        QTest.qWait(60)
    raise AssertionError(f"Timed out: {label}")


def row_of(panel, name):
    return next((i for i, row in enumerate(panel.rows) if row["name"] == name), -1)


def ready(panel):
    return bool(panel.peer and not panel.pending)


def share(panel, path, confirm=True):
    wait(lambda: ready(panel), "sender ready")
    with patch.object(QFileDialog, "getOpenFileName", return_value=(str(path), "")), patch.object(
        QMessageBox, "question", return_value=QMessageBox.StandardButton.Yes if confirm else QMessageBox.StandardButton.No,
    ):
        panel.share_button.click()


def fetch(panel, name, destination):
    wait(lambda: row_of(panel, name) >= 0 and ready(panel), "remote listing " + name)
    panel.table.selectRow(row_of(panel, name))
    assert panel.fetch_button.isEnabled()
    with patch.object(QFileDialog, "getExistingDirectory", return_value=str(destination)):
        panel.fetch_button.click()


def verify_row(panel, path, data, owner):
    row = panel.rows[row_of(panel, path.name)]
    index = row_of(panel, path.name)
    assert index >= 0
    assert row["owner"] == owner.peer
    assert row["size"] == len(data)
    assert row["sha256"] == hashlib.sha256(data).hexdigest()
    assert row["expires_at"] > time.time()
    for col in range(5):
        assert panel.table.item(index, col).text()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    for label in ("sidecar", "t2launch", "torch"):
        p.add_argument(label, type=lambda x: Path(x).resolve())
    p.add_argument("--legacy-sidecar", type=lambda x: Path(x).resolve(),
                   help="verify the download guard with an older local sidecar")
    args = p.parse_args()
    links = json.loads(subprocess.check_output(["ip", "-j", "link", "show"]))
    if [item["ifname"] for item in links] != ["lo"]:
        p.error("use a fresh network namespace (unshare -Urn)")
    subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
    app = QApplication(["mesh-files-integration", "-platform", "offscreen"])
    left, right = [load_panel(getattr(args, name), name) for name in ("t2launch", "torch")]
    with tempfile.TemporaryDirectory(prefix="t2-mesh-files-gui.") as temp:
        root = Path(temp)
        a_args = left.arguments(["--sidecar", str(args.sidecar), "--state-dir", str(root / "retail"),
                                 "--listen", "/ip4/127.0.0.1/tcp/0", "--bootstrap", ""], "t2launch")
        a = left.create_window(a_args)
        a.show()
        a.connect_button.click()
        b = None
        try:
            wait(lambda: ready(a) and a.addresses, "retail panel ready")
            args_b = right.arguments(["--sidecar", str(args.sidecar), "--state-dir", str(root / "torch"),
                                      "--listen", "/ip4/127.0.0.1/tcp/0", "--bootstrap", a.addresses[0]], "torch")
            b = right.create_window(args_b)
            b.show()
            b.connect_button.click()
            wait(lambda: ready(b), "Torch panel ready")
            assert a.peer != b.peer
            try:
                left.lock_identity(a_args.state_dir)
                raise AssertionError("expected a private identity lock")
            except ValueError:
                pass
            QTest.qWait(1700)

            recording = root / "fixture match.rec"
            terrain = root / "fixture terrain.TER"
            rec_data = b"synthetic recording\x00" * 817
            ter_data = b"synthetic terrain\xff" * 513
            recording.write_bytes(rec_data)
            terrain.write_bytes(ter_data)
            a_dest, b_dest = root / "retail downloads", root / "Torch downloads"
            a_dest.mkdir()
            b_dest.mkdir()
            share(a, recording, confirm=False)
            assert row_of(a, recording.name) == row_of(b, recording.name) == -1
            share(a, recording)
            wait(lambda: row_of(b, recording.name) >= 0, "Torch sees the recording")
            verify_row(b, recording, rec_data, a)
            fetch(b, recording.name, "")
            assert not list(b_dest.iterdir())

            out = b_dest / recording.name
            out.write_bytes(b"keep this existing file")
            fetch(b, recording.name, b_dest)
            wait(lambda: ready(b) and "already exists" in b.status.text(), "no overwrite error")
            assert out.read_bytes() == b"keep this existing file"
            out.unlink()
            assert b.supports_download_limit
            b.limit_download.setChecked(True)
            b.limit_rate.setValue(32)
            start = time.monotonic()
            fetch(b, recording.name, b_dest)
            wait(lambda: ready(b) and out.exists(), "verified recording download")
            assert out.read_bytes() == rec_data
            assert time.monotonic() - start >= len(rec_data) / (32 * 1024)
            assert "Verified and saved" in b.status.text()
            b.limit_download.setChecked(False)

            share(b, terrain)
            wait(lambda: row_of(a, terrain.name) >= 0, "Retail sees the terrain")
            verify_row(a, terrain, ter_data, b)
            fetch(a, terrain.name, a_dest)
            downloaded = a_dest / terrain.name
            wait(lambda: ready(a) and downloaded.exists(), "verified terrain download")
            assert downloaded.read_bytes() == ter_data
            downloaded.unlink()

            terrain.write_bytes(ter_data[::-1])
            fetch(a, terrain.name, a_dest)
            wait(lambda: ready(a) and "changed or is unavailable" in a.status.text(), "changed source refused")
            assert not list(a_dest.iterdir())

            wait(lambda: ready(b) and row_of(b, terrain.name) >= 0, "owner can revoke")
            b.table.selectRow(row_of(b, terrain.name))
            assert b.revoke_button.isEnabled()
            b.revoke_button.click()
            wait(lambda: row_of(a, terrain.name) == row_of(b, terrain.name) == -1, "revocation propagated")
            assert a.peer and b.peer
            assert not list(b_dest.glob("*.part"))
            print("PASS: both client panels shared, listed, downloaded and revoked through real loopback peers")
            print("PASS: confirmation and destination cancellation, byte/hash checks, changed source and no overwrite")
            if args.legacy_sidecar:
                old_args = right.arguments(["--sidecar", str(args.legacy_sidecar),
                                            "--state-dir", str(root / "old-sidecar"),
                                            "--listen", "/ip4/127.0.0.1/tcp/0", "--bootstrap", ""], "torch")
                old = right.create_window(old_args)
                try:
                    old.connect_button.click()
                    wait(lambda: ready(old), "old sidecar ready")
                    assert not old.supports_download_limit
                    old.set_rows([a.rows[row_of(a, recording.name)]])
                    old.table.selectRow(0)
                    old.limit_download.setChecked(True)
                    with patch.object(QFileDialog, "getExistingDirectory") as choose:
                        old.fetch_button.click()
                    choose.assert_not_called()
                    assert "Update" in old.status.text()
                    assert old.pending is None
                finally:
                    old.shutdown()
                print("PASS: the panel refuses a capped download with an old local sidecar")
        finally:
            if b:
                b.shutdown()
            a.shutdown()
    app.quit()


if __name__ == "__main__":
    main()
