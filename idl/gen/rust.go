package main

import (
	"fmt"
	"strconv"
	"strings"
)

const rsEscMinimal = `
fn esc(out: &mut ::std::vec::Vec<u8>, s: &str) {
    out.push(b'"');
    for c in s.as_bytes() {
        esc_byte(out, *c);
    }
    out.push(b'"');
}
`

const rsEscASCII = `
fn unit(out: &mut ::std::vec::Vec<u8>, u: u32) {
    out.extend_from_slice(b"\\u");
    for shift in [12, 8, 4, 0] {
        out.push(HEX[((u >> shift) & 0xF) as usize]);
    }
}

fn esc(out: &mut ::std::vec::Vec<u8>, s: &str) {
    out.push(b'"');
    for ch in s.chars() {
        let cp = ch as u32;
        if cp < 0x80 {
            esc_byte(out, cp as u8);
        } else if cp > 0xFFFF {
            let c = cp - 0x10000;
            unit(out, 0xD800 + (c >> 10));
            unit(out, 0xDC00 + (c & 0x3FF));
        } else {
            unit(out, cp);
        }
    }
    out.push(b'"');
}
`

const rsCommon = `
// An opaque payload is bytes the contract forbids us to reinterpret, and String
// would refuse to hold one that is not UTF-8 rather than carry it back out.
pub type Raw = ::std::vec::Vec<u8>;

const HEX: &[u8; 16] = b"0123456789abcdef";

fn esc_byte(out: &mut ::std::vec::Vec<u8>, c: u8) {
    match c {
        b'"' => out.extend_from_slice(b"\\\""),
        b'\\' => out.extend_from_slice(b"\\\\"),
        0x08 => out.extend_from_slice(b"\\b"),
        0x0c => out.extend_from_slice(b"\\f"),
        b'\n' => out.extend_from_slice(b"\\n"),
        b'\r' => out.extend_from_slice(b"\\r"),
        b'\t' => out.extend_from_slice(b"\\t"),
        _ if c < 0x20 => {
            out.extend_from_slice(b"\\u00");
            out.push(HEX[(c >> 4) as usize]);
            out.push(HEX[(c & 0x0F) as usize]);
        }
        _ => out.push(c),
    }
}

fn num(out: &mut ::std::vec::Vec<u8>, n: i64) {
    out.extend_from_slice(n.to_string().as_bytes());
}

fn pad(out: &mut ::std::vec::Vec<u8>, depth: i32) {
    for _ in 0..depth * @INDENT@ {
        out.push(b' ');
    }
}

fn strs(out: &mut ::std::vec::Vec<u8>, v: &[::std::string::String], depth: i32) {
    if v.is_empty() {
        out.extend_from_slice(b"[]");
        return;
    }
    out.extend_from_slice(b"[\n");
    for (i, s) in v.iter().enumerate() {
        pad(out, depth + 1);
        esc(out, s);
        if i + 1 < v.len() {
            out.push(b',');
        }
        out.push(b'\n');
    }
    pad(out, depth);
    out.push(b']');
}

@ENUM_LIST_HELPER@

fn ws(c: u8) -> bool {
    c == b' ' || c == b'\t' || c == b'\n' || c == b'\r'
}

// raw writes an opaque value's bytes as they are ([DEF-A3]).
fn raw(out: &mut ::std::vec::Vec<u8>, b: &[u8], _depth: i32) {
    // Whitespace around the value is not part of it.
    let (mut i, mut j) = (0, b.len());
    while i < j && ws(b[i]) {
        i += 1;
    }
    while j > i && ws(b[j - 1]) {
        j -= 1;
    }
    out.extend_from_slice(&b[i..j]);
}

// A BTreeMap<String, _> walks its keys in String's Ord, which compares the
// UTF-8 bytes — the order the definition declares. Nothing sorts here.
fn rawmap(out: &mut ::std::vec::Vec<u8>, m: &::std::collections::BTreeMap<::std::string::String, Raw>, depth: i32) {
    if m.is_empty() {
        out.extend_from_slice(b"{}");
        return;
    }
    out.extend_from_slice(b"{\n");
    for (i, (k, v)) in m.iter().enumerate() {
        pad(out, depth + 1);
        esc(out, k);
        out.extend_from_slice(b": ");
        raw(out, v, depth + 1);
        if i + 1 < m.len() {
            out.push(b',');
        }
        out.push(b'\n');
    }
    pad(out, depth);
    out.push(b'}');
}
`

const rsEnumListHelper = `fn enum_strs<E, F: ::std::ops::Fn(&E) -> &str>(out: &mut ::std::vec::Vec<u8>, v: &[E], depth: i32, word: F) {
    if v.is_empty() { out.extend_from_slice(b"[]"); return; }
    out.extend_from_slice(b"[\n");
    for (i, item) in v.iter().enumerate() {
        pad(out, depth + 1);
        esc(out, word(item));
        if i + 1 < v.len() { out.push(b','); }
        out.push(b'\n');
    }
    pad(out, depth);
    out.push(b']');
}
`

const rsStrMap = `
fn strmap(out: &mut ::std::vec::Vec<u8>, m: &::std::collections::BTreeMap<::std::string::String, ::std::string::String>, depth: i32) {
    if m.is_empty() {
        out.extend_from_slice(b"{}");
        return;
    }
    out.extend_from_slice(b"{\n");
    for (i, (k, v)) in m.iter().enumerate() {
        pad(out, depth + 1);
        esc(out, k);
        out.extend_from_slice(b": ");
        esc(out, v);
        if i + 1 < m.len() {
            out.push(b',');
        }
        out.push(b'\n');
    }
    pad(out, depth);
    out.push(b'}');
}
`

const rsEncList = `
fn enc_list<T>(out: &mut ::std::vec::Vec<u8>, v: &[T], depth: i32, enc: fn(&mut ::std::vec::Vec<u8>, &T, i32)) {
    if v.is_empty() {
        out.extend_from_slice(b"[]");
        return;
    }
    out.extend_from_slice(b"[\n");
    for (i, x) in v.iter().enumerate() {
        pad(out, depth + 1);
        enc(out, x, depth + 1);
        if i + 1 < v.len() {
            out.push(b',');
        }
        out.push(b'\n');
    }
    pad(out, depth);
    out.push(b']');
}
`

