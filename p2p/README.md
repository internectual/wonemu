# won-mesh prototype

This experimental Go sidecar is the first transport spike for the serverless
backend. It uses libp2p for peer connections, a wonemu-specific Kademlia DHT
protocol for rendezvous, and signed GossipSub messages for server, file, and
channel-chat events. It is intentionally outside the CMake build and communicates
with wonemu through newline-delimited JSON on stdin/stdout.

## Build and run

From this directory:

```sh
go build -o won-mesh ./cmd/won-mesh
./won-mesh --state-dir ./state --listen /ip4/0.0.0.0/tcp/0
```

For an interactive sharing session backed by wonemu's C API:

```sh
WONEMU_BUILD_DIR=build-p2p python3 python/mesh_files.py \
  --state-dir ./mesh-state --sidecar /path/to/won-mesh
```

The helper prints this node's peer ID and listen addresses. Start another
helper with `--bootstrap '/ip4/.../tcp/.../p2p/PEER_ID'` using a reachable
address. Replace `0.0.0.0` with the host's reachable address when sharing the
printed address across machines, and use a stable port with `--listen` for a
node that others will bootstrap from. The mesh node stays alive until you enter
`quit`.

Each process prints a `ready` JSON object containing its peer ID and listen
addresses. Use one of those addresses to connect another node:

```sh
./won-mesh --state-dir ./state-b \
  --bootstrap '/ip4/192.0.2.10/tcp/4001/p2p/PEER_ID'
```

The first node's selected TCP port is ephemeral in the basic example; in a
real run, configure a stable listen port and publish a reachable address. A
peer behind NAT may need a reachable relay or successful hole punching. The
DHT namespace is private to wonemu and does not join the public IPFS DHT.

### More than one bootstrap peer

Keep stable keys and listen ports on at least two reachable peers. Give each
client their full multiaddresses, including the peer IDs. For example, with
actual peer IDs substituted:

```sh
./won-mesh --state-dir ./state-c \
  --bootstrap "/ip4/192.0.2.10/tcp/4001/p2p/${SEED_A_ID}" \
  --bootstrap "/ip4/192.0.2.11/tcp/4001/p2p/${SEED_B_ID}"
```

For wonemu, use repeated `--mesh-bootstrap` options or a comma-separated
`T2LAUNCH_WON_MESH_BOOTSTRAP` for launcher-managed wonemu. Torch also accepts
`TORCH_WON_MESH_BOOTSTRAP` with the same comma-separated format. The C API
config key `mesh_bootstrap` accepts a JSON array. Up to sixteen addresses are
accepted. Multiple addresses for the same peer ID are grouped as alternatives.

The sidecar retries unavailable seeds independently; none is the master.
Live updates use GossipSub. Any connected peer can answer a bounded
`/wonemu/server-sync/1.0.0` snapshot request with cached server leases. The
receiver verifies the original owner's Ed25519 signature and preserves its
exact expiry. It ignores superseded sequences, including a late replay of a
longer lease after a newer, shorter lease expires. Caches are in memory; rows
cannot be recovered if no live peer retained them. Older sidecars still
participate in signed GossipSub but do not serve snapshots of their old
record format. Seed addresses are supplied out of band; no public bootstrap
nodes or central service are added automatically.

See [opt-in game tunnels](../docs/mesh-game-tunnel.md) for the separate
Tribes 2 packet path and private relay setup. Server discovery alone does
not make a game's UDP socket reachable.

## Graphical sharing

Open T2Launch's tray **Mesh Files…** or run `torch --mesh-files`. For the
standalone panel, use a Python with PySide6 and run
`python3 ../python/mesh_files_gui.py --sidecar /path/to/won-mesh` from this
directory. Configure a reachable bootstrap peer or connect directly to the
other panel's copied multiaddress. The panel runs an independent file-sharing
identity over private child-process pipes; it does not need a game login or
a localhost HTTP service. It never shares a whole folder or imports a
download into a game.

## Create and recover a mesh identity

T2Launch's tray **Mesh Identity…** and `torch --mesh-identity` open the
offline manager. Use an updated `won-mesh` executable and check the **Mesh
state folder** before acting. It points at the directory holding
`mesh-identity.key`, not the parent wonemu state folder. Default game paths:

