#include "won/platform_file.h"
#include "won/platform_process.h"
// torch_wonemu: the WON emulator as its own process, with the command line,
// control channel (identity probe, STOP) and state directory of t2launch's
// wonemu.py, so a launcher can run this in its place.
#include "won/cd_key.h"
#include "won/community_store.h"
#include "won/hash.h"
#include "won/won_backends.h"
#include "won/won_emulator.h"
#include "won/won_json.h"

#include <chrono>
#include <csignal>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <filesystem>
#include <thread>
#ifndef _WIN32
#include <fcntl.h>
#include <sys/wait.h>
#include <unistd.h>
#endif

using namespace won;

namespace {

constexpr const char* kIdentity = "T2LAUNCH-WONEMU/1";
const int kDefaultPorts[5] = {15104, 15105, 15106, 15107, 15108};
const char* const kServiceNames[5] = {"directory", "auth", "dbproxy", "irc", "master"};

std::string envOr(const char* name, const std::string& fallback) {
    const char* v = getenv(name);
    return v && *v ? v : fallback;
}

std::string homeDir() {
#ifdef _WIN32
    return envOr("USERPROFILE", ".");
#else
    return envOr("HOME", "/tmp");
#endif
}

struct Options {
    std::string action;  // "", ensure, stop, reserve, cdkey
    std::string reserveUser;
    std::string logDir, clientBinary, authKeyProfile, privateStore, communityDb;
    std::string backends, masterSources, masterBackend, bindAddress, advertiseAddress, tribesnextUrl, motdEditors;
    std::string meshSidecar, meshListen = "/ip4/0.0.0.0/tcp/0";
    std::vector<std::string> meshBootstrapPeers;
    std::string cdKeyPolicy, cdKeyProduct;
    int basePort = 0;
    int ports[5] = {-1, -1, -1, -1, -1};
    bool refresh = false, accountCreation = true, emptyDirectory = false;
};

void usage(FILE* out) {
    fprintf(out,
            "usage: torch_wonemu [options]\n"
            "  The WON emulator (directory, auth, DBProxy, IRC, master) with t2launch's wonemu.py interface.\n"
            "actions (default: run in the foreground):\n"
            "  --ensure                    start/reuse the local service and wait for readiness\n"
            "  --stop                      stop the identified local service\n"
            "  --reserve-local-account U   reserve a local login; the first game login enrolls its password\n"
            "  --generate-cd-key           print a CD key the game's Create Account dialog accepts\n"
            "options:\n"
            "  --log-dir DIR               state directory (default $XDG_STATE_HOME/t2launch/wonemu)\n"
            "  --client-binary FILE        retail binary the root key group is read from (default ~/t2-linux/tribes2.dynamic)\n"
            "  --auth-key-profile P        compat | native (T2LAUNCH_AUTH_KEY_PROFILE)\n"
            "  --private-store FILE        TribesNext private.store (default base/private.store beside the binary)\n"
            "  --community-db FILE         SQLite community database (default LOG_DIR/community.sqlite3)\n"
            "  --backends JSON             ordered list [{kind, auth, master, irc}], including mesh master source\n"
            "  --master-sources LIST       e.g. tribesnext=URL,lan,mesh,torque=HOST:PORT (T2LAUNCH_MASTER_SOURCES)\n"
            "  --master-backend B          local | tribesnext | hybrid (T2LAUNCH_MASTER_BACKEND)\n"
            "  --mesh-sidecar FILE         enable P2P server-list sharing through this won-mesh executable\n"
            "  --mesh-listen MULTIADDR     libp2p listen address (default /ip4/0.0.0.0/tcp/0)\n"
            "  --mesh-bootstrap MULTIADDR  bootstrap peer address; may be repeated\n"
            "  --bind-address A            address the services listen on (T2LAUNCH_WON_BIND)\n"
            "  --advertise-address A       address the directory gives clients (T2LAUNCH_WON_ADVERTISE)\n"
            "  --base-port N               directory port; auth, DBProxy, IRC and master follow (T2LAUNCH_WON_BASE_PORT)\n"
            "  --directory-port/--auth-port/--dbproxy-port/--irc-port/--master-port N\n"
            "  --tribesnext-master-url URL HTTP base of the TribesNext master service\n"
            "  --refresh-tribesnext        refresh a TribesNext account's key on login\n"
            "  --no-account-creation       refuse the game's Create Account dialog\n"
            "  --motd-editors LIST         native accounts that may edit the MOTD and news (comma separated)\n"
            "  --empty-directory           serve successful directory queries with no entities\n"
            "  --cd-key-policy P           strict (default, as wonemu) | optional | off\n"
            "  --cd-key-product NAME       product name in the CD key check (default Tribes2)\n");
}

bool parseArgs(int argc, char** argv, Options& o) {
#ifdef _WIN32
    o.logDir = envOr("LOCALAPPDATA", homeDir() + "/AppData/Local") + "/t2launch/wonemu";
    o.clientBinary = "";
#else
    o.logDir = envOr("XDG_STATE_HOME", homeDir() + "/.local/state") + "/t2launch/wonemu";
    o.clientBinary = homeDir() + "/t2-linux/tribes2.dynamic";
#endif
    o.authKeyProfile = envOr("T2LAUNCH_AUTH_KEY_PROFILE", "compat");
    o.backends = envOr("T2LAUNCH_WON_BACKENDS", "");
    o.masterSources = envOr("T2LAUNCH_MASTER_SOURCES", "");
    o.masterBackend = envOr("T2LAUNCH_MASTER_BACKEND", "hybrid");
    o.bindAddress = envOr("T2LAUNCH_WON_BIND", "127.0.0.1");
    o.meshSidecar = envOr("T2LAUNCH_WON_MESH_SIDECAR", "");
    const std::string meshBootstrap = envOr("T2LAUNCH_WON_MESH_BOOTSTRAP", "");
    if (!meshBootstrap.empty()) {
        size_t begin = 0;
        while (begin < meshBootstrap.size()) {
            const size_t end = meshBootstrap.find(',', begin);
            const std::string address = meshBootstrap.substr(begin, end == std::string::npos ? end : end - begin);
            if (!address.empty()) o.meshBootstrapPeers.push_back(address);
            if (end == std::string::npos) break;
            begin = end + 1;
        }
    }
    o.advertiseAddress = envOr("T2LAUNCH_WON_ADVERTISE", "");
    o.basePort = atoi(envOr("T2LAUNCH_WON_BASE_PORT", "0").c_str());
    o.tribesnextUrl = envOr("T2LAUNCH_TRIBESNEXT_MASTER_URL", kTribesNextMasterUrl);
    o.refresh = envOr("T2LAUNCH_REFRESH_TRIBESNEXT", "0") == "1";
    o.accountCreation = envOr("T2LAUNCH_WON_ACCOUNT_CREATION", "1") != "0";
    o.motdEditors = envOr("T2LAUNCH_WON_MOTD_EDITORS", "");
    o.cdKeyPolicy = envOr("WONEMU_CDKEY_POLICY", envOr("TORCH_WON_CDKEY_POLICY", "strict"));
    o.cdKeyProduct = "Tribes2";
    for (int i = 1; i < argc; ++i) {
        const std::string a = argv[i];
        auto value = [&](std::string& out) {
            if (i + 1 >= argc) { fprintf(stderr, "%s needs a value\n", a.c_str()); return false; }
            out = argv[++i];
            return true;
        };
        if (a == "-h" || a == "--help") { usage(stdout); exit(0); }
        else if (a == "--ensure") o.action = "ensure";
        else if (a == "--stop") o.action = "stop";
        else if (a == "--generate-cd-key") o.action = "cdkey";
        else if (a == "--reserve-local-account") { o.action = "reserve"; if (!value(o.reserveUser)) return false; }
        else if (a == "--log-dir") { if (!value(o.logDir)) return false; }
        else if (a == "--client-binary") { if (!value(o.clientBinary)) return false; }
        else if (a == "--auth-key-profile") { if (!value(o.authKeyProfile)) return false; }
        else if (a == "--private-store") { if (!value(o.privateStore)) return false; }
        else if (a == "--community-db") { if (!value(o.communityDb)) return false; }
        else if (a == "--backends") { if (!value(o.backends)) return false; }
        else if (a == "--master-sources") { if (!value(o.masterSources)) return false; }
        else if (a == "--master-backend") { if (!value(o.masterBackend)) return false; }
        else if (a == "--mesh-sidecar") { if (!value(o.meshSidecar)) return false; }
        else if (a == "--mesh-listen") { if (!value(o.meshListen)) return false; }
        else if (a == "--mesh-bootstrap") { std::string v; if (!value(v)) return false; o.meshBootstrapPeers.push_back(v); }
        else if (a == "--bind-address") { if (!value(o.bindAddress)) return false; }
        else if (a == "--advertise-address") { if (!value(o.advertiseAddress)) return false; }
        else if (a == "--tribesnext-master-url") { if (!value(o.tribesnextUrl)) return false; }
        else if (a == "--motd-editors") { if (!value(o.motdEditors)) return false; }
        else if (a == "--cd-key-policy") { if (!value(o.cdKeyPolicy)) return false; }
        else if (a == "--cd-key-product") { if (!value(o.cdKeyProduct)) return false; }
        else if (a == "--base-port") { std::string v; if (!value(v)) return false; o.basePort = atoi(v.c_str()); }
        else if (a == "--refresh-tribesnext") o.refresh = true;
        else if (a == "--no-account-creation") o.accountCreation = false;
        else if (a == "--empty-directory") o.emptyDirectory = true;
        else {
            bool matched = false;
            for (int s = 0; s < 5; ++s)
                if (a == std::string("--") + kServiceNames[s] + "-port") {
                    std::string v;
                    if (!value(v)) return false;
                    o.ports[s] = atoi(v.c_str());
                    matched = true;
                }
            if (!matched) { fprintf(stderr, "unknown option %s\n", a.c_str()); usage(stderr); return false; }
        }
    }
    if (o.basePort && (o.basePort < 1 || o.basePort > 65535 - 4)) {
        fprintf(stderr, "--base-port must leave room for five consecutive ports\n");
        return false;
    }
    // Per-service ports: an explicit flag wins, then base-port + offset, then the stock port.
    for (int s = 0; s < 5; ++s)
        if (o.ports[s] < 0) o.ports[s] = o.basePort ? o.basePort + s : kDefaultPorts[s];
    return true;
}

std::string resolvePath(const std::string& p) {
#ifdef _WIN32
    std::error_code ec;
    auto path = std::filesystem::absolute(std::filesystem::u8path(p), ec);
    if (ec) return p;
    auto utf8 = path.lexically_normal().u8string();
    return std::string(utf8.begin(), utf8.end());
#else
    char buf[4096];
    if (realpath(p.c_str(), buf)) return buf;
    const size_t slash = p.rfind('/');
    if (slash != std::string::npos && realpath(p.substr(0, slash).c_str(), buf)) return std::string(buf) + p.substr(slash);
    return p;
#endif
}

static std::string selfExe(const char* argv0);
std::string selfSha256() {
    std::string path = selfExe(nullptr);
    FILE* f = fopen(path.c_str(), "rb");
    if (!f) return "unknown";
    Bytes data;
    uint8_t buf[65536];
    size_t n;
    while ((n = fread(buf, 1, sizeof buf, f)) > 0) data.insert(data.end(), buf, buf + n);
    fclose(f);
    return hexEncode(sha256(data));
}

std::string dirOf(const std::string& p) {
    const size_t slash = p.find_last_of("/\\");
    return slash == std::string::npos ? "." : p.substr(0, slash);
}

// The backends the options name (wonemu's --backends, or built from the master sources).
std::vector<Backend> resolveBackends(const Options& o) {
    if (!o.backends.empty() && o.backends.find_first_not_of(" \t\r\n") != std::string::npos)
        return parseBackends(o.backends, o.tribesnextUrl);
    std::vector<MasterSource> sources = !o.masterSources.empty() ? parseMasterSources(o.masterSources, o.tribesnextUrl)
                                                                 : masterBackendSources(o.masterBackend, o.tribesnextUrl);
    return backendsFromMasterSources(sources, o.tribesnextUrl);
}

EmulatorConfig buildConfig(const Options& o) {
    EmulatorConfig cfg;
    cfg.bind = o.bindAddress;
    cfg.advertise = o.advertiseAddress;
    for (int s = 0; s < 5; ++s) cfg.ports[s] = o.ports[s];
    cfg.stateDir = o.logDir;
    cfg.communityDb = resolvePath(o.communityDb.empty() ? o.logDir + "/community.sqlite3" : o.communityDb);
    cfg.emptyDirectory = o.emptyDirectory;
    cfg.accountCreation = o.accountCreation;
    cfg.refreshTribesnext = o.refresh;
    cfg.nativeAuthProfile = o.authKeyProfile == "native";
    cfg.backends = resolveBackends(o);
    cfg.autoBackends = true;
    cfg.tribesnextMasterUrl = o.tribesnextUrl;
    cfg.meshSidecar = o.meshSidecar;
    cfg.meshListen = o.meshListen;
    cfg.meshBootstrapPeers = o.meshBootstrapPeers;
    cfg.cdKeyPolicy = parseCdKeyPolicy(o.cdKeyPolicy, CdKeyPolicy::Strict);
    cfg.cdKeyProduct = o.cdKeyProduct;
    const std::string privateStore = !o.privateStore.empty() ? o.privateStore :
        o.clientBinary.empty() ? o.logDir + "/private.store" : dirOf(o.clientBinary) + "/base/private.store";
    cfg.tribesnextStoreDirs = {dirOf(resolvePath(privateStore))};
    cfg.clientBinary = o.clientBinary;
    cfg.implementation = selfSha256();
    for (size_t p = 0; p <= o.motdEditors.size() && !o.motdEditors.empty();) {
        size_t c = o.motdEditors.find(',', p);
        std::string name = o.motdEditors.substr(p, c == std::string::npos ? std::string::npos : c - p);
        while (!name.empty() && isspace((unsigned char)name.front())) name.erase(name.begin());
        while (!name.empty() && isspace((unsigned char)name.back())) name.pop_back();
        if (!name.empty()) cfg.motdEditors.push_back(name);
        if (c == std::string::npos) break;
        p = c + 1;
    }
    // The root group a retail client verifies against, read from its binary when it is there.
    if (std::filesystem::exists(o.clientBinary)) {
        try {
            cfg.rootGroup = verifierGroupFromElf(o.clientBinary);
        } catch (const WonError& e) {
            fprintf(stderr, "[wonemu] %s: %s; using the local root group\n", o.clientBinary.c_str(), e.what());
        }
    } else if (!o.clientBinary.empty()) {
        fprintf(stderr, "[wonemu] %s not found; retail clients need its root group, using the local one\n", o.clientBinary.c_str());
    }
    return cfg;
}

std::string controlHost(const std::string& bind) {
    return bind.empty() || bind == "0.0.0.0" || bind.rfind("127.", 0) == 0 || bind == "localhost" ? "127.0.0.1" : bind;
}

// The identity report of a service on `port`, or "" when nothing answers.
std::string health(int port, const std::string& bind) {
    try {
        FrameSocket s = FrameSocket::connectTo(controlHost(bind), port, 500);
        s.sendFrame(toBytes(kIdentity));
        Bytes reply;
        if (!s.recvFrame(reply)) return "";
        Json j = Json::parse(toString(reply));
        const Json* id = j.find("identity");
        return id && id->isString() && id->asString() == kIdentity ? toString(reply) : "";
    } catch (const WonError&) {
        return "";
    }
}

bool stopService(int port, const std::string& bind) {
    try {
        FrameSocket s = FrameSocket::connectTo(controlHost(bind), port, 1000);
        s.sendFrame(toBytes(std::string(kIdentity) + " STOP"));
        Bytes reply;
        return s.recvFrame(reply) && toString(reply) == std::string(kIdentity) + " STOPPING";
    } catch (const WonError&) {
        return false;
    }
}

volatile sig_atomic_t g_signalled = 0;
void onSignal(int) { g_signalled = 1; }

// The state directory and any missing parents (a fresh $XDG_STATE_HOME has no t2launch/ yet);
// the directory itself is owner-only.
static void makeStateDir(const std::string& dir) {
    std::error_code ec;
    std::filesystem::create_directories(dir, ec);
    restrictFile(dir.c_str(), 0700);
}

int runForeground(const Options& o) {
    makeStateDir(o.logDir);
    EmulatorConfig cfg = buildConfig(o);
    Emulator emu(cfg);
    emu.start();
    printf("[wonemu] Ready on %s:%d (advertising %s); traffic log: %s/traffic.jsonl\n", cfg.bind.c_str(), emu.ports().directory,
           emu.advertisedAddress().c_str(), o.logDir.c_str());
    fflush(stdout);
    signal(SIGTERM, onSignal);
    signal(SIGINT, onSignal);
#ifndef _WIN32
    signal(SIGPIPE, SIG_IGN);
#endif
    std::thread watcher([&] {
        while (!g_signalled && !emu.stopRequested()) std::this_thread::sleep_for(std::chrono::milliseconds(100));
        emu.requestStop();
    });
    emu.waitForStop();
    watcher.join();
    emu.stop();
    return 0;
}

// The identity fields a running service must report for --ensure to reuse it.
std::string expectedIdentityMismatch(const Options& o, const std::string& reply, EmulatorConfig& cfg, Emulator& probe) {
    Json running = Json::parse(reply);
    Json expected = Json::parse(probe.identityJson());
    for (const char* key : {"empty_directory", "stage", "verifier_sha256", "auth_key_sha256", "implementation_sha256",
                            "refresh_tribesnext", "account_creation", "motd_editors", "private_store_path_sha256",
                            "community_db_path_sha256", "backends", "bind_address", "advertise_address", "mesh_sidecar",
                            "mesh_listen", "mesh_bootstrap"}) {
        const Json* a = running.find(key);
        const Json* b = expected.find(key);
        if (!a || !b || a->dump() != b->dump()) return key;
    }
    const Json* ports = running.find("ports");
    for (int s = 0; s < 5; ++s) {
        const Json* p = ports ? ports->find(kServiceNames[s]) : nullptr;
        if (!p || p->asInt() != o.ports[s]) return std::string("ports.") + kServiceNames[s];
    }
    (void)cfg;
    return "";
}

static std::string selfExe(const char* argv0) {
#ifdef _WIN32
    std::wstring buf(32768, L'\0');
    DWORD n = GetModuleFileNameW(nullptr, buf.data(), static_cast<DWORD>(buf.size()));
    if (n && n < buf.size()) {
        buf.resize(n);
        auto utf8 = std::filesystem::path(buf).u8string();
        return std::string(utf8.begin(), utf8.end());
    }
#else
    char buf[4096];
    const ssize_t n = readlink("/proc/self/exe", buf, sizeof(buf) - 1);
    if (n > 0) {
        buf[n] = '\0';
        return buf;
    }
#endif
    return argv0 ? argv0 : "wonemu";
}

int ensure(const Options& o, const char* self) {
    if (o.emptyDirectory) { fprintf(stderr, "--ensure serves a populated directory\n"); return 1; }
    makeStateDir(o.logDir);
    // An emulator built from these options (not started) tells us the identity the service must report.
    EmulatorConfig cfg = buildConfig(o);
    // Keys are provisioned by start(); do it on a probe with ephemeral ports so the identity hashes match.
    EmulatorConfig probeCfg = cfg;
    for (int& p : probeCfg.ports) p = 0;
    probeCfg.identityProbe = true;
    Emulator probe(probeCfg);
    probe.start();
    const int directoryPort = o.ports[0];
    std::string ready = health(directoryPort, o.bindAddress);
    if (!ready.empty()) {
        Json running = Json::parse(ready);
        // Compare ports with the real configuration; everything else with the probe.
        std::string mismatch = expectedIdentityMismatch(o, ready, cfg, probe);
        if (mismatch.empty()) {
            printf("[wonemu] Reusing PID %lld; logs: %s\n", (long long)running.find("pid")->asInt(), o.logDir.c_str());
            probe.stop();
            return 0;
        }
        fprintf(stderr, "[wonemu] Running service differs in %s; restarting\n", mismatch.c_str());
        if (!stopService(directoryPort, o.bindAddress)) {
            fprintf(stderr, "Running wonemu has different settings (%s); stop it before switching configuration\n", mismatch.c_str());
            probe.stop();
            return 1;
        }
        for (int i = 0; i < 50 && !health(directoryPort, o.bindAddress).empty(); ++i) std::this_thread::sleep_for(std::chrono::milliseconds(100));
        if (!health(directoryPort, o.bindAddress).empty()) {
            fprintf(stderr, "Existing wonemu did not stop; stop it before switching configuration\n");
            probe.stop();
            return 1;
        }
    }
    probe.stop();
    // Start a detached copy of ourselves running in the foreground mode.
    const std::string exePath = selfExe(self);
    const std::string logPath = o.logDir + "/wonemu.log";
    std::vector<std::string> args = {exePath, "--log-dir", o.logDir, "--client-binary", o.clientBinary, "--auth-key-profile",
                                     o.authKeyProfile, "--community-db", cfg.communityDb, "--bind-address", o.bindAddress,
                                     "--tribesnext-master-url", o.tribesnextUrl, "--backends", formatBackends(cfg.backends),
                                     "--cd-key-policy", o.cdKeyPolicy, "--cd-key-product", o.cdKeyProduct,
                                     "--private-store", cfg.tribesnextStoreDirs[0] + "/private.store"};
    if (!o.meshSidecar.empty()) { args.push_back("--mesh-sidecar"); args.push_back(o.meshSidecar); }
    if (!o.meshListen.empty()) { args.push_back("--mesh-listen"); args.push_back(o.meshListen); }
    for (const std::string& peer : o.meshBootstrapPeers) { args.push_back("--mesh-bootstrap"); args.push_back(peer); }
    if (!o.advertiseAddress.empty()) { args.push_back("--advertise-address"); args.push_back(o.advertiseAddress); }
    for (int s = 0; s < 5; ++s) { args.push_back(std::string("--") + kServiceNames[s] + "-port"); args.push_back(std::to_string(o.ports[s])); }
    if (o.refresh) args.push_back("--refresh-tribesnext");
    if (!o.accountCreation) args.push_back("--no-account-creation");
    if (!o.motdEditors.empty()) { args.push_back("--motd-editors"); args.push_back(o.motdEditors); }
#ifdef _WIN32
    SECURITY_ATTRIBUTES sa{sizeof(sa), nullptr, TRUE};
    HANDLE log = CreateFileW(std::filesystem::u8path(logPath).c_str(), FILE_APPEND_DATA,
                             FILE_SHARE_READ | FILE_SHARE_WRITE, &sa, OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL, nullptr);
    HANDLE nul = CreateFileW(L"NUL", GENERIC_READ, FILE_SHARE_READ | FILE_SHARE_WRITE, &sa, OPEN_EXISTING, 0, nullptr);
    if (log == INVALID_HANDLE_VALUE || nul == INVALID_HANDLE_VALUE) {
        if (log != INVALID_HANDLE_VALUE) CloseHandle(log);
        if (nul != INVALID_HANDLE_VALUE) CloseHandle(nul);
        fprintf(stderr, "Cannot open service log or input\n");
        return 1;
    }
    HANDLE child = startWindowsProcess(args, nul, log, log, CREATE_NO_WINDOW);
    CloseHandle(nul); CloseHandle(log);
    if (!child) { fprintf(stderr, "Cannot start wonemu\n"); return 1; }
#else
    pid_t pid = fork();
    if (pid < 0) { perror("fork"); return 1; }
    if (pid == 0) {
        setsid();
        int fd = open(logPath.c_str(), O_CREAT | O_WRONLY | O_APPEND, 0600);
        int nul = open("/dev/null", O_RDONLY);
        if (fd < 0 || nul < 0) _exit(127);
        dup2(nul, 0); dup2(fd, 1); dup2(fd, 2);
        close(nul); close(fd);
        std::vector<char*> cargs;
        for (std::string& a : args) cargs.push_back(a.data());
        cargs.push_back(nullptr);
        execvp(exePath.c_str(), cargs.data());
        _exit(127);
    }
#endif
    for (int i = 0; i < 50; ++i) {
        const std::string up = health(directoryPort, o.bindAddress);
        if (!up.empty()) {
            printf("[wonemu] Ready (PID %lld); logs: %s\n", (long long)Json::parse(up).find("pid")->asInt(), o.logDir.c_str());
#ifdef _WIN32
            CloseHandle(child);
#endif
            return 0;
        }
#ifdef _WIN32
        if (WaitForSingleObject(child, 0) == WAIT_OBJECT_0) {
            CloseHandle(child);
#else
        int status = 0;
        if (waitpid(pid, &status, WNOHANG) == pid) {
#endif
            if (!health(directoryPort, o.bindAddress).empty()) return 0;
            fprintf(stderr, "wonemu failed to bind/start; see %s\n", logPath.c_str());
            return 1;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds(100));
    }
#ifdef _WIN32
    TerminateProcess(child, 1);
    WaitForSingleObject(child, INFINITE);
    CloseHandle(child);
#else
    kill(pid, SIGTERM);
    waitpid(pid, nullptr, 0);
#endif
    fprintf(stderr, "wonemu readiness timeout; see %s\n", logPath.c_str());
    return 1;
}

}  // namespace

int main(int argc, char** argv) {
    Options o;
    if (!parseArgs(argc, argv, o)) return 2;
    try {
        if (o.action == "cdkey") {
            printf("%s\n", generateCdKey(o.cdKeyProduct).c_str());
            return 0;
        }
        if (o.action == "reserve") {
            makeStateDir(o.logDir);
            CommunityStore store(o.communityDb.empty() ? o.logDir + "/community.sqlite3" : o.communityDb);
            Profile p = store.reserveLocalAccount(o.reserveUser, localAuthUserId(o.reserveUser));
            printf("[wonemu] Reserved local account %s; enter its chosen password at the game login screen.\n", p.username.c_str());
            return 0;
        }
        if (o.action == "stop") {
            if (health(o.ports[0], o.bindAddress).empty()) {
                fprintf(stderr, "No identified wonemu service is listening\n");
                return 1;
            }
            if (!stopService(o.ports[0], o.bindAddress)) { fprintf(stderr, "Unexpected stop response\n"); return 1; }
            printf("[wonemu] Stopping local service\n");
            return 0;
        }
        if (o.action == "ensure") return ensure(o, argv[0]);
        return runForeground(o);
    } catch (const WonError& e) {
        fprintf(stderr, "[wonemu] ERROR: %s\n", e.what());
        return 1;
    }
}