const rsDecodeCommon = `
const DEPTH_LIMIT: i32 = @DEPTH@;

#[derive(Debug)]
pub struct Refusal {
    pub word: &'static str,
    pub offset: usize,
}

impl ::std::fmt::Display for Refusal {
    fn fmt(&self, f: &mut ::std::fmt::Formatter) -> ::std::fmt::Result {
        write!(f, "refused: {} at byte {}", self.word, self.offset)
    }
}

impl ::std::error::Error for Refusal {}

fn append_rune(out: &mut ::std::vec::Vec<u8>, cp: u32) {
    if cp < 0x80 {
        out.push(cp as u8);
    } else if cp < 0x800 {
        out.push(0xC0 | (cp >> 6) as u8);
        out.push(0x80 | (cp & 0x3F) as u8);
    } else if cp < 0x10000 {
        out.push(0xE0 | (cp >> 12) as u8);
        out.push(0x80 | ((cp >> 6) & 0x3F) as u8);
        out.push(0x80 | (cp & 0x3F) as u8);
    } else {
        out.push(0xF0 | (cp >> 18) as u8);
        out.push(0x80 | ((cp >> 12) & 0x3F) as u8);
        out.push(0x80 | ((cp >> 6) & 0x3F) as u8);
        out.push(0x80 | (cp & 0x3F) as u8);
    }
}

struct Reader<'a> {
    buf: &'a [u8],
    pos: usize,
    depth: i32,
    // The max_encoded a check proved for the value ending before the second.
    proven: ::std::cell::Cell<(usize, usize)>,
}

impl<'a> Reader<'a> {
    fn refuse<T>(&self, word: &'static str) -> ::std::result::Result<T, Refusal> {
        Err(Refusal { word, offset: self.pos })
    }

    fn at(&self) -> u8 {
        if self.pos < self.buf.len() { self.buf[self.pos] } else { 0 }
    }

    fn skip_ws(&mut self) {
        while self.pos < self.buf.len() && ws(self.buf[self.pos]) {
            self.pos += 1;
        }
    }

    fn enter(&mut self) -> ::std::result::Result<(), Refusal> {
        self.depth += 1;
        if self.depth > DEPTH_LIMIT {
            return self.refuse("depth_exceeded");
        }
        Ok(())
    }

    fn string(&mut self) -> ::std::result::Result<::std::string::String, Refusal> {
        if self.at() != b'"' {
            return self.refuse("wrong_type");
        }
        self.pos += 1;
        let mut out: ::std::vec::Vec<u8> = ::std::vec::Vec::new();
        loop {
            if self.pos >= self.buf.len() {
                return self.refuse("malformed");
            }
            let c = self.buf[self.pos];
            if c == b'"' {
                self.pos += 1;
                return match ::std::string::String::from_utf8(out) {
                    Ok(s) => Ok(s),
                    Err(_) => self.refuse("bad_string"),
                };
            }
            if c < 0x20 {
                return self.refuse("bad_string");
            }
            if c == b'\\' {
                self.escape(&mut out)?;
            } else {
                out.push(c);
                self.pos += 1;
            }
        }
    }

    fn escape(&mut self, out: &mut ::std::vec::Vec<u8>) -> ::std::result::Result<(), Refusal> {
        self.pos += 1;
        if self.pos >= self.buf.len() {
            return self.refuse("malformed");
        }
        let c = self.buf[self.pos];
        self.pos += 1;
        match c {
            b'"' | b'\\' | b'/' => out.push(c),
            b'b' => out.push(0x08),
            b'f' => out.push(0x0c),
            b'n' => out.push(b'\n'),
            b'r' => out.push(b'\r'),
            b't' => out.push(b'\t'),
            b'u' => {
                let mut u = self.hex4()?;
                if (0xDC00..=0xDFFF).contains(&u) {
                    return self.refuse("bad_string");
                }
                if (0xD800..=0xDBFF).contains(&u) {
                    if self.pos + 1 >= self.buf.len()
                        || self.buf[self.pos] != b'\\'
                        || self.buf[self.pos + 1] != b'u'
                    {
                        return self.refuse("bad_string");
                    }
                    self.pos += 2;
                    let low = self.hex4()?;
                    if !(0xDC00..=0xDFFF).contains(&low) {
                        return self.refuse("bad_string");
                    }
                    u = 0x10000 + ((u - 0xD800) << 10) + (low - 0xDC00);
                }
                append_rune(out, u);
            }
            _ => return self.refuse("bad_string"),
        }
        Ok(())
    }

    fn hex4(&mut self) -> ::std::result::Result<u32, Refusal> {
        if self.pos + 4 > self.buf.len() {
            return self.refuse("bad_string");
        }
        let mut u: u32 = 0;
        for i in 0..4 {
            let c = self.buf[self.pos + i];
            let d = match c {
                b'0'..=b'9' => c - b'0',
                b'a'..=b'f' => c - b'a' + 10,
                b'A'..=b'F' => c - b'A' + 10,
                _ => return self.refuse("bad_string"),
            };
            u = u << 4 | d as u32;
        }
        self.pos += 4;
        Ok(u)
    }

    fn integer(&mut self, low: i64, high: i64) -> ::std::result::Result<i64, Refusal> {
        let c = self.at();
        if c != b'-' && !c.is_ascii_digit() {
            return self.refuse("wrong_type");
        }
        let negative = c == b'-';
        if negative {
            self.pos += 1;
        }
        if !self.at().is_ascii_digit() {
            return self.refuse("malformed");
        }
        let mut u: u64 = 0;
        if self.at() == b'0' {
            self.pos += 1;
        } else {
            while self.at().is_ascii_digit() {
                if u > 922337203685477580 {
                    return self.refuse("number_spelling");
                }
                u = u * 10 + (self.at() - b'0') as u64;
                self.pos += 1;
            }
        }
        let after = self.at();
        if after == b'.' || after == b'e' || after == b'E' || after.is_ascii_digit() {
            return self.refuse("number_spelling");
        }
        if negative && u == 0 {
            return self.refuse("number_spelling");
        }
        let n = if negative {
            if u > 1u64 << 63 {
                return self.refuse("number_spelling");
            }
            if u == 1u64 << 63 { i64::MIN } else { -(u as i64) }
        } else {
            if u > i64::MAX as u64 {
                return self.refuse("number_spelling");
            }
            u as i64
        };
        if n < low || n > high {
            return self.refuse("number_spelling");
        }
        Ok(n)
    }

    fn boolean(&mut self) -> ::std::result::Result<bool, Refusal> {
        match self.at() {
            b't' => {
                self.literal(b"true")?;
                Ok(true)
            }
            b'f' => {
                self.literal(b"false")?;
                Ok(false)
            }
            _ => self.refuse("wrong_type"),
        }
    }

    fn literal(&mut self, word: &[u8]) -> ::std::result::Result<(), Refusal> {
        if self.pos + word.len() > self.buf.len() || &self.buf[self.pos..self.pos + word.len()] != word {
            return self.refuse("malformed");
        }
        self.pos += word.len();
        Ok(())
    }

    fn str_list(&mut self) -> ::std::result::Result<::std::vec::Vec<::std::string::String>, Refusal> {
        if self.at() != b'[' {
            return self.refuse("wrong_type");
        }
        self.enter()?;
        self.pos += 1;
        let mut out = ::std::vec::Vec::new();
        self.skip_ws();
        if self.at() != b']' {
            loop {
                self.skip_ws();
                out.push(self.string()?);
                self.skip_ws();
                if self.at() != b',' {
                    break;
                }
                self.pos += 1;
            }
        }
        if self.at() != b']' {
            return self.refuse("malformed");
        }
        self.pos += 1;
        self.depth -= 1;
        Ok(out)
    }

    fn raw_map(&mut self) -> ::std::result::Result<::std::collections::BTreeMap<::std::string::String, Raw>, Refusal> {
        if self.at() != b'{' {
            return self.refuse("wrong_type");
        }
        self.enter()?;
        self.pos += 1;
        let mut out = ::std::collections::BTreeMap::new();
        self.skip_ws();
        if self.at() != b'}' {
            loop {
                self.skip_ws();
                if self.at() != b'"' {
                    return self.refuse("malformed");
                }
                let k = self.string()?;
@DUPKEY@                self.skip_ws();
                if self.at() != b':' {
                    return self.refuse("malformed");
                }
                self.pos += 1;
                self.skip_ws();
                let v = self.raw_value()?;
                out.insert(k, v);
                self.skip_ws();
                if self.at() != b',' {
                    break;
                }
                self.pos += 1;
            }
        }
        if self.at() != b'}' {
            return self.refuse("malformed");
        }
        self.pos += 1;
        self.depth -= 1;
        Ok(out)
    }

    fn raw_value(&mut self) -> ::std::result::Result<Raw, Refusal> {
        let start = self.pos;
        self.skip_value()?;
        Ok(self.buf[start..self.pos].to_vec())
    }

    fn skip_value(&mut self) -> ::std::result::Result<(), Refusal> {
        let c = self.at();
        match c {
            b'"' => self.skip_string(),
            b'{' | b'[' => self.skip_container(),
            b't' => self.literal(b"true"),
            b'f' => self.literal(b"false"),
            b'n' => self.literal(b"null"),
            b'-' => self.skip_number(),
            _ if c.is_ascii_digit() => self.skip_number(),
            _ => self.refuse("malformed"),
        }
    }

    // An opaque value is validated and carried, never interpreted. Its syntax is
    // the record's own — the same string reader, so an escape, a control byte or
    // a lone surrogate is judged identically at any depth — and what it is free
    // to spell, it keeps: the bytes between these two offsets are what a writer
    // re-emits. A number is walked, never converted, so a value no host type
    // holds survives the reader that carried it.
    fn skip_string(&mut self) -> ::std::result::Result<(), Refusal> {
        self.string()?;
        Ok(())
    }

    fn some_digits(&mut self) -> ::std::result::Result<(), Refusal> {
        let mut n = 0;
        while self.at().is_ascii_digit() {
            self.pos += 1;
            n += 1;
        }
        if n == 0 {
            return self.refuse("number_spelling");
        }
        Ok(())
    }

    fn skip_number(&mut self) -> ::std::result::Result<(), Refusal> {
        if self.at() == b'-' {
            self.pos += 1;
        }
        match self.at() {
            b'0' => self.pos += 1,
            c if c.is_ascii_digit() => {
                while self.at().is_ascii_digit() {
                    self.pos += 1;
                }
            }
            _ => return self.refuse("number_spelling"),
        }
        if self.at() == b'.' {
            self.pos += 1;
            self.some_digits()?;
        }
        if self.at() == b'e' || self.at() == b'E' {
            self.pos += 1;
            if self.at() == b'+' || self.at() == b'-' {
                self.pos += 1;
            }
            self.some_digits()?;
        }
        Ok(())
    }

    fn skip_container(&mut self) -> ::std::result::Result<(), Refusal> {
        let opener = self.at();
        let shut = if opener == b'{' { b'}' } else { b']' };
        self.enter()?;
        self.pos += 1;
        self.skip_ws();
@SKIPSEEN@        if self.at() != shut {
            loop {
                self.skip_ws();
                if opener == b'{' {
                    if self.at() != b'"' {
                        return self.refuse("malformed");
                    }
                    @SKIPKEY@self.string()?;
@SKIPDUP@                    self.skip_ws();
                    if self.at() != b':' {
                        return self.refuse("malformed");
                    }
                    self.pos += 1;
                    self.skip_ws();
                }
                self.skip_value()?;
                self.skip_ws();
                if self.at() != b',' {
                    break;
                }
                self.pos += 1;
            }
        }
        if self.at() != shut {
            return self.refuse("malformed");
        }
        self.pos += 1;
        self.depth -= 1;
        Ok(())
    }
}
`

