#include "won/won_mesh.h"

#include "won/won_json.h"
#include "won/won_irc.h"
#include "won/hash.h"

#include <cerrno>
#include <csignal>
#include <cstdio>
#include <cstring>
#include <ctime>
#ifdef _WIN32
#include "won/platform_process.h"
#else
#include <spawn.h>
#include <sys/socket.h>
#include <sys/wait.h>
#include <unistd.h>
#endif

#ifndef _WIN32
extern char** environ;
#endif

namespace won {
namespace {

constexpr int kAdvertisementTtlSeconds = 120;
constexpr size_t kMaxSidecarLine = 4 * 1024 * 1024;
constexpr size_t kMaxSidecarCommand = 16 * 1024;

const Json* field(const Json& value, const char* key) { return value.isObject() ? value.find(key) : nullptr; }

}  // namespace

struct MeshSidecar::PendingRequest {
    std::mutex mu;
    std::condition_variable cv;
    bool done = false;
    Json response;
};

bool MeshSidecar::start(const MeshSidecarConfig& config, MasterService& master, IrcHub& irc, std::string& error) {
    if (config.executable.empty()) return true;  // Disabled.
#ifdef _WIN32
    if (childHandle_) return true;
#else
    if (childPid_ > 0) return true;
#endif
    if (config.stateDir.empty()) {
        error = "mesh sidecar requires a persistent state directory";
        return false;
    }

#ifndef _WIN32
    int sockets[2];
    if (::socketpair(AF_UNIX, SOCK_STREAM, 0, sockets) != 0) {
        error = std::string("mesh sidecar socketpair: ") + strerror(errno);
        return false;
    }
#endif
    std::vector<std::string> args = {config.executable, "--state-dir", config.stateDir,
                                     "--listen", config.listen};
    for (const std::string& peer : config.bootstrapPeers) {
        args.push_back("--bootstrap");
        args.push_back(peer);
    }
#ifdef _WIN32
    SECURITY_ATTRIBUTES sa{sizeof(sa), nullptr, TRUE};
    HANDLE childIn = nullptr, parentIn = nullptr, parentOut = nullptr, childOut = nullptr;
    if (!CreatePipe(&childIn, &parentIn, &sa, 0) || !CreatePipe(&parentOut, &childOut, &sa, 0)) {
        if (childIn) CloseHandle(childIn);
        if (parentIn) CloseHandle(parentIn);
        if (parentOut) CloseHandle(parentOut);
        if (childOut) CloseHandle(childOut);
        error = "cannot create mesh sidecar pipes";
        return false;
    }
    SetHandleInformation(parentIn, HANDLE_FLAG_INHERIT, 0);
    SetHandleInformation(parentOut, HANDLE_FLAG_INHERIT, 0);
    HANDLE stderrHandle = nullptr;
    DuplicateHandle(GetCurrentProcess(), GetStdHandle(STD_ERROR_HANDLE), GetCurrentProcess(), &stderrHandle,
                    0, TRUE, DUPLICATE_SAME_ACCESS);
    if (!stderrHandle) {
        SECURITY_ATTRIBUTES inherit{sizeof(inherit), nullptr, TRUE};
        stderrHandle = CreateFileW(L"NUL", GENERIC_WRITE, FILE_SHARE_READ | FILE_SHARE_WRITE, &inherit, OPEN_EXISTING, 0, nullptr);
    }
    HANDLE child = startWindowsProcess(args, childIn, childOut, stderrHandle, CREATE_NO_WINDOW);
    CloseHandle(childIn); CloseHandle(childOut);
    if (stderrHandle && stderrHandle != INVALID_HANDLE_VALUE) CloseHandle(stderrHandle);
    if (!child) {
        CloseHandle(parentIn); CloseHandle(parentOut);
        error = "cannot start mesh sidecar";
        return false;
    }
    childHandle_ = child;
    writePipe_ = parentIn;
    readPipe_ = parentOut;
#else
    std::vector<char*> raw;
    raw.reserve(args.size() + 1);
    for (std::string& arg : args) raw.push_back(arg.data());
    raw.push_back(nullptr);

    posix_spawn_file_actions_t actions;
    int result = posix_spawn_file_actions_init(&actions);
    const bool actionsInitialized = result == 0;
    if (actionsInitialized) result = posix_spawn_file_actions_addclose(&actions, sockets[0]);
    if (result == 0) result = posix_spawn_file_actions_adddup2(&actions, sockets[1], STDIN_FILENO);
    if (result == 0) result = posix_spawn_file_actions_adddup2(&actions, sockets[1], STDOUT_FILENO);
    if (result == 0) result = posix_spawn_file_actions_addclose(&actions, sockets[1]);
    pid_t pid = -1;
    if (result == 0)
        result = posix_spawnp(&pid, config.executable.c_str(), &actions, nullptr, raw.data(), environ);
    if (actionsInitialized) {
        const int destroyResult = posix_spawn_file_actions_destroy(&actions);
        if (result == 0 && destroyResult != 0) result = destroyResult;
    }
    if (result != 0) {
        error = std::string("mesh sidecar spawn: ") + strerror(result);
        ::close(sockets[0]);
        ::close(sockets[1]);
        return false;
    }

    ::close(sockets[1]);
#endif
    master_ = config.discovery ? &master : nullptr;
    irc_ = config.community ? &irc : nullptr;
#ifndef _WIN32
    childPid_ = pid;
    socket_ = sockets[0];
#endif
    stopping_ = false;
    ready_ = false;
    childExited_ = false;
    reader_ = std::thread([this] { readLoop(); });
    {
        std::unique_lock<std::mutex> lock(waitMu_);
        if (!waitCv_.wait_for(lock, std::chrono::seconds(5), [this] { return ready_ || childExited_; }) || !ready_) {
            error = childExited_ ? "mesh sidecar exited during startup" : "mesh sidecar did not become ready within five seconds";
            lock.unlock();
            stop();
            return false;
        }
    }
    publisher_ = std::thread([this] { publishLoop(); });
    return true;
}

void MeshSidecar::stop() {
#ifdef _WIN32
    if (!childHandle_) return;
    stopping_ = true;
    waitCv_.notify_all();
    if (publisher_.joinable()) publisher_.join();
    {
        std::lock_guard<std::mutex> lock(socketMu_);
        if (writePipe_) { CloseHandle(writePipe_); writePipe_ = nullptr; }
    }
    if (WaitForSingleObject(childHandle_, 1500) == WAIT_TIMEOUT) {
        TerminateProcess(childHandle_, 1);
        WaitForSingleObject(childHandle_, INFINITE);
    }
    if (reader_.joinable()) reader_.join();
    if (readPipe_) { CloseHandle(readPipe_); readPipe_ = nullptr; }
    CloseHandle(childHandle_); childHandle_ = nullptr;
#else
    if (childPid_ <= 0) return;
    stopping_ = true;
    waitCv_.notify_all();
    if (publisher_.joinable()) publisher_.join();
    {
        std::lock_guard<std::mutex> lock(socketMu_);
        if (socket_ >= 0) ::shutdown(socket_, SHUT_WR);
    }
    if (reader_.joinable()) reader_.join();
    {
        std::lock_guard<std::mutex> lock(socketMu_);
        if (socket_ >= 0) {
            ::close(socket_);
            socket_ = -1;
        }
    }
    int status = 0;
    pid_t waited = waitpid(childPid_, &status, WNOHANG);
    if (waited == 0) {
        for (int i = 0; i < 20 && waited == 0; ++i) {
            std::this_thread::sleep_for(std::chrono::milliseconds(50));
            waited = waitpid(childPid_, &status, WNOHANG);
        }
    }
    if (waited == 0) {
        kill(childPid_, SIGTERM);
        waitpid(childPid_, &status, 0);
    }
    childPid_ = -1;
#endif
    master_ = nullptr;
    irc_ = nullptr;
}

bool MeshSidecar::shareFile(const std::string& path, Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "share_file");
    message.set("path", path);
    return fileCommand(std::move(message), response, error, std::chrono::minutes(10));
}

