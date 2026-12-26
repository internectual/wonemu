# Serverless P2P backend: research and implementation plan

## Goal

Replace the requirement for a continuously running WON/Auth, IRC, and master
service with a peer mesh. Existing TribesNext accounts remain usable by proving
possession of their installed account key. Players may create a new mesh
identity only when they need one. The supported post-TribesNext client/server
is a hook-modified t2launch-like client or an engine replacement; compatibility
with untouched retail WON clients or legacy TribesNext servers is out of scope.
wonemu owns translation between P2P identity/services and the T2-facing APIs,
as it does for current backends. The hook or engine integration supplies any
additional client-side calls the game needs to consume those services.

“Serverless” means no single required service owns the network state. It does
not mean every peer is reachable: NAT relays, bootstrap information, and online
peers are still needed. A community-operated peer can help availability without
becoming a trusted central authority.

## What the repository already provides

- WON Auth1, directory, DBProxy, IRC, and Torque master protocol handlers.
- TribesNext certificate verification, installed account-store unlocking,
  challenge helpers, and account recovery/creation support.
- A local master table that accepts Torque heartbeats and expires entries.
- A local IRC hub and optional upstream IRC relay.
- A local SQLite community store for profiles, news, tribes, and accounts.

The relevant seams are `Emulator` and `AuthSession` in
`include/won/won_emulator.h`, provider selection in
`include/won/won_backends.h`, `MasterService` in
`include/won/won_master.h`, and `IrcHub` in `include/won/won_irc.h`.
The hook contract is specified in [`mesh-auth-hook-api.md`](mesh-auth-hook-api.md).
The server-side proof stream and TribesNext hook natives exist, but no client
login flow calls them and verified identities do not yet create game sessions.

## Initial architecture decision

Build the P2P layer as an optional transport and replicated-data service
inside/alongside wonemu’s backend architecture. wonemu adapts peer identities,
server records, chat, and community data into the existing T2-facing behavior
and protocols. Add hook/engine functions only where the current T2 API surface
cannot express the new login or service behavior. Do not embed WASTE’s 2003
application wholesale or replace the existing WON/Torque codecs prematurely.

The first transport spike is a Go sidecar using go-libp2p: its upstream
implementation has the required GossipSub and relay ecosystem, unlike the
current C++ implementation, which marks GossipSub as work-in-progress and
does not list relay or hole-punch support. The sidecar remains outside the
CMake core, with JSON-lines IPC as the wonemu boundary. This choice can be
revisited after Windows packaging and network behavior are exercised. The
sidecar uses the `/wonemu/kad/1.0.0` DHT protocol, signed GossipSub
announcements, a persistent Ed25519 transport key, and newline-delimited JSON
IPC. WASTE remains useful as a reference for small-mesh file sharing and friend
networks. The supplied 2003 source identifies itself as GPL version 2 or later,
uses a manually authorized public-key network, and implements its own RSA and
Blowfish handshake. Its connection and routing model does not provide the open
membership, peer discovery, NAT traversal, or service data model required here.
Treat it as a protocol and product reference; do not copy its code into the
current implementation without a deliberate license and crypto review.

| Service | Mesh representation | Local game-facing adapter |
| --- | --- | --- |
| Identity/Auth | Peer key plus a signed identity binding. TribesNext identities carry the original certificate and prove private-key possession with a fresh challenge. New identities use a separate modern key type. | wonemu authenticates through the mesh backend and returns the normal T2-facing login result/session. If Auth1 cannot represent the required proof or session, extend the hook/engine API and keep backend policy and identity translation in wonemu. |
| Server list | Signed server advertisements with address, game/mod/map metadata, sequence, and expiry. Peers gossip updates and can query/cache current records. | Existing Torque UDP master handler returns locally known, unexpired records. It can keep accepting game-server heartbeats from the local host. |
| Chat | Ephemeral signed public-channel message events. Presence leases are future work. | Existing IRC handler maps local channel `PRIVMSG`/`NOTICE` to the mesh and displays received events through the local IRC hub. |
| Profiles/tribes/news | Versioned signed records with author identity and deterministic conflict rules. | Existing DBProxy/DBQuery translates requests to local cached/replicated records. This area needs access-control and abuse-policy design before replication. |
| Demo/terrain files | Content-addressed manifests and chunk transfer. Publish only files a user explicitly shares; verify hashes and enforce size/type limits. | Launcher/client UI handles search, download approval, and destination. `.rec` and `.ter` do not need to pass through WON Auth or master protocols. |

## Identity and backwards compatibility

The installed TribesNext certificate is not a WASTE key and is not a general
WON Auth1 certificate. Reuse it as an identity credential at the mesh boundary:
validate the certificate against the existing TribesNext root, issue a fresh
challenge, and verify the response using the certificate public key. Never send
the password, private exponent, or decrypted store entry to peers. The
certificate’s GUID is 64-bit; current `TribesNextAccounts` narrows it to
`uint32_t` for the WON session. Mesh identity should retain the full GUID and
public-key fingerprint, with any game-compatible ID mapping handled explicitly
and persisted to prevent collisions.