const rsStrMapDecode = `
fn str_map(r: &mut Reader) -> ::std::result::Result<::std::collections::BTreeMap<::std::string::String, ::std::string::String>, Refusal> {
    if r.at() != b'{' {
        return r.refuse("wrong_type");
    }
    r.enter()?;
    r.pos += 1;
    let mut out = ::std::collections::BTreeMap::new();
    r.skip_ws();
    if r.at() != b'}' {
        loop {
            r.skip_ws();
            if r.at() != b'"' {
                return r.refuse("malformed");
            }
            let k = r.string()?;
@STRDUP@            r.skip_ws();
            if r.at() != b':' {
                return r.refuse("malformed");
            }
            r.pos += 1;
            r.skip_ws();
            let v = r.string()?;
            out.insert(k, v);
            r.skip_ws();
            if r.at() != b',' {
                break;
            }
            r.pos += 1;
        }
    }
    if r.at() != b'}' {
        return r.refuse("malformed");
    }
    r.pos += 1;
    r.depth -= 1;
    Ok(out)
}
`

const rsDecodeList = `
fn decode_list<T>(
    r: &mut Reader,
    elem: fn(&mut Reader) -> ::std::result::Result<T, Refusal>,
) -> ::std::result::Result<::std::vec::Vec<T>, Refusal> {
    if r.at() != b'[' {
        return r.refuse("wrong_type");
    }
    r.enter()?;
    r.pos += 1;
    let mut out = ::std::vec::Vec::new();
    r.skip_ws();
    if r.at() != b']' {
        loop {
            r.skip_ws();
            out.push(elem(r)?);
            r.skip_ws();
            if r.at() != b',' {
                break;
            }
            r.pos += 1;
        }
    }
    if r.at() != b']' {
        return r.refuse("malformed");
    }
    r.pos += 1;
    r.depth -= 1;
    Ok(out)
}
`

const rsDupKeyRefuse = `                if out.contains_key(&k) {
                    return self.refuse("duplicate_key");
                }
`

const rsStrDupKey = `            if out.contains_key(&k) {
                return r.refuse("duplicate_key");
            }
`

const rsSkipDupKey = `                    if seen.insert(k, true).is_some() {
                        return self.refuse("duplicate_key");
                    }
`

const rsTimestamp = `
fn digits(s: &[u8], i: usize, n: usize) -> bool {
    s.len() >= i + n && s[i..i + n].iter().all(|c| c.is_ascii_digit())
}

fn date_part(s: &[u8]) -> bool {
    s.len() >= 19
        && digits(s, 0, 4) && s[4] == b'-' && digits(s, 5, 2) && s[7] == b'-' && digits(s, 8, 2)
        && digits(s, 11, 2) && s[13] == b':' && digits(s, 14, 2) && s[16] == b':' && digits(s, 17, 2)
}

/// [DEF-G1] rfc3339-wide: what a reader accepts. Any fraction of one to nine
/// digits or none, either case of the separators, and a numeric offset.
fn lexical_timestamp(text: &str) -> bool {
    let s = text.as_bytes();
    if !date_part(s) || (s[10] != b'T' && s[10] != b't') {
        return false;
    }
    let mut i = 19;
    if i < s.len() && s[i] == b'.' {
        i += 1;
        let start = i;
        while i < s.len() && s[i].is_ascii_digit() {
            i += 1;
        }
        if i - start < 1 || i - start > 9 {
            return false;
        }
    }
    if i >= s.len() {
        return false;
    }
    if s[i] == b'Z' || s[i] == b'z' {
        return i + 1 == s.len();
    }
    if s[i] != b'+' && s[i] != b'-' {
        return false;
    }
    s.len() == i + 6 && digits(s, i + 1, 2) && s[i + 3] == b':' && digits(s, i + 4, 2)
}

/// [DEF-G2] rfc3339-micros: what a writer emits. Exactly six fractional digits,
/// upper-case separators, UTC.
fn micros_timestamp(text: &str) -> bool {
    text.len() == 27 && normalized_timestamp(text) == text
}

fn read_timestamp(r: &mut Reader) -> ::std::result::Result<::std::string::String, Refusal> {
    let at = r.pos;
    let s = r.string()?;
    if !wide_timestamp(&s) {
        r.pos = at;
        return r.refuse("bad_timestamp");
    }
    Ok(s)
}
`

