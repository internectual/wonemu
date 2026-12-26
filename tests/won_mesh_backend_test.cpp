// Exercises the actual WON Auth1, master UDP, IRC and database services
// with two private wonemu instances and two real mesh sidecars.
#include "won/won_client.h"
#include "won/won_emulator.h"

#include <algorithm>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <filesystem>
#include <fstream>
#include <iterator>
#include <sys/stat.h>
#include <thread>
#include <unistd.h>

using namespace won;
#define CHECK(c) do { if (!(c)) { fprintf(stderr, "FAIL %s:%d %s\n", __FILE__, __LINE__, #c); return 1; } } while (0)
// A minimal IRC connection speaking WON's login.
struct Irc {
    FrameSocket sock;
    std::string buf;
    std::string nick, ident;

    // Waits for a line containing `needle`; other lines are skipped. "" on timeout.
    std::string expect(const std::string& needle, int ms = 3000) {
        auto end = std::chrono::steady_clock::now() + std::chrono::milliseconds(ms);
        sock.setTimeout(100);
        for (;;) {
            for (size_t eol; (eol = buf.find("\r\n")) != std::string::npos;) {
                std::string line = buf.substr(0, eol);
                buf.erase(0, eol + 2);
                if (line.find(needle) != std::string::npos) return line;
            }
            if (std::chrono::steady_clock::now() > end) return "";
            uint8_t tmp[2048];
            long n = sock.recvSome(tmp, sizeof tmp);
            if (n == 0) return "";
            if (n > 0) buf.append((const char*)tmp, (size_t)n);
        }
    }
    void send(const std::string& line) { sock.sendAll(toBytes(line + "\r\n")); }
};

static std::string tokenArg(const std::string& line) {  // last space-separated word
    return line.substr(line.rfind(' ') + 1);
}

static bool ircLogin(Irc& irc, int port, const std::string& local, const LoginOutcome& login) {
    irc.sock = FrameSocket::connectTo("127.0.0.1", port, 3000, local);
    irc.send("CERT " + ircCertToken());
    std::string challenge = irc.expect("CHALLENGE");
    if (challenge.empty()) return false;
    std::string response = ircChallengeResponse(tokenArg(challenge), login);
    if (response.empty()) return false;
    irc.send("CHALRESP " + response);
    std::string reply = irc.expect("CHALRESP_REPLY");
    if (reply.empty() || !ircVerifyReply(tokenArg(reply), login)) return false;
    // ":wonemu.local CHALRESP_REPLY nick ident token"
    size_t a = reply.find("CHALRESP_REPLY ") + 15, b = reply.find(' ', a), c = reply.find(' ', b + 1);
    irc.nick = reply.substr(a, b - a);
    irc.ident = reply.substr(b + 1, c - b - 1);
    return true;
}