- T2Launch: `${XDG_STATE_HOME:-$HOME/.local/state}/t2launch/wonemu/mesh`
- Torch: `$HOME/.torch/won/mesh`, or `<outputDir>/won/mesh` for a custom
  output directory. If the game uses remote wonemu, manage its key on the host
  that runs the sidecar. Do not select the separate Mesh Files identity unless
  you mean to recover file-sharing identity rather than your game's peer ID.

Click **Create new** to generate a key, or **Show peer ID** for an existing
one. **Back up…** writes an encrypted, owner-only `.wonmesh` file using your
passphrase. On the second install, before letting the game create a key,
select its mesh state directory and **Restore…** the backup. Compare the
displayed peer IDs, then start that install. Neither create nor restore
replaces an existing key. Do not run one peer ID on two online installs at
once. When switching machines, stop the old game's wonemu sidecar first.

The equivalent commands start no mesh listeners and print only public IDs:

```sh
won-mesh identity create --state-dir "$mesh_state"
won-mesh identity show --state-dir "$mesh_state"

# Bash: capture the two prompts without echo or putting a passphrase in argv.
(
  read -rsp 'New backup passphrase: ' first; printf '\n' >&2
  read -rsp 'Confirm passphrase: ' second; printf '\n' >&2
  printf '%s\n%s\n' "$first" "$second" |
    won-mesh identity backup --state-dir "$mesh_state" --file "$backup_path" --passphrase-stdin
)

(
  read -rsp 'Backup passphrase: ' phrase; printf '\n' >&2
  printf '%s\n' "$phrase" |
    won-mesh identity restore --state-dir "$new_install_mesh_state" --file "$backup_path" --passphrase-stdin
)
```

Store the backup privately and keep its passphrase separately. Losing both
the key and a usable backup means losing the peer ID: there is no server-side
identity reset. The passphrase encrypts the **backup**; the live key is a
separate owner-only file used by the daemon. For automated starts where
silently creating a different ID is undesirable, use `--require-identity`
on the sidecar or set `WON_MESH_REQUIRE_IDENTITY=1` in its launch environment.
Existing configurations still auto-create a transport key when that guard
is off.

The [mesh identity policy](../docs/mesh-identity-policy.md) describes display
names, moderation, key loss and how this stays separate from TribesNext.

## IPC commands

Send one JSON object per line to stdin. Events and replies are one JSON object
per line on stdout; diagnostics go to stderr.

```json
{"op":"announce_server","server":{"address":"203.0.113.4:28000","game_type":"Tribes2","mission_type":"Katabatic","player_count":3,"max_players":16,"ttl_seconds":120}}
{"op":"list_servers"}
{"op":"share_file","path":"/home/player/demos/match.rec"}
{"op":"list_files"}
{"op":"fetch_file","owner":"12D3KooW...","hash":"<64 lowercase hex chars>","destination":"/home/player/downloads"}
{"op":"unshare_file","hash":"<64 lowercase hex chars>"}
```

When used through wonemu, joining a public `#` IRC channel announces this
node's presence there. Presence refreshes every 30 seconds and expires after
90 seconds if the node disappears. The IRC hub shows remote mesh peers as
`mesh-<peer-id-prefix>` nicknames; these are not game account names.

GossipSub checks the original author of server and file events. Server leases
also carry an owner signature that is independently verified during snapshot
sync. Local `announce_server` requests normally refresh at one third of the
TTL or every 30 seconds, whichever is sooner. Set `"lease_only": true` inside
`server` to publish once and not refresh automatically. The wonemu master
adapter uses this mode so it only refreshes while it sees local game heartbeats.
File manifests keep their separate 30-second refresh behavior.

File sharing is opt-in per source file. Only regular `.rec` and `.ter` files
up to 2 GiB are accepted. Manifests include the file name, size, SHA-256 hash,
owner, and expiry. Transfers use an authenticated, encrypted libp2p stream;
the receiver checks the length and hash, writes a temporary file, and refuses
to overwrite an existing destination. At most four transfers are served at
once. The sender transmits a temporary copy of the bytes it verified, rather
than reading a changing source after verification. An online, reachable
owner serves its shared files to mesh peers; there is no per-file access
list. Revoking a share stops new transfers and does not delete copies peers
already downloaded. To fetch, first choose a manifest
from `list_files`, then pass its owner and hash plus an existing destination
directory. A `file_downloaded` event reports the resulting path. `unshare_file`
removes local availability and gossips a revocation to peers.