func rsDecoder(b *strings.Builder, s *Definition) {
	emitMaxEncodedReader(b, s, "rust")
	for _, st := range s.Structs {
		rsStructDecoder(b, s, st)
	}
	if s.Document != "" {
		fmt.Fprintf(b, "\npub fn decode(data: &[u8]) -> ::std::result::Result<%s, Refusal> {\n", s.Document)
		b.WriteString("    let mut r = Reader { buf: data, pos: 0, depth: 0, proven: Default::default() };\n    r.skip_ws();\n")
		bind := "let v"
		if s.Vocab != nil {
			bind = "let mut v"
		}
		fmt.Fprintf(b, "    %s = decode_%s(&mut r)?;\n    r.skip_ws();\n", bind, rsFn(s.Document))
		b.WriteString("    if r.pos < r.buf.len() {\n        return r.refuse(\"trailing_bytes\");\n    }\n")
		b.WriteString(membersOneCheck(s, "rust"))
		if s.Vocab != nil {
			b.WriteString("    derive(&r, &mut v)?;\n")
		}
		b.WriteString("    Ok(v)\n}\n")
	}
	rsDerive(b, s)
}

func rsStructDecoder(b *strings.Builder, s *Definition, st Struct) {
	fmt.Fprintf(b, "\nfn decode_%s(r: &mut Reader) -> ::std::result::Result<%s, Refusal> {\n", rsFn(st.Name), st.Name)
	b.WriteString("    if r.at() != b'{' {\n        return r.refuse(\"wrong_type\");\n    }\n")
	emitMaxEncodedDecode(b, st, "rust")
	b.WriteString("    r.enter()?;\n    r.pos += 1;\n")
	for _, f := range st.Fields {
		init := "::std::default::Default::default()"
		if rsLocalOptional(s, f) {
			init = "None"
		}
		fmt.Fprintf(b, "    let mut %s: %s = %s;\n", rsLocal(f), rsLocalType(s, f), init)
	}
	if st.PreservesUnknown() {
		b.WriteString("    let mut extras: ::std::collections::BTreeMap<::std::string::String, Raw> = ::std::collections::BTreeMap::new();\n")
	}
	if tracksSkippedKeys(s, st) {
		b.WriteString("    let mut unknown_keys: ::std::collections::BTreeMap<::std::string::String, bool> = ::std::collections::BTreeMap::new();\n")
	}
	if len(st.Fields) > 0 {
		b.WriteString("    let mut seen: u32 = 0;\n")
	}
	b.WriteString("    r.skip_ws();\n")
	if len(st.Fields) == 0 && st.RefuseUnknown() {
		// Every member of a fieldless refusing record is unknown. A loop whose
		// only arm returns would leave its tail unreachable.
		b.WriteString("    if r.at() != b'}' {\n        if r.at() != b'\"' {\n            return r.refuse(\"malformed\");\n        }\n")
		b.WriteString("        r.string()?;\n        r.skip_ws();\n")
		b.WriteString("        if r.at() != b':' {\n            return r.refuse(\"malformed\");\n        }\n")
		b.WriteString("        return r.refuse(\"unknown_field\");\n    }\n")
	} else {
		b.WriteString("    if r.at() != b'}' {\n        loop {\n            r.skip_ws();\n")
		b.WriteString("            if r.at() != b'\"' {\n                return r.refuse(\"malformed\");\n            }\n")
		if len(st.Fields) == 0 && !st.PreservesUnknown() && !tracksSkippedKeys(s, st) {
			b.WriteString("            r.string()?;\n            r.skip_ws();\n")
		} else {
			b.WriteString("            let key = r.string()?;\n            r.skip_ws();\n")
		}
		b.WriteString("            if r.at() != b':' {\n                return r.refuse(\"malformed\");\n            }\n")
		b.WriteString("            r.pos += 1;\n            r.skip_ws();\n")
		unknown := func(ind string) {
			if st.PreservesUnknown() {
				if s.Encoding.RefuseDuplicateKeys() {
					fmt.Fprintf(b, "%sif extras.contains_key(&key) {\n%s    return r.refuse(\"duplicate_key\");\n%s}\n", ind, ind, ind)
				}
				fmt.Fprintf(b, "%slet raw = r.raw_value()?;\n%sextras.insert(key, raw);\n", ind, ind)
			} else {
				if tracksSkippedKeys(s, st) {
					fmt.Fprintf(b, "%sif unknown_keys.insert(key, true).is_some() { return r.refuse(\"duplicate_key\"); }\n", ind)
				}
				fmt.Fprintf(b, "%sr.skip_value()?;\n", ind)
			}
		}
		if len(st.Fields) == 0 {
			unknown("            ")
		} else {
			b.WriteString("            match key.as_str() {\n")
			for i, f := range st.Fields {
				fmt.Fprintf(b, "                %q => {\n", f.Name)
				fmt.Fprintf(b, "                    if seen & %d != 0 {\n                        return r.refuse(\"duplicate_field\");\n                    }\n", 1<<i)
				fmt.Fprintf(b, "                    seen |= %d;\n", 1<<i)
				fmt.Fprintf(b, "                    %s = %s;\n                }\n", rsLocal(f), rsLocalRead(s, f))
			}
			b.WriteString("                _ => {\n")
			if st.RefuseUnknown() {
				b.WriteString("                    return r.refuse(\"unknown_field\");\n")
			} else {
				unknown("                    ")
			}
			b.WriteString("                }\n            }\n")
		}
		b.WriteString("            r.skip_ws();\n            if r.at() != b',' {\n                break;\n            }\n            r.pos += 1;\n        }\n    }\n")
	}
	b.WriteString("    if r.at() != b'}' {\n        return r.refuse(\"malformed\");\n    }\n    r.pos += 1;\n    r.depth -= 1;\n")
	if req := requiredMask(st); req != 0 {
		fmt.Fprintf(b, "    if seen & %d != %d {\n        return r.refuse(\"missing_field\");\n    }\n", req, req)
	}
	for _, f := range st.Fields {
		if rsRequiredWithoutDefault(s, f) {
			fmt.Fprintf(b, "    let Some(%[1]s) = %[1]s else {\n        return r.refuse(\"missing_field\");\n    };\n", rsLocal(f))
		}
	}
	emitChecks(b, lowerChecks(st), "rust", siteRustLocals)
	for _, f := range st.Fields {
		if rsClosedEnumList(f) {
			enum := rsEnumName(f.EnumType)
			fmt.Fprintf(b, "    let mut parsed_%[1]s = ::std::vec::Vec::with_capacity(%[1]s.len());\n    for name in %[1]s {\n        let Some(value) = %[2]s::from_wire(&name) else { return r.refuse(\"bad_enum\"); };\n        parsed_%[1]s.push(value);\n    }\n    let %[1]s = parsed_%[1]s;\n", rsLocal(f), enum)
			continue
		}
		if !rsClosedEnum(f) {
			continue
		}
		enum := rsEnumName(f.EnumType)
		if f.Omit == "never" {
			fmt.Fprintf(b, "    let Some(%[1]s) = %[1]s.as_deref().and_then(%[2]s::from_wire) else {\n        return r.refuse(\"bad_enum\");\n    };\n", rsLocal(f), enum)
			continue
		}
		fmt.Fprintf(b, "    let %[1]s = match %[1]s {\n        Some(name) => match %[2]s::from_wire(&name) {\n            Some(value) => Some(value),\n            None => return r.refuse(\"bad_enum\"),\n        },\n        None => None,\n    };\n", rsLocal(f), enum)
	}
	configValueDecodeCheck(b, s, st, "rust")
	fmt.Fprintf(b, "    Ok(%s {", st.Name)
	for _, f := range st.Fields {
		fmt.Fprintf(b, "\n        %s: %s,", f.Ident("rust"), rsLocal(f))
	}
	if st.PreservesUnknown() {
		b.WriteString("\n        extras,")
	}
	if len(st.Fields) > 0 || st.PreservesUnknown() {
		b.WriteString("\n    ")
	}
	b.WriteString("})\n}\n")
}