bool MeshSidecar::listFiles(Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "list_files");
    return fileCommand(std::move(message), response, error, std::chrono::seconds(10));
}

bool MeshSidecar::fetchFile(const std::string& owner, const std::string& hash, const std::string& destination,
                            Json& response, std::string& error, std::chrono::milliseconds timeout) {
    Json message = Json::object();
    message.set("op", "fetch_file");
    message.set("owner", owner);
    message.set("hash", hash);
    message.set("destination", destination);
    return fileCommand(std::move(message), response, error, timeout);
}

bool MeshSidecar::unshareFile(const std::string& hash, Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "unshare_file");
    message.set("hash", hash);
    return fileCommand(std::move(message), response, error, std::chrono::seconds(30));
}

bool MeshSidecar::meshAuthBegin(const std::string& serverPeerId, const std::string& certificate,
                                const std::string& clientNonce, Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "mesh_auth_client_begin");
    message.set("owner", serverPeerId);
    message.set("certificate", certificate);
    message.set("client_nonce", clientNonce);
    if (!fileCommand(std::move(message), response, error, std::chrono::seconds(35))) return false;
    const Json* type = field(response, "type");
    if (!type || !type->isString() || type->asString() != "mesh_auth_client_challenge") {
        error = "unexpected mesh authentication challenge response";
        return false;
    }
    const Json* detail = field(response, "error");
    if (detail && detail->isString() && !detail->asString().empty()) {
        error = detail->asString();
        return false;
    }
    return true;
}

