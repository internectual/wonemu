#!/usr/bin/env python3
"""Thin Python wrapper and CLI launcher backed by the native C/C++ wonemu."""

from __future__ import annotations

import ctypes
import json
import os
import shutil
import socket
import struct
import subprocess
import sys
from pathlib import Path

HOST = "127.0.0.1"
PORTS = {"directory": 15104, "auth": 15105, "dbproxy": 15106, "irc": 15107, "master": 15108}
BACKEND_SERVICES = ("auth", "master", "irc")

_REPO_ROOT = Path(__file__).resolve().parent.parent
_LIB = None


def _candidate_build_dirs() -> list[Path]:
    dirs: list[Path] = []
    if env_dir := os.environ.get("WONEMU_BUILD_DIR"):
        dirs.append(Path(env_dir))
    dirs.append(_REPO_ROOT / "build")
    return dirs


def _ensure_built() -> None:
    if not (_REPO_ROOT / "CMakeLists.txt").is_file():
        return
    if shutil.which("cmake") is None:
        return
    build_dir = Path(os.environ.get("WONEMU_BUILD_DIR") or (_REPO_ROOT / "build"))
    subprocess.run(
        ["cmake", "-S", str(_REPO_ROOT), "-B", str(build_dir), "-DWONEMU_BUILD_TESTS=OFF"],
        check=True,
        stdout=subprocess.DEVNULL,
    )
    subprocess.run(
        ["cmake", "--build", str(build_dir), "--target", "won_shared", "wonemu", "--parallel"],
        check=True,
        stdout=subprocess.DEVNULL,
    )


def find_library() -> Path:
    """Locate libwon.so, building it from source if running in a source checkout."""
    if env_path := os.environ.get("WONEMU_LIB_PATH"):
        path = Path(env_path)
        if path.is_file():
            return path
    for d in _candidate_build_dirs():
        for name in ("libwon.so", "libwon.dylib", "won.dll"):
            candidate = d / name
            if candidate.is_file():
                return candidate
    _ensure_built()
    for d in _candidate_build_dirs():
        for name in ("libwon.so", "libwon.dylib", "won.dll"):
            candidate = d / name
            if candidate.is_file():
                return candidate
    found = ctypes.util.find_library("won") if hasattr(ctypes, "util") else None
    if found:
        return Path(found)
    raise FileNotFoundError("Cannot locate libwon shared library; build wonemu with CMake first.")


def find_binary() -> Path:
    """Locate the native wonemu executable, building it from source if needed."""
    if env_bin := os.environ.get("WONEMU_BIN"):
        path = Path(env_bin)
        if os.access(path, os.X_OK):
            return path
    for d in _candidate_build_dirs():
        candidate = d / "wonemu"
        if os.access(candidate, os.X_OK):
            return candidate
    if on_path := shutil.which("wonemu"):
        return Path(on_path)
    _ensure_built()
    for d in _candidate_build_dirs():
        candidate = d / "wonemu"
        if os.access(candidate, os.X_OK):
            return candidate
    raise FileNotFoundError("Cannot locate wonemu executable; build wonemu with CMake first.")