func rsRead(s *Definition, f Field) string {
	if scalarAbsent(f) {
		f.Omit = "never"
		return "Some(" + rsRead(s, f) + ")"
	}
	if enumAbsent(f) {
		return "Some(r.string()?)"
	}
	switch f.Type {
	case "binary":
		if f.Omit == "absent" {
			return "Some(read_binary(r)?)"
		}
		return "read_binary(r)?"
	case "string":
		if f.Grammar.Named() {
			return "read_timestamp(r)?"
		}
		return "r.string()?"
	case "i32":
		return "r.integer(-2147483648, 2147483647)? as i32"
	case "i64":
		return "r.integer(i64::MIN, i64::MAX)?"
	case "bool":
		return "r.boolean()?"
	case "json":
		return "r.raw_value()?"
	case "list<string>":
		return "r.str_list()?"
	case "map<string,json>":
		return "r.raw_map()?"
	case "list<json>":
		return "raw_list(r)?"
	case "map<string,string>":
		return "str_map(r)?"
	}
	if elem := s.Repeated(f.Type); elem != "" {
		return "decode_list(r, decode_" + rsFn(elem) + ")?"
	}
	if f.Omit == "absent" {
		return "Some(decode_" + rsFn(f.Type) + "(r)?)"
	}
	return "decode_" + rsFn(f.Type) + "(r)?"
}

func rsDerive(b *strings.Builder, s *Definition) {
	v := s.Vocab
	if v == nil {
		return
	}
	fmt.Fprintf(b, "\npub const %s_TERMS: [&str; %d] = [", screamingName(v.Name), len(v.Terms))
	for i, t := range v.Terms {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", t.Name)
	}
	b.WriteString("];\n")
	var strip []Term
	for _, t := range v.Terms {
		if t.StripCritical {
			strip = append(strip, t)
		}
	}
	fmt.Fprintf(b, "pub const %s_STRIP_CRITICAL: [&str; %d] = [", screamingName(v.Name), len(strip))
	for i, t := range strip {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", t.Name)
	}
	b.WriteString("];\n")
	fmt.Fprintf(b, "\nfn derive(r: &Reader, v: &mut %s) -> ::std::result::Result<(), Refusal> {\n", v.Of)
	fmt.Fprintf(b, "    let names = v.%s.clone();\n", snakeName(v.Names))
	b.WriteString("    let present = |n: &str| names.iter().any(|x| x == n);\n")
	b.WriteString("    let mut kept: ::std::vec::Vec<::std::string::String> = ::std::vec::Vec::new();\n")
	fmt.Fprintf(b, "    for name in &v.%s {\n", snakeName(v.Critical))
	fmt.Fprintf(b, "        if %s_STRIP_CRITICAL.contains(&name.as_str()) {\n            continue;\n        }\n", screamingName(v.Name))
	fmt.Fprintf(b, "        if !%s_TERMS.contains(&name.as_str()) {\n            return r.refuse(\"unknown_critical\");\n        }\n", screamingName(v.Name))
	b.WriteString("        if !present(name) {\n            return r.refuse(\"not_a_subset\");\n        }\n        kept.push(name.clone());\n    }\n")
	fmt.Fprintf(b, "    v.%s = kept;\n", snakeName(v.Critical))
	for _, t := range v.Terms {
		fmt.Fprintf(b, "    if (%s) != present(%q) {\n        return r.refuse(\"content_mismatch\");\n    }\n", rsTest(s, t), t.Name)
	}
	b.WriteString("    Ok(())\n}\n")
	if v.UsesMember() {
		b.WriteString(rsMember)
	}
}

func rsTest(s *Definition, t Term) string {
	if t.Always() {
		return "true"
	}
	e := "v"
	for _, f := range t.Path {
		e += "." + f.Ident("rust")
	}
	switch {
	case t.Member != "":
		return fmt.Sprintf("member(&%s, %q)", e, t.Member)
	case t.Membership():
		parts := make([]string, len(t.Is))
		for i, w := range t.Is {
			parts[i] = fmt.Sprintf("%q", w)
		}
		return fmt.Sprintf("matches!(%s.as_str(), %s)", e, strings.Join(parts, " | "))
	}
	return rsPresent(s, t.Last(), e)
}

const rsMember = `
/// [DEF-A8] Whether an opaque value is an object naming this member with
/// something other than null. The key is decoded, so two spellings of one name
/// are one name; the value is neither decoded nor judged.
fn member(raw: &[u8], name: &str) -> bool {
    let mut r = Reader { buf: raw, pos: 0, depth: 0, proven: Default::default() };
    r.skip_ws();
    if r.at() != b'{' {
        return false;
    }
    r.pos += 1;
    r.skip_ws();
    while r.at() == b'"' {
        let k = match r.string() {
            Ok(k) => k,
            Err(_) => return false,
        };
        r.skip_ws();
        r.pos += 1;
        r.skip_ws();
        if k == name {
            return r.at() != b'n';
        }
        if r.skip_value().is_err() {
            return false;
        }
        r.skip_ws();
        if r.at() != b',' {
            return false;
        }
        r.pos += 1;
        r.skip_ws();
    }
    false
}
`

func genRust(s *Definition) string {
	return genRustBody(s) + rsInternal(s, nil)
}

