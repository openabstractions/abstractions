#include <abstraction/ipc/frame.hpp>
#include <abstraction/logging/rec.h>
#include <cstdlib>
#include <iostream>

// One version-1 record of msg at level 0, as an application's handler builds it.
static abstraction::logging::Record record_of(std::string msg, std::map<std::string, std::string> attrs = {}) {
    abstraction::logging::Record record;
    record.schema = 1;
    record.time = "2026-09-11T12:00:00.000000Z";
    record.level = 0;
    record.msg = std::move(msg);
    record.attrs = std::move(attrs);
    abstraction::logging::Attestation self;
    self.by = "self";
    self.uid = self.gid = self.pid = -1;
    record.identity.push_back(std::move(self));
    return record;
}

int main(int argc, char** argv) {
    if (argc != 2) return 2;
    // This capability fixture supplies its provider explicitly, from the
    // endpoint its runner hands it. The separate facade fixture proves runtime
    // resolution.
    const char* endpoint = std::getenv("ABSTRACTION_LOG_ENDPOINT");
    abstraction::ipc::FrameTransport transport(endpoint ? endpoint : "", 2000, abstraction::ipc::kDefaultMaxFrame);
    abstraction::logging::SinkClient<abstraction::ipc::FrameTransport> client(transport);
    const std::string mode = argv[1];
    if (mode == "write") {
        client.write(record_of("from cpp\nsecond line \xE2\x98\x83", {{"language", "cpp"}, {"empty", ""}}));
    } else if (mode == "bad-schema") {
        abstraction::logging::Record record;
        record.schema = 2;
        record.time = "2026-09-11T12:00:00.000000Z";
        record.msg = "must not be written";
        bool refused = false;
        try { client.write(record); } catch (const std::exception&) { refused = true; }
        if (!refused) return 1;
    } else if (mode == "absent") {
        bool refused = false;
        try { client.write(record_of("must not create local state")); } catch (const std::exception&) { refused = true; }
        if (!refused) return 1;
    } else return 2;
    std::cout << "PASS: C++ " << mode << '\n';
}
