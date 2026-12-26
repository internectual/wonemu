# Opt-in Tribes 2 game tunnels

The original game still sends and receives UDP. A client-side sidecar listens
on a fresh loopback UDP port and carries those datagrams over an authenticated
libp2p stream to the server's pinned peer. The host sidecar uses a separate
loopback UDP socket per player, aimed **only** at the fixed game port configured
by the host. Clients cannot request another destination. Nothing changes for
ordinary direct IP, LAN or browser joins.

## Private playtest

1. Build the updated `won-mesh` and the wonemu and client from these working
   trees. Use the new sidecar binary for both participants, not an older
   installed one. Obtain the client and server peer IDs from the sidecar's
   `ready` event or the local WON mesh identity interface.
2. On a reachable third machine, start a sidecar as a private relay. Pass
   `--game-relay-peer CLIENT_PEER_ID --game-relay-peer SERVER_PEER_ID` and a
   reachable `--listen` multiaddress. It does not allow reservations from or
   connections between unlisted peers. The tested settings cap a relay circuit
   at 30 minutes and 64 MiB each way (separate from the reservation lifetime).
   Allow the relay's configured listen port through its own firewall, not the
   game port on either player's router.
3. Set `WON_MESH_GAME_RELAY` to the relay's complete multiaddress including
   `/p2p/RELAY_PEER_ID` on both WON services. Set `WON_MESH_GAME_PORT` to the
   dedicated game's UDP port on the host service only. The game must accept
   datagrams on that port from loopback. In a standalone sidecar use
   `--game-relay` and `--game-port` instead. For discovery use the existing
   mesh bootstrap settings; the same relay can also be a bootstrap peer.
   Start fresh WON services after changing their environment: an already
   running service cannot inherit those changes. A T2Launch local WON service
   uses `T2LAUNCH_WON_MESH_SIDECAR` to select the updated child;
   an embedded Torch service uses `TORCH_WON_MESH_SIDECAR`.
4. Enable mesh game admission on the receiving dedicated server. The tunnel
   secures transport between sidecars but does not replace the in-game proof or
   TribesNext policy. The server sees loopback source addresses for tunneled
   players. Do not enable this on a server that grants privileges based on
   loopback or relies on IP bans or IP rate limits to distinguish players.
   From the client console call
   `t2launch_joinMeshTunnel("IP:192.0.2.40:28000", "SERVER_PEER_ID");`
   with the selected mesh advertisement's address and full owner peer ID.
   The address supplies the game port; the owner selects the authenticated
   endpoint. The console prints whether the game stream is direct or relayed.
   To close early or reconnect to the same peer after a disconnect, call
   `mesh_game_tunnel_close("SERVER_PEER_ID");`. Idle streams time out after
   75 seconds. Direct-IP joins remain available separately.

## Retail server browser

With the stock server browser loaded and any ordinary refresh finished, call
`t2launch_probeMeshServer("IP:192.0.2.40:28000", "SERVER_PEER_ID");` in the
retail console, using a selected mesh advertisement's address and owner.
This opens one pinned tunnel and inserts a temporary loopback row with
the game's normal **Insert IP** query. Its details come from the server's
live query response, not the signed discovery record. Select that row and
use **Join**, or call `t2launch_joinProbedMeshServer();` from the console.
Joining consumes the probe and reuses its existing pinned game path. An unused
probe closes after 60 seconds; `t2launch_cancelMeshProbe();` closes it sooner.
The displayed loopback port is temporary. Do not save it as a favorite.

Ordinary browser rows and LAN/direct-IP joins keep their existing behavior.
This does not automatically tunnel a master-list refresh, and the probe
helper is currently only for the original retail browser.

## Relay restart and rejoin

An active game stream does not survive relay loss. When the host sidecar
notices that the relay connection closed, it clears its cached reservation
and tries to get a new one. Failed attempts retry after five seconds; the
connection attempt and transport backoff can add time. The old game tunnel
closes instead of keeping a stale local socket in service. Once the relay
is back, disconnect and make a fresh join using the server's public peer ID
(or probe the browser again). Do not reuse the previous loopback row. The
replacement relay must use the configured address and the same relay key;
this is not failover to a different relay or seamless player migration.