// rsInternal is the crate's explicit internal module: the items a generated
// crate that includes this one, or a conformance driver, reaches. Each is a
// wrapper over a private item, so the API stays the contract's types, errors,
// codecs and services, and nothing here is API (idl/LANGUAGE.md "Public surface").
func rsInternal(s *Definition, named []string) string {
	var b strings.Builder
	if s.Timestamps() {
		b.WriteString(rsInternalTimestamps)
	}
	if s.Vocab != nil && s.Vocab.UsesMember() {
		b.WriteString(rsInternalMember)
	}
	for _, n := range named {
		fmt.Fprintf(&b, rsInternalNamedCodec, n, rsFn(n))
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n/// Items generated crates that include this one, and conformance drivers,\n/// reach. Nothing here is API; it may change in any release.\npub mod internal {" + b.String() + "}\n"
}

const rsInternalTimestamps = `
    /// [DEF-G2] rfc3339-micros: what a writer emits.
    pub fn micros_timestamp(text: &str) -> bool {
        super::micros_timestamp(text)
    }

    /// [DEF-G2] rfc3339-wide: what a reader accepts.
    pub fn wide_timestamp(text: &str) -> bool {
        super::wide_timestamp(text)
    }
`

const rsInternalMember = `
    /// [DEF-A8] Whether an opaque value is an object naming this member with
    /// something other than null.
    pub fn member(raw: &[u8], name: &str) -> bool {
        super::member(raw, name)
    }
`

// %[1]s record, %[2]s lower record.
const rsInternalNamedCodec = `
    pub fn decode_%[2]s_at(data: &[u8], depth: i32, limit: i32) -> ::std::result::Result<(super::%[1]s, usize), super::Refusal> {
        super::decode_%[2]s_at(data, depth, limit)
    }

    pub fn check_%[2]s(v: &super::%[1]s, depth: i32, limit: i32) -> ::std::result::Result<(), super::Refusal> {
        super::check_%[2]s(v, depth, limit)
    }

    pub fn encode_%[2]s_at(v: &super::%[1]s, depth: i32) -> ::std::result::Result<::std::vec::Vec<u8>, super::Refusal> {
        super::encode_%[2]s_at(v, depth)
    }
`

func rsVocabulary(b *strings.Builder, s *Definition) {
	for _, en := range s.Enums {
		if en.Ann["unknown"] == "refuse" {
			rsClosedVocabulary(b, en)
			continue
		}
		fmt.Fprintf(b, "\n/// Names of the open vocabulary %s. A reader keeps a name it has never heard\n/// of, so fields carry `String` and a match needs an arm for the rest.\npub mod %s {\n", en.Name, snakeName(en.Name))
		for _, m := range en.Members {
			fmt.Fprintf(b, "    pub const %s: &str = %q;\n", screamingName(m.Name), m.WireName())
		}
		fmt.Fprintf(b, "    /// Every name this definition declares, in declaration order.\n    pub const ALL: [&str; %d] = [", len(en.Members))
		for i, m := range en.Members {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(screamingName(m.Name))
		}
		b.WriteString("];\n")
		for _, key := range en.MemberAnn() {
			var rows []Member
			for _, m := range en.Members {
				if _, ok := m.Ann[key]; ok {
					rows = append(rows, m)
				}
			}
			fmt.Fprintf(b, "    pub const %s: [(&str, &str); %d] = [\n", screamingName(key), len(rows))
			for _, m := range rows {
				fmt.Fprintf(b, "        (%s, %q),\n", screamingName(m.Name), m.Ann[key])
			}
			b.WriteString("    ];\n")
		}
		b.WriteString("}\n")
	}
	for _, c := range s.Consts {
		if c.StringScalar() {
			fmt.Fprintf(b, "\npub const %s: &str = %s;\n", screamingName(c.Name), constantString(c.Strings[0], "rust"))
			continue
		}
		if c.Scalar() {
			fmt.Fprintf(b, "\npub const %s: %s = %d;\n", screamingName(c.Name), c.Type, c.Ints[0])
			continue
		}
		if c.Type == "list<i32>" {
			fmt.Fprintf(b, "\npub const %s: [i32; %d] = [", screamingName(c.Name), len(c.Ints))
			for i, n := range c.Ints {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(b, "%d", n)
			}
		} else {
			fmt.Fprintf(b, "\npub const %s: [&str; %d] = [", screamingName(c.Name), len(c.Strings))
			for i, v := range c.Strings {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(b, "%q", v)
			}
		}
		b.WriteString("];\n")
	}
}

func rsEncoder(b *strings.Builder, s *Definition, st Struct, flat bool) {
	p := plan(st)
	v, depth := "v", "depth"
	if len(st.Fields) == 0 && !st.PreservesUnknown() {
		v, depth = "_v", "_depth"
	}
	if flat {
		fmt.Fprintf(b, "\nfn enc_wire_%s(out: &mut ::std::vec::Vec<u8>, %s: &%s) {\n", rsFn(st.Name), v, st.Name)
	} else {
		fmt.Fprintf(b, "\nfn enc_%s(out: &mut ::std::vec::Vec<u8>, %s: &%s, %s: i32) {\n", rsFn(st.Name), v, st.Name, depth)
	}
	emitMaxEncodedStart(b, st, "rust")
	emitEqualities(b, st, "rust", true)
	b.WriteString("    out.push(b'{');\n")
	// A flat encoder reads the flag only before a later member, so a clear
	// with no later reader is left out rather than assigned and never read.
	readAfter := func(i int) bool {
		if !flat || st.PreservesUnknown() {
			return true
		}
		for j := i + 1; j < len(st.Fields); j++ {
			if p.before[j] == "flag" {
				return true
			}
		}
		return false
	}
	if p.flag && readAfter(-1) {
		b.WriteString("    let mut first = true;\n")
	}
	for i, f := range st.Fields {
		e := "v." + f.Ident("rust")
		ind := "    "
		value := ""
		if f.Omit != "never" {
			if !flat && rsOptional(s, f) {
				fmt.Fprintf(b, "    if let Some(value) = &%s {\n", e)
				value = rsSomeValue(s, f)
			} else {
				fmt.Fprintf(b, "    if %s {\n", rsPresent(s, f, e))
			}
			ind = "        "
		}
		switch p.before[i] {
		case "always":
			fmt.Fprintf(b, "%sout.push(b',');\n", ind)
		case "flag":
			fmt.Fprintf(b, "%sif !first {\n%s    out.push(b',');\n%s}\n", ind, ind, ind)
		}
		if p.clears(i) && readAfter(i) {
			fmt.Fprintf(b, "%sfirst = false;\n", ind)
		}
		if flat {
			fmt.Fprintf(b, "%sesc(out, %q);\n%sout.push(b':');\n", ind, f.Name, ind)
			fmt.Fprintf(b, "%s%s\n", ind, rsValueFlat(s, f, e))
		} else {
			if value == "" {
				value = rsValue(s, f, e)
			}
			fmt.Fprintf(b, "%sout.push(b'\\n');\n%spad(out, depth + 1);\n", ind, ind)
			fmt.Fprintf(b, "%sesc(out, %q);\n%sout.extend_from_slice(b\": \");\n", ind, f.Name, ind)
			fmt.Fprintf(b, "%s%s\n", ind, value)
		}
		if f.Omit != "never" {
			b.WriteString("    }\n")
		}
		emitMaxEncodedEnd(b, st, "rust")
	}
	if st.PreservesUnknown() {
		fmt.Fprintf(b, "    first = extra_fields(out, &v.extras, &[%s], depth, first);\n", quotedFieldNames(st))
	}
	if !flat {
		switch {
		case p.closeAlways:
			b.WriteString("    out.push(b'\\n');\n    pad(out, depth);\n")
		case len(st.Fields) > 0 || st.PreservesUnknown():
			b.WriteString("    if !first {\n        out.push(b'\\n');\n        pad(out, depth);\n    }\n")
		}
	}
	b.WriteString("    out.push(b'}');\n")
	emitMaxEncodedEnd(b, st, "rust")
	b.WriteString("}\n")
}

func rsType(s *Definition, f Field) string {
	if scalarAbsent(f) {
		f.Omit = "never"
		return "::std::option::Option<" + rsType(s, f) + ">"
	}
	if rsClosedEnumList(f) {
		return "::std::vec::Vec<" + rsEnumName(f.EnumType) + ">"
	}
	if rsClosedEnum(f) {
		if f.Omit != "never" {
			return "::std::option::Option<" + rsEnumName(f.EnumType) + ">"
		}
		return rsEnumName(f.EnumType)
	}
	if enumAbsent(f) {
		return "::std::option::Option<::std::string::String>"
	}
	switch f.Type {
	case "binary":
		if f.Omit == "absent" {
			return "::std::option::Option<::std::vec::Vec<u8>>"
		}
		return "::std::vec::Vec<u8>"
	case "string":
		return "::std::string::String"
	case "json":
		return "Raw"
	case "i32":
		return "i32"
	case "i64":
		return "i64"
	case "bool":
		return "bool"
	case "list<string>":
		return "::std::vec::Vec<::std::string::String>"
	case "map<string,json>":
		return "::std::collections::BTreeMap<::std::string::String, Raw>"
	case "list<json>":
		return "::std::vec::Vec<Raw>"
	case "map<string,string>":
		return "::std::collections::BTreeMap<::std::string::String, ::std::string::String>"
	}
	if elem := s.Repeated(f.Type); elem != "" {
		return "::std::vec::Vec<" + elem + ">"
	}
	if f.Omit == "absent" {
		return "::std::option::Option<" + f.Type + ">"
	}
	return f.Type
}

func rsPresent(s *Definition, f Field, e string) string {
	if rsOptional(s, f) {
		return e + ".is_some()"
	}
	if rsClosedEnum(f) {
		return "true"
	}
	switch f.Type {
	case "i32", "i64":
		return e + " != 0"
	case "bool":
		return e
	}
	return "!" + e + ".is_empty()"
}

func rsValue(s *Definition, f Field, e string) string {
	if rsClosedEnumList(f) {
		return "enum_strs(out, &" + e + ", depth + 1, |v| v.as_str());"
	}
	if rsClosedEnum(f) {
		return "esc(out, " + e + ".as_str());"
	}
	if f.Grammar.Named() {
		return "esc(out, &write_timestamp(&" + e + "));"
	}
	switch f.Type {
	case "binary":
		return "esc(out, &encode_binary(&" + e + "));"
	case "string":
		return "esc(out, &" + e + ");"
	case "json":
		if f.Ann["service_raw"] == "true" {
			return "out.extend_from_slice(&" + e + ");"
		}
		return "raw(out, &" + e + ", depth + 1);"
	case "i32":
		return "num(out, i64::from(" + e + "));"
	case "i64":
		return "num(out, " + e + ");"
	case "bool":
		return "out.extend_from_slice(if " + e + ` { b"true" } else { b"false" });`
	case "list<string>":
		return "strs(out, &" + e + ", depth + 1);"
	case "map<string,json>":
		return "rawmap(out, &" + e + ", depth + 1);"
	case "map<string,string>":
		return "strmap(out, &" + e + ", depth + 1);"
	}
	if elem := s.Repeated(f.Type); elem != "" {
		return "enc_list(out, &" + e + ", depth + 1, enc_" + rsFn(elem) + ");"
	}
	return "enc_" + rsFn(f.Type) + "(out, &" + e + ", depth + 1);"
}

// Binary uses the same padded, canonical base64 spelling as the other backends.
const rsBinary = `
fn encode_binary(value: &[u8]) -> ::std::string::String {
    const ALPHABET: &[u8] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = ::std::string::String::new();
    for chunk in value.chunks(3) {
        let mut v = (chunk[0] as u32) << 16;
        if chunk.len() > 1 { v |= (chunk[1] as u32) << 8; }
        if chunk.len() > 2 { v |= chunk[2] as u32; }
        out.push(ALPHABET[(v >> 18) as usize] as char);
        out.push(ALPHABET[((v >> 12) & 63) as usize] as char);
        out.push(if chunk.len() > 1 { ALPHABET[((v >> 6) & 63) as usize] as char } else { '=' });
        out.push(if chunk.len() > 2 { ALPHABET[(v & 63) as usize] as char } else { '=' });
    }
    out
}
fn read_binary(r: &mut Reader) -> ::std::result::Result<::std::vec::Vec<u8>, Refusal> {
    let text = r.string()?;
    let bytes = text.as_bytes();
    if bytes.len() % 4 != 0 { return r.refuse("bad_binary"); }
    let mut out = ::std::vec::Vec::new();
    for (i, chunk) in bytes.chunks(4).enumerate() {
        let mut v = 0u32;
        let mut pad = 0;
        for (j, &c) in chunk.iter().enumerate() {
            let digit = if c == b'=' {
                if j < 2 || (i + 1) * 4 != bytes.len() { return r.refuse("bad_binary"); }
                pad += 1;
                0
            } else {
                if pad != 0 { return r.refuse("bad_binary"); }
                match c {
                    b'A'..=b'Z' => c - b'A',
                    b'a'..=b'z' => c - b'a' + 26,
                    b'0'..=b'9' => c - b'0' + 52,
                    b'+' => 62,
                    b'/' => 63,
                    _ => return r.refuse("bad_binary"),
                }
            };
            v = (v << 6) | digit as u32;
        }
        out.push((v >> 16) as u8);
        if pad < 2 { out.push((v >> 8) as u8); }
        if pad == 0 { out.push(v as u8); }
    }
    if encode_binary(&out) != text { return r.refuse("bad_binary"); }
    Ok(out)
}
`

func genRustBody(s *Definition) string {
	if rsConstantsOnly(s) {
		var b strings.Builder
		rsVocabulary(&b, s)
		return b.String()
	}
	if !s.NoIPC {
		s = serviceTypes(s, usesIntrinsicEndpoint(s, "rust"))
	}
	s = enumCarriers(s)
	var b strings.Builder
	esc := rsEscMinimal
	if s.Encoding.EscapeNonASCII() {
		esc = rsEscASCII
	}
	enumListHelper := ""
	if hasEnumLists(s) {
		enumListHelper = rsEnumListHelper
	}
	prelude := strings.Replace(rsCommon, "@ENUM_LIST_HELPER@", enumListHelper, 1) + esc
	if s.StringMapDocument() {
		prelude += rsStrMap
	}
	if s.HasRepeated() {
		prelude += rsEncList
	}
	b.WriteString(strings.NewReplacer("@INDENT@", strconv.Itoa(s.Encoding.Indent)).Replace(opaqueLayout(s, "rust", prelude)))
	rsVocabulary(&b, s)
	carriers := rsCarriers(s)
	for _, st := range s.Structs {
		derives := "Clone, Debug, PartialEq, Eq"
		if rsDefaultable(s, st.Name) {
			derives = "Clone, Debug, Default, PartialEq, Eq"
		}
		vis := "pub "
		if carriers[st.Name] {
			vis = ""
		}
		fmt.Fprintf(&b, "\n%s#[derive(%s)]\n%sstruct %s {\n", structDoc(st, "/// "), derives, vis, st.Name)
		for _, f := range st.Fields {
			fmt.Fprintf(&b, "    %s%s: %s,\n", vis, f.Ident("rust"), rsType(s, f))
		}
		if st.PreservesUnknown() {
			fmt.Fprintf(&b, "    %sextras: ::std::collections::BTreeMap<::std::string::String, Raw>,\n", vis)
		}
		b.WriteString("}\n")
	}
	for _, st := range s.Structs {
		if !s.Envelope(st.Name) {
			rsEncoder(&b, s, st, false)
		}
	}
	tail := ""
	if s.Encoding.TrailingNewline() {
		tail = "    out.push(b'\\n');\n"
	}
	if s.Document != "" {
		fmt.Fprintf(&b, "\npub fn encode(v: &%s) -> ::std::vec::Vec<u8> {\n    let mut out = ::std::vec::Vec::new();\n    enc_%s(&mut out, v, 0);\n%s    out\n}\n",
			s.Document, rsFn(s.Document), tail)
	}
	dup, skipSeen, skipKey, skipDup, strDup := "", "", "", "", ""
	if s.Encoding.RefuseDuplicateKeys() {
		dup = rsDupKeyRefuse
		skipSeen = "        let mut seen: ::std::collections::BTreeMap<::std::string::String, bool> = ::std::collections::BTreeMap::new();\n"
		skipKey = "let k = "
		skipDup = rsSkipDupKey
		strDup = rsStrDupKey
	}
	decode := rsDecodeCommon
	if s.HasStringMap() {
		decode += rsStrMapDecode
	}
	if s.HasRepeated() {
		decode += rsDecodeList
	}
	b.WriteString(strings.NewReplacer(
		"@DEPTH@", strconv.Itoa(s.Encoding.DepthLimit),
		"@DUPKEY@", dup,
		"@SKIPSEEN@", skipSeen,
		"@SKIPKEY@", skipKey,
		"@SKIPDUP@", skipDup,
		"@STRDUP@", strDup,
	).Replace(decode))
	if s.Timestamps() {
		b.WriteString(rsTimestamp)
		b.WriteString(rsTimestampNormalize)
	}
	if s.PreservesUnknown() {
		b.WriteString(rsPreserve)
	}
	if hasBinary(s) {
		b.WriteString(rsBinary)
	}
	rsDecoder(&b, s)
	rsJSONAPI(&b, s)
	rsProtocol(&b, s)
	rsServices(&b, s)
	rsIdempotencyKey(&b, s)
	configCatalogueRust(&b, s)
	return b.String()
}

// A selected constants projection has no values to encode or decode. Keep
// record, vocabulary, service and included definitions on the codec path.
func rsConstantsOnly(s *Definition) bool {
	return len(s.Consts) > 0 && len(s.Structs) == 0 && len(s.Services) == 0 &&
		len(s.Enums) == 0 && len(s.Imports) == 0 && len(s.Typedefs) == 0 &&
		s.Vocab == nil && s.Proto == nil && s.Document == ""
}

func rsClosedVocabulary(b *strings.Builder, en Enum) {
	name := upperCamelName(en.Name)
	fmt.Fprintf(b, "\n/// The closed vocabulary %s. A reader refuses a name it does not list.\n", en.Name)
	fmt.Fprintf(b, "#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]\npub enum %s {\n", name)
	for _, m := range en.Members {
		fmt.Fprintf(b, "    %s,\n", upperCamelName(m.Name))
	}
	b.WriteString("}\n")
	fmt.Fprintf(b, "\nimpl %s {\n", name)
	fmt.Fprintf(b, "    /// Every member, in declaration order.\n    pub const ALL: [Self; %d] = [", len(en.Members))
	for i, m := range en.Members {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "Self::%s", upperCamelName(m.Name))
	}
	b.WriteString("];\n\n")
	b.WriteString("    /// The member's name on the wire.\n    pub fn as_str(self) -> &'static str {\n        match self {\n")
	for _, m := range en.Members {
		fmt.Fprintf(b, "            Self::%s => %q,\n", upperCamelName(m.Name), m.WireName())
	}
	b.WriteString("        }\n    }\n\n")
	b.WriteString("    /// The member a wire name spells, or `None` for a name this vocabulary refuses.\n    pub fn from_wire(name: &str) -> ::std::option::Option<Self> {\n        match name {\n")
	for _, m := range en.Members {
		fmt.Fprintf(b, "            %q => Some(Self::%s),\n", m.WireName(), upperCamelName(m.Name))
	}
	b.WriteString("            _ => None,\n        }\n    }\n")
	for _, key := range en.MemberAnn() {
		fmt.Fprintf(b, "\n    /// The member's %q annotation, where the definition gives one.\n    pub fn %s(self) -> ::std::option::Option<&'static str> {\n        match self {\n", key, rustIdent(key))
		all := true
		for _, m := range en.Members {
			if v, ok := m.Ann[key]; ok {
				fmt.Fprintf(b, "            Self::%s => Some(%q),\n", upperCamelName(m.Name), v)
			} else {
				all = false
			}
		}
		if !all {
			b.WriteString("            _ => None,\n")
		}
		b.WriteString("        }\n    }\n")
	}
	b.WriteString("}\n")
	fmt.Fprintf(b, "\nimpl ::std::fmt::Display for %s {\n    fn fmt(&self, f: &mut ::std::fmt::Formatter<'_>) -> ::std::fmt::Result {\n        f.write_str(self.as_str())\n    }\n}\n", name)
	// A member equals its wire name, so code holding the contract's word compares directly.
	fmt.Fprintf(b, "\nimpl ::std::cmp::PartialEq<str> for %[1]s {\n    fn eq(&self, other: &str) -> bool {\n        self.as_str() == other\n    }\n}\n\nimpl ::std::cmp::PartialEq<&str> for %[1]s {\n    fn eq(&self, other: &&str) -> bool {\n        self.as_str() == *other\n    }\n}\n", name)
}

