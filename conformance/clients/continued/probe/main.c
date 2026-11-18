/* The C client of the continued-request cases (IPC-S13): every call goes
   through the shared library's oa_ipc_session_call with OA_IPC_CALL_CONTINUED.
   Arguments: the endpoint, then one request per call, all placed at once on
   their own threads. A request is its length in bytes, prefixed "h:" to ask
   the receiver to hold it after its first part, cancelled when a line arrives
   on standard input, or "s:" for a call made without sessions. Byte i of a request is i % 251, and a held
   request starts with 'h'. Output: one line per call, "<status> <sent>
   <reply>", in argument order, then "growth <bytes>": how far the process's
   peak memory rose during the calls. In place of the requests, one word runs
   the stepwise calls (oa_ipc_call_begin, part, end, release):
   "early": 70 calls whose handler answers after the first part, each released
   without an end once a part finds the answer, then one ordinary call; prints "early <answered> <status>
   <reply>". "after-end": a part and an end after a call's end; prints their
   statuses. "two": two parts of one held call at once; prints both statuses. */
#include <abstraction/ipc/client.h>

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#include <windows.h>
#include <psapi.h>
typedef HANDLE thread_t;
#else
#include <pthread.h>
#include <sys/resource.h>
typedef pthread_t thread_t;
#endif

struct call {
    const char* endpoint;
    unsigned char* frame;
    size_t length;
    int held, single;
    oa_ipc_cancellation* cancel;
    oa_ipc_status status;
    size_t sent;
    char reply[256];
};

static unsigned long long peak_bytes(void) {
#ifdef _WIN32
    PROCESS_MEMORY_COUNTERS counters;
    if (!GetProcessMemoryInfo(GetCurrentProcess(), &counters, sizeof counters)) return 0;
    return counters.PeakPagefileUsage;
#else
    struct rusage usage;
    if (getrusage(RUSAGE_SELF, &usage)) return 0;
    return (unsigned long long)usage.ru_maxrss * 1024;
#endif
}

static void run(struct call* c) {
    oa_ipc_reply* reply = NULL;
    c->status = oa_ipc_session_call(c->endpoint, strlen(c->endpoint), 60000, c->cancel, NULL,
        c->frame, c->length, 4096, OA_IPC_CALL_CONTINUED | (c->single ? OA_IPC_CALL_SINGLE_EXCHANGE : 0), &reply, &c->sent);
    size_t size = 0;
    const unsigned char* data = oa_ipc_reply_data(reply, &size);
    if (size >= sizeof c->reply) size = sizeof c->reply - 1;
    if (data) memcpy(c->reply, data, size);
    c->reply[size] = 0;
    oa_ipc_reply_release(reply);
}

