# wonemu peer-to-peer backend handoff plan

## Goal

Build a peer-to-peer backend for Tribes 2 that can replace the manually hosted
master service, preserves existing TribesNext accounts, and gives new clients
an account identity if TribesNext becomes unavailable. The backend should let
players discover and join servers, authenticate to game sessions, and share
`.rec` and `.ter` files without a website host. wonemu remains the adapter to
the T2-facing APIs used by retail clients and Torch.

## Current workspaces

All three checkouts already contain uncommitted work. Continue on these
branches and preserve unrelated local edits:

| Repository | Branch | Relevant work |
|---|---|---|
| `/home/methodown/wonemu` | `codex/p2p-backend-research` | Mesh sidecar, discovery/master adapter, file transfer, TribesNext mesh proof, local control API, Ed25519 identity operations |
| `/home/methodown/t2launch` | `codex/mesh-auth-hook-natives` | Hook natives and script helper for TribesNext mesh preflight; mesh identity public key, nonce, signing, and verification natives |
| `/home/methodown/torch` | `codex/mesh-auth-hook-natives` | Mesh preflight and server-list owner mapping; same mesh identity natives through the embedded or external wonemu sidecar |

The t2launch checkout has a pre-existing untracked `.t2ltest/` directory, and
Torch has a pre-existing `torch.cfg` edit. Do not clean or reset these trees.
No commits have been made.

## Implemented foundations

- wonemu's libp2p sidecar keeps a persistent Ed25519 key and signs mesh
  advertisements and file manifests.
- wonemu translates signed server advertisements into the existing T2 master
  list shape and retains the advertising peer ID beside each server record.
- The sidecar supports authenticated TribesNext proof exchange. Existing
  TribesNext private credentials are used without sending passwords to peers.
- t2launch and Torch can run TribesNext mesh preflight before joining. Torch
  associates a selected server row with its advertised peer ID.
- The sidecar exposes `mesh_identity_public()`, `mesh_identity_nonce()`,
  `mesh_identity_sign(transcript)`, and
  `mesh_identity_verify(peer_id, public_key, transcript, signature)` to the
  hooks. Signing is restricted to the
  `wonemu-game-connection-v1\n` transcript domain; the private key stays in
  wonemu.
- Mesh file manifests and encrypted libp2p transfers exist in wonemu. The
  client UI/launcher selection and destination approval are not implemented.

The current mesh proof is still a pre-join check. It is not bound to the later
T2 UDP `GameConnection`, and it does not become a game `AuthSession`. The
identity signing primitives are present, but the game-server challenge and
response handlers are not yet wired into `GameConnection`.

## Work packages

### 1. Bind mesh identity to the game connection

Implement this first in t2launch and Torch, reusing the protected identity
natives. The server must create a fresh nonce for each pending connection,
send its mesh peer ID and nonce to that client, and defer `onConnect` until the
client proves possession of its Ed25519 key.

Use this transcript exactly:

```text
wonemu-game-connection-v1\n<server_peer_id>\n<server_nonce>\n<client_peer_id>
```

Requirements:

- The client compares the challenge's server peer ID to the selected/expected
  mesh server peer ID before signing. Abort the connection on a mismatch.
- The server binds pending state to the actual `GameConnection`, verifies the
  peer ID is derived from the supplied public key, and checks the signature
  over the exact transcript.
- Expire pending challenges, consume each challenge once, bound fields, and
  rate-limit attempts. Disconnect or reject on verification failure.
- Start with an opt-in server setting such as `server.mesh_auth`; do not change
  the default behavior of existing servers.
- On success, retain the full peer ID and public-key fingerprint on the game
  connection. Do not treat a 32-bit game-facing ID as the identity.
- Provide a stable display name and, if T2 scripts need a numeric GUID, derive
  a compatibility ID while detecting collisions. Preserve the full ID for
  bans, stats, and comparisons.
- Keep the existing T2CSRI path for TribesNext accounts. A compatible server
  can continue to verify their original certificate independently.

Acceptance: a Torch client can complete the new challenge with a Torch server;
a t2launch hook client can do so with a hook-enabled server; stale, replayed,
wrong-peer, malformed, and invalid-signature responses fail closed. A server
with mesh auth disabled retains its previous connection flow.

### 2. Make server discovery lead to a reachable game connection

