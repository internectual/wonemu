#pragma once

#include "won/won_master.h"
#include "won/won_json.h"
#include "won/mesh_auth.h"

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <map>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

namespace won {

class IrcHub;

struct MeshSidecarConfig {
    std::string executable;
    std::string stateDir;
    std::string listen = "/ip4/0.0.0.0/tcp/0";
    std::vector<std::string> bootstrapPeers;
    bool discovery = true, community = true;
};

// Owns the experimental Go libp2p child and translates server-list and chat
// events into existing Torque/IRC services. Local game-server heartbeats and
// local IRC channel messages are announced back into the mesh.
class MeshSidecar {
public:
    MeshSidecar() = default;
    ~MeshSidecar() { stop(); }
    MeshSidecar(const MeshSidecar&) = delete;
    MeshSidecar& operator=(const MeshSidecar&) = delete;

    bool start(const MeshSidecarConfig& config, MasterService& master, IrcHub& irc, std::string& error);
    void stop();
    bool shareFile(const std::string& path, Json& response, std::string& error);
    bool listFiles(Json& response, std::string& error);
    bool fetchFile(const std::string& owner, const std::string& hash, const std::string& destination,
                   Json& response, std::string& error,
                   std::chrono::milliseconds timeout = std::chrono::minutes(30));
    bool unshareFile(const std::string& hash, Json& response, std::string& error);
    bool meshAuthBegin(const std::string& serverPeerId, const std::string& certificate,
                       const std::string& clientNonce, Json& response, std::string& error);
    bool meshAuthComplete(const std::string& challengeId, const std::string& proof,
                          Json& response, std::string& error);
    bool publicProfile(const std::string& peerId, Json& card);
    bool meshIdentityPublic(Json& response, std::string& error);
    bool meshIdentitySign(const std::string& transcript, Json& response, std::string& error);
    bool meshIdentityNonce(Json& response, std::string& error);
    bool meshIdentityVerify(const std::string& peerId, const std::string& publicKey,
                            const std::string& transcript, const std::string& signature,
                            Json& response, std::string& error);
    bool meshGameTunnel(const std::string& peerId, uint16_t port, Json& response, std::string& error);
    bool publishChat(const std::string& command, const std::string& channel, const std::string& text);
    bool publishPresence(const std::string& channel, bool joined);
    Json infoJson() const;

private:
    void readLoop();
    void publishLoop();
    bool sendServer(const MasterService::LiveServer& server);
    bool sendMessage(const Json& message);
    bool fileCommand(Json message, Json& response, std::string& error, std::chrono::milliseconds timeout);
    void failPending(const std::string& reason);
    void handleLine(const std::string& line);

    struct PendingRequest;

    MasterService* master_ = nullptr;
    IrcHub* irc_ = nullptr;
#ifdef _WIN32
    void* childHandle_ = nullptr;
    void* readPipe_ = nullptr;
    void* writePipe_ = nullptr;
#else
    int childPid_ = -1;
    int socket_ = -1;
#endif
    std::atomic<bool> stopping_{false};
    std::atomic<uint64_t> nextRequestId_{0};
    std::thread reader_, publisher_;
    std::mutex socketMu_, waitMu_;
    std::mutex requestsMu_;
    std::map<std::string, std::shared_ptr<PendingRequest>> requests_;
    MeshAuthChallenges authChallenges_;
    mutable std::mutex infoMu_;
    std::string peerId_;
    std::vector<std::string> listenAddrs_;
    std::condition_variable waitCv_;
    bool ready_ = false;
    std::atomic<bool> childExited_{false};
};

}  // namespace won