To run the restart regression, use the headless `mesh_retail_nat.py` command
with `--relay-restart` instead of `--graphical`. It kills only its own private
relay during original-client game traffic, checks that the old tunnel is
gone and a new join is refused while it is offline, then restarts that relay
on the same address and key. It leaves both WON sidecars and the dedicated
game running and verifies a fresh retail client authenticates and gets a
game reply again. Add `--wan-profile moderate` to run it with simulated loss.

## Verify ordinary relay reservation renewal

This is different from the relay-restart check: the relay and the host stay
connected, and an existing match keeps running. In `p2p/`, the Go test
`TestGameRelayRenewsWithoutInterruptingGame` uses a short relay lease. It
checks that the host actually receives a later expiration before the original
one, then starts a new forced-relay session from a distinct peer after that
original expiry. Both players must exchange UDP traffic on the same host and
relay. A successful late dial by itself is not proof of renewal: an expired
relay entry can remain until the relay's next cleanup pass.

To repeat it with the original retail client and dedicated server, build the
short-lease relay into a Go **test** binary from wonemu's `p2p/` directory:

```sh
scratch=$(mktemp -d)
go test -c -o "$scratch/won-mesh.test" ./cmd/won-mesh
```

Then from the T2Launch checkout, pass that test binary and the normal sidecar:

```sh
unshare -Urn python3 -u tests/mesh_retail_nat.py   /path/to/tribes2d.dynamic /path/to/tribes2.dynamic   "$HOOK_DIR" "$WONEMU" "$SIDECAR"   --lease-test-binary "$scratch/won-mesh.test" --wan-profile moderate
```

The short lease (18 seconds) is available only in the test executable, with
one named host, two named clients and isolated NAT namespaces. Production
relay reservation and circuit limits are unchanged. The fixture observes
the renewal's successful reply before the old expiry, independently confirms
both original retail clients by peer ID, and checks that the first client
keeps receiving game replies while the second joins after the old deadline.
This checks a headless running session; it is not a graphical or Internet test.

## Graphical playtest

From the T2Launch checkout, run the same two-router fixture with stock
client and dedicated installs. Use `--accepted-eula` only if you have already
accepted the retail game's EULA; the fixture uses a disposable HOME and Xvfb,
not your active desktop or preferences.

```sh
unshare -Urn python3 -u tests/mesh_retail_nat.py \
  /path/to/tribes2d.dynamic /path/to/tribes2.dynamic \
  "$HOOK_DIR" "$WONEMU" "$SIDECAR" --graphical --accepted-eula
```

The test uses the original CTF missions, verifies a server-owned player and
horizontal movement on Katabatic, then asks the stock dedicated server to
load Slapdash. It expects the same authenticated connection to retain control
of a player and move again. The client is rendered but sound is disabled; it
does not test microphone capture, voice decoding, or audible playback.

## Synthetic voice test

The same fixture can run a dedicated server and two original retail clients
behind three separate NAT routers. Both clients use the private relay; the
game's normal team policy controls who can listen. The test adapter replaces
only microphone input and monitors decoded audio sent to OpenAL Soft's null
output. It does not open real microphones or play through speakers.

From the T2Launch checkout:

```sh
scratch=$(mktemp -d)
gcc -m32 -O2 -std=gnu99 -mstackrealign -mincoming-stack-boundary=2 \
  -fPIC -fvisibility=hidden -shared -o "$scratch/t2_openal_voice.so" \
  tests/mesh_voice_openal.c -pthread -ldl -lm
unshare -Urn python3 -u tests/mesh_retail_nat.py \
  /path/to/tribes2d.dynamic /path/to/tribes2.dynamic \
  "$HOOK_DIR" "$WONEMU" "$SIDECAR" --graphical --accepted-eula \
  --voice-adapter "$scratch/t2_openal_voice.so"
```

Use `--accepted-eula` only if you have already accepted the retail EULA. Do
not install the test adapter as a real audio backend. When the fixture says
`VOICE READY`, wait until the sender is in the mission, then run
`fixtureVoiceSend();` in the sender's **private Xvfb** console. That sender's
`fixture-display` file lists its display and Xauthority on separate lines for
use with an X client such as xdotool. Do not send the command to your desktop
display. The scripted cue at join time was not consistently sufficient to
make the retail client read capture frames. A talking indicator by itself is
not a pass: the test expects the listener's OpenAL playback buffer to contain
the synthetic signal.

## Test coverage and limits