Current mesh advertisements carry IP/port addresses, but the game itself still
uses direct UDP. This will fail for some players behind carrier NAT or routers
that do not allow inbound traffic. Evaluate and implement either:

- direct UDP hole punching coordinated by the mesh, with a relay fallback; or
- a relay/tunnel that carries T2 game traffic while preserving the engine's
  expected packet behavior.

Include connect, game packets, disconnects, and any required query/voice
traffic. Keep direct IP as a fallback. Measure packet size/MTU, latency,
reliability, and relay bandwidth before choosing a default.

Acceptance: two peers on different private networks can discover and join a
host without manually forwarding ports; direct LAN/public-IP joins continue to
work.

Prototype: the game-only stream described in [Game tunnels](mesh-game-tunnel.md)
carries stock UDP datagrams through a separately configured libp2p relay if the
peer has no direct libp2p connection. The test fixtures distinguish the stream's
actual route from peer connectivity, and the clients expose an explicit
console join. Discovered address and owner remain the inputs. The optional retail
`t2launch_probeMeshServer(address, peerId)` helper uses the stock Insert IP
query and displays a temporary row with the server's live name and map. The
stock Join flow reuses the pinned tunnel only for that row; ordinary browser
queries and direct-IP joins are unchanged. The retail
client discovered a signed server row across two private subnets with
outbound-only NAT and then exchanged authenticated game commands and replies
for 125 seconds over a forced relay. In a separate Xvfb run, the original
client rendered Katabatic, spawned, and moved; the original dedicated server
changed to Slapdash and confirmed a second spawn and movement on the same
authenticated relay connection. The fixture checks real player displacement
server-side and confirms the graphical client is in PlayGui. Direct retail
joins, the Torch builds, and the retail window-resolution smoke test passed
during the tunnel implementation. The retail browser test verified a live
Katabatic query across both simulated NATs and joined via the resulting row.
A two-client voice run across three simulated NAT routers sent generated
8000 Hz audio through the original GSM encoder, dedicated server, and two
relay tunnels. The original listener decoded both test tones and OpenAL
accepted the resulting buffer for playback. This required restoring Loki's
no-context error behavior in the OpenAL Soft shim so the retail driver
picker would initialize sound. Automatic mesh-list browsing, the Torch
browser, real microphone and speaker hardware, and real Internet
latency/loss remain unverified.

### 3. Complete serverless discovery and bootstrap

Advertisements currently expire and are cached in memory; bootstrap addresses
are provided out of band. Add a documented multi-peer bootstrap configuration,
refresh/retry behavior, and anti-entropy so a peer that reconnects can recover
current advertisements. Avoid making one bootstrap peer a permanent master.

Wire the t2launch browser to match a selected address to its mesh owner peer ID
so `server_join` can run automatically. Preserve the chosen alternate flow in
which the user authenticates from the menu before joining. Handle duplicate
addresses and stale advertisements explicitly.

Acceptance: a client with only configured bootstrap peers receives and refreshes
server rows; after a peer restarts, current rows repopulate within the
advertisement TTL.

### 4. Expose `.rec` and `.ter` sharing in the clients

Connect the existing wonemu share/list/fetch/unshare operations to a launcher or
in-game UI. Require explicit sharing and destination selection. Show file name,
size, hash, owner, and expiry. Keep hash/length verification and refuse to
overwrite files. Document that shared files are downloadable by mesh peers
while the owner is online; add access controls only if the product requires
them.

Acceptance: users can share and fetch demo recordings and terrain files from
both clients without a web host, with integrity checks and a clear destination.

### 5. Add new-account creation, recovery, and identity policy

The sidecar key is a persistent mesh identity, not a TribesNext certificate.
Add an explicit account-creation and recovery/backup flow before presenting it
as a user account. Define how display names, profiles, bans, permissions, and
cross-device account recovery work. Never mint a fake TribesNext certificate.

Acceptance: a new mesh identity can be created and restored on a second install;
it remains distinct from TribesNext identity while legacy TribesNext accounts
continue to authenticate without replacement accounts.

## Work package 1 implementation checkpoint

The wonemu sidecar now enforces the exact four-field game transcript, validates
the nonce and canonical peer IDs, signs only as its own client identity, and
verifies a canonical Ed25519 key/signature against the claimed full client peer
ID. Go tests cover malformed proof inputs, changed server/client/nonces, and
the proof operations between two isolated sidecar processes. This is only the
proof layer. The sidecar verifier has no connection or replay state.