bool MeshSidecar::meshAuthComplete(const std::string& challengeId, const std::string& proof,
                                   Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "mesh_auth_client_complete");
    message.set("challenge_id", challengeId);
    message.set("proof", proof);
    if (!fileCommand(std::move(message), response, error, std::chrono::seconds(35))) return false;
    const Json* type = field(response, "type");
    if (!type || !type->isString() || type->asString() != "mesh_auth_client_result") {
        error = "unexpected mesh authentication result";
        return false;
    }
    const Json* authenticated = field(response, "authenticated");
    if (!authenticated || authenticated->type() != Json::Type::Bool || !authenticated->asBool()) {
        const Json* detail = field(response, "error");
        error = detail && detail->isString() ? detail->asString() : "mesh authentication failed";
        return false;
    }
    return true;
}

bool MeshSidecar::publicProfile(const std::string& peerId, Json& card) {
    Json command = Json::object(), response;
    command.set("op", "mesh_public_profile");
    command.set("owner", peerId);
    std::string error;
    if (!fileCommand(std::move(command), response, error, std::chrono::seconds(3))) return false;
    const Json* type = field(response, "type");
    const Json* profile = field(response, "profile");
    if (!type || !type->isString() || type->asString() != "mesh_public_profile_result" ||
        !profile || !profile->isObject()) return false;
    const Json* peer = field(*profile, "peer_id");
    if (!peer || !peer->isString() || peer->asString() != peerId) return false;
    card = *profile;
    return true;
}

bool MeshSidecar::meshIdentityPublic(Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "mesh_identity_public");
    return fileCommand(std::move(message), response, error, std::chrono::seconds(10));
}

bool MeshSidecar::meshIdentitySign(const std::string& transcript, Json& response, std::string& error) {
    static const std::string prefix = "wonemu-game-connection-v1\n";
    if (transcript.size() <= prefix.size() || transcript.size() > 1024 ||
        transcript.compare(0, prefix.size(), prefix) != 0) {
        error = "identity signer accepts only bounded wonemu-game-connection-v1 transcripts";
        return false;
    }
    Json message = Json::object();
    message.set("op", "mesh_identity_sign");
    message.set("transcript", transcript);
    return fileCommand(std::move(message), response, error, std::chrono::seconds(10));
}

bool MeshSidecar::meshIdentityNonce(Json& response, std::string& error) {
    Json message = Json::object();
    message.set("op", "mesh_identity_nonce");
    return fileCommand(std::move(message), response, error, std::chrono::seconds(10));
}

bool MeshSidecar::meshIdentityVerify(const std::string& peerId, const std::string& publicKey,
                                    const std::string& transcript, const std::string& signature,
                                    Json& response, std::string& error) {
    static const std::string prefix = "wonemu-game-connection-v1\n";
    if (peerId.empty() || peerId.size() > 256 || publicKey.empty() || publicKey.size() > 256 ||
        signature.empty() || signature.size() > 256 || transcript.size() <= prefix.size() ||
        transcript.size() > 1024 || transcript.compare(0, prefix.size(), prefix) != 0) {
        error = "invalid versioned mesh identity proof";
        return false;
    }
    Json message = Json::object();
    message.set("op", "mesh_identity_verify");
    message.set("owner", peerId);
    message.set("public_key", publicKey);
    message.set("transcript", transcript);
    message.set("signature", signature);
    return fileCommand(std::move(message), response, error, std::chrono::seconds(10));
}

// A zero port closes the selected peer's local session.
bool MeshSidecar::meshGameTunnel(const std::string& peerId, uint16_t port, Json& response, std::string& error) {
    if (peerId.empty() || peerId.size() > 128 ||
        peerId.find_first_not_of("123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz") != std::string::npos) {
        error = "invalid game peer ID";
        return false;
    }
    Json message = Json::object();
    message.set("op", port ? "mesh_game_tunnel_open" : "mesh_game_tunnel_close");
    message.set("owner", peerId);
    if (port) message.set("game_port", int64_t(port));
    return fileCommand(std::move(message), response, error, std::chrono::seconds(10));
}

