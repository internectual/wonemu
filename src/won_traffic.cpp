#include "won/platform_file.h"
#include "won/won_traffic.h"

#include "won/hash.h"

#include <ctime>
#include <chrono>
#ifndef _WIN32
#include <fcntl.h>
#include <unistd.h>
#endif

namespace won {

void TrafficLog::open(const std::string& path) {
    std::lock_guard<std::mutex> lock(mu_);
    if (file_) { fclose(file_); file_ = nullptr; }
    if (path.empty()) return;
    const size_t slash = path.rfind('/');
    if (slash != std::string::npos && slash > 0) {
        const std::string dir = path.substr(0, slash);
        makeDirectory(dir.c_str(), 0700);
        restrictFile(dir.c_str(), 0700);
    }
    std::error_code ec;
    if (std::filesystem::file_size(path, ec) > kMaxBytes && !ec)
        std::filesystem::rename(path, path + ".1", ec);
#ifdef _WIN32
    file_ = _wfopen(std::filesystem::u8path(path).c_str(), L"ab");
#else
    int fd = ::open(path.c_str(), O_CREAT | O_WRONLY | O_APPEND, 0600);
    if (fd < 0) return;
    fchmod(fd, 0600);
    file_ = fdopen(fd, "a");
    if (!file_) ::close(fd);
#endif
    if (file_) setvbuf(file_, nullptr, _IOLBF, 0);
}

void TrafficLog::close() {
    std::lock_guard<std::mutex> lock(mu_);
    if (file_) { fclose(file_); file_ = nullptr; }
}

void TrafficLog::event(const std::string& name, Json fields) {
    std::lock_guard<std::mutex> lock(mu_);
    if (!file_) return;
    char stamp[48];
    const auto now = std::chrono::system_clock::now();
    const auto micros = std::chrono::duration_cast<std::chrono::microseconds>(now.time_since_epoch());
    std::time_t seconds = std::chrono::system_clock::to_time_t(now);
    tm t{};
    utcTime(seconds, t);
    snprintf(stamp, sizeof stamp, "%04d-%02d-%02dT%02d:%02d:%02d.%06ld+00:00", t.tm_year + 1900, t.tm_mon + 1, t.tm_mday,
             t.tm_hour, t.tm_min, t.tm_sec, static_cast<long>(micros.count() % 1000000));
    Json record = Json::object();
    record.set("time", stamp);
    record.set("event", name);
    if (fields.isObject())
        for (const auto& m : fields.members()) record.set(m.first, m.second);
    const std::string line = record.dump() + "\n";
    fwrite(line.data(), 1, line.size(), file_);
}

Json frameDigest(const Bytes& data) {
    Json j = Json::object();
    j.set("bytes", (int64_t)data.size());
    j.set("sha256", hexEncode(sha256(data)));
    return j;
}

}  // namespace won
