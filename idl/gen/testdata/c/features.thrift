// Every shape the C records profile carries, for the differential test
// between the generated Go and C codecs (c_differential_test.go): closed and
// open vocabularies and their lists, both kinds of optional, nested records,
// granted members, equality, ranges, lengths, patterns and a keyword field.
namespace * oa.ctest
encoding json { escape="minimal" indent="4" map_keys="utf8-bytes" numbers="integer-decimal" opaque="verbatim" terminator="none" duplicate_keys="refuse" depth_limit="6" }
refusal {
 1: malformed(stage="grammar")
 2: bad_string(stage="grammar")
 3: number_spelling(stage="grammar")
 4: wrong_type(stage="grammar")
 5: depth_exceeded(stage="grammar")
 6: duplicate_key(stage="grammar")
 7: duplicate_field(stage="structure")
 8: unknown_field(stage="structure")
 9: missing_field(stage="structure")
 10: bad_enum(stage="structure")
 11: bad_value(stage="structure")
 12: wrong_magic(stage="structure")
 13: trailing_bytes(stage="document")
}

const i64 big = 9007199254740993
const string greeting = "hi \"there\"\n"
const list<i32> sizes = [1, -2, 3]
const list<string> names = ["a", "b"]

typedef string Tag(length="1..8",pattern="ascii_lower_token")

enum Color { 1: red 2: green 3: blue(wire="BLUE-ish") }(unknown="refuse",reader="act")
enum Mood { 1: calm 2: busy }(unknown="grant",reader="display")

struct Inner {
 1: required i32 small(range="-5..5")
 2: optional string note(omit="zero",pattern="no_control")
}(unknown_fields="grant")

struct Doc {
 1: required i32 magic(equals="7",equals_refusal="wrong_magic")
 2: required list<Tag> tags(length="..4")
 3: required list<Color> colors
 4: optional list<Mood> moods(omit="zero")
 5: optional Color color(omit="absent")
 6: optional Color shade(omit="zero")
 7: optional Mood mood(omit="absent")
 8: optional Mood temper(omit="zero")
 9: optional i64 count(omit="absent",range="0..100")
 10: optional i32 level(omit="zero",range="1..9")
 11: optional bool flag(omit="absent")
 12: optional bool lit(omit="zero")
 13: required Inner inner
 14: optional Inner extra(omit="absent")
 15: required list<Inner> inners(length="..3")
 16: optional string name(omit="absent",length="2..")
 17: optional list<string> words(omit="zero")
 18: required string default(length="..16")
}(document="true",unknown_fields="refuse")
