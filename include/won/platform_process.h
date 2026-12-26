#pragma once
#ifdef _WIN32
#include "won/platform_file.h"
#include <vector>

namespace won {
inline std::wstring wideArgument(const std::string& s) {
    if (s.empty()) return {};
    int n = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s.data(), static_cast<int>(s.size()), nullptr, 0);
    if (!n) return {};
    std::wstring result(n, L'\0');
    MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s.data(), static_cast<int>(s.size()), result.data(), n);
    return result;
}
// Windows command-line quoting follows the C runtime's backslash/quote rules.
inline std::wstring quoteArgument(const std::wstring& arg) {
    std::wstring out = L"\"";
    size_t slashes = 0;
    for (wchar_t c : arg) {
        if (c == L'\\') { ++slashes; continue; }
        if (c == L'"') out.append(slashes * 2 + 1, L'\\');
        else out.append(slashes, L'\\');
        slashes = 0;
        out += c;
    }
    out.append(slashes * 2, L'\\');
    return out + L"\"";
}
inline HANDLE startWindowsProcess(const std::vector<std::string>& args, HANDLE input, HANDLE output,
                                  HANDLE error, DWORD flags = 0) {
    std::wstring command;
    for (const auto& arg : args) {
        auto wide = wideArgument(arg);
        if (!arg.empty() && wide.empty()) return nullptr;
        if (!command.empty()) command += L' ';
        command += quoteArgument(wide);
    }
    STARTUPINFOEXW info{};
    info.StartupInfo.cb = sizeof(info);
    info.StartupInfo.dwFlags = STARTF_USESTDHANDLES;
    info.StartupInfo.hStdInput = input;
    info.StartupInfo.hStdOutput = output;
    info.StartupInfo.hStdError = error;
    HANDLE handles[] = {input, output, error};
    // Avoid duplicate handles in the explicit inheritance list.
    std::vector<HANDLE> unique;
    for (HANDLE h : handles)
        if (h && h != INVALID_HANDLE_VALUE && std::find(unique.begin(), unique.end(), h) == unique.end()) unique.push_back(h);
    SIZE_T size = 0;
    InitializeProcThreadAttributeList(nullptr, 1, 0, &size);
    std::vector<unsigned char> storage(size);
    info.lpAttributeList = reinterpret_cast<LPPROC_THREAD_ATTRIBUTE_LIST>(storage.data());
    if (!InitializeProcThreadAttributeList(info.lpAttributeList, 1, 0, &size)) return nullptr;
    bool ok = UpdateProcThreadAttribute(info.lpAttributeList, 0, PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
                                        unique.data(), unique.size() * sizeof(HANDLE), nullptr, nullptr) != 0;
    PROCESS_INFORMATION process{};
    if (ok) ok = CreateProcessW(nullptr, command.data(), nullptr, nullptr, TRUE,
                                flags | EXTENDED_STARTUPINFO_PRESENT, nullptr, nullptr, &info.StartupInfo, &process) != 0;
    DeleteProcThreadAttributeList(info.lpAttributeList);
    if (!ok) return nullptr;
    CloseHandle(process.hThread);
    return process.hProcess;
}
} // namespace won
#endif