def _load_lib():
    global _LIB
    if _LIB is not None:
        return _LIB
    lib = ctypes.CDLL(str(find_library()))
    c_void_p = ctypes.c_void_p
    c_char_p = ctypes.c_char_p
    c_int = ctypes.c_int
    c_uint32 = ctypes.c_uint32
    ptr_char_p = ctypes.POINTER(c_void_p)

    lib.won_free_string.argtypes = [c_void_p]
    lib.won_free_string.restype = None

    lib.won_identity.argtypes = []
    lib.won_identity.restype = c_char_p

    lib.won_tribesnext_master_url.argtypes = []
    lib.won_tribesnext_master_url.restype = c_char_p

    lib.won_backend_kinds_json.argtypes = []
    lib.won_backend_kinds_json.restype = c_void_p

    lib.won_default_backends_json.argtypes = [c_char_p]
    lib.won_default_backends_json.restype = c_void_p

    for fn_name in (
        "won_parse_backends_json",
        "won_parse_master_sources_json",
        "won_master_backend_sources_json",
        "won_backends_from_master_sources_json",
        "won_backends_master_sources_json",
        "won_generate_cd_key",
    ):
        fn = getattr(lib, fn_name)
        fn.argtypes = [c_char_p, c_char_p, ptr_char_p, ptr_char_p] if fn_name != "won_generate_cd_key" else [
            c_char_p,
            ptr_char_p,
            ptr_char_p,
        ]
        fn.restype = c_int

    lib.won_cd_key_is_valid.argtypes = [c_char_p, c_char_p]
    lib.won_cd_key_is_valid.restype = c_int

    lib.won_local_auth_user_id.argtypes = [c_char_p]
    lib.won_local_auth_user_id.restype = c_uint32

    lib.won_legacy_local_auth_user_id.argtypes = [c_char_p]
    lib.won_legacy_local_auth_user_id.restype = c_uint32

    lib.won_emulator_create.argtypes = [c_char_p, ptr_char_p]
    lib.won_emulator_create.restype = c_void_p

    lib.won_emulator_start.argtypes = [c_void_p, ptr_char_p]
    lib.won_emulator_start.restype = c_int

    lib.won_emulator_stop.argtypes = [c_void_p]
    lib.won_emulator_stop.restype = None

    lib.won_emulator_destroy.argtypes = [c_void_p]
    lib.won_emulator_destroy.restype = None

    lib.won_emulator_identity_json.argtypes = [c_void_p]
    lib.won_emulator_identity_json.restype = c_void_p

    lib.won_emulator_port.argtypes = [c_void_p, c_int]
    lib.won_emulator_port.restype = c_int

    lib.won_emulator_mesh_share_file.argtypes = [c_void_p, c_char_p, ptr_char_p, ptr_char_p]
    lib.won_emulator_mesh_share_file.restype = c_int
    lib.won_emulator_mesh_list_files.argtypes = [c_void_p, ptr_char_p, ptr_char_p]
    lib.won_emulator_mesh_list_files.restype = c_int
    lib.won_emulator_mesh_fetch_file.argtypes = [c_void_p, c_char_p, c_char_p, c_char_p, ptr_char_p, ptr_char_p]
    lib.won_emulator_mesh_fetch_file.restype = c_int
    lib.won_emulator_mesh_unshare_file.argtypes = [c_void_p, c_char_p, ptr_char_p, ptr_char_p]
    lib.won_emulator_mesh_unshare_file.restype = c_int
    lib.won_emulator_mesh_auth_begin.argtypes = [c_void_p, c_char_p, c_char_p, c_char_p, ptr_char_p, ptr_char_p]
    lib.won_emulator_mesh_auth_begin.restype = c_int
    lib.won_emulator_mesh_auth_complete.argtypes = [c_void_p, c_char_p, c_char_p, ptr_char_p, ptr_char_p]
    lib.won_emulator_mesh_auth_complete.restype = c_int
    lib.won_emulator_mesh_servers_json.argtypes = [c_void_p]
    lib.won_emulator_mesh_servers_json.restype = c_void_p

    _LIB = lib
    return lib


def _take_string(ptr: int | None) -> str:
    if not ptr:
        return ""
    lib = _load_lib()
    try:
        return ctypes.cast(ptr, ctypes.c_char_p).value.decode("utf-8")
    finally:
        lib.won_free_string(ptr)


def _call_json(fn_name: str, *args: str | None):
    lib = _load_lib()
    out_ptr = ctypes.c_void_p()
    err_ptr = ctypes.c_void_p()
    encoded = [a.encode("utf-8") if a is not None else None for a in args]
    rc = getattr(lib, fn_name)(*encoded, ctypes.byref(out_ptr), ctypes.byref(err_ptr))
    if rc != 0:
        raise ValueError(_take_string(err_ptr.value) or f"{fn_name} failed")
    return _take_string(out_ptr.value)


