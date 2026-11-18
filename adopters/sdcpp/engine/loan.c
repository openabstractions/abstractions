// sd-oa-engine's model loans (adopters/sdcpp; parts.hpp open_part): the
// definitions of OpenAbstractions' generated loan code and its handle
// primitives, compiled once as C from the C headers in oa-c, and the one
// call parts.hpp makes. The C++ OA headers the engine also uses stay out of
// this unit.
#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#define ABSTRACTION_STORAGE_LEND2_IMPLEMENTATION
#include "abstraction/storage/lend2/rec.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

// The model region of a received loan: its weights part, else its one
// mapping part.
static int sd_oa_region_of(const abstraction_storage_lend2_received_loan *r, const void **data, uint64_t *size) {
    const abstraction_storage_lend2_part *only = NULL;
    char role[129];
    size_t i;
    if (abstraction_storage_lend2_received_loan_mapped(r, "weights", data, size)) return 1;
    for (i = 0; i < r->document->parts_count; i++) {
        if (r->document->parts[i].delivery != ABSTRACTION_STORAGE_LEND2_DELIVERY_MAPPING) continue;
        if (only != NULL) return 0;
        only = &r->document->parts[i];
    }
    if (only == NULL || only->role.length >= sizeof role) return 0;
    memcpy(role, only->role.data, only->role.length);
    role[only->role.length] = '\0';
    return abstraction_storage_lend2_received_loan_mapped(r, role, data, size);
}

// sd_oa_receive_loan reads the loan on handle once and answers 0 with its
// model region, or a nonzero code with the reason in *why. The loan lives
// until the process exits: its mapping backs the model's tensors, and the
// exit ends its lease.
int sd_oa_receive_loan(int64_t handle, const void **data, uint64_t *size, const char **why) {
    abstraction_storage_lend2_received_loan *r = calloc(1, sizeof *r);
    int rc;
    if (r == NULL) {
        *why = "out of memory";
        return ABSTRACTION_STORAGE_LEND2_ENOMEM;
    }
    rc = abstraction_storage_lend2_receive_loan(handle, oa_handles_ops(), r);
    if (rc != 0) {
        const char *word = rc == ABSTRACTION_STORAGE_LEND2_ENOMEM ? "out of memory" : abstraction_storage_lend2_word(rc);
        *why = word != NULL ? word : "refused";
        free(r);
        return rc;
    }
    if (!sd_oa_region_of(r, data, size)) {
        *why = "the loan carries no mapped model part";
        abstraction_storage_lend2_received_loan_release(r);
        free(r);
        return -2;
    }
    fprintf(stderr, "sd-oa-engine: received loan %.*s of %.*s: %zu parts, proven %s\n",
            (int)r->document->id.length, r->document->id.data, (int)r->document->object.length, r->document->object.data,
            r->document->parts_count, r->document->proven ? "yes" : "not yet");
    fflush(stderr);
    return 0;
}
