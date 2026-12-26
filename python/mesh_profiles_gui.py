#!/usr/bin/env python3
"""Look up a connected peer's public Mesh Community card through local WON."""

import argparse
import json
import re
import struct
import sys

PEER = re.compile(r"12D3KooW[1-9A-HJ-NP-Za-km-z]{44}\Z")
CONTROL = "T2LAUNCH-WONEMU/1 MESH_PUBLIC_PROFILE"
MAX_FRAME = 1024


def frame(text):
    payload = text.encode("ascii")
    return struct.pack("<I", len(payload) + 4) + payload


def create_window(port):
    from PySide6.QtCore import Qt, QTimer
    from PySide6.QtNetwork import QAbstractSocket, QHostAddress, QTcpSocket
    from PySide6.QtWidgets import (
        QDialog, QFormLayout, QLabel, QLineEdit, QPlainTextEdit, QPushButton,
        QSpinBox, QVBoxLayout,
    )

    class Panel(QDialog):
        def __init__(self):
            super().__init__()
            self.setWindowTitle("Tribes 2 Mesh Profiles")
            self.resize(580, 330)
            self.pending = None
            self.connection = QTcpSocket(self)
            self.connection.setReadBufferSize(MAX_FRAME + 1)
            self.connection.connected.connect(self.send_request)
            self.connection.readyRead.connect(self.read_response)
            self.connection.errorOccurred.connect(self.socket_error)
            self.timeout = QTimer(self)
            self.timeout.setSingleShot(True)
            self.timeout.timeout.connect(self.timed_out)
            self.buffer = bytearray()

            layout = QVBoxLayout(self)
            description = QLabel("Look up an opted-in public card from a connected peer. "
                                 "Launch or apply a local WON profile with Mesh Community enabled first. "
                                 "This window cannot publish a card.")
            description.setWordWrap(True)
            layout.addWidget(description)
            form = QFormLayout()
            self.port = QSpinBox()
            self.port.setRange(1, 65535)
            self.port.setValue(port)
            form.addRow("Local WON directory port", self.port)
            self.peer = QLineEdit()
            self.peer.setPlaceholderText("12D3KooW…")
            self.peer.setMaxLength(80)
            self.peer.returnPressed.connect(self.lookup)
            form.addRow("Full peer ID", self.peer)
            layout.addLayout(form)
            self.find_button = QPushButton("Look up")
            self.find_button.setAutoDefault(False)
            self.find_button.clicked.connect(self.lookup)
            layout.addWidget(self.find_button)
            self.status = QLabel()
            self.status.setTextFormat(Qt.TextFormat.PlainText)
            self.status.setWordWrap(True)
            layout.addWidget(self.status)
            self.card = QPlainTextEdit()
            self.card.setReadOnly(True)
            self.card.setPlaceholderText("Public display name and bio")
            layout.addWidget(self.card)

        def lookup(self):
            if self.pending is not None:
                return
            self.card.clear()
            peer = self.peer.text().strip()
            if not PEER.fullmatch(peer):
                self.status.setText("Paste a full Mesh peer ID, not a display name.")
                return
            self.pending = peer
            self.buffer.clear()
            self.find_button.setEnabled(False)
            self.status.setText("Looking up the public card…")
            self.timeout.start(4500)
            self.connection.connectToHost(QHostAddress(QHostAddress.SpecialAddress.LocalHost), self.port.value())

        def send_request(self):
            if self.pending is not None:
                self.connection.write(frame(CONTROL) + frame(self.pending))

        def timed_out(self):
            self.finish("No response. Check the port and make sure local wonemu is up to date.")

        def socket_error(self, error):
            if self.pending is None:
                return
            if error == QAbstractSocket.SocketError.ConnectionRefusedError:
                self.finish("No local WON service on this port. Launch a Mesh Community profile first.")
            else:
                self.finish("The local WON service did not complete the lookup. Check the port and version.")

        def read_response(self):
            if self.pending is None:
                return
            self.buffer.extend(bytes(self.connection.readAll()))
            if len(self.buffer) < 4:
                return
            size, = struct.unpack_from("<I", self.buffer)
            if size < 5 or size > MAX_FRAME:
                self.finish("The local WON service sent an invalid response.")
                return
            if len(self.buffer) < size:
                return
            try:
                result = json.loads(self.buffer[4:size])
                status = result["status"]
                if status == "ok":
                    data = result["card"]
                    name, bio = data["display_name"], data.get("bio", "")
                    if (len(self.buffer) != size or data["peer_id"] != self.pending
                            or not isinstance(name, str) or not 1 <= len(name) <= 32
                            or not isinstance(bio, str) or len(bio) > 160
                            or any(not 32 <= ord(c) <= 126 or c in "<>\\" for c in name + bio)):
                        raise ValueError("invalid card")
                    self.card.setPlainText(name + ("\n\n" + bio if bio else ""))
                    self.finish("Public card from " + self.pending)
                    return
                message = {
                    "disabled": "Mesh Community is disabled in the running local WON service.",
                    "unavailable": "No public card is available. The peer may be offline or not sharing one.",
                    "invalid": "That is not a valid Mesh peer ID.",
                }[status]
            except (ValueError, TypeError, KeyError, UnicodeError):
                message = "The local WON service sent an invalid response."
            self.finish(message)

        def finish(self, message):
            self.pending = None
            self.timeout.stop()
            self.connection.abort()
            self.find_button.setEnabled(True)
            self.status.setText(message)

    return Panel()


def main(argv=None):
    from PySide6.QtWidgets import QApplication
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("client", choices=("torch", "t2launch"))
    parser.add_argument("--port", type=int, default=15104, help="local WON directory port")
    args = parser.parse_args(argv)
    if not 1 <= args.port <= 65535:
        parser.error("port must be 1–65535")
    app = QApplication([sys.argv[0]])
    window = create_window(args.port)
    window.show()
    return app.exec()


if __name__ == "__main__":
    raise SystemExit(main())
