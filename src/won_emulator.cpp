#include "won/platform_file.h"
#include "won/platform_socket.h"
#include "won/won_emulator.h"

#include "won/hash.h"
#include "won/tribesnext.h"
#include "won/won_json.h"
#include "won/won_dbproxy.h"
#include "won/won_irc.h"

#include <algorithm>

namespace won {

static std::string sha256Hex(const std::string& text) { return hexEncode(sha256(toBytes(text))); }

static std::string meshTicketName(int port) {
    return "mesh-login-" + std::to_string(port) + ".json";
}

// The ticket is an owner-only bridge to the stock local login form. It is
// never published on the mesh or returned by WON's TCP control endpoint.
static bool writeMeshTicket(const std::string& directory, const std::string& name, const Json& data) {
    if (directory.empty()) return false;
#ifdef _WIN32
    return writePrivateFile(directory + "/" + name, data.dump() + "\n");
#else
    int root = open(directory.c_str(), O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    if (root < 0) return false;
    struct stat info {};
    if (fstat(root, &info) || info.st_uid != geteuid() || (info.st_mode & 0022)) {
        close(root);
        return false;
    }
    const std::string tmp = ".mesh-login-" + hexEncode(randomBytes(8));
    int fd = openat(root, tmp.c_str(), O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0600);
    if (fd < 0) {
        close(root);
        return false;
    }
    const std::string raw = data.dump() + "\n";
    const bool written = write(fd, raw.data(), raw.size()) == static_cast<decltype(write(fd, raw.data(), raw.size()))>(raw.size());
    const bool closed = close(fd) == 0;
    const bool ok = written && closed && renameat(root, tmp.c_str(), root, name.c_str()) == 0;
    if (!ok) unlinkat(root, tmp.c_str(), 0);
    close(root);
    return ok;
#endif
}

static std::string lowerAscii(std::string s);

static bool isMeshLoginAlias(const std::string& username) {
    std::string lower = lowerAscii(username);
    return lower.size() == 16 && lower.rfind("mesh", 0) == 0 &&
           lower.find_first_not_of("0123456789abcdef", 4) == std::string::npos;
}

static std::string makeMeshLoginSecret() {
    // The stock login box accepts at most 16 characters (80 random bits).
    static constexpr char alphabet[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
    std::string out;
    for (uint8_t byte : randomBytes(16)) out += alphabet[byte & 31];
    return out;
}

// The address the directory hands out: the configured one, else the bind address, else (when
// listening on every interface) the address that routes outward.
static std::string resolveAdvertise(const std::string& bind, const std::string& advertise) {
    if (!ensureSockets()) throw WonError("socket initialization failed");
    auto resolve = [](const std::string& host) {
        in_addr a{};
        if (inet_pton(AF_INET, host.c_str(), &a) == 1) return host;
        addrinfo hints{};
        hints.ai_family = AF_INET;
        addrinfo* res = nullptr;
        if (getaddrinfo(host.c_str(), nullptr, &hints, &res) != 0 || !res) throw WonError("cannot resolve " + host);
        char buf[INET_ADDRSTRLEN];
        inet_ntop(AF_INET, &((sockaddr_in*)res->ai_addr)->sin_addr, buf, sizeof buf);
        freeaddrinfo(res);
        return std::string(buf);
    };
    if (!advertise.empty()) return resolve(advertise);
    if (bind.empty() || bind == "0.0.0.0") {
        Socket fd = ::socket(AF_INET, SOCK_DGRAM, 0);
        std::string out = "127.0.0.1";
        if (fd >= 0) {
            sockaddr_in probe{};
            probe.sin_family = AF_INET;
            probe.sin_port = htons(9);
            inet_pton(AF_INET, "192.0.2.1", &probe.sin_addr);
            if (::connect(fd, (sockaddr*)&probe, sizeof probe) == 0) {
                sockaddr_in me{};
                SocketLength len = sizeof me;
                char buf[INET_ADDRSTRLEN];
                if (getsockname(fd, (sockaddr*)&me, &len) == 0) out = inet_ntop(AF_INET, &me.sin_addr, buf, sizeof buf);
            }
            closeSocket(fd);
        }
        return out;
    }
    return resolve(bind);
}

Emulator::Emulator(EmulatorConfig config) : config_(std::move(config)) {
    std::string db = config_.communityDb;
    if (db.empty()) db = config_.stateDir.empty() ? std::string(":memory:") : config_.stateDir + "/community.sqlite3";
    community_ = std::make_shared<CommunityStore>(db);
    community_->setPasswordIterations(config_.passwordIterations, config_.minVerifyIterations);
    irc_ = std::make_shared<IrcHub>();
    recoverySecret_ = randomBytes(32);
    robot_ = std::make_shared<RobotClient>(config_.robotBaseUrl, config_.robotTransport);
    // The backends: as given, or derived from the master sources with the default auth and IRC.
    backends_ = config_.backends.empty()
                    ? backendsFromMasterSources(parseMasterSources(config_.masterSources, config_.tribesnextMasterUrl),
                                                config_.tribesnextMasterUrl)
                    : config_.backends;
    if (config_.backends.empty() && config_.autoBackends) {
        // Only the native accounts unless a TribesNext store is configured.
        if (config_.tribesnextStoreDirs.empty()) backends_.erase(backends_.begin());
    }
}

void Emulator::requestStop() {
    {
        std::lock_guard<std::mutex> lock(stopMu_);
        stop_ = true;
    }
    stopCv_.notify_all();
}

void Emulator::waitForStop() {
    std::unique_lock<std::mutex> lock(stopMu_);
    stopCv_.wait(lock, [this] { return stop_; });
}

std::string Emulator::identityJson() const {
    Json j = Json::object();
    j.set("identity", "T2LAUNCH-WONEMU/1");
    Json ports = Json::object();
    // Read from the listeners, which know their port as soon as they bind (this can be asked
    // while start() is still finishing).
    ports.set("directory", directoryServer_.port());
    ports.set("auth", authServer_.port());
    ports.set("dbproxy", dbproxyServer_.port());
    ports.set("irc", ircServer_.port());
    ports.set("master", master_.port());
    j.set("ports", ports);
    j.set("empty_directory", config_.emptyDirectory);
    j.set("pid", (int64_t)processId());
    j.set("stage", "directory + local-account Auth1 + IRC auth + SQLite community DB + Torque/TribesNext master proxy");
    j.set("implementation_sha256", config_.implementation);
    j.set("backends", formatBackends(backends_));
    j.set("bind_address", config_.bind);
    j.set("advertise_address", advertise_);
    j.set("refresh_tribesnext", config_.refreshTribesnext);
    j.set("account_creation", config_.accountCreation);
    std::vector<std::string> editors;
    for (const std::string& e : config_.motdEditors) editors.push_back(e);
    std::sort(editors.begin(), editors.end());
    std::string joined;
    for (const std::string& e : editors) joined += (joined.empty() ? "" : ",") + e;
    j.set("motd_editors", joined);
    j.set("verifier_sha256", hexEncode(sha256(publicKeyDer(keys_.root))));
    j.set("auth_key_sha256", hexEncode(sha256(publicKeyDer(keys_.auth))));
    j.set("private_store_path_sha256",
          config_.tribesnextStoreDirs.empty() ? Json() : Json(sha256Hex(config_.tribesnextStoreDirs[0] + "/private.store")));
    j.set("community_db_path_sha256", sha256Hex(communityDbPath_));
    j.set("mesh_sidecar", config_.meshSidecar);
    j.set("mesh_listen", config_.meshListen);
    Json meshBootstrap = Json::array();
    for (const std::string& peer : config_.meshBootstrapPeers) meshBootstrap.push(peer);
    j.set("mesh_bootstrap", meshBootstrap);
    j.set("mesh_node", mesh_.infoJson());
    return j.dump();
}

void Emulator::start() {
    if (running_) return;
    if (config_.stateDir.empty()) {
        keys_ = Keys{makeKey(config_.rootGroup ? *config_.rootGroup : localAuthGroup()), makeKey(localAuthGroup())};
    } else {
        ProvisionOptions opt;
        opt.nativeAuthProfile = config_.nativeAuthProfile;
        opt.rootGroup = config_.rootGroup;
        keys_ = provisionKeys(config_.stateDir, opt);
    }
    if (!config_.stateDir.empty()) log_.open(config_.stateDir + "/traffic.jsonl");
    communityDbPath_ = config_.communityDb.empty() ? (config_.stateDir.empty() ? ":memory:" : config_.stateDir + "/community.sqlite3")
                                                    : config_.communityDb;
    advertise_ = resolveAdvertise(config_.bind, config_.advertise);
    // The DBProxy key is per process and certified by the auth key when a peer asks.
    dbproxyKey_ = makeKey({keys_.auth.p, keys_.auth.q, keys_.auth.g});
    // The account backends the list names, in priority order.
    if (config_.autoBackends) {
        for (const std::string& kind : authOrder(backends_)) {
            if (kind == "tribesnext" && !config_.tribesnextStoreDirs.empty())
                addBackend(std::make_shared<TribesNextAccounts>(config_.tribesnextStoreDirs));
            else if (kind == "native") {
                auto native = std::make_shared<NativeAccounts>(community_);
                native->setAutoEnroll(config_.autoEnroll);
                addBackend(native);
            }
        }
    }
    auto bindPort = [&](int index) {
        if (config_.ports[index] >= 0) return config_.ports[index];
        return config_.basePort ? config_.basePort + index : 0;
    };
    std::vector<MasterSource> sources = backendsMasterSources(backends_);
    bool hasMeshSource = false;
    bool explicitMesh = false;
    for (const auto& backend : backends_) {
        if (backend.kind != "mesh") continue;
        explicitMesh = true;
        meshAuthEnabled_ = meshAuthEnabled_ || backend.auth.enabled;
        hasMeshSource = hasMeshSource || backend.master.enabled;
        explicitMeshCommunity_ = explicitMeshCommunity_ || backend.irc.enabled;
    }
    if ((meshAuthEnabled_ || hasMeshSource || explicitMeshCommunity_) && config_.meshSidecar.empty())
        throw WonError("Mesh backend requires a won-mesh executable (--mesh-sidecar)");
    // Command-line launches that predate service-specific rows retain their
    // discovery and chat behavior. Explicit rows select services independently.
    if (!explicitMesh && !config_.meshSidecar.empty()) {
        hasMeshSource = true;
        sources.push_back({MasterSource::Kind::Mesh, ""});
    }
    meshCommunityEnabled_ = explicitMeshCommunity_ || (!explicitMesh && !config_.meshSidecar.empty());
    master_.setLog(&log_);
    master_.setSources(std::move(sources));
    // The five services in start order (auth, master, dbproxy, irc, directory).
    // Every frame of the auth and DBProxy connections is logged as size + SHA-256, never as bytes.
    auto framed = [this](const char* service, void (*handler)(Emulator&, FrameSocket&, const std::string&)) {
        return [this, service, handler](FrameSocket& s, const std::string& ip, int) {
            const uint64_t connection = nextConnectionId();
            auto serviceEvent = [this, service, connection](const char* name, Json ev = Json::object()) {
                ev.set("service", service);
                ev.set("connection", (int64_t)connection);
                log_.event(name, ev);
            };
            Json peer = Json::object();
            peer.set("peer", ip);
            serviceEvent("connected", peer);
            s.tap = [this, serviceEvent](bool sent, const Bytes& payload) {
                serviceEvent(sent ? "sent" : "received", frameDigest(payload));
            };
            try {
                handler(*this, s, ip);
            } catch (const WonError& ex) {
                Json err = Json::object();
                err.set("error", ex.what());
                serviceEvent("connection_error", err);
                throw;
            }
            serviceEvent("disconnected");
        };
    };
    if (!authServer_.start(config_.bind, bindPort(1), framed("auth", handleAuthConnection)))
        throw WonError("auth: " + authServer_.error());
    ports_.auth = authServer_.port();
    if (!master_.start(config_.bind, bindPort(4))) {
        authServer_.stop();
        throw WonError("master: " + master_.error());
    }
    ports_.master = master_.port();
    auto fail = [&](const std::string& what, const std::string& error) {
        irc_->setMeshPublisher({});
        irc_->setMeshPresencePublisher({});
        mesh_.stop();
        authServer_.stop();
        master_.stop();
        dbproxyServer_.stop();
        ircServer_.stop();
        throw WonError(what + ": " + error);
    };
    if (!config_.meshSidecar.empty() && !config_.identityProbe) {
        MeshSidecarConfig meshConfig;
        meshConfig.executable = config_.meshSidecar;
        meshConfig.stateDir = config_.stateDir + "/mesh";
        meshConfig.listen = config_.meshListen;
        meshConfig.bootstrapPeers = config_.meshBootstrapPeers;
        meshConfig.discovery = hasMeshSource;
        meshConfig.community = meshCommunityEnabled_;
        std::string meshError;
        if (!mesh_.start(meshConfig, master_, *irc_, meshError)) fail("mesh", meshError);
        if (meshCommunityEnabled_) {
            irc_->setMeshPublisher([this](const std::string& command, const std::string& channel, const std::string& text) {
                mesh_.publishChat(command, channel, text);
            });
            irc_->setMeshPresencePublisher([this](const std::string& channel, bool joined) {
                mesh_.publishPresence(channel, joined);
            });
        }
        if (meshAuthEnabled_) {
            Json response;
            if (!mesh_.meshIdentityPublic(response, meshError)) fail("mesh auth", meshError);
            const Json* peer = response.find("peer_id");
            if (!peer || !peer->isString() || peer->asString().empty())
                fail("mesh auth", "won-mesh did not return its public peer ID");
            const auto fullHash = sha256Hex(peer->asString());
            std::lock_guard<std::mutex> lock(mu_);
            meshPeerId_ = peer->asString();
            // Retail normalizes punctuation before sending an Auth1 name.
            meshAlias_ = "mesh" + fullHash.substr(0, 12);
            meshAccountKey_ = "mesh:" + fullHash;
            meshSecret_ = makeMeshLoginSecret();
        }
    }
    if (!dbproxyServer_.start(config_.bind, bindPort(2), framed("dbproxy", handleDbproxyConnection)))
        fail("dbproxy", dbproxyServer_.error());
    ports_.dbproxy = dbproxyServer_.port();
    if (!ircServer_.start(config_.bind, bindPort(3), [this](FrameSocket& s, const std::string& ip, int) {
            handleIrcConnection(*this, s, ip);
        }))
        fail("irc", ircServer_.error());
    ports_.irc = ircServer_.port();
    records_ = config_.emptyDirectory ? DirectoryRecords{{"/TitanServers/Auth", {}}, {"/TitanServers/DBProxy", {}}, {"/Tribes2", {}}}
                                      : directoryRecords(ports_, advertise_);
    if (!directoryServer_.start(config_.bind, bindPort(0), [this](FrameSocket& s, const std::string& ip, int) {
            const std::string identity = "T2LAUNCH-WONEMU/1";
            Bytes payload;
            while (s.recvFrame(payload)) {
                const std::string text = toString(payload);
                // Launcher health checks and STOP identify this service; this machine only.
                if (text.rfind(identity, 0) == 0) {
                    if (!s.fromThisMachine()) {
                        log_.event("control_refused");
                        return;
                    }
                    if (text == identity) {
                        s.sendFrame(toBytes(identityJson()));
                        continue;
                    }
                    if (text == identity + " STOP") {
                        s.sendFrame(toBytes(identity + " STOPPING"));
                        requestStop();
                        return;
                    }
                    if (text == identity + " MESH_SERVERS") {
                        s.sendFrame(toBytes(meshServerListJson().dump()));
                        continue;
                    }
                    if (text == identity + " MESH_SERVER_OWNER") {
                        Bytes addressFrame;
                        ServerAddress address;
                        if (!s.recvFrame(addressFrame) || addressFrame.size() > 21 ||
                            !ServerAddress::parse(toString(addressFrame), address)) {
                            s.sendFrame(toBytes("ERR\tinvalid server address"));
                            continue;
                        }
                        const auto owners = master_.meshOwners(address);
                        if (owners.empty()) s.sendFrame(toBytes("NONE"));
                        else if (owners.size() != 1) s.sendFrame(toBytes("AMBIGUOUS"));
                        else s.sendFrame(toBytes("OK\t" + owners.front()));
                        continue;
                    }
                    if (text == identity + " MESH_PUBLIC_PROFILE") {
                        // Only the local desktop's lookup panel may use this bridge.
                        if (ip != "127.0.0.1" && ip != "::1") return;
                        Bytes peerFrame;
                        if (!s.recvFrame(peerFrame)) return;
                        Json result = Json::object(), card;
                        const std::string peerId = toString(peerFrame);
                        if (peerId.size() != 52 || peerId.compare(0, 8, "12D3KooW") != 0 ||
                            peerId.find_first_not_of("123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz")
                                != std::string::npos) {
                            result.set("status", "invalid");
                        } else if (!explicitMeshCommunity_) {
                            result.set("status", "disabled");
                        } else if (!meshPublicProfile(peerId, card)) {
                            result.set("status", "unavailable");
                        } else {
                            result.set("status", "ok");
                            result.set("card", card);
                        }
                        s.sendFrame(toBytes(result.dump()));
                        continue;
                    }
                    if (text == identity + " MESH_IDENTITY_PUBLIC") {
                        Json response = Json::object();
                        std::string error;
                        if (meshIdentityPublic(response, error)) {
                            const Json* peer = response.find("peer_id");
                            const Json* key = response.find("public_key");
                            if (peer && key && peer->isString() && key->isString()) {
                                s.sendFrame(toBytes(peer->asString() + "\t" + key->asString()));
                                continue;
                            }
                            error = "mesh sidecar returned an incomplete public identity";
                        }
                        s.sendFrame(toBytes("ERR\t" + error));
                        continue;
                    }
                    if (text == identity + " MESH_IDENTITY_SIGN") {
                        Bytes transcriptFrame;
                        Json response = Json::object();
                        std::string error;
                        if (!s.recvFrame(transcriptFrame)) {
                            error = "incomplete identity signing request";
                        } else if (meshIdentitySign(toString(transcriptFrame), response, error)) {
                            const Json* peer = response.find("peer_id");
                            const Json* signature = response.find("signature");
                            if (peer && signature && peer->isString() && signature->isString()) {
                                s.sendFrame(toBytes(peer->asString() + "\t" + signature->asString()));
                                continue;
                            }
                            error = "mesh sidecar returned an incomplete signature";
                        }
                        s.sendFrame(toBytes("ERR\t" + error));
                        continue;
                    }
                    if (text == identity + " MESH_GAME_TUNNEL_OPEN" || text == identity + " MESH_GAME_TUNNEL_CLOSE") {
                        const bool open = text == identity + " MESH_GAME_TUNNEL_OPEN";
                        Bytes peerFrame, portFrame;
                        Json response = Json::object();
                        std::string error;
                        unsigned port = 0;
                        if (!s.recvFrame(peerFrame) || (open && !s.recvFrame(portFrame))) {
                            error = "incomplete game tunnel request";
                        } else {
                            const std::string digits = toString(portFrame);
                            if (open && (digits.empty() || digits.size() > 5 ||
                                         digits.find_first_not_of("0123456789") != std::string::npos)) {
                                error = "invalid game UDP port";
                            } else {
                                for (const char digit : digits) port = port * 10 + unsigned(digit - '0');
                                if (open && (port < 1 || port > 65535)) error = "invalid game UDP port";
                            }
                        }
                        if (error.empty() && meshGameTunnel(toString(peerFrame), uint16_t(port), response, error)) {
                            if (!open) {
                                s.sendFrame(toBytes("1"));
                                continue;
                            }
                            const Json* address = response.find("address");
                            const Json* route = response.find("game_route");
                            if (address && route && address->isString() && route->isString()) {
                                s.sendFrame(toBytes(address->asString() + "\t" + route->asString()));
                                continue;
                            }
                            error = "mesh sidecar returned an incomplete game tunnel response";
                        }
                        s.sendFrame(toBytes("ERR\t" + error));
                        continue;
                    }
                    if (text == identity + " MESH_IDENTITY_NONCE") {
                        Json response = Json::object();
                        std::string error;
                        if (meshIdentityNonce(response, error)) {
                            const Json* nonce = response.find("nonce");
                            if (nonce && nonce->isString()) {
                                s.sendFrame(toBytes(nonce->asString()));
                                continue;
                            }
                            error = "mesh sidecar returned an invalid nonce";
                        }
                        s.sendFrame(toBytes("ERR\t" + error));
                        continue;
                    }
                    if (text == identity + " MESH_IDENTITY_VERIFY") {
                        Bytes peerFrame, keyFrame, transcriptFrame, signatureFrame;
                        Json response = Json::object();
                        std::string error;
                        if (!s.recvFrame(peerFrame) || !s.recvFrame(keyFrame) || !s.recvFrame(transcriptFrame) ||
                            !s.recvFrame(signatureFrame)) {
                            error = "incomplete identity verification request";
                        } else if (meshIdentityVerify(toString(peerFrame), toString(keyFrame), toString(transcriptFrame),
                                                       toString(signatureFrame), response, error)) {
                            const Json* verified = response.find("verified");
                            s.sendFrame(toBytes(verified && verified->type() == Json::Type::Bool && verified->asBool() ? "1" : "0"));
                            continue;
                        }
                        s.sendFrame(toBytes("ERR\t" + error));
                        continue;
                    }
                    if (text == identity + " MESH_AUTH_BEGIN") {
                        Bytes peerFrame, certificateFrame, nonceFrame;
                        Json response = Json::object();
                        if (!s.recvFrame(peerFrame) || !s.recvFrame(certificateFrame) || !s.recvFrame(nonceFrame)) {
                            response.set("error", "incomplete mesh authentication request");
                        } else {
                            std::string error;
                            if (!meshAuthBegin(toString(peerFrame), toString(certificateFrame), toString(nonceFrame), response, error))
                                response.set("error", error);
                        }
                        if (!response.find("error")) {
                            const Json* challenge = response.find("challenge_id");
                            const Json* peer = response.find("server_peer_id");
                            const Json* nonce = response.find("server_nonce");
                            const Json* cipher = response.find("ciphertext");
                            if (challenge && peer && nonce && cipher && challenge->isString() && peer->isString() &&
                                nonce->isString() && cipher->isString()) {
                                s.sendFrame(toBytes(challenge->asString() + "\t" + peer->asString() + "\t" +
                                                    nonce->asString() + "\t" + cipher->asString()));
                                continue;
                            }
                            response.set("error", "mesh sidecar returned an incomplete challenge");
                        }
                        const Json* detail = response.find("error");
                        s.sendFrame(toBytes("ERR\t" + (detail && detail->isString() ? detail->asString() : "mesh auth failed")));
                        continue;
                    }
                    if (text == identity + " MESH_AUTH_COMPLETE") {
                        Bytes challengeFrame, proofFrame;
                        Json response = Json::object();
                        if (!s.recvFrame(challengeFrame) || !s.recvFrame(proofFrame)) {
                            response.set("error", "incomplete mesh authentication response");
                        } else {
                            std::string error;
                            if (!meshAuthComplete(toString(challengeFrame), toString(proofFrame), response, error))
                                response.set("error", error);
                        }
                        const Json* auth = response.find("authenticated");
                        if (auth && auth->type() == Json::Type::Bool && auth->asBool()) {
                            const Json* username = response.find("username");
                            const Json* guid = response.find("guid");
                            const Json* fingerprint = response.find("fingerprint");
                            if (username && guid && fingerprint && username->isString() && guid->isString() && fingerprint->isString()) {
                                s.sendFrame(toBytes(username->asString() + "\t" + guid->asString() + "\t" + fingerprint->asString()));
                                continue;
                            }
                            response.set("error", "mesh sidecar returned an incomplete identity");
                        }
                        const Json* detail = response.find("error");
                        s.sendFrame(toBytes("ERR\t" + (detail && detail->isString() ? detail->asString() : "mesh auth failed")));
                        continue;
                    }
                }
                GetDirRequest q = decodeGetDir(payload);
                Json ev = Json::object();
                ev.set("path", q.path);
                ev.set("flags", (int64_t)q.flags);
                ev.set("peer", ip);
                log_.event("getdir", ev);
                s.sendAll(getDirResponse(q, records_));
            }
        })) {
        fail("directory", directoryServer_.error());
    }
    ports_.directory = directoryServer_.port();
    running_ = true;
    if (meshAuthEnabled_ && !config_.identityProbe) {
        Json ticket = Json::object();
        {
            std::lock_guard<std::mutex> lock(mu_);
            ticket.set("username", meshAlias_);
            ticket.set("password", meshSecret_);
            ticket.set("peer_id", meshPeerId_);
        }
        ticket.set("pid", (int64_t)processId());
        const auto name = meshTicketName(ports_.directory);
        if (!writeMeshTicket(config_.stateDir, name, ticket)) {
            stop();
            throw WonError("mesh auth: cannot write a private local login file");
        }
        meshLoginFile_ = config_.stateDir + "/" + name;
    }
}

void Emulator::stop() {
    if (!running_) return;
    irc_->setMeshPublisher({});
    irc_->setMeshPresencePublisher({});
    mesh_.stop();
    directoryServer_.stop();
    ircServer_.stop();
    dbproxyServer_.stop();
    authServer_.stop();
    master_.stop();
    if (!meshLoginFile_.empty()) {
        std::error_code ignored;
        std::filesystem::remove(meshLoginFile_, ignored);
        meshLoginFile_.clear();
    }
    {
        std::lock_guard<std::mutex> lock(mu_);
        meshSecret_.clear();
        meshPeerId_.clear();
        meshAlias_.clear();
        meshAccountKey_.clear();
    }
    running_ = false;
}

DsaKey Emulator::rootPublic() const {
    DsaKey k = keys_.root;
    k.x = BigInt();
    return k;
}

void Emulator::addBackend(std::shared_ptr<AccountBackend> backend) {
    std::lock_guard<std::mutex> lock(mu_);
    accountBackends_.push_back(std::move(backend));
}

void Emulator::logResult(const char* event, const char* result) {
    Json ev = Json::object();
    ev.set("result", result);
    log_.event(event, ev);
}

AuthResult Emulator::authenticate(const std::string& username, const std::string& password,
                                  bool fromThisMachine) {
    if (lowerAscii(username).rfind("mesh:", 0) == 0) return {};
    std::vector<std::shared_ptr<AccountBackend>> backends;
    {
        std::lock_guard<std::mutex> lock(mu_);
        if (isMeshLoginAlias(username)) {
            AuthResult result;
            result.provider = "mesh";
            result.outcome = AuthOutcome::Invalid;
            // Mesh credentials belong only to this local service, and must
            // never fall through to Native enrollment or TribesNext recovery.
            if (!meshAuthEnabled_ || !fromThisMachine || meshAlias_ != lowerAscii(username) ||
                meshSecret_.size() != 16 || password.size() != 16) return result;
            unsigned difference = 0;
            for (size_t i = 0; i < meshSecret_.size(); ++i)
                difference |= (unsigned char)meshSecret_[i] ^ (unsigned char)password[i];
            if (difference) return result;
            result.outcome = AuthOutcome::Valid;
            result.canonicalName = meshAlias_;
            result.meshPeerId = meshPeerId_;
            result.meshAccountKey = meshAccountKey_;
            result.userId = localAuthUserId(meshAccountKey_);
            return result;
        }
        backends = accountBackends_;
    }
    AuthResult best;
    for (const auto& b : backends) {
        AuthResult r = b->authenticate(username, password, fromThisMachine);
        const bool tribesnext = std::string(b->kind()) == "tribesnext";
        // An account not installed here is fetched from TribesNext with the name and password, then checked like any other.
        bool recovered = false;
        if (tribesnext && r.outcome == AuthOutcome::AccountMissing && fromThisMachine && config_.refreshTribesnext) {
            recovered = recoverTribesnextAccount(username, password) == "refreshed";
            if (recovered) r = b->authenticate(username, password, fromThisMachine);
        }
        if (r.outcome == AuthOutcome::Valid) {
            if (tribesnext && !recovered && fromThisMachine && config_.refreshTribesnext)
                refreshTribesnextAccount(username, password);  // best effort; the login already succeeded
            return r;
        }
        // Report the most specific failure: a known account beats a missing one.
        if (best.outcome == AuthOutcome::AccountMissing || r.outcome == AuthOutcome::Invalid) best = r;
    }
    return best;
}

std::string Emulator::recoverTribesnextAccount(const std::string& username, const std::string& password) {
    constexpr int kFailureSeconds = 5 * 60;
    auto lower = [](std::string s) {
        for (char& ch : s) ch = (char)tolower((unsigned char)ch);
        return s;
    };
    // Keyed by name and an HMAC of the password under a per-process secret, so a typo followed by the
    // right password is not blocked.
    const auto attempt = std::make_pair(lower(username), hmacSha256(recoverySecret_, Bytes(password.begin(), password.end())));
    const auto now = std::chrono::steady_clock::now();
    {
        std::lock_guard<std::mutex> lock(recoveryMu_);
        for (auto it = recoveryFailures_.begin(); it != recoveryFailures_.end();)
            it = it->second <= now ? recoveryFailures_.erase(it) : std::next(it);
        if (recoveryFailures_.count(attempt)) {
            logResult("tribesnext_recovery", "recently_failed");
            return "recently_failed";
        }
    }
    const std::string result = refreshTribesnextAccount(username, password);
    if (result != "refreshed") {
        std::lock_guard<std::mutex> lock(recoveryMu_);
        recoveryFailures_[attempt] = now + std::chrono::seconds(kFailureSeconds);
    }
    return result;
}

std::string Emulator::refreshTribesnextAccount(const std::string& username, const std::string& password) {
    if (config_.tribesnextStoreDirs.empty()) {
        logResult("tribesnext_recovery", "store_missing");
        return "store_missing";
    }
    const std::string& dir = config_.tribesnextStoreDirs.front();
    try {
        recoverAccount(username, password, dir + "/public.store", dir + "/private.store",
                       config_.accountServer ? config_.accountServer : tcpAccountServer("", 0, 8000));
    } catch (const WonError&) {
        logResult("tribesnext_recovery", "failed");
        return "failed";
    }
    logResult("tribesnext_recovery", "refreshed");
    return "refreshed";
}

void Emulator::registerAuthSession(const std::string& ip, AuthSession session) {
    std::lock_guard<std::mutex> lock(mu_);
    session.created = std::chrono::steady_clock::now();
    sessions_[ip] = std::move(session);
}

bool Emulator::findAuthSession(const std::string& ip, AuthSession& out) {
    std::lock_guard<std::mutex> lock(mu_);
    auto it = sessions_.find(ip);
    if (it == sessions_.end()) return false;
    if (std::chrono::steady_clock::now() - it->second.created > std::chrono::seconds(config_.authSessionSeconds)) {
        sessions_.erase(it);
        return false;
    }
    out = it->second;
    return true;
}

void Emulator::dropAuthSession(const std::string& ip) {
    std::lock_guard<std::mutex> lock(mu_);
    sessions_.erase(ip);
}

std::vector<std::pair<std::string, AuthSession>> Emulator::authSessions() {
    std::lock_guard<std::mutex> lock(mu_);
    return {sessions_.begin(), sessions_.end()};
}

Json Emulator::meshServerListJson() {
    Json result = Json::object();
    Json servers = Json::array();
    for (const MasterService::LiveServer& live : master_.liveServers()) {
        if (!live.fromMesh || live.meshOwner.empty()) continue;
        Json item = Json::object();
        item.set("address", live.address.toString());
        item.set("peer_id", live.meshOwner);
        item.set("game_type", live.info.gameType);
        item.set("mission_type", live.info.missionType);
        item.set("player_count", (int)live.info.playerCount);
        item.set("max_players", (int)live.info.maxPlayers);
        item.set("age_seconds", live.ageSeconds);
        servers.push(std::move(item));
    }
    result.set("servers", std::move(servers));
    return result;
}

// ---------------- DBProxy support ----------------

bool Emulator::openPeerSession(const std::string& ip, const Bytes& key, const AuthSession& auth) {
    std::lock_guard<std::mutex> lock(mu_);
    PeerSession p;
    p.key = key;
    p.username = auth.username;
    p.provider = auth.provider;
    p.userId = auth.userId;
    p.created = std::chrono::steady_clock::now();
    peers_[ip] = p;
    return true;
}

bool Emulator::peerSession(const std::string& ip, PeerSession& out) {
    std::lock_guard<std::mutex> lock(mu_);
    auto it = peers_.find(ip);
    if (it == peers_.end()) return false;
    if (std::chrono::steady_clock::now() - it->second.created > std::chrono::seconds(3600)) {
        peers_.erase(it);
        return false;
    }
    out = it->second;
    return true;
}

bool Emulator::advancePeerSequence(const std::string& ip, uint32_t sequence, uint32_t& replySequence) {
    std::lock_guard<std::mutex> lock(mu_);
    auto it = peers_.find(ip);
    if (it == peers_.end() || sequence <= it->second.clientSequence) return false;
    it->second.clientSequence = sequence;
    replySequence = ++it->second.serverSequence;
    return true;
}

bool Emulator::accountExists(const std::string& username) {
    if (community_->localAccountExists(username)) return true;
    for (const std::string& dir : config_.tribesnextStoreDirs)
        if (privateStoreContains(dir + "/private.store", username)) return true;
    return false;
}

uint32_t Emulator::authUserId(const std::string& username, const std::string& provider) {
    if (provider == "local") {
        if (auto id = community_->localAccountUserId(username)) return (uint32_t)*id;
    }
    for (const std::string& dir : config_.tribesnextStoreDirs)
        if (uint32_t guid = publicStoreGuid(dir + "/public.store", username)) return guid;
    if (auto id = community_->localAccountUserId(username)) return (uint32_t)*id;
    return localAuthUserId(username);
}

std::set<std::string> Emulator::knownAccountNames(const std::string& extra) {
    auto lower = [](std::string s) {
        for (char& ch : s) ch = (char)tolower((unsigned char)ch);
        return s;
    };
    std::set<std::string> names;
    for (const std::string& dir : config_.tribesnextStoreDirs)
        for (const std::string& n : privateStoreUsernames(dir + "/private.store")) names.insert(lower(n));
    for (const std::string& n : community_->localAccountUsernames()) names.insert(lower(n));
    names.insert(lower(extra));
    return names;
}

static std::string lowerAscii(std::string s) {
    for (char& c : s)
        if (c >= 'A' && c <= 'Z') c = (char)(c - 'A' + 'a');
    return s;
}

std::pair<int, std::string> Emulator::createStockAccount(const StockAccountFields& f, bool thisMachine) {
    if (!config_.accountCreation) return {kDbShowText, "Account creation is turned off on this server."};
    if (isMeshLoginAlias(f.login) || isMeshLoginAlias(f.warrior))
        return {kDbShowText, "That alias is reserved for local Mesh sign-in."};
    if (!cdKeyAcceptable(config_.cdKeyPolicy, f.cdKey, config_.cdKeyProduct)) return {kDbInvalidCdKey, ""};
    // The client uppercases the login name; keep the warrior name's capitalization when they are the same name.
    const std::string username = lowerAscii(f.warrior) == lowerAscii(f.login) ? f.warrior : f.login;
    // The first auth backend that can create: native always, TribesNext only for this machine with a store
    // (its keys are installed for, and used by, this machine).
    std::string provider;
    for (const Backend& b : backends_) {
        if (!b.auth.enabled) continue;
        if (b.kind == "native" || (b.kind == "tribesnext" && thisMachine && !config_.tribesnextStoreDirs.empty())) {
            provider = b.kind;
            break;
        }
    }
    if (provider.empty()) return {kDbShowText, "This server cannot create accounts for another machine."};
    if (provider == "native") {
        // Login names: letters, digits and underscores, 3 to 16 characters.
        bool valid = f.login.size() >= 3 && f.login.size() <= 16;
        for (char ch : f.login)
            valid = valid && ((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_');
        if (!valid) return {kDbInvalidUserName, ""};
    }
    if (accountExists(username)) return {kDbUserExists, ""};
    auto logCreated = [&](const char* result) {
        Json ev = Json::object();
        ev.set("provider", provider);
        ev.set("result", result);
        log_.event("account_created", ev);
    };
    try {
        if (provider == "tribesnext") {
            const std::string& dir = config_.tribesnextStoreDirs.front();
            if (config_.accountServer) createAccount(username, f.password, dir + "/public.store", dir + "/private.store", config_.accountServer);
            else createAccount(username, f.password, dir + "/public.store", dir + "/private.store");
        } else {
            const int64_t userId = localAuthUserId(username);
            community_->createLocalAccount(username, userId, f.password);
            if (f.warrior != username && !f.warrior.empty()) community_->updateProfile(username, userId, {{"display_name", f.warrior}});
        }
    } catch (const AccountServerError& e) {
        logCreated(e.code.c_str());
        if (e.code == "TAKEN") return {kDbUserExists, ""};
        if (e.code == "TOOSHORT" || e.code == "TOOLONG" || e.code == "INVALID" || e.code == "INVALIDNAME") return {kDbInvalidUserName, ""};
        return {kDbShowText, e.what()};
    } catch (const WonError& e) {
        logCreated("rejected");
        return {kDbShowText, e.what()};
    }
    community_->setAccountInfo(username, provider, f.email, f.sendInfo);
    logCreated("created");
    return {0, ""};
}

std::pair<int, std::string> Emulator::updateStockAccount(const PeerSession& peer, const StockAccountFields& f) {
    if (peer.provider == "mesh")
        return {kDbShowText, "Mesh credentials are issued locally and cannot be changed here."};
    try {
        if (community_->verifyLocalAccount(peer.username, f.password) != PasswordCheck::Valid)
            community_->setLocalPassword(peer.username, f.password);
        community_->setAccountInfo(peer.username, "native", f.email, f.sendInfo);
    } catch (const WonError& e) {
        return {kDbShowText, e.what()};
    }
    return {0, ""};
}

bool Emulator::isMotdEditor(const std::string& username, const std::string& provider) const {
    if (provider == "tribesnext" || provider == "mesh") return false;
    const std::string name = lowerAscii(username);
    for (const std::string& e : config_.motdEditors)
        if (lowerAscii(e) == name) return true;
    return false;
}

void Emulator::sessionBackends(const std::string& provider, bool hasCredentials, std::string& community, std::string& chatKind,
                               std::string& chatAddress) const {
    community.clear();
    chatKind.clear();
    chatAddress.clear();
    if (provider == "mesh" && explicitMeshCommunity_) {
        community = "native"; // The database is local; only channel chat/presence is relayed.
        chatKind = "mesh";
        return;
    }
    const auto irc = ircBackends(backends_);
    for (const auto& b : irc)
        if (b.first == "native" || b.first == "mesh" ||
            (b.first == "tribesnext" && provider == "tribesnext" && hasCredentials)) {
            community = b.first == "mesh" ? "native" : b.first;
            break;
        }
    // Keep legacy implicit chat bridging, but explicit Mesh rows participate
    // in ordering and never gossip chat belonging to a different backend.
    for (const auto& b : irc)
        if (b.first == "native" || b.first == "mesh" || !b.second.empty()) {
            chatKind = b.first == "native" && meshCommunityEnabled_ && !explicitMeshCommunity_ ? "mesh" : b.first;
            chatAddress = b.second;
            break;
        }
}

bool Emulator::mergesNativeCommunity(const std::string& community) const {
    if (community != "tribesnext") return false;
    for (const auto& b : ircBackends(backends_))
        if (b.first == "native" || b.first == "mesh") return true;
    return false;
}

std::vector<AuthTribe> Emulator::authInfoTribes(const std::string& username, const std::string& provider,
                                                const AccountCredentials* tribesnext) {
    std::vector<AuthTribe> memberships;
    if (provider == "server") return memberships;
    try {
        if (provider == "tribesnext") {
            uint32_t guid = 0;
            for (const std::string& dir : config_.tribesnextStoreDirs)
                if ((guid = publicStoreGuid(dir + "/public.store", username))) break;
            if (tribesnext && guid) {
                RobotProfile profile = robot_->userView(*tribesnext, std::to_string(guid));
                for (const RobotMembership& m : profile.memberships) {
                    AuthTribe t;
                    t.id = (uint32_t)atoll(m.id.c_str());
                    t.name = m.name;
                    t.tag = m.tag;
                    std::string ap = m.append;
                    while (!ap.empty() && isspace((unsigned char)ap.back())) ap.pop_back();
                    while (!ap.empty() && isspace((unsigned char)ap.front())) ap.erase(ap.begin());
                    t.append = ap == "1";
                    t.rank = (uint32_t)atoll(m.rank.c_str());
                    t.title = m.title;
                    memberships.push_back(t);
                }
            }
        } else {
            for (const SqlRow& t : community_->listProfileTribes(username)) {
                AuthTribe a;
                a.id = (uint32_t)t.at("tribe_id").asInt();
                a.name = t.at("name").asString();
                a.tag = t.at("tag").asString();
                a.append = t.at("appending").asInt() != 0;
                a.rank = (uint32_t)t.at("access").asInt();
                a.title = t.at("title").asString();
                memberships.push_back(a);
            }
        }
    } catch (const WonError&) {
        return {};
    }
    // The stock client shows its MOTD and news edit controls to members of tribe 1402; the store never
    // gives a real tribe that id.
    if (isMotdEditor(username, provider)) {
        AuthTribe t;
        t.id = kReservedTribeEditors;
        t.name = "T2Launch Editors";
        memberships.push_back(t);
    }
    std::vector<AuthTribe> tribes;
    for (const AuthTribe& t : memberships) {
        if (tribes.size() == kAuthInfoMaxTribes) break;
        try {
            t2AuthInfoBlob("", {t});  // skip a tribe whose strings exceed the client's limits
        } catch (const WonError&) {
            continue;
        }
        tribes.push_back(t);
    }
    return tribes;
}

void Emulator::updateIrcPresence(int64_t userId, uint64_t connection, bool online) {
    std::lock_guard<std::mutex> lock(mu_);
    auto& set = presence_[userId];
    if (online) {
        set.insert(connection);
    } else {
        set.erase(connection);
        if (set.empty()) presence_.erase(userId);
    }
}

std::set<int64_t> Emulator::onlineUserIds() {
    std::lock_guard<std::mutex> lock(mu_);
    std::set<int64_t> out;
    for (const auto& kv : presence_) out.insert(kv.first);
    return out;
}

}  // namespace won