Torch now wires proof into its script-engine player path and separate browser
observer path. The opt-in Torch server (`TORCH_SERVER_MESH_AUTH=1`) keeps
pending links out of ClientGroup, ignores gameplay commands before proof,
consumes the challenge once, and retains the verified full peer ID and
fingerprint before running ordinary admission. The fingerprint is SHA-256 of
the canonical unpadded Base64 encoding of the serialized public key.
The existing WON and T2CSRI paths are not replaced. The hooked retail client
exposes `t2launch_joinMeshServer(address, peerId)` for explicitly pinned joins.

The retail dedicated hook now implements the opt-in `server.mesh_auth`
gate for the supported Linux 25034 binary. It defers `onConnect`, binds the
proof to the engine connection, and restricts remote command dispatch to the
active authentication phase. Unsupported binaries fail closed when opted in.
Retail-server loopback tests with distinct server and client sidecar keys
verified Torch joins, wrong-owner rejection, blocked pre-proof gameplay,
legacy opt-out, and that T2CSRI remains a separate check when enabled.

The stock retail client and dedicated server also completed a pinned join
over loopback with separate sidecar keys. The headless fixture checks that
an incorrect pin is rejected and that gameplay commands are blocked until
proof succeeds. The graphical menu and a full mission load were not tested.
The challenge does not protect subsequent legacy UDP traffic. Network
reachability is the next work package; account policy and numeric ID
projections remain separate work.

## Handoff instructions

Work in the order above. The first implementation target is the server/client
game-connection challenge (work package 1); the network reachability design in
work package 2 is the next architectural decision because server discovery
alone does not provide a usable path through NAT. Build the t2launch hook,
Torch client/server, wonemu C++ targets, and Go sidecar after changes. Do not
reset branches, discard the pre-existing local edits listed above, or claim
mesh preflight alone is game-session authentication.

## Work package 3 implementation checkpoint

