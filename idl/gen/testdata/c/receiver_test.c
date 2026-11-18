/* The generated loan receiver (idl/LANGUAGE.md DEF-A14) against a fake
 * oa_handle_ops table: in-memory objects, every call recorded. It checks the
 * step order, every receiver word, that no_inherit reaches every handle the
 * document names, and that each of them is closed exactly once on every
 * refusal and on release, the document's own lease last. It also checks the
 * encoder's refusals. c_receiver_test.go builds and runs it; it prints "ok"
 * and exits 0, or names the first failed check and exits 1. */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define ABSTRACTION_STORAGE_LOAN_IMPLEMENTATION
#include "rec.h"

#define P(x) abstraction_storage_loan_##x
#define W(x) ABSTRACTION_STORAGE_LOAN_WORD_##x
#define MAXH 64
#define LIMIT 65536

typedef struct {
    const char *doc; /* a document handle's stream */
    size_t doc_len;
    int lie;          /* read_document reports one byte past the limit */
    const char *kind; /* a mappable object's type */
    uint64_t size;
    int writable;
    int fail_no_inherit, fail_map;
    int closed, no_inherit, mapped, unmapped;
} fake_obj;

static fake_obj objs[MAXH];
static unsigned char backing[MAXH][64];
static char calls[4096];
static int failures;

static void note(char op, int64_t h) {
    char one[32];
    snprintf(one, sizeof one, "%s%c%lld", calls[0] ? " " : "", op, (long long)h);
    strncat(calls, one, sizeof calls - strlen(calls) - 1);
}

static fake_obj *obj(int64_t h) {
    static fake_obj none;
    if (h < 0 || h >= MAXH) {
        memset(&none, 0, sizeof none);
        return &none;
    }
    return &objs[h];
}

static int f_read(int64_t h, size_t limit, unsigned char *buf, size_t *n) {
    fake_obj *o = obj(h);
    note('R', h);
    o->closed++;
    if (o->doc == NULL) return OA_HANDLE_EHANDLE;
    if (o->doc_len > limit) return OA_HANDLE_EDOCUMENT;
    memcpy(buf, o->doc, o->doc_len);
    *n = o->lie ? limit + 1 : o->doc_len;
    return 0;
}

static int f_no_inherit(int64_t h) {
    fake_obj *o = obj(h);
    note('N', h);
    if (o->fail_no_inherit) return o->fail_no_inherit;
    o->no_inherit++;
    return 0;
}

static int f_map(int64_t h, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out) {
    fake_obj *o = obj(h);
    note('M', h);
    if (o->fail_map) return o->fail_map;
    if (o->kind == NULL || strcmp(o->kind, kind) != 0) return OA_HANDLE_EHANDLE;
    if (o->writable) return OA_HANDLE_EWRITABLE;
    if (offset > o->size || length > o->size - offset) return OA_HANDLE_ESIZE;
    out->data = &backing[h][offset];
    out->length = length;
    out->private_[0] = (void *)(intptr_t)h;
    out->private_[1] = NULL;
    o->mapped++;
    return 0;
}

static void f_unmap(oa_handle_view *view) {
    int64_t h = (int64_t)(intptr_t)view->private_[0];
    note('U', h);
    obj(h)->unmapped++;
}

static void f_close(int64_t h) {
    note('C', h);
    obj(h)->closed++;
}

static const oa_handle_ops ops = {f_read, f_no_inherit, f_map, f_unmap, f_close};

static void check(int ok, const char *what, const char *detail) {
    if (!ok) {
        failures++;
        printf("FAIL %s: %s\n  calls: %s\n", what, detail, calls);
    }
}

static const char *DIGEST = "sha256:cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd";