def _emulator_mesh_json(handle, fn_name: str, *args: str) -> dict:
    lib = _load_lib()
    out_ptr = ctypes.c_void_p()
    err_ptr = ctypes.c_void_p()
    encoded = [arg.encode("utf-8") for arg in args]
    rc = getattr(lib, fn_name)(handle, *encoded, ctypes.byref(out_ptr), ctypes.byref(err_ptr))
    if rc != 0:
        raise ValueError(_take_string(err_ptr.value) or f"{fn_name} failed")
    return json.loads(_take_string(out_ptr.value))


IDENTITY: bytes = _load_lib().won_identity()
TRIBESNEXT_MASTER_URL: str = _load_lib().won_tribesnext_master_url().decode("utf-8")
BACKEND_KINDS: dict = json.loads(_take_string(_load_lib().won_backend_kinds_json()))


def default_backends(tribesnext_url: str = TRIBESNEXT_MASTER_URL) -> list[dict]:
    return json.loads(_take_string(_load_lib().won_default_backends_json(tribesnext_url.encode("utf-8"))))


def parse_backends(spec, tribesnext_url: str = TRIBESNEXT_MASTER_URL) -> list[dict]:
    raw = spec if isinstance(spec, str) else json.dumps(spec)
    return json.loads(_call_json("won_parse_backends_json", raw, tribesnext_url))


def format_backends(backends) -> str:
    return json.dumps(parse_backends(backends), separators=(",", ":"))


def parse_master_sources(spec: str, tribesnext_url: str = TRIBESNEXT_MASTER_URL) -> list[tuple[str, str]]:
    return [tuple(pair) for pair in json.loads(_call_json("won_parse_master_sources_json", spec, tribesnext_url))]


def master_backend_sources(choice: str, tribesnext_url: str = TRIBESNEXT_MASTER_URL) -> list[tuple[str, str]]:
    return [tuple(pair) for pair in json.loads(_call_json("won_master_backend_sources_json", choice, tribesnext_url))]


def backends_from_master_sources(sources, tribesnext_url: str = TRIBESNEXT_MASTER_URL) -> list[dict]:
    raw = json.dumps([list(s) for s in sources])
    return json.loads(_call_json("won_backends_from_master_sources_json", raw, tribesnext_url))


def backends_master_sources(backends, tribesnext_url: str = TRIBESNEXT_MASTER_URL) -> list[tuple[str, str]]:
    raw = backends if isinstance(backends, str) else json.dumps(backends)
    return [tuple(pair) for pair in json.loads(_call_json("won_backends_master_sources_json", raw, tribesnext_url))]


def generate_cd_key(product: str = "Tribes2") -> str:
    return _call_json("won_generate_cd_key", product)


def cd_key_is_valid(key: str, product: str = "Tribes2") -> bool:
    return bool(_load_lib().won_cd_key_is_valid(key.encode("utf-8"), product.encode("utf-8")))


def local_auth_user_id(username: str) -> int:
    return int(_load_lib().won_local_auth_user_id(username.encode("utf-8")))


def legacy_local_auth_user_id(username: str) -> int:
    return int(_load_lib().won_legacy_local_auth_user_id(username.encode("utf-8")))


