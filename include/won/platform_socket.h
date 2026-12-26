#pragma once

#include <algorithm>
#include <cstdint>
#include <climits>
#include <cstring>
#ifdef _WIN32
#ifndef NOMINMAX
#define NOMINMAX
#endif
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <winsock2.h>
#include <ws2tcpip.h>
#else
#include <arpa/inet.h>
#include <cerrno>
#include <fcntl.h>
#include <netdb.h>
#include <netinet/in.h>
#include <netinet/tcp.h>
#include <poll.h>
#include <sys/socket.h>
#include <unistd.h>
#endif

namespace won {
#ifdef _WIN32
using Socket = intptr_t;
using SocketLength = int;
constexpr int kShutdownBoth = SD_BOTH;
inline bool ensureSockets() {
    struct Runtime {
        int result;
        Runtime() { WSADATA data; result = WSAStartup(MAKEWORD(2, 2), &data); }
        ~Runtime() { if (!result) WSACleanup(); }
    };
    static Runtime runtime;
    return runtime.result == 0;
}
inline const char* socketErrorText() { return "Winsock error"; }
inline void closeSocket(Socket s) { closesocket(static_cast<SOCKET>(s)); }
inline bool socketInterrupted() { return WSAGetLastError() == WSAEINTR; }
inline bool socketWouldBlock() {
    int e = WSAGetLastError();
    return e == WSAEWOULDBLOCK || e == WSAETIMEDOUT;
}
inline bool socketConnecting() { return WSAGetLastError() == WSAEWOULDBLOCK; }
inline bool socketNonblocking(Socket s, bool on) {
    u_long mode = on ? 1 : 0;
    return ioctlsocket(static_cast<SOCKET>(s), FIONBIO, &mode) == 0;
}
inline int socketOption(Socket s, int level, int option, const void* value, int size) {
    return setsockopt(static_cast<SOCKET>(s), level, option, static_cast<const char*>(value), size);
}
inline int socketGetOption(Socket s, int level, int option, void* value, SocketLength* size) {
    return getsockopt(static_cast<SOCKET>(s), level, option, static_cast<char*>(value), size);
}
inline int socketSend(Socket s, const void* data, size_t size) {
    return send(static_cast<SOCKET>(s), static_cast<const char*>(data), static_cast<int>(std::min(size, size_t(INT_MAX))), 0);
}
inline int socketRecv(Socket s, void* data, size_t size) {
    return recv(static_cast<SOCKET>(s), static_cast<char*>(data), static_cast<int>(std::min(size, size_t(INT_MAX))), 0);
}
inline bool waitSocket(Socket s, bool write, int ms) {
    fd_set ready, errors;
    FD_ZERO(&ready); FD_SET(static_cast<SOCKET>(s), &ready);
    FD_ZERO(&errors); FD_SET(static_cast<SOCKET>(s), &errors);
    timeval tv{ms / 1000, (ms % 1000) * 1000};
    return select(0, write ? nullptr : &ready, write ? &ready : nullptr, &errors, &tv) > 0;
}
#else
using Socket = int;
using SocketLength = socklen_t;
constexpr int kShutdownBoth = SHUT_RDWR;
inline bool ensureSockets() { return true; }
inline const char* socketErrorText() { return strerror(errno); }
inline void closeSocket(Socket s) { ::close(s); }
inline bool socketInterrupted() { return errno == EINTR; }
inline bool socketWouldBlock() { return errno == EAGAIN || errno == EWOULDBLOCK; }
inline bool socketConnecting() { return errno == EINPROGRESS; }
inline bool socketNonblocking(Socket s, bool on) {
    int flags = fcntl(s, F_GETFL, 0);
    return flags >= 0 && fcntl(s, F_SETFL, on ? flags | O_NONBLOCK : flags & ~O_NONBLOCK) == 0;
}
inline int socketOption(Socket s, int level, int option, const void* value, int size) {
    return setsockopt(s, level, option, value, size);
}
inline int socketGetOption(Socket s, int level, int option, void* value, SocketLength* size) {
    return getsockopt(s, level, option, value, size);
}
inline auto socketSend(Socket s, const void* data, size_t size) {
#ifdef MSG_NOSIGNAL
    return send(s, data, size, MSG_NOSIGNAL);
#else
    return send(s, data, size, 0);
#endif
}
inline auto socketRecv(Socket s, void* data, size_t size) { return recv(s, data, size, 0); }
inline bool waitSocket(Socket s, bool write, int ms) {
    pollfd p{s, static_cast<short>(write ? POLLOUT : POLLIN), 0};
    return poll(&p, 1, ms) > 0;
}
#endif
} // namespace won
