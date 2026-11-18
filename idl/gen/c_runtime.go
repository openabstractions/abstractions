package main

// cRuntime is the reader and writer every C header carries: the JSON grammar
// of the profile, read byte for byte the way the Go reader reads it, so the
// same input reaches the same word at the same offset. @p and @P are the
// definition's prefixes; @DEPTH@ and @INDENT@ come from its encoding block.
// Private names end in an underscore and every private function is static
// inline, so a definition that reaches only part of the reader compiles
// without warnings.
const cRuntime = `
const char *@pword(int code) {
    if (code < 1 || code > (int)(sizeof @pwords_ / sizeof @pwords_[0])) return NULL;
    return @pwords_[code - 1];
}

static inline int @pcode_(const char *word) {
    int i;
    for (i = 0; i < (int)(sizeof @pwords_ / sizeof @pwords_[0]); i++) {
        if (strcmp(@pwords_[i], word) == 0) return i + 1;
    }
    return @PENOMEM;
}

// An arena is a chain of blocks. The first block holds the record a decoder
// returns at its start, which is how @p<record>_free finds the chain.
typedef union @palign_ {
    long double f;
    double d;
    void *p;
    int64_t i;
} @palign_;

typedef struct @pblock_ {
    struct @pblock_ *next;
    size_t used, cap;
    @palign_ data[];
} @pblock_;

typedef struct @preader_ {
    const unsigned char *buf;
    size_t len, pos, offset;
    int depth, limit;
    @pblock_ *first, *block;
    void *arena;
    void *(*alloc)(void *, size_t);
} @preader_;

#define @prefuse(word) @prefuse_at_(r, (word))

static inline int @prefuse_at_(@preader_ *r, const char *word) {
    r->offset = r->pos;
    return @pcode_(word);
}

static inline void *@palloc_(@preader_ *r, size_t size) {
    const size_t unit = sizeof(@palign_);
    size_t need, cap;
    @pblock_ *b = r->block;
    void *p;
    if (r->alloc != NULL) return r->alloc(r->arena, size);
    if (size > SIZE_MAX - unit) return NULL;
    need = size == 0 ? 1 : (size + unit - 1) / unit;
    if (b == NULL || b->cap - b->used < need) {
        cap = need > 256 ? need : 256;
        if (cap > (SIZE_MAX - sizeof(@pblock_)) / unit) return NULL;
        b = (@pblock_ *)malloc(sizeof(@pblock_) + cap * unit);
        if (b == NULL) return NULL;
        b->used = 0;
        b->cap = cap;
        if (r->first == NULL) {
            b->next = NULL;
            r->first = b;
        } else {
            b->next = r->first->next;
            r->first->next = b;
        }
        r->block = b;
    }
    p = &b->data[b->used];
    b->used += need;
    return p;
}

// @pgrow_ answers items with room for one more after count, moving them to
// a block twice the size when they are full, and NULL when memory is out.
static inline void *@pgrow_(@preader_ *r, void *items, size_t *cap, size_t count, size_t size) {
    size_t next;
    void *p;
    if (count < *cap) return items;
    next = *cap != 0 ? *cap * 2 : 4;
    if (next > SIZE_MAX / size) return NULL;
    if ((p = @palloc_(r, next * size)) == NULL) return NULL;
    if (count != 0) memcpy(p, items, count * size);
    *cap = next;
    return p;
}

static inline void @pfree_blocks_(@pblock_ *b) {
    while (b != NULL) {
        @pblock_ *next = b->next;
        free(b);
        b = next;
    }
}

static inline void @pfree_root_(void *root) {
    if (root != NULL) @pfree_blocks_((@pblock_ *)(void *)((char *)root - offsetof(@pblock_, data)));
}

static inline unsigned char @pat_(const @preader_ *r) {
    return r->pos < r->len ? r->buf[r->pos] : 0;
}

static inline void @pws_(@preader_ *r) {
    while (r->pos < r->len) {
        const unsigned char c = r->buf[r->pos];
        if (c != ' ' && c != '\t' && c != '\n' && c != '\r') return;
        r->pos++;
    }
}

static inline int @penter_(@preader_ *r) {
    r->depth++;
    if (r->depth > (r->limit == 0 ? @DEPTH@ : r->limit)) return @prefuse("depth_exceeded");
    return 0;
}

static inline int @pkey_(const @pstring *key, const char *name, size_t n) {
    return key->length == n && memcmp(key->data, name, n) == 0;
}

static inline int @putf8_(const unsigned char *b, size_t len) {
    static const uint32_t lowest[5] = {0, 0, 0x80, 0x800, 0x10000};
    size_t i = 0, n, k;
    uint32_t cp;
    while (i < len) {
        const unsigned char c = b[i];
        if (c < 0x80) {
            i++;
            continue;
        }
        if ((c >> 5) == 0x6) {
            n = 2;
            cp = c & 0x1F;
        } else if ((c >> 4) == 0xE) {
            n = 3;
            cp = c & 0x0F;
        } else if ((c >> 3) == 0x1E) {
            n = 4;
            cp = c & 0x07;
        } else {
            return 0;
        }
        if (n > len - i) return 0;
        for (k = 1; k < n; k++) {
            if ((b[i + k] >> 6) != 0x2) return 0;
            cp = (cp << 6) | (uint32_t)(b[i + k] & 0x3F);
        }
        if (cp < lowest[n] || cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) return 0;
        i += n;
    }
    return 1;
}

static inline int @phex4_(@preader_ *r, uint32_t *out) {
    uint32_t u = 0;
    int i;
    if (r->len - r->pos < 4) return @prefuse("bad_string");
    for (i = 0; i < 4; i++) {
        const unsigned char c = r->buf[r->pos + (size_t)i];
        if (c >= '0' && c <= '9') {
            u = (u << 4) | (uint32_t)(c - '0');
        } else if (c >= 'a' && c <= 'f') {
            u = (u << 4) | (uint32_t)(c - 'a' + 10);
        } else if (c >= 'A' && c <= 'F') {
            u = (u << 4) | (uint32_t)(c - 'A' + 10);
        } else {
            return @prefuse("bad_string");
        }
    }
    r->pos += 4;
    *out = u;
    return 0;
}

// A decoded string never outgrows the raw span it came from, so the guards
// on cap are never reached by input the grammar admits.
static inline int @prune_(@preader_ *r, unsigned char *s, size_t *n, size_t cap, uint32_t cp) {
    unsigned char t[4];
    size_t k = 0, i;
    if (cp < 0x80) {
        t[k++] = (unsigned char)cp;
    } else if (cp < 0x800) {
        t[k++] = (unsigned char)(0xC0 | (cp >> 6));
        t[k++] = (unsigned char)(0x80 | (cp & 0x3F));
    } else if (cp < 0x10000) {
        t[k++] = (unsigned char)(0xE0 | (cp >> 12));
        t[k++] = (unsigned char)(0x80 | ((cp >> 6) & 0x3F));
        t[k++] = (unsigned char)(0x80 | (cp & 0x3F));
    } else {
        t[k++] = (unsigned char)(0xF0 | (cp >> 18));
        t[k++] = (unsigned char)(0x80 | ((cp >> 12) & 0x3F));
        t[k++] = (unsigned char)(0x80 | ((cp >> 6) & 0x3F));
        t[k++] = (unsigned char)(0x80 | (cp & 0x3F));
    }
    if (k > cap - *n) return @prefuse("malformed");
    for (i = 0; i < k; i++) s[(*n)++] = t[i];
    return 0;
}

static inline int @pescape_(@preader_ *r, unsigned char *s, size_t *n, size_t cap) {
    unsigned char c;
    uint32_t u = 0, lo = 0;
    int e;
    r->pos++;
    if (r->pos >= r->len) return @prefuse("malformed");
    c = r->buf[r->pos];
    r->pos++;
    switch (c) {
    case '"':
    case '\\':
    case '/':
        return @prune_(r, s, n, cap, c);
    case 'b':
        return @prune_(r, s, n, cap, 0x08);
    case 'f':
        return @prune_(r, s, n, cap, 0x0c);
    case 'n':
        return @prune_(r, s, n, cap, '\n');
    case 'r':
        return @prune_(r, s, n, cap, '\r');
    case 't':
        return @prune_(r, s, n, cap, '\t');
    case 'u':
        if ((e = @phex4_(r, &u)) != 0) return e;
        if (u >= 0xDC00 && u <= 0xDFFF) return @prefuse("bad_string");
        if (u >= 0xD800 && u <= 0xDBFF) {
            if (r->pos + 1 >= r->len || r->buf[r->pos] != '\\' || r->buf[r->pos + 1] != 'u') return @prefuse("bad_string");
            r->pos += 2;
            if ((e = @phex4_(r, &lo)) != 0) return e;
            if (lo < 0xDC00 || lo > 0xDFFF) return @prefuse("bad_string");
            u = 0x10000 + ((u - 0xD800) << 10) + (lo - 0xDC00);
        }
        return @prune_(r, s, n, cap, u);
    }
    return @prefuse("bad_string");
}

static inline int @pstr_(@preader_ *r, @pstring *out) {
    size_t i, cap, n = 0;
    unsigned char *s;
    int e;
    if (@pat_(r) != '"') return @prefuse("wrong_type");
    r->pos++;
    for (i = r->pos; i < r->len && r->buf[i] != '"'; i++) {
        if (r->buf[i] == '\\') i++;
    }
    cap = (i < r->len ? i : r->len) - r->pos;
    if ((s = (unsigned char *)@palloc_(r, cap + 1)) == NULL) return @PENOMEM;
    for (;;) {
        unsigned char c;
        if (r->pos >= r->len) return @prefuse("malformed");
        c = r->buf[r->pos];
        if (c == '"') {
            r->pos++;
            if (!@putf8_(s, n)) return @prefuse("bad_string");
            s[n] = 0;
            out->data = (const char *)s;
            out->length = n;
            return 0;
        }
        if (c < 0x20) return @prefuse("bad_string");
        if (c == '\\') {
            if ((e = @pescape_(r, s, &n, cap)) != 0) return e;
            continue;
        }
        if (n >= cap) return @prefuse("malformed");
        s[n++] = c;
        r->pos++;
    }
}

static inline int @pint_(@preader_ *r, int64_t min, int64_t max, int64_t *out) {
    unsigned char c = @pat_(r), d;
    int neg;
    uint64_t u = 0;
    int64_t v;
    if (c != '-' && (c < '0' || c > '9')) return @prefuse("wrong_type");
    neg = c == '-';
    if (neg) r->pos++;
    d = @pat_(r);
    if (d < '0' || d > '9') return @prefuse("malformed");
    if (d == '0') {
        r->pos++;
    } else {
        for (d = @pat_(r); d >= '0' && d <= '9'; d = @pat_(r)) {
            if (u > UINT64_C(922337203685477580)) return @prefuse("number_spelling");
            u = u * 10 + (uint64_t)(d - '0');
            r->pos++;
        }
    }
    c = @pat_(r);
    if (c == '.' || c == 'e' || c == 'E' || (c >= '0' && c <= '9')) return @prefuse("number_spelling");
    if (neg && u == 0) return @prefuse("number_spelling");
    if (neg && u == (UINT64_C(1) << 63)) {
        v = INT64_MIN;
    } else if (u > (uint64_t)INT64_MAX) {
        return @prefuse("number_spelling");
    } else if (neg) {
        v = -(int64_t)u;
    } else {
        v = (int64_t)u;
    }
    if (v < min || v > max) return @prefuse("number_spelling");
    *out = v;
    return 0;
}

static inline int @pliteral_(@preader_ *r, const char *word, size_t n) {
    if (r->len - r->pos < n || memcmp(r->buf + r->pos, word, n) != 0) return @prefuse("malformed");
    r->pos += n;
    return 0;
}

static inline int @pbool_(@preader_ *r, int *out) {
    switch (@pat_(r)) {
    case 't':
        *out = 1;
        return @pliteral_(r, "true", 4);
    case 'f':
        *out = 0;
        return @pliteral_(r, "false", 5);
    }
    return @prefuse("wrong_type");
}

static inline int @pstrs_(@preader_ *r, @pstring **items, size_t *count) {
    @pstring *v = NULL;
    size_t cap = 0, n = 0;
    int e;
    if (@pat_(r) != '[') return @prefuse("wrong_type");
    if ((e = @penter_(r)) != 0) return e;
    r->pos++;
    @pws_(r);
    if (@pat_(r) != ']') {
        for (;;) {
            @pws_(r);
            if ((v = (@pstring *)@pgrow_(r, v, &cap, n, sizeof *v)) == NULL) return @PENOMEM;
            if ((e = @pstr_(r, &v[n])) != 0) return e;
            n++;
            @pws_(r);
            if (@pat_(r) != ',') break;
            r->pos++;
        }
    }
    if (@pat_(r) != ']') return @prefuse("malformed");
    r->pos++;
    r->depth--;
    *items = v;
    *count = n;
    return 0;
}

// The value walker reads a member a record grants, validates it and drops it.
static inline int @pskip_value_(@preader_ *r);

static inline int @pdigits_(@preader_ *r) {
    size_t n = 0;
    while (@pat_(r) >= '0' && @pat_(r) <= '9') {
        r->pos++;
        n++;
    }
    if (n == 0) return @prefuse("number_spelling");
    return 0;
}

static inline int @pskip_number_(@preader_ *r) {
    unsigned char c;
    int e;
    if (@pat_(r) == '-') r->pos++;
    c = @pat_(r);
    if (c == '0') {
        r->pos++;
    } else if (c >= '1' && c <= '9') {
        while (@pat_(r) >= '0' && @pat_(r) <= '9') r->pos++;
    } else {
        return @prefuse("number_spelling");
    }
    if (@pat_(r) == '.') {
        r->pos++;
        if ((e = @pdigits_(r)) != 0) return e;
    }
    c = @pat_(r);
    if (c == 'e' || c == 'E') {
        r->pos++;
        c = @pat_(r);
        if (c == '+' || c == '-') r->pos++;
        if ((e = @pdigits_(r)) != 0) return e;
    }
    return 0;
}

static inline int @pskip_container_(@preader_ *r) {
    const unsigned char open = r->buf[r->pos];
    const unsigned char shut = open == '[' ? ']' : '}';
    @pstring key;
#if @DUPKEYS@
    @pstring *seen = NULL;
    size_t count = 0, cap = 0, k;
#endif // @DUPKEYS@
    int e;
    if ((e = @penter_(r)) != 0) return e;
    r->pos++;
    @pws_(r);
    if (@pat_(r) != shut) {
        for (;;) {
            @pws_(r);
            if (open == '{') {
                if (@pat_(r) != '"') return @prefuse("malformed");
                if ((e = @pstr_(r, &key)) != 0) return e;
#if @DUPKEYS@
                for (k = 0; k < count; k++) {
                    if (seen[k].length == key.length && memcmp(seen[k].data, key.data, key.length) == 0) return @prefuse("duplicate_key");
                }
                if ((seen = (@pstring *)@pgrow_(r, seen, &cap, count, sizeof *seen)) == NULL) return @PENOMEM;
                seen[count++] = key;
#endif // @DUPKEYS@
                @pws_(r);
                if (@pat_(r) != ':') return @prefuse("malformed");
                r->pos++;
                @pws_(r);
            }
            if ((e = @pskip_value_(r)) != 0) return e;
            @pws_(r);
            if (@pat_(r) != ',') break;
            r->pos++;
        }
    }
    if (@pat_(r) != shut) return @prefuse("malformed");
    r->pos++;
    r->depth--;
    return 0;
}

static inline int @pskip_value_(@preader_ *r) {
    const unsigned char c = @pat_(r);
    @pstring s;
    if (c == '"') return @pstr_(r, &s);
    if (c == '{' || c == '[') return @pskip_container_(r);
    if (c == 't') return @pliteral_(r, "true", 4);
    if (c == 'f') return @pliteral_(r, "false", 5);
    if (c == 'n') return @pliteral_(r, "null", 4);
    if (c == '-' || (c >= '0' && c <= '9')) return @pskip_number_(r);
    return @prefuse("malformed");
}

typedef struct @pout_ {
    char *data;
    size_t len, cap;
    int failed;
} @pout_;

static inline void @pputn_(@pout_ *o, const char *s, size_t n) {
    size_t next;
    char *p;
    if (o->failed || n == 0) return;
    if (n > o->cap - o->len) {
        next = o->cap != 0 ? o->cap : 256;
        while (next - o->len < n) {
            if (next > SIZE_MAX / 2) {
                o->failed = 1;
                return;
            }
            next *= 2;
        }
        if ((p = (char *)realloc(o->data, next)) == NULL) {
            o->failed = 1;
            return;
        }
        o->data = p;
        o->cap = next;
    }
    memcpy(o->data + o->len, s, n);
    o->len += n;
}

static inline void @pputc_(@pout_ *o, char c) {
    @pputn_(o, &c, 1);
}

static inline void @ppad_(@pout_ *o, int depth) {
    int i;
    for (i = 0; i < depth * @INDENT@; i++) @pputc_(o, ' ');
}

static inline void @pesc_(@pout_ *o, const char *s, size_t n) {
    static const char hex[] = "0123456789abcdef";
    size_t i;
    @pputc_(o, '"');
    for (i = 0; i < n; i++) {
        const unsigned char c = (unsigned char)s[i];
        switch (c) {
        case '"':
            @pputn_(o, "\\\"", 2);
            break;
        case '\\':
            @pputn_(o, "\\\\", 2);
            break;
        case 0x08:
            @pputn_(o, "\\b", 2);
            break;
        case 0x0c:
            @pputn_(o, "\\f", 2);
            break;
        case '\n':
            @pputn_(o, "\\n", 2);
            break;
        case '\r':
            @pputn_(o, "\\r", 2);
            break;
        case '\t':
            @pputn_(o, "\\t", 2);
            break;
        default:
            if (c < 0x20) {
                char u[6];
                u[0] = '\\';
                u[1] = 'u';
                u[2] = '0';
                u[3] = '0';
                u[4] = hex[c >> 4];
                u[5] = hex[c & 0xF];
                @pputn_(o, u, 6);
            } else {
                @pputc_(o, (char)c);
            }
        }
    }
    @pputc_(o, '"');
}

static inline void @pnum_(@pout_ *o, int64_t n) {
    char d[24];
    int p = 24;
    uint64_t u = n < 0 ? (uint64_t)0 - (uint64_t)n : (uint64_t)n;
    if (n == 0) {
        @pputc_(o, '0');
        return;
    }
    while (u > 0) {
        d[--p] = (char)('0' + (int)(u % 10));
        u /= 10;
    }
    if (n < 0) @pputc_(o, '-');
    @pputn_(o, d + p, (size_t)(24 - p));
}

static inline void @pwrite_strs_(@pout_ *o, const @pstring *v, size_t n, int depth) {
    size_t i;
    if (n == 0) {
        @pputn_(o, "[]", 2);
        return;
    }
    @pputn_(o, "[\n", 2);
    for (i = 0; i < n; i++) {
        @ppad_(o, depth + 1);
        @pesc_(o, v[i].data, v[i].length);
        if (i + 1 < n) @pputc_(o, ',');
        @pputc_(o, '\n');
    }
    @ppad_(o, depth);
    @pputc_(o, ']');
}

// @pencode_root_ writes one record into one malloc block. The block ends
// with a NUL beyond *n, so text output can be printed as it is.
static inline int @pencode_root_(const void *v, int (*write)(@pout_ *, const void *, int), int newline, char **out, size_t *n) {
    @pout_ o;
    int e;
    *out = NULL;
    if (n != NULL) *n = 0;
    if (v == NULL) return @pcode_("wrong_type");
    memset(&o, 0, sizeof o);
    e = write(&o, v, 0);
    if (e == 0 && newline) @pputc_(&o, '\n');
    if (e == 0) {
        @pputc_(&o, '\0');
        o.len--;
    }
    if (e != 0 || o.failed) {
        free(o.data);
        return e != 0 ? e : @PENOMEM;
    }
    *out = o.data;
    if (n != NULL) *n = o.len;
    return 0;
}
`
