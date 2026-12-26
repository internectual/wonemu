#!/usr/bin/env python3
"""Share Tribes 2 recordings and terrain files using a private sidecar pipe."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import fcntl
import json
import os
from pathlib import Path
import shutil
import stat
import sys


def arguments(argv, client):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--sidecar", help="won-mesh executable (or configure it in the window)")
    p.add_argument("--listen", default="/ip4/0.0.0.0/tcp/0")
    p.add_argument("--bootstrap", action="append", help="full peer multiaddress; repeat as needed")
    p.add_argument("--state-dir", type=Path, help="separate, private identity directory for this panel")
    args = p.parse_args(argv)
    prefixes = ["TORCH_WON", "T2LAUNCH_WON"] if client == "torch" else ["T2LAUNCH_WON"]
    def configured(suffix):
        return next((os.environ[name + suffix] for name in prefixes if os.environ.get(name + suffix)), "")
    bundled = Path(__file__).resolve().parents[1] / "p2p" / "won-mesh"
    args.sidecar = args.sidecar or configured("_MESH_SIDECAR") or shutil.which("won-mesh") or (
        str(bundled) if os.access(bundled, os.X_OK) else "")
    if args.bootstrap is None:
        args.bootstrap = configured("_MESH_BOOTSTRAP").split(",")
    if args.state_dir is None:
        base = Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state")
        args.state_dir = base / client / "mesh-files"
    return args


def lock_identity(directory):
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    info = directory.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise ValueError("The file-sharing identity directory must be private to your user (mode 0700).")
    if not (directory / ".panel-identity").exists() and (directory / "mesh-identity.key").exists():
        raise ValueError("Choose a separate state directory, not the game's wonemu identity directory.")
    fd = os.open(directory / ".panel-identity", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.close(fd)
        raise ValueError("This file-sharing identity is already open in another panel.") from None
    return fd


def expiry_label(seconds):
    return datetime.fromtimestamp(seconds, timezone.utc).strftime("%Y-%m-%d %H:%M:%S UTC")


def create_window(args):
    from PySide6.QtCore import QProcess, QProcessEnvironment, QTimer, Qt
    from PySide6.QtWidgets import (
        QApplication, QCheckBox, QDialog, QFileDialog, QHBoxLayout, QLabel, QLineEdit,
        QMessageBox, QPushButton, QSpinBox, QTableWidget, QTableWidgetItem, QVBoxLayout,
    )

    class Panel(QDialog):
        operations = {"list_files": "file_list", "share_file": "file_shared",
                      "fetch_file": "file_downloaded", "unshare_file": "file_unshared"}

        def __init__(self):
            super().__init__()
            self.setWindowTitle("Tribes 2 Mesh Files")
            self.resize(1060, 480)
            self.peer = ""
            self.supports_download_limit = False
            self.rows = []
            self.addresses = []
            self.pending = None
            self.request_id = 0
            self.identity_lock = None
            self.buffer = bytearray()
            self.stderr = ""
            self.closing = False

            layout = QVBoxLayout(self)
            layout.addWidget(QLabel("Share recordings (.rec) and terrain (.ter). Any mesh peer can "
                                    "download a file you share while this panel is online."))
            setup = QHBoxLayout()
            self.binary = QLineEdit(args.sidecar)
            self.binary.setAccessibleName("won-mesh executable")
            self.binary.setPlaceholderText("Path to won-mesh")
            self.browse = QPushButton("Choose sidecar…")
            self.browse.clicked.connect(self.choose_sidecar)
            self.bootstrap = QLineEdit(",".join(s.strip() for s in args.bootstrap if s.strip()))
            self.bootstrap.setAccessibleName("Bootstrap peer addresses")
            self.bootstrap.setPlaceholderText("Bootstrap multiaddresses, separated by commas")
            self.connect_button = QPushButton("Connect")
            self.connect_button.clicked.connect(self.connect_mesh)
            for widget in (self.binary, self.browse, self.bootstrap, self.connect_button):
                setup.addWidget(widget)
            layout.addLayout(setup)

            actions = QHBoxLayout()
            self.share_button = QPushButton("Share a file…")
            self.share_button.clicked.connect(self.choose_share)
            self.fetch_button = QPushButton("Download selected…")
            self.fetch_button.clicked.connect(self.choose_destination)
            self.revoke_button = QPushButton("Stop sharing selected")
            self.revoke_button.clicked.connect(self.revoke)
            self.refresh_button = QPushButton("Refresh")
            self.refresh_button.clicked.connect(self.refresh)
            self.copy_button = QPushButton("Copy my addresses")
            self.copy_button.clicked.connect(self.copy_addresses)
            for widget in (self.share_button, self.fetch_button, self.revoke_button,
                           self.refresh_button, self.copy_button):
                actions.addWidget(widget)
            actions.addStretch()
            layout.addLayout(actions)

            transfer = QHBoxLayout()
            self.limit_download = QCheckBox("Limit download speed")
            self.limit_rate = QSpinBox()
            self.limit_rate.setRange(32, 8192)
            self.limit_rate.setValue(256)
            self.limit_rate.setSuffix(" KiB/s")
            self.limit_rate.setAccessibleName("Download speed limit in KiB per second")
            self.limit_download.setToolTip("Applies to each new download. Both peers need an updated won-mesh.")
            self.limit_download.toggled.connect(self.update_actions)
            transfer.addWidget(self.limit_download)
            transfer.addWidget(self.limit_rate)
            transfer.addStretch()
            layout.addLayout(transfer)

            self.table = QTableWidget(0, 6)
            self.table.setHorizontalHeaderLabels(["File", "Bytes", "SHA-256", "Owner peer ID", "Expires", "Share"])
            self.table.setEditTriggers(QTableWidget.EditTrigger.NoEditTriggers)
            self.table.setSelectionBehavior(QTableWidget.SelectionBehavior.SelectRows)
            self.table.setSelectionMode(QTableWidget.SelectionMode.SingleSelection)
            self.table.itemSelectionChanged.connect(self.update_actions)
            layout.addWidget(self.table)
            self.status = QLabel("Connect to browse and share. Use the same bootstrap peers as the other player.")
            self.status.setTextFormat(Qt.TextFormat.PlainText)
            self.status.setWordWrap(True)
            layout.addWidget(self.status)

            self.proc = QProcess(self)
            child_env = QProcessEnvironment.systemEnvironment()
            for name in ("WON_MESH_GAME_PORT", "WON_MESH_GAME_RELAY"):
                child_env.remove(name)
            self.proc.setProcessEnvironment(child_env)
            self.proc.readyReadStandardOutput.connect(self.read)
            self.proc.readyReadStandardError.connect(self.read_error)
            self.proc.errorOccurred.connect(self.process_error)
            self.proc.finished.connect(self.process_exit)
            self.poll = QTimer(self)
            self.poll.setInterval(4000)
            self.poll.timeout.connect(self.refresh)
            self.start_timeout = QTimer(self)
            self.start_timeout.setSingleShot(True)
            self.start_timeout.setInterval(12000)
            self.start_timeout.timeout.connect(self.start_expired)
            self.update_actions()

        def note(self, message):
            self.status.setText(message)

        def choose_sidecar(self):
            path, _ = QFileDialog.getOpenFileName(self, "Select the won-mesh executable")
            if path:
                self.binary.setText(path)

        def connect_mesh(self):
            if self.proc.state() != QProcess.ProcessState.NotRunning:
                return
            path = os.path.abspath(os.path.expanduser(self.binary.text().strip()))
            peers = [p.strip() for p in self.bootstrap.text().split(",") if p.strip()]
            if not os.path.isfile(path) or not os.access(path, os.X_OK):
                self.note("Choose an executable won-mesh sidecar first.")
                return
            if len(peers) > 16 or any(not address.startswith("/") for address in peers):
                self.note("Enter up to 16 full bootstrap multiaddresses, including their peer IDs.")
                return
            directory = args.state_dir.expanduser().absolute()
            try:
                self.identity_lock = lock_identity(directory)
            except (OSError, ValueError) as exc:
                self.note(str(exc))
                return
            self.buffer.clear()
            self.stderr = ""
            self.note("Connecting…")
            opts = ["--state-dir", str(directory), "--listen", args.listen]
            for peer in peers:
                opts += ["--bootstrap", peer]
            self.proc.start(path, opts)
            self.start_timeout.start()
            self.update_actions()

        def start_expired(self):
            self.note("The sidecar didn’t finish starting. Check the executable and peer addresses.")
            self.proc.kill()

        def read_error(self):
            self.stderr = (self.stderr + bytes(self.proc.readAllStandardError()).decode(errors="replace"))[-4000:]

        def process_error(self, error):
            if error == QProcess.ProcessError.FailedToStart:
                self.reset()
                self.note("Could not start won-mesh: " + self.proc.errorString())

        def process_exit(self, *_):
            self.read_error()
            self.reset()
            if not self.closing:
                self.note("Sidecar stopped." + (" " + self.stderr.strip() if self.stderr.strip() else ""))

        def reset(self):
            self.poll.stop()
            self.start_timeout.stop()
            self.peer = ""
            self.supports_download_limit = False
            self.addresses = []
            self.pending = None
            if self.identity_lock is not None:
                os.close(self.identity_lock)
                self.identity_lock = None
            self.set_rows([])
            self.update_actions()

        def send(self, op, **fields):
            if not self.peer or self.pending or self.proc.state() != QProcess.ProcessState.Running:
                return
            self.request_id += 1
            ident = f"files-{self.request_id}"
            self.pending = (ident, op)
            raw = (json.dumps(dict(fields, op=op, request_id=ident)) + "\n").encode()
            if len(raw) > 16000 or self.proc.write(raw) != len(raw):
                self.pending = None
                self.note("Could not send the operation to won-mesh.")
            self.update_actions()

        def read(self):
            self.buffer.extend(bytes(self.proc.readAllStandardOutput()))
            while (end := self.buffer.find(b"\n")) >= 0:
                line = bytes(self.buffer[:end])
                del self.buffer[:end + 1]
                if len(line) > 4 * 1024 * 1024:
                    self.note("Sidecar returned an oversized message.")
                    self.proc.kill()
                    return
                try:
                    msg = json.loads(line)
                    self.dispatch(msg)
                except (ValueError, KeyError, TypeError, OverflowError, OSError):
                    self.note("Could not read the file catalog from won-mesh.")
                    self.proc.kill()
                    return
            if len(self.buffer) > 4 * 1024 * 1024:
                self.proc.kill()

        def dispatch(self, msg):
            kind = msg.get("type")
            if kind == "ready" and not self.peer:
                self.peer = msg["peer_id"]
                self.addresses = msg.get("addrs", [])
                self.supports_download_limit = msg.get("file_download_limit") is True
                self.start_timeout.stop()
                self.note("Online as " + self.peer + ". Give another player a reachable bootstrap address.")
                self.refresh()
                self.poll.start()
                return
            if kind == "error" and not msg.get("request_id") and not self.pending:
                self.note(msg.get("error", "won-mesh reported an error."))
                return
            if not self.pending or msg.get("request_id") != self.pending[0]:
                return
            _, operation = self.pending
            self.pending = None
            if kind == "error":
                self.note(msg.get("error", "The operation failed."))
            elif kind != self.operations[operation]:
                self.note("Unexpected reply from won-mesh.")
            elif kind == "file_list":
                self.set_rows(msg.get("files", []))
            else:
                if kind == "file_shared":
                    self.note("Sharing " + msg["file"]["name"] + " with mesh peers.")
                elif kind == "file_downloaded":
                    self.note("Verified and saved " + msg["path"])
                else:
                    self.note("Stopped sharing. Other peers may still show the old listing until it expires.")
                self.refresh()
            self.update_actions()

        def refresh(self):
            self.send("list_files")

        def selection(self):
            index = self.table.currentRow()
            return self.rows[index] if 0 <= index < len(self.rows) else None

        def update_actions(self):
            row = self.selection()
            ready = bool(self.peer and not self.pending)
            stopped = self.proc.state() == QProcess.ProcessState.NotRunning and self.identity_lock is None
            for widget in (self.binary, self.browse, self.bootstrap, self.connect_button):
                widget.setEnabled(stopped)
            self.share_button.setEnabled(ready)
            self.refresh_button.setEnabled(ready)
            self.fetch_button.setEnabled(bool(ready and row and row["owner"] != self.peer))
            self.revoke_button.setEnabled(bool(ready and row and row["owner"] == self.peer))
            self.copy_button.setEnabled(bool(self.addresses))
            self.limit_download.setEnabled(not self.pending)
            self.limit_rate.setEnabled(not self.pending and self.limit_download.isChecked())

        def set_rows(self, records):
            old = self.selection()
            key = (old["owner"], old["sha256"]) if old else None
            records = sorted(records, key=lambda r: (r["owner"] != self.peer, r["name"].casefold(), r["owner"], r["sha256"]))
            if records == self.rows:
                return
            self.table.blockSignals(True)
            self.table.clearSelection()
            self.table.setCurrentCell(-1, -1)
            self.rows = records
            self.table.setRowCount(len(records))
            for index, row in enumerate(records):
                for col, value in enumerate((row["name"], str(row["size"]), row["sha256"], row["owner"],
                                             expiry_label(row["expires_at"]),
                                             "Mine" if row["owner"] == self.peer else "Peer")):
                    item = QTableWidgetItem(value)
                    item.setToolTip(value)
                    self.table.setItem(index, col, item)
                if (row["owner"], row["sha256"]) == key:
                    self.table.selectRow(index)
            for col, width in enumerate((171, 86, 223, 250, 180, 58)):
                self.table.setColumnWidth(col, width)
            self.table.blockSignals(False)
            self.update_actions()

        def choose_share(self):
            self.poll.stop()
            try:
                path, _ = QFileDialog.getOpenFileName(self, "Choose a recording or terrain file", "",
                                                      "Tribes 2 assets (*.rec *.REC *.ter *.TER)")
                if not path:
                    return
                if QMessageBox.question(self, "Share with mesh peers?",
                                        "Share this exact file while the panel stays online?\n\n" + path,
                                        QMessageBox.StandardButton.Yes | QMessageBox.StandardButton.No,
                                        QMessageBox.StandardButton.No) != QMessageBox.StandardButton.Yes:
                    return
                self.note("Checking the selected file…")
                self.send("share_file", path=path)
            finally:
                if self.peer:
                    self.poll.start()

        def choose_destination(self):
            row = self.selection()
            if not row or row["owner"] == self.peer:
                return
            limit = self.limit_rate.value() if self.limit_download.isChecked() else 0
            if limit and not self.supports_download_limit:
                self.note("Update this launcher’s won-mesh before starting a limited download.")
                return
            self.poll.stop()
            try:
                destination = QFileDialog.getExistingDirectory(self, "Choose where to save " + row["name"])
                if not destination:
                    return
                if limit:
                    self.note(f"Downloading and verifying {row['name']} at up to {limit} KiB/s…")
                else:
                    self.note("Downloading and verifying " + row["name"] + "…")
                limits = {"download_limit_kib": limit} if limit else {}
                self.send("fetch_file", owner=row["owner"], hash=row["sha256"], destination=destination, **limits)
            finally:
                if self.peer:
                    self.poll.start()

        def revoke(self):
            row = self.selection()
            if row and row["owner"] == self.peer:
                self.send("unshare_file", hash=row["sha256"])

        def copy_addresses(self):
            QApplication.clipboard().setText("\n".join(self.addresses))
            self.note("Copied addresses. Send only one that the other player can reach.")

        def closeEvent(self, event):
            if self.pending and self.pending[1] != "list_files":
                if QMessageBox.question(self, "Close Mesh Files?", "Close the panel and interrupt the current operation?") != QMessageBox.StandardButton.Yes:
                    event.ignore()
                    return
            self.shutdown()
            event.accept()

        def shutdown(self):
            self.closing = True
            self.poll.stop()
            if self.proc.state() != QProcess.ProcessState.NotRunning:
                self.proc.terminate()
                if not self.proc.waitForFinished(2000):
                    self.proc.kill()
                    self.proc.waitForFinished(1000)
            self.reset()

    return Panel()


def run(argv=None, client="wonemu"):
    args = arguments(argv, client)
    try:
        from PySide6.QtWidgets import QApplication
    except ImportError:
        print("Mesh Files needs PySide6. Use the T2Launch Python environment or install PySide6 for the Python used by Torch.", file=sys.stderr)
        return 1
    app = QApplication([sys.argv[0]])
    panel = create_window(args)
    app.aboutToQuit.connect(panel.shutdown)
    panel.show()
    return app.exec()


if __name__ == "__main__":
    profile = "wonemu"
    argv = sys.argv[1:]
    if argv and argv[0] in ("torch", "t2launch"):
        profile, argv = argv[0], argv[1:]
    raise SystemExit(run(argv, profile))