/* part writes one entry; backing NULL leaves the field out. */
static void part(char *out, size_t cap, const char *role, const char *delivery, const char *back, long long handle, long long offset, long long length, int writable) {
    char b[64] = "";
    if (back != NULL) snprintf(b, sizeof b, "\"backing\":\"%s\",", back);
    snprintf(out, cap, "{\"role\":\"%s\",\"digest\":\"%s\",\"length\":%lld,\"delivery\":\"%s\",%s\"handle\":%lld,\"offset\":%lld,\"writable\":%s}",
             role, DIGEST, length, delivery, b, handle, offset, writable ? "true" : "false");
}

static char docbuf[LIMIT + 64];

static void doc(const char *parts, long long lease) {
    snprintf(docbuf, sizeof docbuf, "{\"id\":\"loan-1\",\"model\":\"sha256:abababababababababababababababababababababababababababababababab\",\"parts\":[%s],\"lease\":%lld,\"residence\":\"memory\",\"proven\":true}\n", parts, lease);
}

static void reset(void) {
    int i;
    memset(objs, 0, sizeof objs);
    calls[0] = 0;
    for (i = 0; i < MAXH; i++) memset(backing[i], 'a' + i % 26, sizeof backing[i]);
    objs[1].doc = docbuf;
    objs[1].doc_len = strlen(docbuf);
    objs[2].kind = "lease";
    for (i = 10; i < 20; i++) {
        objs[i].kind = "section";
        objs[i].size = 64;
    }
    objs[13].kind = "file";
}

/* closed_once checks that each listed handle is closed exactly once and every
 * other handle not at all, the document handle aside. */
static void closed_once(const char *what, const int64_t *named, int n) {
    int i, k;
    char detail[128];
    for (i = 2; i < MAXH; i++) {
        int want = 0;
        for (k = 0; k < n; k++) want |= named[k] == i;
        snprintf(detail, sizeof detail, "handle %d closed %d times, want %d", i, objs[i].closed, want);
        check(objs[i].closed == want, what, detail);
    }
    snprintf(detail, sizeof detail, "document handle closed %d times", objs[1].closed);
    check(objs[1].closed == 1, what, detail);
    for (i = 0; i < MAXH; i++) {
        snprintf(detail, sizeof detail, "handle %d mapped %d unmapped %d", i, objs[i].mapped, objs[i].unmapped);
        check(objs[i].mapped == objs[i].unmapped, what, detail);
    }
}

static int ends_with(const char *s, const char *tail) {
    size_t a = strlen(s), b = strlen(tail);
    return a >= b && strcmp(s + a - b, tail) == 0;
}

/* refused runs one receive that must answer word, and checks the cleanup. */
static void refused(const char *what, int word, const int64_t *named, int n) {
    P(received_loan) r;
    char detail[160];
    int rc = P(receive_loan)(1, &ops, &r);
    snprintf(detail, sizeof detail, "answered %d (%s), want %d (%s)", rc, P(word)(rc) ? P(word)(rc) : "?", word, P(word)(word));
    check(rc == word, what, detail);
    check(r.document == NULL && r.regions_ == NULL, what, "a refusal left the received loan filled");
    closed_once(what, named, n);
    if (n > 0) check(ends_with(calls, "C2"), what, "the lease is not the last handle closed");
}