New identities should be a separate identity type, not fake TribesNext
certificates and not a hash truncated to 32 bits. A mesh public key can identify
the account; the launcher can display a stable short ID. wonemu verifies mesh
identity proofs and maps the authenticated identity to a T2-facing login
session. It must not distribute one shared account-signing private key to
every peer or pretend that a new identity chains to the TribesNext root. The
game-facing user ID still has to fit the existing 32-bit fields; derive it
deterministically from the mesh key and detect collisions, with an explicit
resolution policy rather than silently aliasing identities. Extend the hook or
engine API only if the existing T2-facing session/result shape cannot carry
that identity safely.

Existing TribesNext servers do not need to accept new mesh identities. Legacy
accounts can remain valid in the mesh after the TribesNext website goes away as
long as players have retained their local key stores and the public root key is
embedded in the client. Account creation/recovery is a separate capability and
cannot be promised after the original authority is offline.

## Availability and trust properties

- Gossip is for live events (chat, heartbeats); durable signed records need
  anti-entropy synchronization and local persistence so a peer can catch up
  after being offline.
- TTLs prevent stale game servers and chat presence from appearing forever.
  Signed sequence numbers prevent an old record from replacing a newer record
  from the same key.
- Replication is not consensus. Server owners prove control of their signing
  key, but the mesh still needs policy for duplicate listings, spam, bans,
  moderation, and trust signals.
- A DHT/pubsub network still needs initial peer discovery. Ship multiple
  independently maintained bootstrap addresses, support LAN discovery and
  invite links, and allow peers to exchange fresh peer addresses. If all known
  peers and bootstrap paths disappear, a fresh installation cannot discover a
  partitioned mesh from nothing.
- Relay capacity is a real resource. Prefer direct connections/hole punching;
  bound relay slots, bandwidth, bytes, and duration. Do not assume every player
  can relay or accept inbound traffic.
- Legacy WON Auth1 replies are currently signed by each emulator's provisioned
  auth keys. wonemu keeps identity and backend policy in its provider layer,
  translating a mesh login into the T2-facing result. Mesh identities do not
  need to appear as TribesNext certificates or be accepted by unmodified retail
  clients. Existing TribesNext users retain their identity through verification
  against the original TN root and proof of key possession.

## Implementation sequence

1. **Transport and master slice (prototype implemented):** `p2p/cmd/won-mesh` starts a
   libp2p node, connects to supplied bootstrap peers, discovers peers through
   its private DHT namespace, and exchanges signed/expiring server
   advertisements over GossipSub. `MeshSidecar` launches it, announces local
   heartbeats, and feeds verified records into `MasterService`, which serves
   them through the existing Torque UDP list and type replies. Next, exercise
   two local nodes, then assess NAT, Windows packaging, persistent cache, and
   key protection.
2. **Identity adapter (proof endpoint prototype implemented):** the sidecar
   accepts an authenticated libp2p stream, asks the C++ verifier for a
   context-bound TribesNext challenge, and returns the verified full GUID and
   certificate fingerprint. Next connect the t2launch/Torch natives to the
   client login flow, map the verified identity into a game session, and add the modern key
   provider for new identities.
3. **Chat and data (public channel-chat prototype implemented):** wonemu bridges
   IRC channel `PRIVMSG`/`NOTICE` and channel presence leases through signed
   mesh events. Next add private messages, authenticated user identity, and then signed,
   versioned community records with authorization and conflict rules.
4. **Files (transport/API prototype implemented):** the sidecar supports opt-in
   `.rec` and `.ter` announcements and hash-verified direct transfers. wonemu
   exposes share/list/fetch/unshare through its C API and a small interactive
   Python helper. Next, add launcher/client discovery and destination approval,
   independent of gameplay state replication.

## WASTE source review

The supplied archive is the 2003 WASTE application source, not a standalone
transport library. It includes peer authorization/key distribution, chat,
file database and transfer components, and platform-specific UI/application
code. Its connection handshake exchanges RSA public-key material and uses a
custom Blowfish session setup. Its key acceptance flow is explicitly
user-authorized, which conflicts with the open-membership mesh goal; removing
that gate would also change the security model. The source confirms that file
sharing is a real capability worth retaining in the design, but it does not
make WASTE a drop-in backend. A future `.rec`/`.ter` feature should use explicit
sharing consent, content hashes, bounded chunk transfer, and destination
approval, while reusing the P2P transport rather than WASTE's 2003 crypto and
application code.

## Research links

- [libp2p C++ implementation](https://github.com/libp2p/cpp-libp2p)
- [libp2p DHT](https://libp2p.io/docs/dht/)
- [libp2p Pub/Sub](https://libp2p.io/docs/pubsub/)
- [libp2p Circuit Relay](https://libp2p.io/docs/circuit-relay/)
- [libp2p hole punching](https://libp2p.io/docs/hole-punching/)