int main() {
    const char* binary = std::getenv("WONEMU_TEST_MESH_SIDECAR");
    if (!binary || !*binary) return 77;
    // Do not let the integration fixture dial or bind the host network.
    std::ifstream uidMap("/proc/self/uid_map");
    unsigned inside = 1, outside = 0, count = 0;
    uidMap >> inside >> outside >> count;
    CHECK(getuid() == 0 && inside == 0 && count == 1);
    CHECK(!std::filesystem::exists("/sys/class/net/eth0"));

    char rootName[] = "/tmp/won-mesh-backend.XXXXXX";
    CHECK(mkdtemp(rootName));
    const std::filesystem::path root(rootName);
    struct Cleanup {
        std::filesystem::path path;
        ~Cleanup() { std::error_code err; std::filesystem::remove_all(path, err); }
    } cleanup{root};

    EmulatorConfig cfg;
    cfg.stateDir = (root / "a").string();
    cfg.basePort = 0;
    cfg.autoBackends = true;
    cfg.autoEnroll = true;
    cfg.passwordIterations = cfg.minVerifyIterations = 1000;
    cfg.meshSidecar = binary;
    cfg.meshListen = "/ip4/127.0.0.1/tcp/0";
    cfg.backends = parseBackends(R"([{"kind":"mesh","auth":true,"master":true,"irc":true},
                                    {"kind":"native","auth":true,"master":false,"irc":false}])");
    Emulator a(cfg);
    a.start();
    const Json aHealth = Json::parse(a.identityJson());
    const Json* node = aHealth.find("mesh_node");
    CHECK(node && node->find("addresses") && !node->find("addresses")->items().empty());
    cfg.meshBootstrapPeers = {node->find("addresses")->items().front().asString()};
    cfg.stateDir = (root / "b").string();
    Emulator b(cfg);
    b.start();

    auto ticket = [](const Emulator& emu) {
        std::string path = emu.config().stateDir + "/mesh-login-" + std::to_string(emu.ports().directory) + ".json";
        struct stat st {};
        if (lstat(path.c_str(), &st) || !S_ISREG(st.st_mode) || (st.st_mode & 0777) != 0600)
            throw WonError("missing private Mesh ticket");
        std::ifstream in(path);
        return Json::parse(std::string(std::istreambuf_iterator<char>(in), {}));
    };
    auto login = [](Emulator& emu, const Json& t, bool proper) {
        std::string password = t.find("password")->asString();
        if (!proper) password[0] = password[0] == 'Z' ? 'A' : 'Z';
        LoginRequest req;
        req.username = t.find("username")->asString();
        req.password = password;
        req.rootPublic = emu.rootPublic();
        return wonLoginViaDirectory("127.0.0.1", emu.ports().directory, req);
    };

    const Json at = ticket(a), bt = ticket(b);
    CHECK(at.find("peer_id")->asString() != bt.find("peer_id")->asString());
    CHECK(a.identityJson().find(at.find("password")->asString()) == std::string::npos);
    CHECK(!login(a, at, false).ok);
    CHECK(!a.community()->localAccountExists(at.find("username")->asString()));
    CHECK(a.authenticate(at.find("username")->asString(), at.find("password")->asString(), false).outcome != AuthOutcome::Valid);
    const auto la = login(a, at, true);
    const auto lb = login(b, bt, true);
    CHECK(la.ok && lb.ok && la.name != lb.name);
    AuthSession sa, sb;
    CHECK(a.findAuthSession("127.0.0.1", sa) && b.findAuthSession("127.0.0.1", sb));
    CHECK(sa.provider == "mesh" && sa.community == "native" && sa.chatKind == "mesh");
    CHECK(sa.meshPeerId == at.find("peer_id")->asString() && sb.meshPeerId == bt.find("peer_id")->asString());
    CHECK(sa.username != la.name && a.community()->getProfile(sa.username).has_value());
    CHECK(!b.community()->getProfile(sa.username).has_value());

    a.master().handleDatagram(Bytes{22, 0, 0, 0, 0, 0}, "127.0.0.1", 28031);
    bool discovered = false;
    ServerAddress fixtureAddress;
    CHECK(ServerAddress::parse("127.0.0.1:28031", fixtureAddress));
    const auto until = std::chrono::steady_clock::now() + std::chrono::seconds(50);
    while (std::chrono::steady_clock::now() < until) {
        auto owners = b.master().meshOwners(fixtureAddress);
        if (owners == std::vector<std::string>{sa.meshPeerId}) {
            auto list = torqueMasterServers({}, "127.0.0.1:" + std::to_string(b.ports().master));
            discovered = std::any_of(list.begin(), list.end(), [](const ServerAddress& s) {
                return s.toString() == "127.0.0.1:28031";
            });
            break;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds(100));
    }
    CHECK(discovered);

    Irc ia, ib;
    CHECK(ircLogin(ia, a.ports().irc, "", la));
    CHECK(ircLogin(ib, b.ports().irc, "", lb));
    CHECK(ia.nick == la.name && ib.nick == lb.name);
    ia.send("JOIN #mesh_backend_fixture");
    ib.send("JOIN #mesh_backend_fixture");
    CHECK(!ia.expect("JOIN :#mesh_backend_fixture").empty());
    CHECK(!ib.expect("JOIN :#mesh_backend_fixture").empty());
    bool chat = false;
    for (int attempt = 0; attempt < 30 && !chat; ++attempt) {
        ia.send("PRIVMSG #mesh_backend_fixture :hello from the other wonemu");
        chat = !ib.expect("PRIVMSG #mesh_backend_fixture :hello from the other wonemu", 600).empty();
    }
    CHECK(chat);
    ia.send("DBQAX 7 0 100:");
    CHECK(ia.expect("DBMSG 7 1 :").find("Welcome to the local Tribes 2 community server.") != std::string::npos);
    ia.send("DBQA 8 :105\tMesh local fixture");
    ia.send("DBQAX 8 1 0:post\tbody text");
    CHECK(ia.expect("DBMSG 8 1 :").find("Article submitted") != std::string::npos);
    ib.send("DBQAX 9 C100 0:105");
    ib.send("DBQAX 10 C0 0:");
    CHECK(!ib.expect("DBMSG 9 1 :").empty());
    const auto remoteNews = ib.expect("DBMSG 10 1 :");
    CHECK(!remoteNews.empty() && remoteNews.find("Mesh local fixture") == std::string::npos);
    const auto profile = std::filesystem::path(a.config().stateDir) / "mesh" / "mesh-public-profile.json";
    const std::string publicTarget = "mesh:" + sa.meshPeerId;
    auto lookup = [&](int id) {
        ib.send("DBQAX " + std::to_string(id) + " 23 0:" + publicTarget);
        return ib.expect("DBMSG " + std::to_string(id) + " 1 :", 4000);
    };
    CHECK(lookup(11).find("Public Mesh profile unavailable") != std::string::npos);
    auto writeProfile = [&](const std::string& owner, const std::string& name, const std::string& bio) {
        Json value = Json::object();
        value.set("peer_id", owner);
        value.set("display_name", name);
        value.set("bio", bio);
        const auto tmp = profile.string() + ".fixture";
        { std::ofstream file(tmp); file << value.dump(); }
        if (chmod(tmp.c_str(), 0600)) throw WonError("could not protect fixture profile");
        std::filesystem::rename(tmp, profile);
    };
    writeProfile(sb.meshPeerId, "Wrong owner", "Do not return this.");
    CHECK(lookup(12).find("Public Mesh profile unavailable") != std::string::npos);
    writeProfile(sa.meshPeerId, "<unsafe markup>", "Do not return this.");
    CHECK(lookup(13).find("Public Mesh profile unavailable") != std::string::npos);
    writeProfile(sa.meshPeerId, "Fixture Pilot", "A public fixture bio.");
    if (std::getenv("WON_MESH_COMMUNITY_PROFILES") && std::string(std::getenv("WON_MESH_COMMUNITY_PROFILES")) == "1") {
        const auto publicResult = lookup(14);
        CHECK(publicResult.find("Fixture Pilot") != std::string::npos &&
              publicResult.find("A public fixture bio.") != std::string::npos);
        CHECK(chmod(profile.c_str(), 0644) == 0);
        CHECK(lookup(15).find("Public Mesh profile unavailable") != std::string::npos);
        CHECK(chmod(profile.c_str(), 0600) == 0);
        CHECK(std::filesystem::remove(profile));
        CHECK(lookup(16).find("Public Mesh profile unavailable") != std::string::npos);
    } else {
        CHECK(lookup(14).find("Public Mesh profile unavailable") != std::string::npos);
    }
    CHECK(!b.community()->getProfile(sa.username).has_value());
    CHECK(!b.community()->getProfile(publicTarget).has_value());
    puts("PASS: Mesh Auth1, signed browser row, cross-peer IRC, profile opt-in and private DB isolation");
}