func rsSomeValue(s *Definition, f Field) string {
	if scalarAbsent(f) {
		f.Omit = "never"
		return rsValue(s, f, "*value")
	}
	switch {
	case rsClosedEnum(f):
		return "esc(out, value.as_str());"
	case enumAbsent(f):
		return "esc(out, value);"
	case f.Type == "binary":
		return "esc(out, &encode_binary(value));"
	}
	return "enc_" + rsFn(f.Type) + "(out, value, depth + 1);"
}

func rsFn(record string) string { return snakeName(record) }

func rsEnumName(en *Enum) string { return upperCamelName(en.Name) }

// rsClosedEnum reports a member of a closed vocabulary, which Rust types as an enum.
func rsClosedEnum(f Field) bool {
	return f.EnumType != nil && !f.EnumList && f.EnumType.Ann["unknown"] == "refuse"
}
func rsClosedEnumList(f Field) bool {
	return f.EnumType != nil && f.EnumList && f.EnumType.Ann["unknown"] == "refuse"
}

// rsOptional reports a member whose Rust type is Option.
func rsOptional(s *Definition, f Field) bool {
	if rsClosedEnum(f) {
		return f.Omit != "never"
	}
	return f.Omit == "absent" && (s.IsStruct(f.Type) || f.EnumType != nil || f.Type == "binary" || scalarAbsent(f))
}

