package main

import (
	"fmt"
	"strconv"
	"strings"
)

// Idempotency keys (rulings 2026-11-24 generated-only-2, 2). A definition
// with a method carrying the idempotency_key trait gets one key function:
// Go NewIdempotencyKey, Python, C++ and Rust new_idempotency_key, JavaScript
// newIdempotencyKey. The service annotation idempotency_key_form selects the
// form: random (the default), 32 base64url characters from 24 random bytes,
// or timed, <tag>.<unix ms>.<the same 32 characters>, whose tag is the
// profile's first letter and the service version (applications@3 gives a3).

const (
	keyFormRandom = "random"
	keyFormTimed  = "timed"
	// keyFormCaller marks a keyed method whose key the caller forms as its doc states.
	keyFormCaller = "caller"
	// keyRandomChars is the base64url length of 24 random bytes.
	keyRandomChars = 32
	// keyMillisDigits is the length of a Unix time in milliseconds until 2286.
	keyMillisDigits = 13
)

// idempotencyKey is the key function a definition carries.
type idempotencyKey struct {
	Form, Tag string
	Services  []string // the keyed services' wire names, for the doc comment
	NotServed []string // Service.Method whose key argument cannot hold the form
}

func (k idempotencyKey) length() int {
	if k.Form == keyFormTimed {
		return len(k.Tag) + 1 + keyMillisDigits + 1 + keyRandomChars
	}
	return keyRandomChars
}

// describe is the form as each language's doc comment states it.
func (k idempotencyKey) describe() string {
	d := "32 base64url characters from 24 random bytes"
	if k.Form == keyFormTimed {
		d = k.Tag + ".<unix ms>.<32 base64url characters from 24 random bytes>"
	}
	if len(k.NotServed) > 0 {
		d += "; the caller forms the key of " + strings.Join(k.NotServed, ", ") + " as its doc states"
	}
	return d
}

func keyedService(svc Service) bool {
	for _, m := range svc.Methods {
		if m.Trait == "keyed" {
			return true
		}
	}
	return false
}

// servedKeys reports a keyed method whose key the generated function forms.
func servedKeys(svc Service) bool {
	for _, m := range svc.Methods {
		if m.Trait == "keyed" && !m.KeyCaller {
			return true
		}
	}
	return false
}

// keyField is the string a keyed method's idempotency_key names.
func keyField(s *Definition, m Method) *Field {
	path := strings.Split(m.IdempotencyKey, ".")
	owner := s
	var found *Field
	for i := range m.Args {
		if m.Args[i].Name == path[0] {
			found = &m.Args[i]
		}
	}
	for _, name := range path[1:] {
		if found == nil {
			return nil
		}
		st := owner.Struct(found.Type)
		if st == nil {
			if imported, ok := owner.importedRecord(found.Type); ok {
				owner = imported.Def
				st = owner.Struct(imported.Name)
			}
		}
		found = nil
		if st != nil {
			for i := range st.Fields {
				if st.Fields[i].Name == name {
					found = &st.Fields[i]
				}
			}
		}
	}
	return found
}

// definitionKey is the key function of s, or nil when no method is keyed.
// Keyed services of one definition share one form, and the form must meet
// every keyed argument's declared length and pattern.
func definitionKey(s *Definition) (*idempotencyKey, error) {
	if s.NoIPC {
		return nil, nil
	}
	var key *idempotencyKey
	for _, svc := range s.Services {
		if !keyedService(svc) || !servedKeys(svc) {
			continue
		}
		form := svc.KeyForm
		if form == "" {
			form = keyFormRandom
		}
		tag := ""
		if form == keyFormTimed {
			_, profile, version, err := resolveWireParts(svc.WireName)
			if err != nil {
				return nil, fmt.Errorf("service %s: idempotency_key_form timed: %w", svc.Name, err)
			}
			tag = profile[:1] + strconv.Itoa(version)
		}
		if key == nil {
			key = &idempotencyKey{Form: form, Tag: tag}
		} else if key.Form != form || key.Tag != tag {
			return nil, fmt.Errorf("service %s: idempotency_key_form %s differs from another keyed service of the definition; one definition generates one key function", svc.Name, form)
		}
		key.Services = append(key.Services, svc.WireName)
	}
	if key == nil {
		return nil, nil
	}
	// The form must meet the declared length and pattern of every keyed
	// argument it serves. A method with idempotency_key_from = "caller" keys
	// a key its caller forms as the method's doc states; the function does not
	// serve it and names it (RULINGS-2026-11-24-generated-only-2.md, 2).
	n := key.length()
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if m.Trait != "keyed" {
				continue
			}
			if m.KeyCaller {
				key.NotServed = append(key.NotServed, svc.Name+"."+m.Name)
				continue
			}
			f := keyField(s, m)
			if f == nil {
				continue // validateTraitKeys refuses it
			}
			var refusal error
			for _, c := range f.Checks {
				switch c.Kind {
				case checkLength:
					lo, _ := strconv.Atoi(c.Min)
					hi, err := strconv.Atoi(c.Max)
					if (c.Min != "" && lo > n) || (c.Max != "" && err == nil && hi < n) {
						refusal = fmt.Errorf("service %s method %s: a %s idempotency key is %d characters, outside %s = %s..%s", svc.Name, m.Name, key.Form, n, f.Name, c.Min, c.Max)
					}
				case checkPattern:
					// A random key is base64url, which request_key admits.
					if c.Class != "no_control" && c.Class != "ascii_name" && (c.Class != "request_key" || key.Form != keyFormRandom) {
						refusal = fmt.Errorf("service %s method %s: a %s idempotency key does not meet %s's pattern %s", svc.Name, m.Name, key.Form, f.Name, c.Class)
					}
				}
			}
			if refusal != nil {
				return nil, refusal
			}
		}
	}
	return key, nil
}

