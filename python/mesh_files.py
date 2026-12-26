#!/usr/bin/env python3
"""Interactive .rec/.ter sharing over a running wonemu libp2p sidecar."""

from __future__ import annotations

import argparse
import json
import shlex
import sys

from wonemu import Emulator


def show(value: dict) -> None:
    print(json.dumps(value, indent=2, sort_keys=True))


def run() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", required=True, help="persistent wonemu/libp2p state directory")
    parser.add_argument("--sidecar", required=True, help="path to the won-mesh executable")
    parser.add_argument("--listen", default="/ip4/0.0.0.0/tcp/0", help="libp2p listen multiaddress")
    parser.add_argument("--bootstrap", action="append", default=[], help="bootstrap peer address; repeat as needed")
    args = parser.parse_args()

    config = {
        "base_port": 0,
        "state_dir": args.state_dir,
        "mesh_sidecar": args.sidecar,
        "mesh_listen": args.listen,
        "mesh_bootstrap": args.bootstrap,
    }
    try:
        with Emulator(config) as mesh:
            node = mesh.identity().get("mesh_node", {})
            print(f"Mesh peer: {node.get('peer_id', '')}")
            for address in node.get("addresses", []):
                print(f"  {address}")
            print("Commands: list, share PATH, fetch OWNER SHA256 DIRECTORY, unshare SHA256, quit.")
            while True:
                try:
                    parts = shlex.split(input("mesh-files> "))
                except EOFError:
                    break
                if not parts:
                    continue
                try:
                    if parts[0] in ("quit", "exit") and len(parts) == 1:
                        return 0
                    if parts[0] == "list" and len(parts) == 1:
                        show(mesh.mesh_list_files())
                    elif parts[0] == "share" and len(parts) == 2:
                        show(mesh.mesh_share_file(parts[1]))
                    elif parts[0] == "fetch" and len(parts) == 4:
                        show(mesh.mesh_fetch_file(parts[1], parts[2], parts[3]))
                    elif parts[0] == "unshare" and len(parts) == 2:
                        show(mesh.mesh_unshare_file(parts[1]))
                    else:
                        print("Use: list | share PATH | fetch OWNER SHA256 DIRECTORY | unshare SHA256 | quit")
                except (OSError, ValueError) as exc:
                    print(f"error: {exc}", file=sys.stderr)
    except (OSError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(run())
