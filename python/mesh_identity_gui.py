#!/usr/bin/env python3
"""Create, inspect, back up or recover a Tribes 2 mesh identity offline."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import shutil
import sys


def parse_args(argv, frontend):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sidecar", help="path to the updated won-mesh executable")
    parser.add_argument("--state-dir", type=Path, help="exact directory for the game's mesh key")
    args = parser.parse_args(argv)
    bundle = Path(__file__).resolve().parents[1] / "p2p" / "won-mesh"
    torch_bin = os.environ.get("TORCH_WON_MESH_SIDECAR", "") if frontend == "torch" else ""
    args.sidecar = (args.sidecar or torch_bin or os.environ.get("T2LAUNCH_WON_MESH_SIDECAR")
                    or shutil.which("won-mesh") or (str(bundle) if os.access(bundle, os.X_OK) else ""))
    if args.state_dir is None:
        if frontend == "torch":
            args.state_dir = Path.home() / ".torch/won/mesh"
        elif frontend == "t2launch":
            home = Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state")
            args.state_dir = home / "t2launch/wonemu/mesh"
    return args


def create_panel(args):
    from PySide6.QtCore import QProcess, Qt
    from PySide6.QtWidgets import (
        QApplication, QDialog, QFileDialog, QFormLayout, QLabel, QHBoxLayout, QInputDialog,
        QLineEdit, QMessageBox, QPushButton, QVBoxLayout, QWidget,
    )

    class Panel(QDialog):
        def __init__(self):
            super().__init__()
            self.setWindowTitle("Tribes 2 Mesh Identity")
            self.resize(810, 260)
            self.proc = QProcess(self)
            self.proc.started.connect(self.write_secret)
            self.proc.finished.connect(self.done)
            self.proc.errorOccurred.connect(self.error)
            self.secret = bytearray()
            self.action = ""
            layout = QVBoxLayout(self)
            info = QLabel("This is your game mesh key, not a TribesNext account. "
                          "Stop the old wonemu sidecar before using a recovered key on another install.")
            info.setWordWrap(True)
            layout.addWidget(info)
            form = QFormLayout()
            self.sidecar = QLineEdit(args.sidecar)
            self.state = QLineEdit(str(args.state_dir) if args.state_dir else "")
            self.state.setPlaceholderText("For custom game profiles select the exact mesh state directory")
            self.browse_sidecar = QPushButton("Browse…")
            self.browse_sidecar.clicked.connect(self.pick_sidecar)
            self.browse_state = QPushButton("Browse…")
            self.browse_state.clicked.connect(self.pick_state)
            for label, field, button in (("won-mesh", self.sidecar, self.browse_sidecar),
                                          ("Mesh state folder", self.state, self.browse_state)):
                row = QHBoxLayout()
                row.setContentsMargins(0, 0, 0, 0)
                wrapper = QWidget()
                wrapper.setLayout(row)
                row.addWidget(field)
                row.addWidget(button)
                form.addRow(label, wrapper)
            layout.addLayout(form)
            buttons = QHBoxLayout()
            self.actions = []
            for label, method in (("Show peer ID", self.show_identity), ("Create new", self.create_identity),
                                  ("Back up…", self.backup), ("Restore…", self.restore)):
                button = QPushButton(label)
                button.clicked.connect(method)
                buttons.addWidget(button)
                self.actions.append(button)
            layout.addLayout(buttons)
            self.status = QLabel("Create or restore before first launch if you want to choose your identity explicitly.")
            self.status.setTextFormat(Qt.TextFormat.PlainText)
            self.status.setTextInteractionFlags(Qt.TextInteractionFlag.TextSelectableByMouse)
            self.status.setWordWrap(True)
            layout.addWidget(self.status)
            self.copy = QPushButton("Copy peer ID")
            self.copy.setEnabled(False)
            self.copy.clicked.connect(lambda: QApplication.clipboard().setText(self.peer_id))
            self.peer_id = ""
            self.state.textChanged.connect(self.clear_peer)
            layout.addWidget(self.copy)

        def clear_peer(self):
            self.peer_id = ""
            self.copy.setEnabled(False)

        def pick_sidecar(self):
            path, _ = QFileDialog.getOpenFileName(self, "Choose the won-mesh executable")
            if path:
                self.sidecar.setText(path)

        def pick_state(self):
            path = QFileDialog.getExistingDirectory(self, "Choose a mesh state folder", self.state.text())
            if path:
                self.state.setText(path)

        def show_identity(self):
            self.start("show")

        def create_identity(self):
            self.start("create")

        def password(self, label):
            return QInputDialog.getText(self, "Mesh backup passphrase", label, QLineEdit.EchoMode.Password)

        def backup(self):
            path, _ = QFileDialog.getSaveFileName(self, "Save encrypted mesh backup", "mesh-identity.wonmesh",
                                                  "Encrypted mesh backup (*.wonmesh)",
                                                  options=QFileDialog.Option.DontConfirmOverwrite)
            if not path:
                return
            first, ok = self.password("Choose a strong passphrase of at least 12 characters. It cannot be recovered.")
            if not ok:
                return
            second, ok = self.password("Enter the same passphrase again.")
            if not ok:
                return
            if first != second:
                self.status.setText("The passphrases didn’t match. No backup was written.")
                return
            self.start("backup", path, first, second)

        def restore(self):
            path, _ = QFileDialog.getOpenFileName(self, "Choose the encrypted mesh backup", "",
                                                  "Encrypted mesh backup (*.wonmesh);;All files (*)")
            if not path:
                return
            if QMessageBox.question(self, "Restore this mesh identity?",
                                    "Restore into the selected state folder? An existing mesh key will not be replaced.",
                                    QMessageBox.StandardButton.Yes | QMessageBox.StandardButton.No,
                                    QMessageBox.StandardButton.No) != QMessageBox.StandardButton.Yes:
                return
            phrase, ok = self.password("Enter the backup’s passphrase.")
            if ok:
                self.start("restore", path, phrase)

        def start(self, action, path=None, *phrases):
            if self.proc.state() != QProcess.ProcessState.NotRunning:
                return
            sidecar = Path(self.sidecar.text().strip()).expanduser().absolute()
            if not sidecar.is_file() or not os.access(sidecar, os.X_OK):
                self.status.setText("Select the updated won-mesh executable first.")
                return
            if not self.state.text().strip():
                self.status.setText("Select the mesh state folder first.")
                return
            if any("\r" in word or "\n" in word or "\x00" in word for word in phrases):
                self.status.setText("Passphrases can’t contain line breaks or NUL characters.")
                return
            self.clear_peer()
            state = str(Path(self.state.text().strip()).expanduser().absolute())
            command = ["identity", action, "--state-dir", state]
            if path:
                command += ["--file", path, "--passphrase-stdin"]
            self.secret = bytearray("\n".join(phrases) + "\n", "utf-8") if phrases else bytearray()
            self.action = action
            self.status.setText("Working offline…")
            self.disable(True)
            self.proc.start(str(sidecar), command)

        def wipe_secret(self):
            self.secret[:] = b"\x00" * len(self.secret)
            self.secret.clear()

        def write_secret(self):
            if self.secret:
                self.proc.write(bytes(self.secret))
            self.wipe_secret()
            self.proc.closeWriteChannel()

        def disable(self, busy):
            for button in [*self.actions, self.browse_sidecar, self.browse_state, self.sidecar, self.state]:
                button.setEnabled(not busy)

        def error(self, kind):
            if kind == QProcess.ProcessError.FailedToStart:
                self.wipe_secret()
                self.disable(False)
                self.status.setText("Could not start won-mesh.")

        def done(self, result, _exit_status):
            self.wipe_secret()
            self.disable(False)
            output = bytes(self.proc.readAllStandardOutput())
            error = bytes(self.proc.readAllStandardError())
            if result:
                self.status.setText(error[-1600:].decode(errors="replace").strip() or "The identity operation failed.")
                return
            try:
                self.peer_id = json.loads(output)["peer_id"]
                self.copy.setEnabled(True)
            except (ValueError, KeyError, TypeError):
                self.status.setText("Unexpected reply. Check that you’re using an updated won-mesh.")
                return
            text = {"create": "Created mesh identity.", "show": "Current mesh identity.",
                    "backup": "Encrypted backup saved. Keep the passphrase separately.",
                    "restore": "Identity restored. Restart the game to use it."}[self.action]
            self.status.setText(text + "\nPeer ID: " + self.peer_id)

        def closeEvent(self, event):
            if self.proc.state() != QProcess.ProcessState.NotRunning:
                event.ignore()
                return
            self.wipe_secret()
            event.accept()

    return Panel()


def run(argv, frontend):
    args = parse_args(argv, frontend)
    try:
        from PySide6.QtWidgets import QApplication
    except ImportError:
        print("Mesh Identity requires a Python environment with PySide6.", file=sys.stderr)
        return 1
    app = QApplication([sys.argv[0]])
    panel = create_panel(args)
    panel.show()
    return app.exec()


if __name__ == "__main__":
    argv = sys.argv[1:]
    frontend = argv.pop(0) if argv and argv[0] in ("torch", "t2launch") else "wonemu"
    raise SystemExit(run(argv, frontend))
