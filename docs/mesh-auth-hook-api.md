# Mesh identity hook API

## Why the client needs a small extension

wonemu already verifies installed TribesNext credentials by unlocking
`private.store`, matching the key to the root-signed certificate, and retaining
the credential for the session. That is sufficient when wonemu itself has the
local store. It does not prove the account to a remote peer: the current Auth1
login envelope carries a username and password, and remote mesh peers must not
receive either the password or a decrypted private exponent.

The hook or engine therefore needs to answer a fresh challenge as part of the
login flow. This is an internal native/API addition; the user should not need a
new console command.

## Existing TribesNext accounts

The client already has natives for unlocking an installed account,
certificate retrieval, and RSA challenge operations (`hook_tn_unlock`,
`hook_tn_certificate_*`, `hook_tn_decrypt`, and `hook_tn_clear`). Reuse those
primitives and the installed TribesNext root trust. The login starts with a
fresh 32-byte client nonce and public identity. The authenticated server
returns its peer ID, a fresh 32-byte server nonce, and an encrypted challenge.
The client must never send the password or private exponent.

The context transcript is:

```text
"wonemu-mesh-auth-v1\0" || server_peer_id || "\0" || client_nonce || "\0" ||
server_nonce || "\0" || identity_fingerprint
```

For a TribesNext account, `identity_fingerprint` is SHA-256 of the canonical
certificate. The challenge plaintext is SHA-256 of the transcript interpreted
as a big-endian integer and reduced into `[2, n-2]`, then encrypted with the
certificate public key. The hook decrypts it with `hook_tn_decrypt`, checks the
result against the transcript, and returns it as the proof. For a modern mesh
account, `identity_fingerprint` is SHA-256 of the public key and the hook signs
the transcript with its protected Ed25519 key. Keep the exchange on the same
authenticated peer connection and reject reused or expired challenges. The
verifier checks the TribesNext root signature when applicable and verifies the
proof before mapping the full certificate GUID and key fingerprint to the
game session. The
32-bit T2 user ID is a compatibility projection; retain and compare the full
GUID and fingerprint in wonemu so a narrowed ID cannot silently alias another
account.

## New mesh accounts

New accounts must use a modern key type and a distinct identity namespace; do
not mint fake TribesNext certificates. The hook/engine should provide a
keychain-protected Ed25519 identity with these internal operations:

- `mesh_identity_public()` returns the public key and stable account handle.
- `mesh_identity_sign(transcript)` signs only the current versioned login
  transcript and returns the signature. Private key bytes never leave the
  hook/engine key store.
- `mesh_identity_create()` creates the identity after explicit account
  creation, and returns the public identity for wonemu to register in the
  mesh.

Use this proof-of-possession pattern before treating a peer as an account in
server login, private chat, or signed community actions. Do not use a 32-bit hash as the
cryptographic identity. wonemu may derive a game-facing 32-bit ID for legacy
fields, but it must detect collisions and retain the full public-key identity.

## Hook/engine contract to implement

`mesh_auth_begin` and `mesh_auth_respond` are implemented as TorqueScript
natives in t2launch and Torch for `account_kind=tribesnext`. The native returns
a nonce, not the full certificate; the client reads the certificate through
the existing certificate length/chunk calls. wonemu now opens the client-side
libp2p auth stream through `MeshSidecar::meshAuthBegin` / `meshAuthComplete`,
the C API, and the Python `Emulator` methods. The hooks now call these APIs.
t2launch exposes `t2launch_meshAuthenticatePeer(peerId)` and
`mesh_server_list()` to TorqueScript. Torch exposes the same helper and checks
the selected server's mesh owner before joining by default (`meshAuthMode` is
`server_join`). Torch can start its sidecar with `TORCH_WON_MESH_SIDECAR` and
optional `TORCH_WON_MESH_BOOTSTRAP`. Mesh account creation and server-side
identity admission are not implemented yet.

The minimal cross-project API is:

```text
mesh_auth_begin(account_kind)
    -> client_nonce

mesh_auth_respond(server_peer_id, client_nonce, server_nonce,
                  challenge, account_kind)
    -> proof (the installed public identity is already available via certificate chunk calls)
```

Read the public identity through the existing certificate length/chunk natives.
For `account_kind=tribesnext`, the hook checks the decrypted challenge against
the authenticated server peer ID, both nonces, and its root-signed
certificate. Inputs must be length-bounded and versioned. The current hook
natives support TribesNext proof login. The sidecar also exposes the persistent
mesh Ed25519 identity through `mesh_identity_public()`,
`mesh_identity_nonce()`, `mesh_identity_sign(transcript)`, and
`mesh_identity_verify(peer_id, public_key, transcript, signature)`. Signing
requires the exact canonical transcript below, with its client peer ID equal
to the local signing identity; the private key never leaves the sidecar. The t2launch hook and Torch expose these natives. Their opt-in dedicated
server gates use them to verify a one-time proof on the actual game connection,
separately from a TribesNext account check. This does not protect the
subsequent legacy UDP traffic.

The current versioned transcript format is UTF-8 text:

```text
wonemu-game-connection-v1\n<server_peer_id>\n<server_nonce>\n<client_peer_id>
```

The server nonce is 32 random bytes encoded as 64 lowercase hex characters.
Both peers compare the full peer IDs; the Ed25519 public key is carried with
the signature and the verifier checks that it derives the claimed client peer
ID. Proof verification checks the canonical Ed25519 key and signature
encodings and the exact signed transcript. Game connection code must issue a
fresh nonce per pending `GameConnection`, set a deadline, and consume its
challenge after one response. The sidecar verifier is deliberately stateless:
a valid signature is not a session admission decision.

The Torque-compatible master list continues to emit IP/port entries. wonemu
retains the signed advertisement owner beside each cached record and exposes
`mesh_servers()` / `won_emulator_mesh_servers_json()` with each address and
owner peer ID. A caller must match the selected address to this list, then the
sidecar verifies that the remote libp2p identity matches the requested peer
ID. Torch matches this metadata to its browser rows. t2launch's retail browser
does not currently attach owner IDs to rows, so its script helper takes an
explicit peer ID.

The internal exchange passes the selected peer ID, public certificate, nonce,
and proof through wonemu. It returns the verified username, GUID, and
fingerprint to the hook. This proves the account to the mesh peer, but does not
create a legacy game Auth1 session or bind that proof to the later UDP game
connection. Torch uses the proof as a pre-join check before its observer
connection; t2launch exposes the helper for script-driven menu or join flows.
The `menu_login` mode can call the helper explicitly before joining.

For TribesNext accounts, the existing T2CSRI certificate challenge remains the
game-server identity path: a compatible game server can independently verify
the same installed certificate during connection. The mesh preflight does not
replace that exchange. In particular, it does not turn a newly created mesh
identity into a TribesNext certificate or make an unmodified TribesNext server
accept it. Supporting new mesh accounts as in-game identities requires a
versioned game-connection identity extension (or a server-side session grant)
and a way to bind its proof to the game connection; passing only a 32-bit
legacy user ID would be unsafe.
wonemu derives the TribesNext challenge from the server peer ID, both nonces,
and certificate fingerprint. `MeshAuthChallenges` binds each pending challenge
to the authenticated libp2p peer ID, expires it after 30 seconds, consumes it
after one response, and caps pending challenges globally and per peer. The
sidecar handshake uses `/wonemu/auth/1.0.0`, bounds messages and concurrent
streams, and rate-limits inbound requests. Client-side stream state expires
with its 30-second stream deadline.

## Compatibility boundary

This proves a TribesNext identity to the new wonemu mesh. It does not make an
unmodified TribesNext server accept a new mesh account, nor does it make a
legacy client speak the new proof exchange. Existing TribesNext accounts
remain usable because their original certificate and private key are retained;
they do not need to create replacement accounts when the website is offline.