// keyHelpers is false only in a test that compares a keyed definition's
// generated calls with its unkeyed form.
var keyHelpers = true

// mustDefinitionKey is definitionKey for emitters, which run after validation.
func mustDefinitionKey(s *Definition) *idempotencyKey {
	if !keyHelpers {
		return nil
	}
	k, err := definitionKey(s)
	if err != nil {
		fail(err)
	}
	return k
}

// goIdempotencyKey emits NewIdempotencyKey.
func goIdempotencyKey(b *strings.Builder, s *Definition) {
	k := mustDefinitionKey(s)
	if k == nil {
		return
	}
	fmt.Fprintf(b, "\n// NewIdempotencyKey returns a fresh key for the keyed methods of %s: %s.\n// Keep the key to retry the same request; a new operation needs a new key.\nfunc NewIdempotencyKey() (string, error) {\n\tvar nonce [24]byte\n\tif _, err := rand.Read(nonce[:]); err != nil {\n\t\treturn \"\", err\n\t}\n", strings.Join(k.Services, ", "), k.describe())
	if k.Form == keyFormTimed {
		fmt.Fprintf(b, "\tissued := time.Now().UnixMilli()\n\tif issued <= 0 {\n\t\treturn \"\", DispatchError(\"invalid_clock\")\n\t}\n\treturn %q + strconv.FormatInt(issued, 10) + \".\" + base64.RawURLEncoding.EncodeToString(nonce[:]), nil\n}\n", k.Tag+".")
		return
	}
	b.WriteString("\treturn base64.RawURLEncoding.EncodeToString(nonce[:]), nil\n}\n")
}

func goKeyImports(s *Definition) []string {
	k, err := definitionKey(s)
	if err != nil || k == nil || !keyHelpers {
		return nil
	}
	if k.Form == keyFormTimed {
		return []string{"crypto/rand", "encoding/base64", "strconv", "time"}
	}
	return []string{"crypto/rand", "encoding/base64"}
}

// pyIdempotencyKey emits new_idempotency_key.
func pyIdempotencyKey(b *strings.Builder, s *Definition) {
	k := mustDefinitionKey(s)
	if k == nil {
		return
	}
	fmt.Fprintf(b, "\n\ndef new_idempotency_key():\n    \"\"\"A fresh key for the keyed methods of %s: %s.\n\n    Keep the key to retry the same request; a new operation needs a new key.\"\"\"\n    import base64\n    import secrets\n    nonce = base64.urlsafe_b64encode(secrets.token_bytes(24)).decode(\"ascii\").rstrip(\"=\")\n", strings.Join(k.Services, ", "), k.describe())
	if k.Form == keyFormTimed {
		fmt.Fprintf(b, "    import time\n    return %q + str(time.time_ns() // 1000000) + \".\" + nonce\n", k.Tag+".")
		return
	}
	b.WriteString("    return nonce\n")
}

func pyKeyImports(s *Definition) []string {
	k, err := definitionKey(s)
	if err != nil || k == nil || !keyHelpers {
		return nil
	}
	if k.Form == keyFormTimed {
		return []string{"secrets", "time"}
	}
	return []string{"secrets"}
}

// jsIdempotencyKey emits newIdempotencyKey over the platform's Web Crypto.
func jsIdempotencyKey(b *strings.Builder, s *Definition) {
	k := mustDefinitionKey(s)
	if k == nil {
		return
	}
	fmt.Fprintf(b, "\n/** A fresh key for the keyed methods of %s: %s. Keep the key to retry the same request; a new operation needs a new key. */\nexport function newIdempotencyKey() {\n  const nonce = globalThis.crypto.getRandomValues(new Uint8Array(24));\n  const text = btoa(String.fromCharCode(...nonce)).replace(/\\+/g, \"-\").replace(/\\//g, \"_\").replace(/=+$/, \"\");\n", strings.Join(k.Services, ", "), k.describe())
	if k.Form == keyFormTimed {
		fmt.Fprintf(b, "  return %q + String(Date.now()) + \".\" + text;\n}\n", k.Tag+".")
		return
	}
	b.WriteString("  return text;\n}\n")
}