- The Go tests validate a direct and a forced relay path, datagram framing and
  size bounds, the host's fixed destination, per-peer sessions and closure.
  They send about 185 KiB each way, past the default relay byte cap.
- The native fixture in T2Launch's `tests/mesh_retail_nat.py` sets up two
  private subnets, two isolated routers with outbound-only NAT, and a relay on
  their simulated WAN. It checks the path reported by the retail client and
  sends real, authenticated gameplay commands rather than just connecting.
  The retail client found the signed server row and received a game reply
  after two minutes (run with `--seconds 125`). The fixture only runs inside
  a newly unshared Linux user/network namespace.
- The transport preserves game datagram boundaries, but the underlying stream
  is ordered and reliable. Loss can delay later UDP packets behind
  retransmissions. A direct connection discovered later does not migrate an
  already-open relay stream. The current limit is 2,048 bytes per datagram;
  larger packets are dropped whole. Development loopback timings are not a
  measurement of loss or playability on a real network.
- The graphical fixture passed on a private X server at 1024×768: the original
  client spawned and moved on Katabatic, stayed on the same relayed game
  connection across the dedicated server's mission change, then spawned and
  moved on Slapdash. The original browser also received a live ping and info
  reply for the temporary mesh row before taking its normal Join path.
- The voice fixture verified two generated tones through the original retail
  GSM codec, dedicated server, and both relayed game paths. The receiver's
  decoded buffer was accepted by OpenAL. This required a compatibility fix:
  the stock driver picker expects no AL error before opening a device, as
  with Loki OpenAL. Errors with a live context still pass through.
- Automatic mesh-master queries, the Torch browser and voice path, physical
  audio devices, relay expiry, and real-Internet latency/loss remain
  unverified. Do not make this the default based on the prototype tests.

## Isolated delay and packet-loss checks

In the two-router fixture, `--wan-profile moderate` adds 20 ms delay, 4 ms
jitter and 1% independent random loss to each WAN-facing egress, in both
directions. `--wan-profile delay-only` keeps 20 ms and 4 ms jitter but
disables random packet drops. `--wan-profile stress` uses 40 ms, 10 ms and
2%. These are per-leg traffic-shaper inputs, not observed application packet loss.
With two WAN legs, the configured delay alone adds about 80 or 160 ms
round trip before retransmissions, game ticks or scheduling. The default
`clean` installs no traffic shaper. The test needs Linux `tc` with `netem`
and seed support for the two shaped profiles. It configures only interfaces
created inside the private namespaces and reports the kernel's packet/drop
counters. A profile with configured loss cannot pass if no shaped packets
were dropped.

Add `--distributed --seconds 125 --wan-profile moderate` to the headless
fixture to verify signed discovery, authentication and an uninterrupted
session past two minutes. The headless client times the echoed stock game
commands, reporting how many got replies plus their median, p95 and maximum
round-trip times. Those times include netcode ticks and reliable-stream
retries; they are neither ICMP measurements nor graphics/input latency.
For graphical coverage, use `--graphical --accepted-eula --wan-profile moderate`
instead; that run checks the actual browser, spawn, movement and mission
change. No public network or real Internet connection is involved.

## File download versus game traffic on a shared link

Use the headless NAT fixture with `--wan-profile moderate` and one of
`--file-contention baseline`, `--file-contention fifo`, or
`--file-contention fair`. Use `--wan-profile delay-only` to keep latency
and jitter fixed while removing random loss from the comparison. The fixture
adds a 4 Mbps downstream limit on the client-side virtual router. All
modes use the same relayed retail game probe. The baseline does not download a file. The other modes fetch
and verify the same generated 8 MiB `.rec` through the real Mesh Files
sidecar protocol; one uses a FIFO queue, the other uses `fq_codel`
to give separate flows a fairer share. The client game and sharing peers
have separate disposable identities and use separate TCP connections.
The file sender is directly reachable on the simulated WAN: the result
measures contention on the shared access link, not file sharing over the
game relay. The fixture never opens or installs the generated recording.

Each `CONTENTION_RESULT` reports timed replies, round-trip median, tail
and maximum, and the largest observed gap between replies for requests
sent during the file transfer (or a 20-second idle comparison window).
It also verifies the copied file's length, SHA-256 and transfer duration,
and requires a final gameplay acknowledgement afterward. The short
measurements are useful for spotting added queueing, not for predicting
latency on another router. These traffic-control settings are test-only.