static void test_success(void) {
    char a[512], b[512], c[512], parts[2048];
    P(received_loan) r;
    const void *data;
    uint64_t length;
    int64_t named[] = {10, 11, 13, 2};
    reset();
    part(a, sizeof a, "weights", "mapping", "section", 10, 8, 16, 0);
    part(b, sizeof b, "weights", "device", NULL, 11, 0, 16, 0);
    part(c, sizeof c, "weights.config", "mapping", "file", 13, 4, 4, 0);
    snprintf(parts, sizeof parts, "%s,%s,%s", a, b, c);
    doc(parts, 2);
    reset();
    check(P(receive_loan)(1, &ops, &r) == 0, "success", "the loan was refused");
    check(strcmp(calls, "R1 N10 N11 N13 N2 M10 M13") == 0, "success", "step order");
    check(r.document != NULL && r.document->parts_count == 3, "success", "document");
    check(P(received_loan_mapped)(&r, "weights", &data, &length) == 1 && data == &backing[10][8] && length == 16, "success", "weights region");
    check(P(received_loan_mapped)(&r, "weights.config", &data, &length) == 1 && data == &backing[13][4] && length == 4, "success", "config region");
    check(P(received_loan_mapped)(&r, "projector", &data, &length) == 0, "success", "a role with no region maps nothing");
    check(P(received_loan_mapped)(&r, "weight", &data, &length) == 0, "success", "a prefix is no key");
    check(objs[10].closed + objs[11].closed + objs[13].closed + objs[2].closed == 0, "success", "a handle closed before release");
    check(objs[10].no_inherit == 1 && objs[11].no_inherit == 1 && objs[13].no_inherit == 1 && objs[2].no_inherit == 1, "success", "no_inherit reaches every handle once");
    calls[0] = 0;
    P(received_loan_release)(&r);
    check(strcmp(calls, "U10 U13 C10 C11 C13 C2") == 0, "release", "release order");
    closed_once("release", named, 4);
    P(received_loan_release)(&r);
    check(calls[0] != 0 && strcmp(calls, "U10 U13 C10 C11 C13 C2") == 0, "release", "a second release acted");
}

static void test_shared_handles(void) {
    char a[512], b[512], parts[1024];
    P(received_loan) r;
    int64_t named[] = {10};
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 8, 0);
    part(b, sizeof b, "projector", "mapping", "section", 10, 8, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 10);
    reset();
    check(P(receive_loan)(1, &ops, &r) == 0, "shared", "refused");
    check(strcmp(calls, "R1 N10 M10 M10") == 0, "shared", "a shared handle leaves the inheritable set once");
    P(received_loan_release)(&r);
    check(ends_with(calls, "U10 U10 C10"), "shared", "a shared handle is closed once");
    closed_once("shared", named, 1);
}

static void test_document(void) {
    char a[512];
    P(received_loan) r;
    size_t pad;
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 8, 0);
    doc(a, 2);
    reset();
    objs[1].doc = NULL;
    refused("not a stream", W(DOCUMENT), NULL, 0);
    check(strcmp(calls, "R1") == 0, "not a stream", "calls after a failed read");
    reset();
    objs[1].lie = 1;
    refused("longer than the limit, as reported", W(DOCUMENT), NULL, 0);
    /* At the limit, padded with whitespace, the loan is received. */
    doc(a, 2);
    pad = LIMIT - strlen(docbuf);
    memset(docbuf + strlen(docbuf), ' ', pad);
    docbuf[LIMIT] = 0;
    reset();
    check(objs[1].doc_len == LIMIT, "limit", "the padded document is not at the limit");
    check(P(receive_loan)(1, &ops, &r) == 0, "at the limit", "refused");
    P(received_loan_release)(&r);
    docbuf[LIMIT] = ' ';
    docbuf[LIMIT + 1] = 0;
    reset();
    refused("one byte past the limit", W(DOCUMENT), NULL, 0);
}

static void test_decoder(void) {
    char a[512];
    P(received_loan) r;
    part(a, sizeof a, "", "mapping", "section", 10, 0, 8, 0);
    doc(a, 2);
    reset();
    check(P(receive_loan)(1, &ops, &r) == W(BAD_VALUE), "decoder", "an empty role is not bad_value");
    check(r.offset > 0, "decoder", "no refusal offset");
    check(strcmp(calls, "R1") == 0, "decoder", "a refused document reached a handle");
    reset();
    objs[1].doc = "{\"id\":";
    objs[1].doc_len = 6;
    check(P(receive_loan)(1, &ops, &r) == W(WRONG_TYPE) && r.offset == 6, "decoder", "a truncated document is wrong_type at 6");
}