func jsKeyDecl(s *Definition, values map[string]string) {
	if k := mustDefinitionKey(s); k != nil {
		values["newIdempotencyKey"] = "export declare function newIdempotencyKey(): string;\n"
	}
}

// cppClientPath is the C++ client header beside a definition's record
// header. A record header includes only record headers; the identity
// runtime's randomness belongs to the client header.
func cppClientPath(recPath string) string {
	return strings.TrimSuffix(recPath, "rec.h") + "client.h"
}

// cppClientHeader is the C++ client header of a keyed definition: its record
// header, the identity runtime's frame header and new_idempotency_key over
// that runtime's operating-system randomness (abstraction::ipc::random_bytes).
// An unkeyed definition has none.
func cppClientHeader(s *Definition, recPath string) (string, bool) {
	if s.NoIPC || len(s.Services) == 0 {
		return "", false
	}
	k := mustDefinitionKey(s)
	if k == nil {
		return "", false
	}
	ns := strings.ReplaceAll(namespaceFor(s.Namespaces, "cpp"), ".", "::")
	var b strings.Builder
	fmt.Fprintf(&b, "#pragma once\n\n#include <%s>\n#include <abstraction/ipc/frame.hpp>\n\n", strings.TrimPrefix(recPath, "cpp/"))
	if k.Form == keyFormTimed {
		b.WriteString("#include <chrono>\n")
	}
	b.WriteString("#include <cstddef>\n#include <string>\n\n")
	fmt.Fprintf(&b, "namespace %s {\n", ns)
	fmt.Fprintf(&b, "\n// A fresh key for the keyed methods of %s: %s.\n// Keep the key to retry the same request; a new operation needs a new key.\ninline std::string new_idempotency_key() {\n    unsigned char nonce[24];\n    ::abstraction::ipc::random_bytes(nonce, sizeof nonce);\n    static constexpr char alphabet[] = \"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_\";\n    std::string text;\n    for (std::size_t i = 0; i < sizeof nonce; i += 3) {\n        const unsigned v = (unsigned(nonce[i]) << 16) | (unsigned(nonce[i + 1]) << 8) | unsigned(nonce[i + 2]);\n        for (int shift = 18; shift >= 0; shift -= 6) text.push_back(alphabet[(v >> shift) & 63]);\n    }\n", strings.Join(k.Services, ", "), k.describe())
	if k.Form == keyFormTimed {
		fmt.Fprintf(&b, "    const auto issued = std::chrono::duration_cast<std::chrono::milliseconds>(std::chrono::system_clock::now().time_since_epoch()).count();\n    return std::string(%q) + std::to_string(issued) + \".\" + text;\n}\n", k.Tag+".")
	} else {
		b.WriteString("    return text;\n}\n")
	}
	fmt.Fprintf(&b, "\n}  // namespace %s\n", ns)
	return b.String(), true
}

// rsIdempotencyKey emits new_idempotency_key over the shared transport
// crate's operating-system randomness (abstraction_frame::random_bytes).
func rsIdempotencyKey(b *strings.Builder, s *Definition) {
	k := mustDefinitionKey(s)
	if k == nil || !s.SharedRustTransport {
		return
	}
	fmt.Fprintf(b, "\n/// A fresh key for the keyed methods of %s: %s.\n/// Keep the key to retry the same request; a new operation needs a new key.\npub fn new_idempotency_key() -> ::std::io::Result<String> {\n    let mut nonce = [0u8; 24];\n    ::abstraction_frame::random_bytes(&mut nonce)?;\n    const ALPHABET: &[u8; 64] = b\"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_\";\n    let mut text = String::with_capacity(32);\n    for chunk in nonce.chunks(3) {\n        let v = (u32::from(chunk[0]) << 16) | (u32::from(chunk[1]) << 8) | u32::from(chunk[2]);\n        for shift in [18u32, 12, 6, 0] {\n            text.push(char::from(ALPHABET[((v >> shift) & 63) as usize]));\n        }\n    }\n", strings.Join(k.Services, ", "), k.describe())
	if k.Form == keyFormTimed {
		fmt.Fprintf(b, "    let issued = ::std::time::SystemTime::now()\n        .duration_since(::std::time::UNIX_EPOCH)\n        .map_err(::std::io::Error::other)?\n        .as_millis();\n    Ok(format!(\"%s{issued}.{text}\"))\n}\n", k.Tag+".")
		return
	}
	b.WriteString("    Ok(text)\n}\n")
}
