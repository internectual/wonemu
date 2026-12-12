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
- **Python / CLI (`t2launch`)**: import or execute `third_party/wonemu/python/wonemu.py` (or build and run `wonemu` directly).
