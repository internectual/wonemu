#include "won/mesh_auth.h"

#include "won/hash.h"

namespace won {

namespace {
bool validNonce(const std::string& nonce) {
    if (nonce.size() != 64) return false;
    try { return !BigInt::fromHex(nonce).isZero(); }
    catch (const WonError&) { return false; }
}
}  // namespace

MeshAuthChallenge MeshAuthChallenges::begin(const std::string& authenticatedPeerId, const std::string& serverPeerId,
                                            const std::string& clientNonce, const std::string& certificate,
                                            Clock::time_point now) {
    if (authenticatedPeerId.empty() || authenticatedPeerId.size() > 256 ||
        authenticatedPeerId.find('\0') != std::string::npos || serverPeerId.empty() || serverPeerId.size() > 256 ||
        serverPeerId.find('\0') != std::string::npos)
        throw WonError("Invalid authenticated mesh peer ID");
    if (!validNonce(clientNonce)) throw WonError("Invalid mesh client nonce");
    const AccountCertificate identity = parseCertificate(certificate);
    if (!verifyCertificate(identity.wireText)) throw WonError("Untrusted TribesNext certificate");
    const std::string serverNonce = hexEncode(randomBytes(32));
    TribesNextProofChallenge proof = createTribesNextProofChallenge(identity.wireText, serverPeerId,
                                                                    clientNonce, serverNonce);

    std::lock_guard<std::mutex> lock(mu_);
    expireLocked(now);
    if (pending_.size() >= kMaxPending) throw WonError("Too many pending mesh identity challenges");
    size_t peerPending = 0;
    for (const auto& entry : pending_) {
        if (entry.second.peerId == authenticatedPeerId && ++peerPending >= kMaxPendingPerPeer)
            throw WonError("Too many pending identity challenges for this mesh peer");
    }

    std::string id;
    do {
        id = hexEncode(randomBytes(16));
    } while (pending_.find(id) != pending_.end());
    pending_.emplace(id, Pending{authenticatedPeerId, identity, proof, now + kLifetime});
    return {id, proof.ciphertextHex, serverPeerId, clientNonce, serverNonce, identity.username, identity.guid};
}

bool MeshAuthChallenges::complete(const std::string& authenticatedPeerId, const std::string& challengeId,
                                 const std::string& responseHex, AccountCertificate& identity,
                                 Clock::time_point now) {
    Pending pending;
    {
        std::lock_guard<std::mutex> lock(mu_);
        auto found = pending_.find(challengeId);
        if (found == pending_.end() || found->second.peerId != authenticatedPeerId) return false;
        pending = std::move(found->second);
        pending_.erase(found);  // A bad response cannot be retried against this nonce.
    }
    if (now >= pending.expires) return false;
    if (!verifyTribesNextProofResponse(pending.identity, pending.proof, responseHex)) return false;
    identity = std::move(pending.identity);
    return true;
}

size_t MeshAuthChallenges::pending(Clock::time_point now) {
    std::lock_guard<std::mutex> lock(mu_);
    expireLocked(now);
    return pending_.size();
}

void MeshAuthChallenges::expireLocked(Clock::time_point now) {
    for (auto it = pending_.begin(); it != pending_.end();) {
        if (now >= it->second.expires) it = pending_.erase(it);
        else ++it;
    }
}

}  // namespace won
