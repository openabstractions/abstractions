// First chat call through OpenAbstractions' OpenAI-compatible address.
//
//   Windows (MSVC):  cl /EHsc /std:c++17 main.cpp /Fe:first-chat.exe
//   Windows (MinGW): g++ -std=c++17 main.cpp -o first-chat.exe -lws2_32
//   Linux, macOS:    c++ -std=c++17 main.cpp -o first-chat
//   ./first-chat [model] [prompt]
//
// OPENAI_BASE_URL is the address the Panel shows (default
// http://127.0.0.1:8793/v1) and OPENAI_API_KEY any text (default oa). With no
// model named, the first model the address lists answers. Only the standard
// library and the platform's sockets are used: one HTTP/1.0 request per call
// over a loopback socket. An application would use its HTTP and JSON
// libraries.
#include <cstdio>
#include <cstdlib>
#include <iostream>
#include <string>

#ifdef _WIN32
#include <winsock2.h>
#include <ws2tcpip.h>
#pragma comment(lib, "ws2_32.lib")
using socket_t = SOCKET;
static void close_socket(socket_t s) { closesocket(s); }
#else
#include <netdb.h>
#include <sys/socket.h>
#include <unistd.h>
using socket_t = int;
static const socket_t INVALID_SOCKET = -1;
static void close_socket(socket_t s) { close(s); }
#endif

[[noreturn]] static void fail(const std::string& message) {
    std::cerr << message << "\n";
    std::exit(1);
}

static std::string env(const char* name, const char* fallback) {
    const char* value = std::getenv(name);
    return value && *value ? value : fallback;
}

// call sends body (GET when empty) to path under base and returns the reply
// body of a 200 reply.
static std::string call(const std::string& base, const std::string& key, const std::string& path, const std::string& body) {
    if (base.rfind("http://", 0) != 0) fail("OPENAI_BASE_URL must start with http://");
    std::string rest = base.substr(7), prefix;
    if (auto slash = rest.find('/'); slash != std::string::npos) prefix = rest.substr(slash), rest.resize(slash);
    auto colon = rest.rfind(':');
    std::string host = rest.substr(0, colon), port = colon == std::string::npos ? "80" : rest.substr(colon + 1);
    if (host.size() > 1 && host.front() == '[') host = host.substr(1, host.size() - 2);
    addrinfo hints{}, *found = nullptr;
    hints.ai_socktype = SOCK_STREAM;
    if (getaddrinfo(host.c_str(), port.c_str(), &hints, &found) != 0) fail(base + ": the address does not resolve");
    socket_t s = INVALID_SOCKET;
    for (addrinfo* a = found; a && s == INVALID_SOCKET; a = a->ai_next) {
        s = socket(a->ai_family, a->ai_socktype, a->ai_protocol);
        if (s != INVALID_SOCKET && connect(s, a->ai_addr, static_cast<int>(a->ai_addrlen)) != 0) close_socket(s), s = INVALID_SOCKET;
    }
    freeaddrinfo(found);
    if (s == INVALID_SOCKET) fail(base + ": nothing listens there; turn the gateway on in the Panel");
    std::string request = std::string(body.empty() ? "GET " : "POST ") + prefix + path + " HTTP/1.0\r\nHost: " + rest +
                          "\r\nAuthorization: Bearer " + key + "\r\nContent-Type: application/json\r\nContent-Length: " +
                          std::to_string(body.size()) + "\r\n\r\n" + body;
    for (size_t sent = 0; sent < request.size();) {
        int n = send(s, request.data() + sent, static_cast<int>(request.size() - sent), 0);
        if (n <= 0) fail("the request could not be sent");
        sent += static_cast<size_t>(n);
    }
    std::string reply;
    char buffer[4096];
    for (int n; (n = recv(s, buffer, sizeof buffer, 0)) > 0;) reply.append(buffer, static_cast<size_t>(n));
    close_socket(s);
    auto split = reply.find("\r\n\r\n");
    std::string head = reply.substr(0, split), content = split == std::string::npos ? "" : reply.substr(split + 4);
    if (head.find(" 200 ") == std::string::npos) fail(path + " " + head.substr(0, head.find("\r\n")) + ": " + content);
    return content;
}

static void put_utf8(std::string& out, unsigned code) {
    if (code < 0x80) out += static_cast<char>(code);
    else if (code < 0x800) out += static_cast<char>(0xC0 | code >> 6), out += static_cast<char>(0x80 | (code & 0x3F));
    else out += static_cast<char>(0xE0 | code >> 12), out += static_cast<char>(0x80 | (code >> 6 & 0x3F)), out += static_cast<char>(0x80 | (code & 0x3F));
}

// string_after returns the JSON string value that follows the first
// occurrence of name after from, with its escapes decoded; empty when absent.
static std::string string_after(const std::string& json, const std::string& from, const std::string& name) {
    auto at = json.find(from);
    if (at == std::string::npos || (at = json.find("\"" + name + "\":", at)) == std::string::npos) return "";
    at = json.find('"', at + name.size() + 3);
    std::string out;
    for (size_t i = at + 1; at != std::string::npos && i < json.size(); ++i) {
        char c = json[i];
        if (c == '"') return out;
        if (c != '\\' || i + 1 >= json.size()) { out += c; continue; }
        switch (char e = json[++i]) {
            case 'n': out += '\n'; break;
            case 't': out += '\t'; break;
            case 'r': out += '\r'; break;
            case 'u': put_utf8(out, static_cast<unsigned>(std::strtoul(json.substr(i + 1, 4).c_str(), nullptr, 16))); i += 4; break;
            default: out += e;
        }
    }
    return "";
}

static std::string quoted(const std::string& text) {
    std::string out = "\"";
    for (unsigned char c : text) {
        if (c == '"' || c == '\\') out += '\\', out += static_cast<char>(c);
        else if (c < 0x20) { char code[8]; std::snprintf(code, sizeof code, "\\u%04x", c); out += code; }
        else out += static_cast<char>(c);
    }
    return out + "\"";
}

int main(int argc, char** argv) {
#ifdef _WIN32
    WSADATA wsa;
    if (WSAStartup(MAKEWORD(2, 2), &wsa) != 0) fail("Winsock did not start");
#endif
    std::string base = env("OPENAI_BASE_URL", "http://127.0.0.1:8793/v1"), key = env("OPENAI_API_KEY", "oa");
    while (!base.empty() && base.back() == '/') base.pop_back();
    std::string model = argc > 1 ? argv[1] : string_after(call(base, key, "/models", ""), "\"data\"", "id");
    if (model.empty()) fail("No model is served yet. Add one on the Panel's Models page.");
    std::string prompt = argc > 2 ? argv[2] : "Say hello in five words.";
    std::string reply = call(base, key, "/chat/completions",
                             "{\"model\":" + quoted(model) + ",\"messages\":[{\"role\":\"user\",\"content\":" + quoted(prompt) + "}]}");
    std::string content = string_after(reply, "\"message\"", "content");
    if (content.empty()) fail(reply);
    std::cout << content << "\n";
}
