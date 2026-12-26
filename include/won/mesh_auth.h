#pragma once

#include "won/tribesnext.h"

#include <chrono>
#include <map>
#include <mutex>
#include <string>

namespace won {

struct MeshAuthChallenge {
    std::string id;
    std::string ciphertextHex;
    std::string serverPeerId;
    std::string clientNonce;
    std::string serverNonce;
    std::string username;
    uint64_t guid = 0;
};

// Tracks short-lived, one-use TribesNext proofs for authenticated mesh peers.
// The caller must pass the libp2p peer ID (not an IP address) on both calls.
class MeshAuthChallenges {
public:
    using Clock = std::chrono::steady_clock;
    static constexpr std::chrono::seconds kLifetime{30};
    static constexpr size_t kMaxPending = 4096;
    static constexpr size_t kMaxPendingPerPeer = 16;

    // Validates the TribesNext root certificate before creating a challenge.
    MeshAuthChallenge begin(const std::string& authenticatedPeerId, const std::string& serverPeerId,
                            const std::string& clientNonce, const std::string& certificate,
                           Clock::time_point now = Clock::now());
    // Consumes the challenge whether verification succeeds or fails.
    bool complete(const std::string& authenticatedPeerId, const std::string& challengeId,
                  const std::string& responseHex, AccountCertificate& identity,
                  Clock::time_point now = Clock::now());
    size_t pending(Clock::time_point now = Clock::now());

private:
    struct Pending {
        std::string peerId;
        AccountCertificate identity;
        TribesNextProofChallenge proof;
        Clock::time_point expires;
    };
    void expireLocked(Clock::time_point now);

    std::mutex mu_;
    std::map<std::string, Pending> pending_;
};

}  // namespace won
