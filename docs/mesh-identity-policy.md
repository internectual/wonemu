# Mesh identity policy

A mesh identity proves possession of one Ed25519 key. Identify a participant
by the full verified libp2p peer ID, not an IP address, nickname, short key
fingerprint or a client-supplied numeric ID. A copied/restored key is the same
identity, not a new member. Mesh admission does not replace any enabled WON
or TribesNext/T2CSRI check.

## Display names and profiles

Existing game names and IRC labels are cosmetic, and duplicate display names
are allowed. There is no global username registry or automatic link to a
TribesNext GUID, certificate or persona.

A Mesh Community lookup can read an optional public player card from the
already-connected peer identified by its full Ed25519 peer ID. The authenticated
connection establishes which key served the card, not that the display name is
unique or real. The card has only a display name and optional bio; it is not an
account, does not grant privileges, and is never written into the reader's local
community database. There are no offline copies, third-party forwarding, or
automatic harvesting from the local community database.

Selecting Mesh Community enables lookup, not publishing. See the
[separate publication controls](../p2p/README.md#optional-public-player-cards).

## Moderation and permissions

The destination server or community sets policy. For a mesh ban or allowlist
use the full peer ID only after the connection's mesh proof verified it.
Do not use a name, an unverified discovery claim or the tunnel's loopback IP
as a substitute. A valid key provides authentication, not entitlement,
administrator status or access to another community. Keep existing account
and IP-based moderation separate for legacy joins; mesh-specific access
requires mesh authentication to be enabled for that server. This release
does not add a global ban list or a new moderation UI.

## Recovery and rotation

Users create and hold their own key. An encrypted backup restores the
same identity, including its existing local moderation treatment. It does
not copy display settings, server policy, game credentials, Mesh Files
shares or other account data. Keep the backup and a strong, separate
passphrase. A lost key without a usable backup cannot be reset. If a key
may be compromised, stop using it, create a new identity in a fresh state
directory, and tell servers or communities to remove or block the old peer
ID through their own approved process. There is no global revocation or
automatic transfer of privileges to a new key. Do not run the same identity
on both machines simultaneously.

See the [offline setup and backup instructions](../p2p/README.md#create-and-recover-a-mesh-identity).