bool MeshSidecar::publishChat(const std::string& command, const std::string& channel, const std::string& text) {
    if (command != "PRIVMSG" && command != "NOTICE") return false;
    Json message = Json::object();
    message.set("op", "send_chat");
    message.set("command", command);
    message.set("channel", channel);
    message.set("text", text);
    return sendMessage(message);
}

bool MeshSidecar::publishPresence(const std::string& channel, bool joined) {
    if (channel.size() < 2 || channel[0] != '#') return false;
    Json message = Json::object();
    message.set("op", joined ? "join_chat" : "part_chat");
    message.set("channel", channel);
    return sendMessage(message);
}

Json MeshSidecar::infoJson() const {
    Json info = Json::object();
    std::lock_guard<std::mutex> lock(infoMu_);
    info.set("peer_id", peerId_);
    Json addresses = Json::array();
    for (const std::string& address : listenAddrs_) addresses.push(address);
    info.set("addresses", addresses);
    return info;
}

bool MeshSidecar::fileCommand(Json message, Json& response, std::string& error,
                              std::chrono::milliseconds timeout) {
    if (stopping_ || childExited_) {
        error = "mesh sidecar is not running";
        return false;
    }
    const std::string id = std::to_string(++nextRequestId_);
    message.set("request_id", id);
    auto pending = std::make_shared<PendingRequest>();
    {
        std::lock_guard<std::mutex> lock(requestsMu_);
        requests_.emplace(id, pending);
    }
    if (!sendMessage(message)) {
        std::lock_guard<std::mutex> lock(requestsMu_);
        requests_.erase(id);
        error = "could not write command to mesh sidecar";
        return false;
    }

    std::unique_lock<std::mutex> lock(pending->mu);
    if (!pending->cv.wait_for(lock, timeout, [&] { return pending->done; })) {
        lock.unlock();
        std::lock_guard<std::mutex> requestsLock(requestsMu_);
        requests_.erase(id);
        error = "mesh sidecar command timed out";
        return false;
    }
    response = pending->response;
    lock.unlock();
    {
        std::lock_guard<std::mutex> requestsLock(requestsMu_);
        requests_.erase(id);
    }
    const Json* type = field(response, "type");
    if (type && type->isString() && type->asString() == "error") {
        const Json* detail = field(response, "error");
        error = detail && detail->isString() ? detail->asString() : "mesh sidecar command failed";
        return false;
    }
    return true;
}

bool MeshSidecar::sendMessage(const Json& message) {
    const std::string line = message.dump() + "\n";
    if (line.size() > kMaxSidecarCommand) return false;
    std::lock_guard<std::mutex> lock(socketMu_);
#ifdef _WIN32
    if (!writePipe_ || stopping_) return false;
    size_t offset = 0;
    while (offset < line.size()) {
        DWORD n = 0;
        if (!WriteFile(writePipe_, line.data() + offset, static_cast<DWORD>(line.size() - offset), &n, nullptr) || !n)
            return false;
        offset += n;
    }
#else
    if (socket_ < 0 || stopping_) return false;
    size_t offset = 0;
    while (offset < line.size()) {
        const ssize_t n = ::send(socket_, line.data() + offset, line.size() - offset, MSG_NOSIGNAL);
        if (n < 0) {
            if (errno == EINTR) continue;
            return false;
        }
        offset += (size_t)n;
    }
#endif
    return true;
}

void MeshSidecar::failPending(const std::string& reason) {
    std::vector<std::shared_ptr<PendingRequest>> pending;
    {
        std::lock_guard<std::mutex> lock(requestsMu_);
        for (const auto& entry : requests_) pending.push_back(entry.second);
    }
    for (const auto& request : pending) {
        std::lock_guard<std::mutex> lock(request->mu);
        if (!request->done) {
            request->response = Json::object();
            request->response.set("type", "error");
            request->response.set("error", reason);
            request->done = true;
            request->cv.notify_all();
        }
    }
}

