#pragma once

#include <algorithm>
#include <cstdio>
#include <ctime>
#include <filesystem>
#include <string>
#ifdef _WIN32
#ifndef NOMINMAX
#define NOMINMAX
#endif
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <windows.h>
#include <sddl.h>
#else
#include <sys/stat.h>
#include <unistd.h>
#endif

namespace won {
inline void makeDirectory(const std::string& path, unsigned mode) {
#ifdef _WIN32
    (void)mode;
    std::error_code ec;
    std::filesystem::create_directory(std::filesystem::u8path(path), ec);
#else
    mkdir(path.c_str(), mode);
#endif
}
inline void restrictFile(const std::string& path, unsigned mode) {
#ifdef _WIN32
    // Windows permissions are set at creation by writePrivateFile.
    (void)path; (void)mode;
#else
    chmod(path.c_str(), mode);
#endif
}
inline void localTime(std::time_t t, std::tm& out) {
#ifdef _WIN32
    localtime_s(&out, &t);
#else
    localtime_r(&t, &out);
#endif
}
inline void utcTime(std::time_t t, std::tm& out) {
#ifdef _WIN32
    gmtime_s(&out, &t);
#else
    gmtime_r(&t, &out);
#endif
}
inline int processId() {
#ifdef _WIN32
    return static_cast<int>(GetCurrentProcessId());
#else
    return getpid();
#endif
}

#ifdef _WIN32
// Create a new file with a protected DACL granting access to the current user
// and SYSTEM. Publish it with an atomic rename only after the write succeeds.
inline bool writePrivateFile(const std::string& path, const std::string& data) {
    HANDLE token = nullptr;
    if (!OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &token)) return false;
    DWORD size = 0;
    GetTokenInformation(token, TokenUser, nullptr, 0, &size);
    std::string storage(size, '\0');
    bool ok = size && GetTokenInformation(token, TokenUser, storage.data(), size, &size);
    CloseHandle(token);
    if (!ok) return false;
    LPWSTR sid = nullptr;
    if (!ConvertSidToStringSidW(reinterpret_cast<TOKEN_USER*>(storage.data())->User.Sid, &sid)) return false;
    std::wstring sddl = L"D:P(A;;FA;;;" + std::wstring(sid) + L")(A;;FA;;;SY)";
    LocalFree(sid);
    PSECURITY_DESCRIPTOR descriptor = nullptr;
    if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(sddl.c_str(), SDDL_REVISION_1, &descriptor, nullptr))
        return false;
    SECURITY_ATTRIBUTES sa{sizeof(sa), descriptor, FALSE};
    static LONG sequence = 0;
    auto target = std::filesystem::u8path(path);
    auto tmp = target;
    tmp += L".tmp-" + std::to_wstring(GetCurrentProcessId()) + L"-" + std::to_wstring(InterlockedIncrement(&sequence));
    HANDLE file = CreateFileW(tmp.c_str(), GENERIC_WRITE, 0, &sa, CREATE_NEW, FILE_ATTRIBUTE_NORMAL, nullptr);
    LocalFree(descriptor);
    if (file == INVALID_HANDLE_VALUE) return false;
    size_t offset = 0;
    while (offset < data.size()) {
        DWORD written = 0;
        DWORD count = static_cast<DWORD>(std::min(data.size() - offset, size_t(0x7fffffff)));
        if (!WriteFile(file, data.data() + offset, count, &written, nullptr) || !written) break;
        offset += written;
    }
    ok = offset == data.size();
    if (!CloseHandle(file)) ok = false;
    if (ok) ok = MoveFileExW(tmp.c_str(), target.c_str(), MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH) != 0;
    if (!ok) DeleteFileW(tmp.c_str());
    return ok;
}
#endif
} // namespace won