The sidecar now retries separately configured bootstrap addresses, exchanges
bounded snapshots of owner-signed server leases with connected peers, and
refreshes local announcements before expiry. The receiving peer verifies the
owner rather than trusting the peer serving the snapshot, retains the signed
expiry, and tracks superseded sequences past expiry. The original GossipSub
path still accepts announcements from older sidecars. There is no permanent
master, disk snapshot store, or built-in community seed list. See
[bootstrap configuration](../p2p/README.md#more-than-one-bootstrap-peer).

The wonemu adapter keeps separate leases for different owners of the same
address, and stops renewing a game lease after the local master heartbeat ages
out. The normal Torque master list still sends an address only once. Retail
can resolve a unique owner when Join is clicked with
`T2LAUNCH_MESH_AUTO_JOIN=1`; it refuses ambiguous claims and keeps the optional
TribesNext menu authentication separate. It does not turn a stock address-only
row into a relayed connection; the explicit relay probe remains the path for
that. Torch rechecks previously recognized mesh owners at join time before
using them, rather than choosing a duplicate or stale peer.

Verification: the Go process test brought up a client with two configured
seeds, left the first seed and advertiser offline, and recovered the signed
lease from the other peer without extending it. Restarting the client
recovered the same lease; restarting the remaining seed restored short-TTL
refreshes, and an unrefreshed lease expired while its owner remained online.
Signature tests reject changed metadata and late replays of superseded
leases. All 17 wonemu CTest checks passed, including independent expiry of
duplicate owners. In the private retail test
(`t2launch/tests/mesh_retail_discovery.py --accepted-eula` with the fixture
binaries under `unshare -Urn`), duplicate advertisements returned
`AMBIGUOUS` until expiry, and stock Join used the remaining signed owner to
spawn and move on Katabatic. The explicit headless relay path also passed
gameplay commands and replies over two private NATs with the final sidecar.
No Internet seeds were deployed or tested. The 33 launcher option checks and the resolution smoke test passed. Changed
Torch sources passed syntax checks; its full client/server rebuild and full
regression suite were not completed in this run.

## Work package 4 implementation checkpoint

T2Launch's **Mesh Files…** tray action and `torch --mesh-files` open the
same separate PySide6 panel. Each panel runs a private sidecar process with
a separate, persistent file-sharing key and no TCP control port. Shares
require an explicit file and confirmation and are not restored on restart.
Downloads require a selected owner/hash and an explicit directory. The list
shows name, size, SHA-256, owner and expiry. No game assets are installed or
opened automatically. Anyone on the mesh who can reach the owner can fetch
a shared file until unshared or the panel goes offline.

The sidecar serializes file refresh with revocation, verifies a temporary
sending snapshot before transmitting it, and anchors verified downloads to
the chosen directory with an atomic no-overwrite link. The real bundled
panels passed a cross-client loopback test with separate disposable identities
and synthetic `.rec`/`.ter` files. It covered canceling share/download,
original bytes in both directions, existing destinations preserved,
changed sources refused, and revocation. This did not test Internet
reachability or the use of downloaded assets by either game engine.

## Work package 5 implementation checkpoint

The shell and both clients now expose explicit, offline create/show/backup/
restore operations for game mesh keys. A passphrase-protected backup restores
the same Ed25519 key on a fresh install; wrong passwords, tampering, symlink
keys, unsafe key modes and overwrites are rejected. The backup encrypts only
the mesh key. It does not create or migrate a TribesNext certificate, account
or profile. Existing sidecar configurations still auto-create a transport
key unless `--require-identity` or `WON_MESH_REQUIRE_IDENTITY=1` is enabled.
Display name, profile, permission, moderation and rotation rules are defined
in the [mesh identity policy](mesh-identity-policy.md).

The private test created a disposable identity in T2Launch, backed it up,
restored it into a second install in Torch, and compared both the peer ID and
the actual game-connection proof produced by the restored daemon. It did not
access or change any existing user key. Production installation and Internet
testing were not performed.

## Full build and interoperability checkpoint

The Torch client, dedicated server and native WON service have been built
from the current checkout. Both bundled Go sidecars now match the canonical
`p2p/cmd/won-mesh` sources and tests, including strict game proofs, signed
discovery snapshots, game tunnels, sharing and offline identity recovery.
The two bundle builds were byte-identical with `go build -trimpath`. Keep
the Go pin and entry-point sources aligned when updating the two bundles.

The Torch probe now sees a real signed listing through wonemu before it
exercises native Join. It covers a live owner, an out-of-date pin, an
ambiguous cached row, player and observer admission, proof expiration and
legacy joining. The retail interoperability fixture also exercised the
Torch observer transport against the original server and the original player
client against the newly linked Torch dedicated server using both bundled
sidecars. Each path verified that an incorrect pin was refused and that
gameplay commands reached the server only after proof. This is private
headless loopback, not a graphical cross-engine match or an Internet playtest.

A separate run with the synchronized T2Launch sidecar discovered the signed
row and exchanged original client/server game commands and replies across two
private simulated NATs on a forced relay. This short rerun did not repeat
the earlier 125-second or graphical relay tests. The identity and file
panels passed with disposable keys, and the retail window resize regression
passed with disposable settings (1440×900 to 1366×768 despite the old 800×600
preference on disk).

## Private Internet smoke-test preparation

T2Launch's `tests/mesh_retail_playtest.py` provides separate host, client,
and allowlisted relay commands with fresh test identities, bounded processes
and private logs. See the [three-host runbook](mesh-game-tunnel.md#repeatable-two-connection-smoke-test).
The distributed roles passed a 125-second headless rehearsal across two
simulated NATs. The original client found the signed row and received the
final game reply on a forced relay; the dedicated fixture confirmed the
invited peer and no pre-proof gameplay. The packaged `--distributed`
rehearsal, shutdown safeguards and Torch/retail regression tests passed.
No Internet listener was started. A second independently connected Linux
machine and an authorized reachable relay are needed for a real run.

## Local delay and loss results

The isolated retail NAT fixture now supports seeded `tc netem` profiles and
checks that the kernel actually dropped packets. Headless runs timed a stock
game command and its echoed reply once per second on a forced relay:

| Profile | Run | Timed replies | Median | p95 | Maximum |
| --- | ---: | ---: | ---: | ---: | ---: |
| Clean, no traffic shaping | 125 s | 124/124 | 84 ms | 141 ms | 142 ms |
| 20 ms delay, 4 ms jitter, 1% loss per WAN-leg egress | 125 s | 123/123 | 164 ms | 224 ms | 312 ms |
| 40 ms delay, 10 ms jitter, 2% loss per WAN-leg egress | 45 s | 42/42 | 244.5 ms | 420 ms | 483 ms |

The kernel counted 128 drops in the moderate run and 111 in the shorter
stress run. Drops are across all four shaped egresses, not game messages.
Each headless run stayed connected and returned its final authenticated
command. These are single fixture runs, not real Internet benchmarks; the
round trip includes game ticks and reliable transport delays. The higher
tail latency is worth checking in a real playtest when endpoints are available.

The original client also completed stock browser query and Join under the
moderate profile, spawned and moved on Katabatic, and did the same on
Slapdash after a mission change on the same connection. The kernel recorded
55 drops. An initial graphical attempt stopped at OpenGL initialization,
before joining any game; the fixture now explicitly requests X11/OpenGL
in its disposable setup. No normal launcher profile was changed.

## Relay-outage recovery

The old game reservation loop could wait up to a minute for its periodic
refresh after losing the relay. The host sidecar now invalidates that lease
when the direct relay connection closes and wakes the reservation worker.
Unsuccessful attempts retry every five seconds, subject to dial time and
libp2p backoff. Periodic refresh remains as a fallback. The shipped Go
sidecar code and restart regression are mirrored in Torch and T2Launch.

The loopback regression kills a relay with a working game tunnel, starts a
new relay under the same identity and port, and requires a fresh tunnel and
a real UDP reply. The previous code missed the recovery deadline. The new
code recovered the tunnel in about five seconds in two local runs. It does
not migrate or resume the interrupted GameConnection.

The original retail client and dedicated server passed the separate
two-router `--relay-restart --wan-profile moderate` run. The old loopback
socket closed, fresh Join was refused while the relay was offline, and the
same sidecars opened a new circuit 13.7 seconds after the replacement relay
started. A fresh retail client authenticated to the unchanged game server
and got its final gameplay reply. The kernel counted 30 drops. The full
bundled Go suite and direct retail/Torch interoperability passed. Only the
private fixture ran; no live relay or save data was changed.

## Uninterrupted reservation renewal

A new Go regression shortens only the test relay's reservation lifetime to
eight seconds. It observes the host receiving an extended expiry before the
original expiry on the same relay connection, sends UDP gameplay traffic
throughout, then connects a distinct second peer over a fresh relayed path
after the original expiry. We do not infer renewal merely from a late
connection because the pinned relay may retain an expired record until its
next collection tick.

A separate run of the original Tribes 2 client and dedicated server used
an 18-second lease in a Go test-only relay across three isolated NATs.
The relay's successful renewal response arrived before the first lease
expired. The newcomer joined after the first lease's latest possible
expiry, and both clients authenticated exactly once. The established client
got all 42 timed replies, including replies while the newcomer joined; the
newcomer got all seven. The simulated moderate-loss profile dropped 65
packets at the WAN interfaces. See the
[repeatable renewal test](mesh-game-tunnel.md#verify-ordinary-relay-reservation-renewal).
Production relay settings are unchanged, and no test crossed the Internet.

## Shared-link file transfer and game traffic

The private retail fixture now compares an idle game link to an unchanged
retail match receiving a real, SHA-256-verified 8 MiB Mesh Files download.
Separate file peers dial directly; game traffic still traverses the relay.
Both flows share the same 4 Mbps client-side downstream queue. This is not
a test of downloading files through the game relay.

| Link profile | Idle game p95 | Download, FIFO p95 | Download, fair queue p95 |
| --- | ---: | ---: | ---: |
| No injected delay or loss | 123 ms | 352 ms | 162 ms |
| Same 20 ms/4 ms WAN delay and jitter, no injected loss | 209 ms | 438 ms | 213 ms |
| Moderate WAN delay and loss, two runs | 223–229 ms | 238–403 ms | 272–296 ms |

Each short window sent one game command per second. Every timed command got
a reply and all eight loaded runs verified the complete file. The delay-only
file transfer took 17.85 s on FIFO and 17.76 s with fair queuing. The
matched delay-only comparison isolates added queueing without random drops;
with loss, the fair-queue results were less variable here but not better in
every pair. These are private observations, not a promised Internet QoS
result. Reproduce with the [shared-link fixture](mesh-game-tunnel.md#file-download-versus-game-traffic-on-a-shared-link).
No live network, client, or sidecar defaults were changed.

## Opt-in download pacing

Both Mesh Files panels now offer **Limit download speed**, off by default.
Checking it starts at 256 KiB/s; the selected value applies to the next
download. The local sidecar advertises support, and the file owner must
negotiate the limited protocol and confirm the requested value before the
receiver creates a file. The sender paces small blocks without banking
idle bandwidth. Unlimited transfers still use the original protocol and
work with older peers. A requested cap never falls back to an unlimited
download. Existing profile files and installed binaries were not changed.

On the same private 4 Mbps FIFO client link with delay but no injected loss,
the uncapped 8 MiB file finished in 17.74 s with a 476 ms p95 game reply;
the 256 KiB/s download finished in 32.65 s with p95 at 234 ms. With moderate
loss, the capped download finished in 32.66 s with p95 at 220 ms. Hashes
matched, all timed game commands got replies, and both game sessions
stayed connected. The bundled Go sources were synchronized, the full Go
suite passed, and both real panels plus the older-local-sidecar guard
passed with disposable peers. See the
[download pacing runbook](mesh-game-tunnel.md#optional-mesh-files-download-speed-limit).

## Mesh as a three-service WON backend

Both launchers expose Mesh as an opt-in backend rather than an
environment-only discoverer. Its supported services are `auth`, `master`,
and `irc`. They can be selected independently next to TribesNext and Native.
The standalone Torque-protocol master retains its existing role.

Mesh Auth1 signs in using a local disposable ticket issued to the OS account
that owns wonemu's mesh key. The original retail login form strips
punctuation, so the wire alias uses only alphanumeric characters. Account
credentials stay on loopback, and a Mesh alias cannot spill into Native
auto-enrollment or TribesNext recovery. Internally the local community
profile is keyed to the full mesh identity rather than its short alias.
Mesh Community supports peer-to-peer IRC channel chat and presence plus
the local SQLite database. It does not federate account/profile/tribe
records. Dedicated game connection identity proof remains separate from
the local WON login; TribesNext certificates remain supported.

Private verification covered the actual T2Launch settings table, stock
retail sign-in after loading the selected profile, ticket preservation when
the launcher reuses the existing daemon, and the embedded Torch runtime.
Two separate wonemu peers verified a signed browser row, cross-peer
IRC, and local database requests without copying an article to the peer.
No existing profile or identity was migrated, and no public peer was used.

## First public community database lookup

The Mesh Community DBProxy player-profile query (ordinal 23) additionally
accepts `mesh:<full Ed25519 peer ID>` in an explicit Mesh Community session.
It requests a live public card from the specified, already-connected owner.
Native and TribesNext lookups are unchanged. Cards are not written to SQLite
and do not supply a legacy GUID, registered account, roster or privileges.
Publishing requires a separate sidecar opt-in and a matching owner-only card
file; Mesh Community does not turn it on. Private records remain local.
See [public player cards](../p2p/README.md#optional-public-player-cards).

The private two-peer WON regression passed with serving disabled and separately
with a synthetic opt-in card. It verified the exact owner, rejected malformed
and non-private card files, verified that deleting the card stops serving it,
and left private community articles and profile records on their original
peer. The canonical Go and native suites passed, and T2Launch again signed the
original retail client in using disposable state. No existing card was created
or published, and nothing was deployed.

## Public-card lookup dialogs

T2Launch's tray and Torch's Local WON tab now open a shared read-only Qt
dialog. Lookup goes through the existing loopback-only WON directory
control connection and the already-running mesh sidecar; it does not start
a second identity, write a card, turn on publication, or save results.
T2Launch preselects an unambiguous configured or running profile port;
Torch supplies the active directory port. The test opened both actual
dialogs against isolated daemon peers and verified available, removed,
invalid-ID, disabled-community, and stopped-service cases.

## Mixed-service selection regression

The actual T2Launch Qt table now has a regression for every Mesh Auth,
Master, and IRC checkbox combination. It round-trips a disposable profile
through JSON, verifies the existing backend rows and priorities are
unchanged, and checks the launcher only requests Mesh when a service is
selected. The Qt test and the system-Python/native option suite passed
separately.

In a loopback-only isolated network namespace, the Torch WON integration
test also verified that enabling Mesh Master alone does not issue a Mesh
Auth ticket or inhibit Native account creation. Switching to Mesh Community
alone kept that Native account usable and successfully negotiated the IRC
login without issuing a Mesh ticket. This adds coverage, not new backend
behavior. No user profile, game binary, or public peer was used.

## Related implementation notes

- [Mesh auth and hook API](mesh-auth-hook-api.md)
- [P2P sidecar overview](../p2p/README.md)