void MeshSidecar::readLoop() {
    std::string pending;
    char buffer[4096];
    while (!stopping_) {
#ifdef _WIN32
        DWORD n = 0;
        if (!ReadFile(readPipe_, buffer, sizeof buffer, &n, nullptr) || !n) break;
#else
        const ssize_t n = ::recv(socket_, buffer, sizeof buffer, 0);
        if (n == 0) break;
        if (n < 0) {
            if (errno == EINTR) continue;
            break;
        }
#endif
        pending.append(buffer, (size_t)n);
        if (pending.size() > kMaxSidecarLine && pending.find('\n') == std::string::npos) {
            pending.clear();
            continue;
        }
        size_t newline;
        while ((newline = pending.find('\n')) != std::string::npos) {
            std::string line = pending.substr(0, newline);
            pending.erase(0, newline + 1);
            if (line.size() <= kMaxSidecarLine) handleLine(line);
        }
    }
    {
        std::lock_guard<std::mutex> lock(waitMu_);
        childExited_ = true;
    }
    waitCv_.notify_all();
    failPending("mesh sidecar exited before replying");
    if (!stopping_) fprintf(stderr, "[wonemu] mesh sidecar exited; mesh server records will expire and chat/file relay stopped\n");
}

void MeshSidecar::publishLoop() {
    while (!stopping_) {
        if (master_) {
            for (const auto& server : master_->localLiveServers()) {
                if (stopping_) return;
                sendServer(server);
            }
        }
        std::unique_lock<std::mutex> lock(waitMu_);
        waitCv_.wait_for(lock, std::chrono::seconds(30), [this] { return stopping_.load(); });
    }
}

bool MeshSidecar::sendServer(const MasterService::LiveServer& server) {
    Json message = Json::object();
    message.set("op", "announce_server");
    Json value = Json::object();
    value.set("address", server.address.toString());
    value.set("game_type", server.info.gameType);
    value.set("mission_type", server.info.missionType);
    value.set("player_count", (int64_t)server.info.playerCount);
    value.set("max_players", (int64_t)server.info.maxPlayers);
    value.set("ttl_seconds", kAdvertisementTtlSeconds);
    value.set("lease_only", true);  // Refresh only while real master heartbeats remain live.
    message.set("server", value);
    return sendMessage(message);
}

