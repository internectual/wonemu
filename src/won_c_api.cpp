#include "won/won_c.h"

#include "won/cd_key.h"
#include "won/won_backends.h"
#include "won/won_crypto.h"
#include "won/won_emulator.h"
#include "won/won_json.h"
#include "won/won_master.h"

#include <cstdlib>
#include <cstring>
#include <memory>
#include <string>
#include <sys/stat.h>

using namespace won;

namespace {

char* dupStr(const std::string& s) {
    char* p = static_cast<char*>(std::malloc(s.size() + 1));
    if (p) std::memcpy(p, s.c_str(), s.size() + 1);
    return p;
}

void setErr(char** out_err, const std::string& msg) {
    if (out_err) *out_err = dupStr(msg);
}

std::string tnUrl(const char* url) {
    return (url && *url) ? std::string(url) : std::string(kTribesNextMasterUrl);
}

std::string prodName(const char* product) {
    return (product && *product) ? std::string(product) : std::string("Tribes2");
}

Json sourcesToJson(const std::vector<MasterSource>& sources) {
    Json arr = Json::array();
    for (const auto& s : sources) {
        Json pair = Json::array();
        const char* kind = s.kind == MasterSource::Kind::TribesNext ? "tribesnext"
                         : s.kind == MasterSource::Kind::Lan        ? "lan"
                                                                    : "torque";
        pair.push(kind);
        pair.push(s.address);
        arr.push(pair);
    }
    return arr;
}

std::vector<MasterSource> sourcesFromJson(const Json& arr) {
    if (!arr.isArray()) throw WonError("master_sources must be a list of [kind, address] pairs");
    std::vector<MasterSource> out;
    for (const auto& item : arr.items()) {
        if (!item.isArray() || item.items().size() != 2 ||
            !item.items()[0].isString() || !item.items()[1].isString()) {
            throw WonError("each master source must be [kind, address]");
        }
        const std::string& kind = item.items()[0].asString();
        const std::string& addr = item.items()[1].asString();
        MasterSource s;
        if (kind == "tribesnext") s.kind = MasterSource::Kind::TribesNext;
        else if (kind == "lan") s.kind = MasterSource::Kind::Lan;
        else if (kind == "torque") s.kind = MasterSource::Kind::Torque;
        else throw WonError("Unknown master-server source: " + kind);
        s.address = addr;
        out.push_back(std::move(s));
    }
    return out;
}

std::string dirOf(const std::string& p) {
    const size_t slash = p.rfind('/');
    return slash == std::string::npos ? "." : p.substr(0, slash);
}

}  // namespace

struct won_emulator {
    std::unique_ptr<Emulator> impl;
};