static void test_no_inherit(void) {
    char a[512], b[512], parts[1024];
    int64_t named[] = {10, 11, 2};
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 8, 0);
    part(b, sizeof b, "projector", "device", NULL, 11, 0, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    objs[11].fail_no_inherit = OA_HANDLE_EHANDLE;
    refused("no_inherit fails", W(HANDLE), named, 3);
    check(strcmp(calls, "R1 N10 N11 C10 C11 C2") == 0, "no_inherit fails", "order");
    reset();
    objs[2].fail_no_inherit = 99;
    refused("no_inherit fails with an unknown code", W(HANDLE), named, 3);
}

/* read_document closed the document handle, so a document naming its value
 * is refused before any primitive reaches that value, and every other handle
 * it names is closed once. */
static void test_own_handle(void) {
    char a[512], b[512], parts[1024];
    P(received_loan) r;
    int rc;
    int64_t parts_named[] = {10, 11};
    int64_t lease_named[] = {10, 2};
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 8, 0);
    part(b, sizeof b, "projector", "mapping", "section", 11, 0, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 1);
    reset();
    rc = P(receive_loan)(1, &ops, &r);
    check(rc == W(HANDLE), "lease names the document handle", "not refused with handle");
    check(strcmp(calls, "R1 C10 C11") == 0, "lease names the document handle", "order");
    closed_once("lease names the document handle", parts_named, 2);

    part(b, sizeof b, "projector", "mapping", "section", 1, 0, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    rc = P(receive_loan)(1, &ops, &r);
    check(rc == W(HANDLE), "a part names the document handle", "not refused with handle");
    check(strcmp(calls, "R1 C10 C2") == 0, "a part names the document handle", "order");
    closed_once("a part names the document handle", lease_named, 2);
}

