#include <abstraction/ipc/client.h>

#include <inttypes.h>
#include <stdio.h>
#include <string.h>

#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

struct calls {
    const char* head;
    const char* tail;
    unsigned count;
    uint32_t remaining[2];
    char frames[2][4096];
};

static oa_ipc_status retime(void* opaque, uint32_t remaining, const void** frame, size_t* length) {
    struct calls* calls = opaque;
    const unsigned i = calls->count;
    if (i >= 2) return OA_IPC_INTERNAL_ERROR;
    int n = snprintf(calls->frames[i], sizeof calls->frames[i],
                     "%s%" PRIu32 "%s", calls->head, remaining, calls->tail);
    if (n < 0 || (size_t)n >= sizeof calls->frames[i]) return OA_IPC_INVALID_ARGUMENT;
    calls->remaining[i] = remaining;
    calls->count += 1;
    *frame = calls->frames[i];
    *length = (size_t)n;
    return OA_IPC_OK;
}

int main(int argc, char** argv) {
    if (argc != 5 || !(oa_ipc_features() & OA_IPC_FEATURE_TIMED_CALL)) return 2;
#ifdef _WIN32
    // Keep the generated response bytes unchanged across this test's stdout.
    if (_setmode(_fileno(stdout), _O_BINARY) < 0) return 2;
#endif
    struct calls calls = {0};
    calls.head = argv[3];
    calls.tail = argv[4];
    const char* request = argv[2];
    oa_ipc_reply* reply = NULL;
    size_t sent = 0, size = 0;
    oa_ipc_status status = oa_ipc_session_call_timed(argv[1], strlen(argv[1]),
        5000, NULL, NULL, request, strlen(request), 4096, 0,
        retime, &calls, &reply, &sent);
    const unsigned char* body = oa_ipc_reply_data(reply, &size);
    const char* final_request = calls.count ? calls.frames[calls.count - 1] : request;
    int ok = status == OA_IPC_OK && body && sent == strlen(final_request);
    if (ok) {
        ok = printf("%u %" PRIu32 " %" PRIu32 "\n", calls.count, calls.remaining[0],
                    calls.remaining[1]) > 0 && fwrite(body, 1, size, stdout) == size && fflush(stdout) == 0;
    } else {
        fprintf(stderr, "timed ABI status %d, sent %zu, rebuilt %u\n", (int)status, sent, calls.count);
    }
    oa_ipc_reply_release(reply);
    return ok ? 0 : 1;
}