func rsRequiredWithoutDefault(s *Definition, f Field) bool {
	return f.Omit != "absent" && s.Repeated(f.Type) == "" && s.IsStruct(f.Type) && !rsDefaultable(s, f.Type)
}

func rsLocal(f Field) string { return "field_" + f.Ident("rust") }

func rsLocalOptional(s *Definition, f Field) bool {
	return rsClosedEnum(f) || rsRequiredWithoutDefault(s, f) || rsOptional(s, f)
}

func rsLocalType(s *Definition, f Field) string {
	switch {
	case rsClosedEnumList(f):
		return "::std::vec::Vec<::std::string::String>"
	case rsClosedEnum(f):
		return "::std::option::Option<::std::string::String>"
	case rsRequiredWithoutDefault(s, f):
		return "::std::option::Option<" + rsType(s, f) + ">"
	}
	return rsType(s, f)
}

func rsLocalRead(s *Definition, f Field) string {
	switch {
	case rsClosedEnumList(f):
		return "r.str_list()?"
	case rsClosedEnum(f):
		return "Some(r.string()?)"
	case rsRequiredWithoutDefault(s, f):
		return "Some(" + rsRead(s, f) + ")"
	}
	return rsRead(s, f)
}

func rsDefaultable(s *Definition, name string) bool {
	return rsDefaultableSeen(s, name, map[*Struct]bool{})
}

func rsDefaultableSeen(s *Definition, name string, seen map[*Struct]bool) bool {
	if imp, ok := s.importedRecord(name); ok {
		return rsDefaultableSeen(enumCarriers(imp.Def), imp.Name, seen)
	}
	st := s.Struct(name)
	if st == nil || seen[st] {
		return true
	}
	seen[st] = true
	for _, f := range st.Fields {
		if rsClosedEnum(f) && f.Omit == "never" {
			return false
		}
		if f.Omit != "absent" && s.Repeated(f.Type) == "" && s.IsStruct(f.Type) && !rsDefaultableSeen(s, f.Type, seen) {
			return false
		}
	}
	return true
}

func rsCarriers(s *Definition) map[string]bool {
	out := map[string]bool{}
	if len(s.Services) == 0 || s.NoIPC {
		return out
	}
	for _, n := range []string{"OAServiceFrame", "OAServiceReply", "OAServiceError"} {
		out[n] = true
	}
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			out[argsName(svc, m)] = true
			out[resultName(svc, m)] = true
		}
	}
	return out
}
