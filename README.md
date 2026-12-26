# wonemu

Authoritative C/C++ WON emulator, protocol/crypto library (`libwon`), standalone CLI (`wonemu`), and thin Python wrapper (`python/wonemu.py`) shared by [torch](https://github.com/internectual/torch) and [t2launch](https://github.com/internectual/t2launch).

## Layout

- `include/won/` — Public C++ headers (`won/*.h`) and C ABI (`won/won_c.h`)
- `src/` — C/C++ implementation (`won` static/shared library and `wonemu` CLI binary)
- `python/wonemu.py` — Thin Python module & CLI wrapper backed by `libwon` (`ctypes`) and `wonemu`
- `tests/` — Protocol, crypto, TribesNext, DBProxy/DBQuery, master, CLI, C API, and Python wrapper tests

## Build & Test

```sh
cmake -S . -B build
cmake --build build --parallel
ctest --test-dir build --output-on-failure
```

## Submodule Usage

- **CMake (`torch`)**: `add_subdirectory(third_party/wonemu)` and link against `won` (headers available via `won/*.h`).
- **CLI (`t2launch`)**: `runtime/build-wonemu` builds the `wonemu` binary from `third_party/wonemu`, and `runtime/run-game` starts it with `--ensure`. The Python wrapper is only used by tests.

## wonemu is not the whole story

wonemu emulates the services, the WON directory, auth, community database
(DBProxy), IRC and master server, plus the TribesNext account, master and robot
endpoints. If you are building your own Tribes 2 client, engine or launcher,
wonemu alone will not get you logged in. Both torch and t2launch also supply
**internal functions inside the game process** that wonemu cannot provide over
the network:

- **The WON client calls.** The game scripts call `WONInit`, `WONStartLogin`,
  `WONLoginResult`, `WONGetAuthInfo`, `WONLoginIRC`, `WONServerLogin`,
  `WONStartCreateAccount`, `WONStartUpdateAccount`, `WONStartEmailFetch`,
  `WONStartLoginInfoFetch` and related functions. The retail executable has
  these built in. torch implements them in its engine
  (`src/won/won_natives.cpp`) on top of libwon's client helpers
  (`won/won_client.h`).
- **Pointing the client at wonemu.** The retail executable has Sierra's WON
  directory addresses and the auth server's public key compiled in. t2launch's
  hook overwrites both in memory, using the addresses from
  `T2LAUNCH_WON_ENDPOINTS` and the key from wonemu's `verifier.der`, so the game
  finds wonemu and trusts the certificates it signs. torch does the same in
  its engine from its own WON settings. Your client needs to do the same.
- **TribesNext (T2CSRI) support.** TribesNext accounts sign in with an RSA
  account certificate and a challenge/response that the stock game cannot do.
  Both projects add the same console functions for it:
  - `hook_tn_unlock`, `hook_tn_clear`: unlock the installed account key in
    memory with the player's password, and forget it.
  - `hook_tn_certificate_length`, `hook_tn_certificate_chunk`: hand the account
    certificate to scripts in safe-sized pieces.
  - `hook_tn_decrypt`, `hook_tn_verify_cert`: decrypt a server challenge with
    the account key, and check a certificate against the TribesNext root key.
  - `hook_tn_ipv4_hex`, `hook_tn_hex_ipv4`: convert between dotted IPv4
    addresses and the T2CSRI challenge encoding.
  - `hook_sha1`, `hook_rsa_mod_exp`, `hook_rand64`: hashing, RSA arithmetic and
    randomness for the handshake.
  - `hook_tn_trace`, `hook_tn_join_trace`, `hook_tn_ip_trace`: diagnostics.

  They also add small TorqueScript handlers for the client and dedicated-server
  halves of the T2CSRI exchange, which call those functions. t2launch defines
  them in `t2_hook.c`, and torch generates `src/won/tribesnext_scripts.h` from
  the same text, so both behave identically.

In t2launch these live in an `LD_PRELOAD` hook (`t2_hook.c`) that registers the
functions and patches the running game **in memory**. In torch they are part of
the engine. `won/tribesnext_native.h` has the native auth pieces both of them
share.

**Neither project uses the official TribesNext scripts or patch**, and neither
needs you to install, replace or edit any game asset, script, `.vl2` or
executable. The T2CSRI handlers are their own implementation of the protocol,
injected at run time by the hook (t2launch) or compiled into the engine
(torch). The only files written into the game folder are a TribesNext account's
own key stores (`base/public.store` and `base/private.store`), which are account
data, created when you make or recover an account.

## Serverless P2P backend work

The P2P architecture and compatibility notes are in
[`docs/p2p-backend.md`](docs/p2p-backend.md). An experimental Go libp2p sidecar
in [`p2p/`](p2p/) exchanges signed server advertisements, file manifests, and
channel chat over the mesh. The C++ adapter connects server lists to the
existing `MasterService` Torque UDP path and bridges IRC channel
`PRIVMSG`/`NOTICE` events. Mesh authentication and community data are not yet
integrated into game flows. The C API exposes opt-in
`.rec`/`.ter` share, list, fetch, and unshare operations when a mesh sidecar is
configured; [`python/mesh_files.py`](python/mesh_files.py) provides an
interactive helper that keeps a node online while sharing. The TribesNext
mesh-auth natives are implemented in the t2launch and Torch hook projects, but
the client login flow is not connected yet. The API is documented in
[`docs/mesh-auth-hook-api.md`](docs/mesh-auth-hook-api.md).

### Linux and Windows builds

The CMake targets `won` (static), `won_shared` (C ABI), and `wonemu`
(the optional CLI) support Linux and Windows. Both platforms require C++20,
CMake 3.20+, libcurl and SQLite. Windows links Winsock, CNG and Advapi32.

For a Visual Studio x64 build with vcpkg, run the following in PowerShell
with `VCPKG_INSTALLATION_ROOT` set to the vcpkg directory.

```powershell
vcpkg install curl:x64-windows sqlite3:x64-windows
cmake -S . -B build -A x64 "-DCMAKE_TOOLCHAIN_FILE=$env:VCPKG_INSTALLATION_ROOT/scripts/buildsystems/vcpkg.cmake" -DVCPKG_TARGET_TRIPLET=x64-windows
cmake --build build --config Release
ctest --test-dir build -C Release --output-on-failure
```

Consumers can use `add_subdirectory` and link `won`. Configure the same
dependencies and architecture for the consuming project. Set
`WONEMU_BUILD_CLI`, `WONEMU_BUILD_SHARED`, or `WONEMU_BUILD_TESTS` to
`OFF` as needed. The Windows DLL is `won.dll`.

Some tests use POSIX temporary directories or shell scripts and run only on
Linux. Windows runs the portable tests, including the IRC relay and master
socket tests. The optional mesh sidecar uses redirected process pipes on
Windows. Private key and login files are created with a user and SYSTEM
DACL on Windows. Keep the state directory in a user-private location.

The retail verifier extraction helper currently reads Linux ELF binaries
only. Windows PE client binaries use the local root group as a fallback,
which may not satisfy a retail client that requires its embedded verifier.