#ifdef _WIN32
static DWORD WINAPI start(LPVOID p) { run(p); return 0; }
static thread_t spawn(struct call* c) { return CreateThread(NULL, 0, start, c, 0, NULL); }
static void join(thread_t t) { WaitForSingleObject(t, INFINITE); CloseHandle(t); }
static DWORD WINAPI cancel_on_line(LPVOID p) {
#else
static void* start(void* p) { run(p); return NULL; }
static thread_t spawn(struct call* c) { thread_t t; pthread_create(&t, NULL, start, c); return t; }
static void join(thread_t t) { pthread_join(t, NULL); }
static void* cancel_on_line(void* p) {
#endif
    char line[16];
    if (fgets(line, sizeof line, stdin)) oa_ipc_cancellation_signal(p);
    return 0;
}

#define PART ((size_t)1 << 20)
static unsigned char* part_bytes(unsigned char first) {
    unsigned char* bytes = malloc(PART);
    if (!bytes) exit(2);
    for (size_t at = 0; at < PART; ++at) bytes[at] = (unsigned char)(at % 251);
    bytes[0] = first;
    return bytes;
}
static oa_ipc_call* begin(const char* endpoint, size_t length, oa_ipc_cancellation* cancel) {
    oa_ipc_call* call = NULL;
    oa_ipc_status status = oa_ipc_call_begin(endpoint, strlen(endpoint), 60000, cancel, NULL, length, 4096, 0, &call);
    if (status != OA_IPC_OK) { fprintf(stderr, "begin: status %d\n", (int)status); exit(1); }
    return call;
}
struct racer { oa_ipc_call* call; oa_ipc_cancellation* cancel; unsigned char* bytes; oa_ipc_status status; };
/* One of two parts sent at once: the one refused as busy cancels the call,
   which ends the other's wait. */
static void race(struct racer* r) {
    uint8_t answered = 0;
    r->status = oa_ipc_call_part(r->call, r->bytes, PART, &answered);
    if (r->status == OA_IPC_INVALID_ARGUMENT) oa_ipc_cancellation_signal(r->cancel);
}
#ifdef _WIN32
static DWORD WINAPI race_start(LPVOID p) { race(p); return 0; }
#else
static void* race_start(void* p) { race(p); return NULL; }
#endif
static int steps(const char* endpoint, const char* mode) {
    unsigned char* plain = part_bytes(0);
    oa_ipc_reply* reply = NULL;
    size_t sent = 0, size = 0;
    uint8_t answered = 0;
    if (!strcmp(mode, "early")) {
        unsigned char* early = part_bytes('e');
        int count = 0;
        for (int i = 0; i < 70; ++i) {
            /* Parts go until a part finds the early answer; the release then
               has no end to send. */
            oa_ipc_call* call = begin(endpoint, 100 * PART, NULL);
            answered = 0;
            oa_ipc_status status = oa_ipc_call_part(call, early, PART, &answered);
            for (int at = 1; status == OA_IPC_OK && !answered && at < 99; ++at)
                status = oa_ipc_call_part(call, plain, PART, &answered);
            if (status == OA_IPC_OK && answered) ++count;
            oa_ipc_call_release(call);
        }
        oa_ipc_status status = oa_ipc_session_call(endpoint, strlen(endpoint), 60000, NULL, NULL, plain, 100, 4096, 0, &reply, &sent);
        const unsigned char* data = oa_ipc_reply_data(reply, &size);
        printf("early %d %d %.*s\n", count, (int)status, (int)size, data ? (const char*)data : "");
    } else if (!strcmp(mode, "after-end")) {
        oa_ipc_call* call = begin(endpoint, 2 * PART + 1, NULL);
        oa_ipc_status first = oa_ipc_call_part(call, plain, PART, &answered);
        if (first == OA_IPC_OK) first = oa_ipc_call_part(call, plain, PART, &answered);
        oa_ipc_status ended = oa_ipc_call_end(call, plain, 1, &reply, &sent);
        oa_ipc_reply_release(reply);
        reply = NULL;
        oa_ipc_status part = oa_ipc_call_part(call, plain, PART, &answered);
        oa_ipc_status again = oa_ipc_call_end(call, plain, 1, &reply, &sent);
        printf("after-end %d %d %d %d\n", (int)first, (int)ended, (int)part, (int)again);
        oa_ipc_call_release(call);
    } else if (!strcmp(mode, "two")) {
        oa_ipc_cancellation* cancel = NULL;
        if (oa_ipc_cancellation_create(&cancel) != OA_IPC_OK) return 2;
        oa_ipc_call* call = begin(endpoint, 3 * PART, cancel);
        unsigned char* held = part_bytes('h');
        if (oa_ipc_call_part(call, held, PART, &answered) != OA_IPC_OK) return 1;
        struct racer a = {call, cancel, plain, OA_IPC_OK}, b = {call, cancel, plain, OA_IPC_OK};
#ifdef _WIN32
        HANDLE t = CreateThread(NULL, 0, race_start, &a, 0, NULL);
        race(&b);
        WaitForSingleObject(t, INFINITE);
        CloseHandle(t);
#else
        pthread_t t;
        pthread_create(&t, NULL, race_start, &a);
        race(&b);
        pthread_join(t, NULL);
#endif
        printf("two %d %d\n", (int)a.status, (int)b.status);
        oa_ipc_call_release(call);
    } else {
        return 2;
    }
    fflush(stdout);
    return 0;
}

int main(int argc, char** argv) {
    if (argc < 3 || !(oa_ipc_features() & OA_IPC_FEATURE_CONTINUED)) {
        fprintf(stderr, "usage: probe <endpoint> <length|h:length>...; the library must carry continued requests\n");
        return 2;
    }
    if (argc == 3 && (argv[2][0] < '0' || argv[2][0] > '9') && argv[2][1] != ':') return steps(argv[1], argv[2]);
    const int n = argc - 2;
    struct call* calls = calloc((size_t)n, sizeof *calls);
    thread_t* threads = calloc((size_t)n, sizeof *threads);
    if (!calls || !threads) return 2;
    for (int i = 0; i < n; ++i) {
        const char* spec = argv[i + 2];
        calls[i].held = strncmp(spec, "h:", 2) == 0;
        calls[i].single = strncmp(spec, "s:", 2) == 0;
        calls[i].length = (size_t)strtoull(spec + (calls[i].held || calls[i].single ? 2 : 0), NULL, 10);
        calls[i].endpoint = argv[1];
        calls[i].frame = malloc(calls[i].length ? calls[i].length : 1);
        if (!calls[i].frame) return 2;
        for (size_t at = 0; at < calls[i].length; ++at) calls[i].frame[at] = (unsigned char)(at % 251);
        if (calls[i].held && calls[i].length) calls[i].frame[0] = 'h';
        if (calls[i].held && oa_ipc_cancellation_create(&calls[i].cancel) != OA_IPC_OK) return 2;
    }
    const unsigned long long before = peak_bytes();
    for (int i = 0; i < n; ++i) {
        if (calls[i].held) {
#ifdef _WIN32
            CloseHandle(CreateThread(NULL, 0, cancel_on_line, calls[i].cancel, 0, NULL));
#else
            pthread_t t;
            pthread_create(&t, NULL, cancel_on_line, calls[i].cancel);
            pthread_detach(t);
#endif
        }
        threads[i] = spawn(&calls[i]);
    }
    for (int i = 0; i < n; ++i) join(threads[i]);
    const unsigned long long after = peak_bytes();
    for (int i = 0; i < n; ++i)
        printf("%d %llu %s\n", (int)calls[i].status, (unsigned long long)calls[i].sent, calls[i].reply);
    printf("growth %llu\n", after > before ? after - before : 0ULL);
    fflush(stdout);
    /* A held call's cancel thread may still wait on standard input. */
    _Exit(0);
}