static void test_regions(void) {
    char a[512], b[512], c[512], parts[2048];
    int64_t named[] = {10, 11, 2};
    int i;
    struct {
        const char *what;
        int word;
        int fail;
    } maps[] = {
        {"map: kind mismatch", W(HANDLE), 0},
        {"map: handle", W(HANDLE), OA_HANDLE_EHANDLE},
        {"map: writable", W(WRITABLE), OA_HANDLE_EWRITABLE},
        {"map: size", W(SIZE), OA_HANDLE_ESIZE},
        {"map: map", W(MAP), OA_HANDLE_EMAP},
        {"map: document code", W(MAP), OA_HANDLE_EDOCUMENT},
        {"map: unknown code", W(MAP), 77},
    };
    /* The second region fails after the first is mapped. */
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 8, 0);
    for (i = 0; i < (int)(sizeof maps / sizeof maps[0]); i++) {
        part(b, sizeof b, "projector", "mapping", "section", 11, 0, 8, 0);
        snprintf(parts, sizeof parts, "%s,%s", a, b);
        doc(parts, 2);
        reset();
        if (maps[i].fail == 0) objs[11].kind = "memfd";
        objs[11].fail_map = maps[i].fail;
        refused(maps[i].what, maps[i].word, named, 3);
        check(strcmp(calls, "R1 N10 N11 N2 M10 M11 U10 C10 C11 C2") == 0, maps[i].what, "order");
    }
    part(b, sizeof b, "projector", "mapping", "section", 11, 60, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("map: past the object", W(SIZE), named, 3);

    part(b, sizeof b, "projector", "mapping", "section", 11, 0, 8, 1);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("writable part", W(WRITABLE), named, 3);
    check(ends_with(calls, "M10 U10 C10 C11 C2"), "writable part", "the writable part reached map_readonly");

    part(b, sizeof b, "projector", "mapping", NULL, 11, 0, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("kind_absent", W(KIND_ABSENT), named, 3);

    part(b, sizeof b, "projector", "mapping", NULL, 11, 0, 8, 1);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("writable before kind_absent", W(WRITABLE), named, 3);

    part(b, sizeof b, "projector", "mapping", "section", 11, 9223372036854775807LL, 1, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("overflow", W(OVERFLOW), named, 3);

    part(b, sizeof b, "projector", "mapping", "section", 11, 9223372036854775807LL - 8, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("at the overflow edge the object's size decides", W(SIZE), named, 3);

    part(b, sizeof b, "weights", "mapping", "section", 11, 0, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("duplicate", W(DUPLICATE), named, 3);
    check(ends_with(calls, "M10 U10 C10 C11 C2"), "duplicate", "the duplicate reached map_readonly");

    part(b, sizeof b, "weights", "mapping", "section", 11, 9223372036854775807LL, 1, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("overflow before duplicate", W(OVERFLOW), named, 3);

    /* A device part may share a region's role; only regions are keys. */
    part(b, sizeof b, "weights", "device", NULL, 11, 0, 8, 0);
    part(c, sizeof c, "weights", "bytes", NULL, 12, 0, 8, 1);
    snprintf(parts, sizeof parts, "%s,%s,%s", a, b, c);
    doc(parts, 2);
    reset();
    {
        P(received_loan) r;
        int64_t all[] = {10, 11, 12, 2};
        check(P(receive_loan)(1, &ops, &r) == 0, "unmapped entries", "refused");
        P(received_loan_release)(&r);
        closed_once("unmapped entries", all, 4);
    }
}

/* device_span (storage STO-N7): a role's device parts ascend by offset, are
 * disjoint and lie inside the role's mapping; a refusal is the decoder's
 * bad_value at byte 0, after no_inherit and before any region is mapped. */
static void test_device_spans(void) {
    char a[512], b[512], c[512], parts[2048];
    P(received_loan) r;
    int64_t named[] = {10, 11, 12, 2};
    int64_t two[] = {10, 11, 2};
    int i, rc;
    struct {
        const char *what;
        long long b_off, b_len, c_off, c_len;
        int ok;
    } cases[] = {
        {"device parts ascend with a gap", 0, 16, 32, 32, 1},
        {"device parts touch", 0, 16, 16, 48, 1},
        {"device parts overlap", 0, 16, 8, 16, 0},
        {"device parts repeat a range", 0, 16, 0, 16, 0},
        {"device parts descend", 32, 16, 0, 16, 0},
        {"a device part overruns the mapping", 0, 16, 48, 17, 0},
        {"a device part starts at the mapping's end", 0, 16, 64, 1, 0},
        {"a device part at int64 max", 0, 16, 9223372036854775807LL, 1, 0},
    };
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 64, 0);
    for (i = 0; i < (int)(sizeof cases / sizeof cases[0]); i++) {
        part(b, sizeof b, "weights", "device", NULL, 11, cases[i].b_off, cases[i].b_len, 0);
        part(c, sizeof c, "weights", "device", NULL, 12, cases[i].c_off, cases[i].c_len, 0);
        snprintf(parts, sizeof parts, "%s,%s,%s", a, b, c);
        doc(parts, 2);
        reset();
        rc = P(receive_loan)(1, &ops, &r);
        if (cases[i].ok) {
            check(rc == 0, cases[i].what, "refused");
            check(strcmp(calls, "R1 N10 N11 N12 N2 M10") == 0, cases[i].what, "order");
            P(received_loan_release)(&r);
        } else {
            check(rc == W(BAD_VALUE) && r.offset == 0, cases[i].what, "not bad_value at byte 0");
            check(r.document == NULL && r.regions_ == NULL, cases[i].what, "a refusal left the received loan filled");
            check(strcmp(calls, "R1 N10 N11 N12 N2 C10 C11 C12 C2") == 0, cases[i].what, "order");
        }
        closed_once(cases[i].what, named, 4);
    }

    part(b, sizeof b, "projector", "device", NULL, 11, 0, 8, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("a device part with no mapping of its role", W(BAD_VALUE), two, 3);

    /* The first mapping of a role bounds its device parts; the repeated
     * role is then refused as duplicate. */
    part(b, sizeof b, "weights", "mapping", "section", 11, 0, 8, 0);
    part(c, sizeof c, "weights", "device", NULL, 12, 0, 64, 0);
    snprintf(parts, sizeof parts, "%s,%s,%s", a, b, c);
    doc(parts, 2);
    reset();
    refused("a device part inside the first mapping of a repeated role", W(DUPLICATE), named, 4);
    snprintf(parts, sizeof parts, "%s,%s,%s", b, a, c);
    doc(parts, 2);
    reset();
    refused("a device part inside only the second mapping", W(BAD_VALUE), named, 4);

    /* A writable mapping is refused after device_span. */
    part(a, sizeof a, "weights", "mapping", "section", 10, 0, 64, 1);
    part(b, sizeof b, "weights", "device", NULL, 11, 0, 65, 0);
    snprintf(parts, sizeof parts, "%s,%s", a, b);
    doc(parts, 2);
    reset();
    refused("device_span before writable", W(BAD_VALUE), two, 3);
}

static void test_release_empty(void) {
    P(received_loan) r;
    memset(&r, 0, sizeof r);
    calls[0] = 0;
    P(received_loan_release)(&r);
    P(received_loan_release)(NULL);
    check(calls[0] == 0, "empty release", "an empty release acted");
    check(P(received_loan_mapped)(&r, "weights", NULL, NULL) == 0, "empty release", "an empty loan maps");
}

static void test_encoder(void) {
    P(loan) v;
    P(part) p;
    char *out = NULL;
    size_t n = 0;
    memset(&v, 0, sizeof v);
    memset(&p, 0, sizeof p);
    v.id.data = "loan-1";
    v.id.length = 6;
    v.model.data = "sha256:abababababababababababababababababababababababababababababababab";
    v.model.length = 71;
    v.parts = &p;
    v.parts_count = 1;
    v.lease = 2;
    p.role.data = "weights";
    p.role.length = 7;
    p.digest.data = DIGEST;
    p.digest.length = 71;
    p.length = 1;
    p.delivery = ABSTRACTION_STORAGE_LOAN_DELIVERY_MAPPING;
    check(P(encode_loan)(&v, &out, &n) == 0 && n > 0 && out[n - 1] == '\n' && out[n] == 0, "encode", "a valid loan");
    free(out);
    check(P(encode_loan)(NULL, &out, &n) == W(WRONG_TYPE) && out == NULL, "encode", "NULL is wrong_type");
    p.delivery = (P(delivery))0;
    check(P(encode_loan)(&v, &out, &n) == W(BAD_ENUM) && out == NULL, "encode", "no delivery is bad_enum");
    p.delivery = ABSTRACTION_STORAGE_LOAN_DELIVERY_MAPPING;
    p.has_backing = 1;
    p.backing = (P(backing))9;
    check(P(encode_loan)(&v, &out, &n) == W(BAD_ENUM), "encode", "an unknown backing is bad_enum");
    p.has_backing = 0;
    p.role.length = 0;
    check(P(encode_loan)(&v, &out, &n) == W(BAD_VALUE), "encode", "an empty role is bad_value");
    p.role.length = 7;
    v.parts_count = 0;
    check(P(encode_loan)(&v, &out, &n) == W(BAD_VALUE), "encode", "no parts is bad_value");
    check(strcmp(P(word)(W(MAP)), "map") == 0 && P(word)(0) == NULL && P(word)(W(MAP) + 1) == NULL, "words", "word table");
}

int main(void) {
    test_success();
    test_shared_handles();
    test_document();
    test_decoder();
    test_no_inherit();
    test_own_handle();
    test_regions();
    test_device_spans();
    test_release_empty();
    test_encoder();
    if (failures != 0) {
        printf("%d failures\n", failures);
        return 1;
    }
    printf("ok\n");
    return 0;
}