void MeshSidecar::handleLine(const std::string& line) {
    Json value;
    try {
        value = Json::parse(line);
    } catch (const WonError&) {
        return;
    }
    const Json* type = field(value, "type");
    if (!type || !type->isString()) return;
    const Json* requestId = field(value, "request_id");
    if (requestId && requestId->isString()) {
        std::shared_ptr<PendingRequest> pending;
        {
            std::lock_guard<std::mutex> lock(requestsMu_);
            const auto found = requests_.find(requestId->asString());
            if (found != requests_.end()) pending = found->second;
        }
        if (pending) {
            std::lock_guard<std::mutex> lock(pending->mu);
            pending->response = std::move(value);
            pending->done = true;
            pending->cv.notify_all();
            return;
        }
    }
    if (type->asString() == "ready") {
        std::string peerId;
        std::vector<std::string> addresses;
        const Json* peer = field(value, "peer_id");
        if (peer && peer->isString()) peerId = peer->asString();
        const Json* addrs = field(value, "addrs");
        if (addrs && addrs->isArray()) {
            for (const Json& address : addrs->items())
                if (address.isString()) addresses.push_back(address.asString());
        }
        {
            std::lock_guard<std::mutex> lock(infoMu_);
            peerId_ = std::move(peerId);
            listenAddrs_ = std::move(addresses);
        }
        std::lock_guard<std::mutex> lock(waitMu_);
        ready_ = true;
        waitCv_.notify_all();
        return;
    }
    if (type->asString() == "error") {
        const Json* detail = field(value, "error");
        if (detail && detail->isString()) fprintf(stderr, "[wonemu] mesh sidecar: %s\n", detail->asString().c_str());
        return;
    }
    if (type->asString() == "chat_message") {
        const Json* owner = field(value, "owner");
        const Json* command = field(value, "command");
        const Json* channel = field(value, "channel");
        const Json* text = field(value, "text");
        if (!owner || !owner->isString() || owner->asString().size() > 256 ||
            !command || !command->isString() ||
            !channel || !channel->isString() || channel->asString().size() > 64 ||
            !text || !text->isString() || text->asString().size() > 400 ||
            text->asString().find_first_of("\r\n\0", 0, 3) != std::string::npos)
            return;
        if (irc_) irc_->meshMessage(owner->asString(), command->asString(), channel->asString(), text->asString());
        return;
    }
    if (type->asString() == "chat_presence") {
        const Json* owner = field(value, "owner");
        const Json* channel = field(value, "channel");
        const Json* online = field(value, "online");
        if (!owner || !owner->isString() || owner->asString().empty() || owner->asString().size() > 256 ||
            !channel || !channel->isString() || channel->asString().size() < 2 || channel->asString().size() > 64 ||
            !online || online->type() != Json::Type::Bool || channel->asString()[0] != '#') return;
        if (irc_) irc_->meshPresence(owner->asString(), channel->asString(), online->asBool());
        return;
    }
    if (type->asString() == "mesh_auth_begin_request") {
        const Json* owner = field(value, "owner");
        const Json* clientNonce = field(value, "client_nonce");
        const Json* certificate = field(value, "certificate");
        Json response = Json::object();
        response.set("op", "mesh_auth_begin_result");
        if (requestId && requestId->isString()) response.set("request_id", requestId->asString());
        try {
            if (!owner || !owner->isString() || !clientNonce || !clientNonce->isString() ||
                !certificate || !certificate->isString())
                throw WonError("malformed mesh authentication request");
            std::string serverPeerId;
            {
                std::lock_guard<std::mutex> lock(infoMu_);
                serverPeerId = peerId_;
            }
            const MeshAuthChallenge challenge = authChallenges_.begin(owner->asString(), serverPeerId,
                                                                        clientNonce->asString(), certificate->asString());
            response.set("challenge_id", challenge.id);
            response.set("server_peer_id", challenge.serverPeerId);
            response.set("server_nonce", challenge.serverNonce);
            response.set("ciphertext", challenge.ciphertextHex);
            response.set("username", challenge.username);
            response.set("guid", std::to_string(challenge.guid));
        } catch (const std::exception& error) {
            response.set("error", error.what());
        }
        sendMessage(response);
        return;
    }
    if (type->asString() == "mesh_auth_complete_request") {
        const Json* owner = field(value, "owner");
        const Json* challengeId = field(value, "challenge_id");
        const Json* proof = field(value, "response");
        Json response = Json::object();
        response.set("op", "mesh_auth_complete_result");
        if (requestId && requestId->isString()) response.set("request_id", requestId->asString());
        if (!owner || !owner->isString() || !challengeId || !challengeId->isString() ||
            !proof || !proof->isString()) {
            response.set("error", "malformed mesh authentication response");
        } else {
            AccountCertificate identity;
            if (authChallenges_.complete(owner->asString(), challengeId->asString(), proof->asString(), identity)) {
                response.set("authenticated", true);
                response.set("username", identity.username);
                response.set("guid", std::to_string(identity.guid));
                response.set("fingerprint", hexEncode(sha256(toBytes(identity.wireText))));
            } else {
                response.set("error", "identity proof failed or expired");
            }
        }
        sendMessage(response);
        return;
    }
    if (type->asString() != "server_advertisement") return;
    const Json* ad = field(value, "server");
    if (!ad) return;
    const Json* addressField = field(*ad, "address");
    const Json* gameField = field(*ad, "game_type");
    const Json* missionField = field(*ad, "mission_type");
    const Json* playersField = field(*ad, "player_count");
    const Json* maxPlayersField = field(*ad, "max_players");
    const Json* expiresField = field(*ad, "expires_at");
    if (!addressField || !addressField->isString() || !expiresField || expiresField->type() != Json::Type::Number) return;
    if ((gameField && gameField->isString() && gameField->asString().size() > 128) ||
        (missionField && missionField->isString() && missionField->asString().size() > 128)) return;

    ServerAddress address;
    if (!ServerAddress::parse(addressField->asString(), address)) return;
    GameInfo info;
    if (gameField && gameField->isString()) info.gameType = gameField->asString();
    if (missionField && missionField->isString()) info.missionType = missionField->asString();
    if (playersField && playersField->type() == Json::Type::Number && playersField->asInt() >= 0 && playersField->asInt() <= 255)
        info.playerCount = (uint32_t)playersField->asInt();
    if (maxPlayersField && maxPlayersField->type() == Json::Type::Number && maxPlayersField->asInt() >= 0 && maxPlayersField->asInt() <= 255)
        info.maxPlayers = (uint32_t)maxPlayersField->asInt();
    const int64_t now = (int64_t)time(nullptr);
    const int64_t ttl = expiresField->asInt() - now;
    if (ttl <= 0 || ttl > 600 || info.playerCount > info.maxPlayers) return;
    const Json* ownerField = field(*ad, "owner");
    if (!ownerField || !ownerField->isString() || ownerField->asString().empty()) return;
    if (master_) master_->upsertMeshServer(address, info, (int)ttl, ownerField->asString());
}

}  // namespace won