## Optional Mesh Files download speed limit

Check **Limit download speed** before choosing a download in T2Launch or
Torch's Mesh Files panel. The starting value is 256 KiB/s (about 2 Mbps in
file payload). The checkbox starts off, and the setting applies only to new
downloads started from that panel. This is not a router setting, a cap on
uploads you share, or a guarantee of spare bandwidth on a slower connection.

A limited download uses a separate peer protocol and requires updated
`won-mesh` builds on both ends. The sender confirms the limit and paces the
payload before it enters the link. The receiver does not silently retry
unlimited if the setting is unsupported. Normal unlimited downloads still
use the original protocol. The supported range is 32–8192 KiB/s; if a large
file could not fit the existing transfer timeout at the chosen rate, the
panel reports an error rather than starting it. Protocol overhead and
retransmissions count toward actual link use, not the file payload rate.

Use `--file-contention capped --wan-profile delay-only` in the private NAT
fixture to test a 256 KiB/s download against the same 4 Mbps FIFO link.
Use `--file-contention fifo` to compare an unlimited download. Both runs
verify the file hash and the final game reply, and neither changes system
network settings.

## Repeatable two-connection smoke test

The T2Launch checkout includes `tests/mesh_retail_playtest.py`. It separates
the same headless retail command/reply check into three bounded roles: a
server and client on separate Internet connections, and a temporary reachable
relay under your control. The relay will reserve circuits only for the two
test identities and the fixture server admits only the nominated test client.
The host and client game and WON sockets stay on loopback. Use machines and
a relay port already authorized for this test. The helper never opens a port
in a firewall, configures forwarding, installs a service, or exposes game UDP.
An explicitly started relay does listen on the supplied TCP interface.

On each machine, from the T2Launch checkout, substitute the paths for that
machine. Use the **same built version** of `won-mesh` on all three. On each
machine run `init` once, substituting that machine's role, with a state
directory that does not exist yet. Run each role only once at a time:

```sh
role=host  # host, client, or relay
S="$HOME/t2-playtest-$role"
testctl() { python3 tests/mesh_retail_playtest.py --sidecar "$SIDECAR" --state "$S" "$@"; }
testctl init "$role"
```

Record the three printed public IDs. Share those IDs out of band, not the
state folders or keys. Start the relay first, using its authorized bind IP
and TCP port. Its printed public ID must match the suffix of the address
the other machines dial:

```sh
# On the relay
testctl relay --listen "$RELAY_LISTEN" --host-peer "$HOST_PEER" --client-peer "$CLIENT_PEER"
# On host and client: RELAY is the reachable /ip4/.../tcp/.../p2p/<relay ID> address.
```

Now start the dedicated game fixture and wait for `HOST READY`. Then run the
client. A different game port can be passed as `--game-port` on both sides.
The port does not need to be forwarded:

```sh
# On the host
testctl host --relay "$RELAY" --client-peer "$CLIENT_PEER" --wonemu "$WONEMU" \
  --hook-dir "$HOOK_DIR" --retail "$SERVER_BINARY"
# On the client (original tribes2.dynamic)
testctl client --relay "$RELAY" --host-peer "$HOST_PEER" --wonemu "$WONEMU" \
  --hook-dir "$HOOK_DIR" --retail-client "$CLIENT_BINARY" --seconds 125
```

A passing client finds the signed listing for the nominated host, joins
using that specific ID, prints whether the path was `direct` or `relay`, and
receives a server reply just before the end of the run. The host independently
checks the admitted client ID and confirms that the pre-proof command never
reached gameplay. Use `--expect-route relay` when relayed transport is the
test criterion; it will fail if the path was actually direct. The test does
not assume or force a direct upgrade or measure rendered gameplay or audio.
Run the separate graphical mission and voice checks if those are in scope.

To rehearse all three roles on one Linux machine without any external
traffic, add `--distributed --seconds 125` to the `mesh_retail_nat.py`
command above **instead of** `--graphical --accepted-eula`. This asserts
that the three separate role commands succeeded through a forced relay
across two simulated NAT routers. It is not an Internet test.

The relay and host have time limits and can be stopped sooner with Ctrl-C.
Each role prints its private diagnostic folder. Share only the route and PASS
lines by default, not the entire folder: it can contain temporary credentials
and the source addresses of test peers. When finished, stop the relay and
delete the disposable state folders.