For an optional speed ceiling, add an integer `download_limit_kib` to
the local `fetch_file` request (32 through 8192 KiB/s, or 0/omitted for
unlimited). Check the local sidecar's `file_download_limit` capability in
its ready message before sending a nonzero value. The owner must support
and confirm the dedicated limited-file protocol; the client does not
fall back to the unlimited protocol. The ceiling applies to file payload
from the cooperating sender, not every byte on the wire.

## Prototype boundaries

- The sidecar has an inbound `/wonemu/auth/1.0.0` proof stream for TribesNext
  certificates and a local begin/complete API for clients. It verifies the
  one-time, channel-bound proof and returns the certificate identity. t2launch
  and Torch invoke this flow as a pre-join check, but wonemu does not turn the
  result into a game `AuthSession`. The separate opt-in game challenge binds
  the mesh peer key to the actual `GameConnection`; it does not replace
  the TribesNext exchange. `mesh_servers()` returns cached server addresses with
  their signed owner peer IDs for clients selecting a target. New mesh-account
  creation is not implemented. The persisted Ed25519 transport key is not yet
  protected by a passphrase/keychain.
- Server advertisements are cached and reconciled in memory. Only the
  original owner can refresh them; files and chat are not part of server
  snapshot sync. LAN discovery and community bootstrap management are not
  implemented.
- The C++ wonemu master adapter now starts the child, announces local game
  heartbeats, imports signed advertisements, applies their expiry, and includes
  mesh results in its existing Torque UDP list and game-type replies. Enable it
  with `--mesh-sidecar /path/to/won-mesh`; optional peer addresses use repeated
  `--mesh-bootstrap` flags.
- The chat bridge relays only `#` channel `PRIVMSG`/`NOTICE`; `&` local
  channels are not gossiped. It exchanges channel JOIN/PART leases and includes
  current mesh members in the IRC NAMES snapshot sent on JOIN. It does not
  support private messages, profiles/tribes, moderation, or account identity.
  A mesh nickname is a short peer ID label, not a verified TribesNext username.
- File catalogs and approvals are session-only. The graphical panel asks
  for the source explicitly and requires a destination folder for downloads.
- There is no bandwidth quota or peer access control on a shared file; use this
  prototype only for files you intend to make available to the mesh.
- wonemu exposes the file operations through `won_emulator_mesh_share_file`,
  `won_emulator_mesh_list_files`, `won_emulator_mesh_fetch_file`, and
  `won_emulator_mesh_unshare_file` in `include/won/won_c.h`. Configure
  `mesh_sidecar` and `state_dir` when creating the emulator. These calls are
  synchronous; call share/fetch off the game/render thread.


## Optional public player cards

Mesh Community can request a display name and bio from a connected peer
using its full Ed25519 peer ID. There is no card search by name and no cache:
if the owner is not connected, has an older sidecar, or has not published a
card, the lookup returns unavailable. This is a read-only DBProxy addition,
not a public directory or community database sync. A test/programmatic client
can pass `mesh:<full peer ID>` as the ordinal 23 argument. For an ordinary
lookup, open **Mesh Profiles…** in T2Launch's tray or Torch's **WON** tab.
Both panels query a running local Mesh Community service over loopback. They
do not start a sidecar, save cards, or expose publishing controls.

Merely selecting Mesh Community does **not** publish anything. Serving a
card is an advanced, separate opt-in: the operator must explicitly launch
the sidecar with `WON_MESH_COMMUNITY_PROFILES=1` **and** deliberately create
an owner-only (0600) regular `mesh-public-profile.json` beside that sidecar's
identity, with exactly the fields shown below. Use the actual local peer ID:
the example placeholder never matches an identity.

```json
{"peer_id":"<your full peer ID>","display_name":"Example Pilot","bio":"Optional public bio"}
```

The name can be 1–32 bytes and the optional bio 0–160 bytes. Both must be
plain printable ASCII without leading or trailing whitespace, angle brackets,
or backslashes. No existing profile data is copied into this file. Only add
text you want any connected mesh peer to read. Delete the file to stop
serving it immediately on subsequent requests; remote parties may retain
what they already saw. Replace the file atomically when editing to avoid
serving a partially written card. Ordinary Mesh Auth and Master do not
require this opt-in.