extern "C" {

void won_free_string(char* str) { std::free(str); }

const char* won_identity(void) { return "T2LAUNCH-WONEMU/1"; }

const char* won_tribesnext_master_url(void) { return kTribesNextMasterUrl; }

char* won_backend_kinds_json(void) {
    Json root = Json::object();
    Json tn = Json::object();
    tn.set("auth", Json());
    tn.set("master", "url");
    tn.set("irc", "chat");
    root.set("tribesnext", tn);

    Json nat = Json::object();
    nat.set("auth", Json());
    nat.set("master", Json());
    nat.set("irc", Json());
    root.set("native", nat);

    Json tq = Json::object();
    tq.set("master", "endpoint");
    root.set("torque", tq);
    return dupStr(root.dump());
}

char* won_default_backends_json(const char* tribesnext_url) {
    return dupStr(formatBackends(defaultBackends(tnUrl(tribesnext_url))));
}

int won_parse_backends_json(const char* spec_json, const char* tribesnext_url, char** out_json, char** out_err) {
    if (out_json) *out_json = nullptr;
    if (out_err) *out_err = nullptr;
    try {
        const auto parsed = parseBackends(spec_json ? spec_json : "", tnUrl(tribesnext_url));
        if (out_json) *out_json = dupStr(formatBackends(parsed));
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

int won_parse_master_sources_json(const char* spec, const char* tribesnext_url, char** out_json, char** out_err) {
    if (out_json) *out_json = nullptr;
    if (out_err) *out_err = nullptr;
    try {
        const auto sources = parseMasterSources(spec ? spec : "", tnUrl(tribesnext_url));
        if (out_json) *out_json = dupStr(sourcesToJson(sources).dump());
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

int won_master_backend_sources_json(const char* choice, const char* tribesnext_url, char** out_json, char** out_err) {
    if (out_json) *out_json = nullptr;
    if (out_err) *out_err = nullptr;
    try {
        const auto sources = masterBackendSources(choice ? choice : "", tnUrl(tribesnext_url));
        if (out_json) *out_json = dupStr(sourcesToJson(sources).dump());
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

int won_backends_from_master_sources_json(const char* sources_json, const char* tribesnext_url,
                                          char** out_json, char** out_err) {
    if (out_json) *out_json = nullptr;
    if (out_err) *out_err = nullptr;
    try {
        const Json parsed = Json::parse(sources_json ? sources_json : "[]");
        const auto sources = sourcesFromJson(parsed);
        const auto backends = backendsFromMasterSources(sources, tnUrl(tribesnext_url));
        if (out_json) *out_json = dupStr(formatBackends(backends));
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

int won_backends_master_sources_json(const char* backends_json, const char* tribesnext_url,
                                     char** out_json, char** out_err) {
    if (out_json) *out_json = nullptr;
    if (out_err) *out_err = nullptr;
    try {
        const auto backends = parseBackends(backends_json ? backends_json : "[]", tnUrl(tribesnext_url));
        const auto sources = backendsMasterSources(backends);
        if (out_json) *out_json = dupStr(sourcesToJson(sources).dump());
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

int won_generate_cd_key(const char* product, char** out_key, char** out_err) {
    if (out_key) *out_key = nullptr;
    if (out_err) *out_err = nullptr;
    try {
        if (out_key) *out_key = dupStr(generateCdKey(prodName(product)));
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

int won_cd_key_is_valid(const char* key, const char* product) {
    if (!key) return 0;
    return isValidCdKey(key, prodName(product)) ? 1 : 0;
}

uint32_t won_local_auth_user_id(const char* username) {
    return localAuthUserId(username ? username : "");
}

uint32_t won_legacy_local_auth_user_id(const char* username) {
    return legacyLocalAuthUserId(username ? username : "");
}

won_emulator_t* won_emulator_create(const char* config_json, char** out_err) {
    if (out_err) *out_err = nullptr;
    try {
        EmulatorConfig cfg;
        cfg.autoBackends = true;
        if (config_json && *config_json) {
            const Json j = Json::parse(config_json);
            if (!j.isObject()) throw WonError("config_json must be an object");
            auto strField = [&](const char* k, std::string& dst) {
                if (const Json* v = j.find(k); v && v->isString()) dst = v->asString();
            };
            auto boolField = [&](const char* k, bool& dst) {
                if (const Json* v = j.find(k); v && v->isBool()) dst = v->asBool();
            };
            strField("bind", cfg.bind);
            strField("advertise", cfg.advertise);
            strField("state_dir", cfg.stateDir);
            strField("client_binary", cfg.clientBinary);
            strField("community_db", cfg.communityDb);
            strField("master_sources", cfg.masterSources);
            strField("tribesnext_master_url", cfg.tribesnextMasterUrl);
            strField("cd_key_product", cfg.cdKeyProduct);
            if (const Json* v = j.find("base_port"); v && v->type() == Json::Type::Number)
                cfg.basePort = static_cast<int>(v->asInt());
            if (const Json* v = j.find("ports"); v && v->isArray() && v->items().size() == 5) {
                for (size_t i = 0; i < 5; ++i) cfg.ports[i] = static_cast<int>(v->items()[i].asInt());
            }
            boolField("empty_directory", cfg.emptyDirectory);
            boolField("account_creation", cfg.accountCreation);
            boolField("refresh_tribesnext", cfg.refreshTribesnext);
            boolField("native_auth_profile", cfg.nativeAuthProfile);
            boolField("auto_enroll", cfg.autoEnroll);
            if (const Json* v = j.find("cd_key_policy"); v && v->isString())
                cfg.cdKeyPolicy = parseCdKeyPolicy(v->asString(), CdKeyPolicy::Strict);
            if (const Json* v = j.find("backends")) {
                if (v->isString() && !v->asString().empty())
                    cfg.backends = parseBackends(v->asString(), cfg.tribesnextMasterUrl);
                else if (v->isArray())
                    cfg.backends = parseBackends(v->dump(), cfg.tribesnextMasterUrl);
            }
            if (const Json* v = j.find("motd_editors"); v && v->isArray()) {
                for (const auto& item : v->items())
                    if (item.isString() && !item.asString().empty()) cfg.motdEditors.push_back(item.asString());
            }
            if (!cfg.clientBinary.empty()) {
                struct stat st;
                if (stat(cfg.clientBinary.c_str(), &st) == 0)
                    cfg.rootGroup = verifierGroupFromElf(cfg.clientBinary);
                if (cfg.tribesnextStoreDirs.empty())
                    cfg.tribesnextStoreDirs.push_back(dirOf(cfg.clientBinary) + "/base");
            }
        }
        auto handle = std::make_unique<won_emulator>();
        handle->impl = std::make_unique<Emulator>(cfg);
        return handle.release();
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return nullptr;
    }
}

int won_emulator_start(won_emulator_t* emu, char** out_err) {
    if (out_err) *out_err = nullptr;
    if (!emu || !emu->impl) {
        setErr(out_err, "invalid emulator handle");
        return -1;
    }
    try {
        emu->impl->start();
        return 0;
    } catch (const std::exception& e) {
        setErr(out_err, e.what());
        return -1;
    }
}

void won_emulator_stop(won_emulator_t* emu) {
    if (emu && emu->impl) emu->impl->stop();
}

void won_emulator_destroy(won_emulator_t* emu) {
    delete emu;
}

char* won_emulator_identity_json(won_emulator_t* emu) {
    if (!emu || !emu->impl) return nullptr;
    return dupStr(emu->impl->identityJson());
}

int won_emulator_port(won_emulator_t* emu, int service_index) {
    if (!emu || !emu->impl) return -1;
    const auto p = emu->impl->ports();
    switch (service_index) {
        case 0: return p.directory;
        case 1: return p.auth;
        case 2: return p.dbproxy;
        case 3: return p.irc;
        case 4: return p.master;
        default: return -1;
    }
}

}  // extern "C"