class Emulator:
    """In-process handle to a native won::Emulator instance."""

    def __init__(self, config: dict | None = None):
        lib = _load_lib()
        err_ptr = ctypes.c_void_p()
        raw = json.dumps(config or {}).encode("utf-8")
        handle = lib.won_emulator_create(raw, ctypes.byref(err_ptr))
        if not handle:
            raise ValueError(_take_string(err_ptr.value) or "won_emulator_create failed")
        self._handle = handle

    def start(self) -> None:
        err_ptr = ctypes.c_void_p()
        if _load_lib().won_emulator_start(self._handle, ctypes.byref(err_ptr)) != 0:
            raise OSError(_take_string(err_ptr.value) or "won_emulator_start failed")

    def stop(self) -> None:
        if self._handle:
            _load_lib().won_emulator_stop(self._handle)

    def close(self) -> None:
        if self._handle:
            _load_lib().won_emulator_destroy(self._handle)
            self._handle = None

    def __enter__(self):
        self.start()
        return self

    def __exit__(self, *_exc):
        self.stop()
        self.close()

    def __del__(self):
        self.close()

    @property
    def ports(self) -> dict[str, int]:
        lib = _load_lib()
        return {name: lib.won_emulator_port(self._handle, idx) for idx, name in enumerate(PORTS)}

    def identity(self) -> dict:
        return json.loads(_take_string(_load_lib().won_emulator_identity_json(self._handle)))

    def mesh_share_file(self, path: str | os.PathLike) -> dict:
        """Explicitly share one local .rec or .ter file; hashing blocks this call."""
        return _emulator_mesh_json(self._handle, "won_emulator_mesh_share_file", os.fsdecode(path))

    def mesh_list_files(self) -> dict:
        """Return the currently cached mesh file manifests."""
        return _emulator_mesh_json(self._handle, "won_emulator_mesh_list_files")

    def mesh_fetch_file(self, owner: str, sha256: str, destination: str | os.PathLike) -> dict:
        """Fetch a selected manifest into an existing directory; this call blocks."""
        return _emulator_mesh_json(
            self._handle, "won_emulator_mesh_fetch_file", owner, sha256, os.fsdecode(destination)
        )

    def mesh_unshare_file(self, sha256: str) -> dict:
        """Stop sharing a file previously shared by this mesh node."""
        return _emulator_mesh_json(self._handle, "won_emulator_mesh_unshare_file", sha256)

    def mesh_auth_begin(self, server_peer_id: str, certificate: str, client_nonce: str) -> dict:
        """Open a mesh login challenge; keep the account private key in the client hook."""
        return _emulator_mesh_json(
            self._handle, "won_emulator_mesh_auth_begin", server_peer_id, certificate, client_nonce
        )

    def mesh_auth_complete(self, challenge_id: str, proof: str) -> dict:
        """Complete a mesh challenge with a proof produced by the client hook."""
        return _emulator_mesh_json(
            self._handle, "won_emulator_mesh_auth_complete", challenge_id, proof
        )

    def mesh_servers(self) -> list[dict]:
        """Return cached mesh servers with their authenticated owner peer IDs."""
        payload = json.loads(_take_string(_load_lib().won_emulator_mesh_servers_json(self._handle)))
        return payload.get("servers", [])


def control_host(bind_address: str) -> str:
    if not bind_address or bind_address in ("0.0.0.0", "localhost") or bind_address.startswith("127."):
        return "127.0.0.1"
    return bind_address


def _frame(payload: bytes) -> bytes:
    return struct.pack("<I", 4 + len(payload)) + payload


def _recv_exact(sock: socket.socket, count: int) -> bytes:
    buf = bytearray()
    while len(buf) < count:
        chunk = sock.recv(count - len(buf))
        if not chunk:
            raise EOFError("Connection closed")
        buf.extend(chunk)
    return bytes(buf)


def _recv_frame(sock: socket.socket) -> bytes:
    (length,) = struct.unpack("<I", _recv_exact(sock, 4))
    return _recv_exact(sock, length - 4)


def health(port: int = PORTS["directory"], bind_address: str = HOST) -> dict | None:
    try:
        with socket.create_connection((control_host(bind_address), port), timeout=0.5) as conn:
            conn.sendall(_frame(IDENTITY))
            data = json.loads(_recv_frame(conn).decode("utf-8"))
        return data if data.get("identity") == IDENTITY.decode("ascii") else None
    except (OSError, EOFError, ValueError):
        return None


def main(argv: list[str] | None = None) -> int:
    binary = find_binary()
    args = sys.argv[1:] if argv is None else list(argv)
    return subprocess.run([str(binary), *args]).returncode


if __name__ == "__main__":
    binary = find_binary()
    os.execv(str(binary), [str(binary), *sys.argv[1:]])
