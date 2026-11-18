package main

import "strings"

type Encoding struct {
	// Kind is "json" or "thrift_compact" (DEF-E10); the keys below are json's.
	Kind          string
	Escape        string
	Indent        int
	MapKeys       string
	Numbers       string
	Opaque        string
	Terminator    string
	DuplicateKeys string
	DepthLimit    int
}

func (e Encoding) Compact() bool             { return e.Kind == "thrift_compact" }
func (e Encoding) TrailingNewline() bool     { return e.Terminator == "newline" }
func (e Encoding) EscapeNonASCII() bool      { return e.Escape == "ascii" }
func (e Encoding) RefuseDuplicateKeys() bool { return e.DuplicateKeys == "refuse" }

type Grammar struct {
	Read  string
	Write string
}

func (g Grammar) Named() bool { return g.Read != "" }

type Typedef struct {
	Alias   string
	Base    string
	Grammar Grammar
	Ann     map[string]string
}

type Field struct {
	EnumType    *Enum // backend carrier metadata; never changes the schema
	EnumList    bool  // the backend carrier is a list of EnumType, encoded as strings
	ID          int
	Type        string
	Alias       string
	Name        string
	Omit        string
	Grammar     Grammar
	Ann         map[string]string
	Line        int
	Checks      []check           // the declared constraints, lowered once by the parser
	TypeAliases map[string]string // scalar or fixed collection position -> local typedef owner
}

type Struct struct {
	CodecDepthLimit int // compiler-only copied-record owner limit; zero uses definition
	Name            string
	Fields          []Field
	Ann             map[string]string
	Document        bool
	UnknownFields   string
}

func (s Struct) RefuseUnknown() bool    { return s.UnknownFields == "refuse" }
func (s Struct) PreservesUnknown() bool { return s.UnknownFields == "preserve" }

func (s *Definition) PreservesUnknown() bool {
	for _, st := range s.Structs {
		if st.PreservesUnknown() {
			return true
		}
	}
	return false
}

// Path is the fields a predicate walks from the document, root first, and is
// nil for "always". Member is the key one level into the opaque value the path
// ends at, and "" when the path ends at a field. Is is the words a membership
// term accepts, and nil for a presence term.
type Term struct {
	ID            int
	Name          string
	When          string
	Is            []string
	StripCritical bool
	Path          []Field
	Member        string
}

func (t Term) Always() bool     { return t.When == "always" }
func (t Term) Membership() bool { return len(t.Is) > 0 }
func (t Term) Last() Field      { return t.Path[len(t.Path)-1] }

type Vocabulary struct {
	Name     string
	Terms    []Term
	Of       string
	Names    string
	Critical string
}

func (v *Vocabulary) UsesMember() bool {
	for _, t := range v.Terms {
		if t.Member != "" {
			return true
		}
	}
	return false
}

type Member struct {
	ID   int
	Name string
	Ann  map[string]string
}

// WireName is the exact JSON string for this member. The logical Name remains
// the source and native-language identifier when a contract supplies an alias.
func (m Member) WireName() string {
	if word, ok := m.Ann["wire"]; ok {
		return word
	}
	return m.Name
}

type Enum struct {
	Name    string
	Members []Member
	Ann     map[string]string
}

type Const struct {
	Name    string
	Type    string
	Strings []string
	Ints    []int64
	Ann     map[string]string
}

// Scalar reports whether c is one i32 or i64 rather than a list; its value is
// Ints[0].
func (c Const) Scalar() bool { return c.Type == "i32" || c.Type == "i64" }

func (c Const) StringScalar() bool { return c.Type == "string" }

type Refusal struct {
	ID    int
	Word  string
	Stage string
}

type Operation struct {
	ID   int
	Name string
}

type Protocol struct {
	Name       string
	Operations []Operation
	Request    string
	Response   string
	OpField    string
	Verdict    string
	Verdicts   string
	Unknown    string
}

type Method struct {
	ResultPresent, ResultWhen, ResultIs string               // non-wire service result relation
	ResultPostcondition                 *resultPostcondition // lowered typed relation
	Observe                             string               // compiler-only input cursor argument
	ObserveNext                         string               // compiler-only output continuation field
	ObserveGap                          string               // compiler-only outcome member that is the gap (observe.go)
	ObserveOn                           []string             // compiler-only outcome members a follower goes on after (observe.go)
	List, ListNext, ListItems           string               // compiler-only list metadata (list.go)
	ListPage, ListEnd                   string               // compiler-only list metadata (list.go)
	CrashHook                           bool                 // compiler-only: emit the language's crash hook over this method (crash_hook.go)
	Client                              string               // compiler-only: "queued" emits the language's queued writer over this oneway method (queued.go)
	Parked, ParkedBounds, ParkedAnswer  string               // compiler-only: the parked wait this method takes (go_parked.go)
	Older                               string               // compiler-only: the method an earlier receiver serves instead (older.go)
	Remote                              string               // effective compiler-only remote profile; no wire field
	Oneway                              bool
	Events                              string // the record an engine handler emits while it runs ([DEF-E11]); thrift_compact only
	Result                              Field
	Doc                                 string
	Name                                string
	Args                                []Field
	// Trait is how a repeat of the call recovers ([DEF-S3], abstraction-ipc
	// IPC-I1): "idempotent", "readonly", "keyed", or "" without a replay guarantee.
	Trait string
	// Waits is the method's waits annotation: "true", "false" or unset.
	Waits          string
	NonIdempotent  bool   // compiler-only explicit idempotent=false; no replay guarantee
	IdempotencyKey string // keyed: the argument or required record path that makes a repeat safe
	KeyCaller      bool   // idempotency_key_from = "caller": the caller forms this method's key (keys.go)
	// RequestStream is request = "stream" ([DEF-S5]): generated Go dispatch
	// hands the handler its one argument as a stream. Compiler-only: no
	// client, wire field or definition hash reads it.
	RequestStream bool
}
type Service struct {
	RemoteDefault string // compiler-only default; absent means local
	// Adopt marks the sink a language's one-line adoption binds (crash_hook.go).
	Adopt    bool
	Doc      string
	WireName string
	Name     string
	Methods  []Method
	// KeyForm is idempotency_key_form: random (also when absent) or timed (keys.go).
	KeyForm string
	// ErrorCodesConst names the const list<string> that declares the codes
	// this service's handlers send on the reply error channel; ErrorCodes
	// holds its words once the definition is validated.
	ErrorCodesConst string
	ErrorCodes      []string
}

type Definition struct {
	ConfigCatalogue           string            // compiler-only validated definition-owned config catalogue
	EndpointHashes            map[string]string // compiler-only original service wire hashes
	SuppressIntrinsicEndpoint bool              // verifier-only schema refusal reachability
	VerificationWhole         *Definition       // verifier-only original definition before selection
	Imports                   []IncludedDefinition
	Foreign                   map[string]ImportedRecord
	ForeignEnums              map[string]ImportedRecord // private backend aliases, separate from record codecs
	NamedCodecs               bool
	GoImports                 map[string]string
	GoTypeAliases             goTypeAliases
	JSImports                 map[string]string
	RustImports               map[string]string
	NoIPC                     bool // output mode only; never schema semantics
	Resolve                   bool // output mode only: JavaScript emits the typed resolvers (resolve.go)
	SDKNames                  *sdkNames
	SharedRustTransport       bool // generated Rust IPC uses abstraction-frame; standalone remains default
	Namespaces                map[string]string
	Services                  []Service
	Encoding                  Encoding
	Typedefs                  []Typedef
	Structs                   []Struct
	Enums                     []Enum
	Consts                    []Const
	Vocab                     *Vocabulary
	Refusals                  []Refusal
	Proto                     *Protocol
	Abi                       *Abi // the C ABI of an application-local library (DEF-C1, abi.go)
	Document                  string

	byName map[string]*Struct
}

func (s *Definition) Envelope(name string) bool {
	return s.Proto != nil && (s.Proto.Request == name || s.Proto.Response == name)
}

func (s *Definition) Enum(name string) *Enum {
	for i := range s.Enums {
		if s.Enums[i].Name == name {
			return &s.Enums[i]
		}
	}
	if imp, ok := s.ForeignEnums[name]; ok {
		if en := imp.Def.Enum(imp.Name); en != nil {
			copy := *en
			copy.Name = name
			return &copy
		}
	}
	if alias, local, ok := strings.Cut(name, "."); ok && !strings.Contains(local, ".") {
		for _, imp := range s.Imports {
			if imp.Alias == alias {
				return imp.Def.Enum(local)
			}
		}
	}
	return nil
}

func (s *Definition) ListOfJSON() bool {
	for _, st := range s.Structs {
		for _, f := range st.Fields {
			if f.Type == "list<json>" {
				return true
			}
		}
	}
	return false
}

func (s *Definition) Words() []string {
	out := make([]string, len(s.Refusals))
	for i, r := range s.Refusals {
		out[i] = r.Word
	}
	return out
}

func (s *Definition) IsStruct(t string) bool { return s.Struct(t) != nil }

func listElement(t string) string {
	if strings.HasPrefix(t, "list<") && strings.HasSuffix(t, ">") {
		return t[len("list<") : len(t)-1]
	}
	return ""
}

// Repeated names the struct a field repeats, and "" for every other type.
func (s *Definition) Repeated(t string) string {
	if e := listElement(t); s.IsStruct(e) {
		return e
	}
	return ""
}

// DocumentUses asks whether a type is reached outside the envelope, because an
// indented helper and a flat one are emitted by different questions.
func (s *Definition) DocumentUses(pred func(Field) bool) bool {
	for _, st := range s.Structs {
		if s.Envelope(st.Name) {
			continue
		}
		for _, f := range st.Fields {
			if pred(f) {
				return true
			}
		}
	}
	return false
}

func (s *Definition) HasRepeated() bool {
	return s.DocumentUses(func(f Field) bool { return s.Repeated(f.Type) != "" })
}

func (s *Definition) StringMapDocument() bool {
	return s.DocumentUses(func(f Field) bool { return f.Type == "map<string,string>" })
}

func (s *Definition) HasStringMap() bool {
	return s.StringMapDocument() || envelopeUses(s, "map<string,string>")
}

func (s *Definition) Struct(name string) *Struct {
	if st := s.byName[name]; st != nil {
		return st
	}
	if _, ok := s.importedRecord(name); ok {
		return &Struct{Name: name}
	}
	return nil
}

func (s *Definition) Timestamps() bool {
	for _, st := range s.Structs {
		for _, f := range st.Fields {
			if f.Grammar.Named() {
				return true
			}
		}
	}
	return false
}

func (f Field) Ident(lang string) string {
	if n, ok := f.Ann[lang+".name"]; ok {
		return n
	}
	switch lang {
	case "rust":
		return snakeName(f.Name)
	case "cpp":
		return cppIdent(f.Name)
	case "go":
		return goName(f.Name)
	case "python":
		return pyName(f.Name)
	case "javascript":
		return jsName(f.Name)
	}
	return f.Name
}

type separators struct {
	before      []string
	flag        bool
	clearFlagTo int
	closeAlways bool
}

func plan(st Struct) separators {
	p := separators{before: make([]string, len(st.Fields)), clearFlagTo: len(st.Fields)}
	if st.PreservesUnknown() {
		p.flag = true
		for i := range p.before {
			p.before[i] = "flag"
		}
		return p
	}
	written := false
	for i, f := range st.Fields {
		switch {
		case i == 0:
			p.before[i] = "none"
		case written:
			p.before[i] = "always"
		default:
			p.before[i] = "flag"
			p.flag = true
		}
		if f.Omit == "never" && !written {
			written = true
			p.clearFlagTo = i
		}
	}
	p.closeAlways = written
	if !written && len(st.Fields) > 0 {
		p.flag = true
	}
	return p
}

func (p separators) clears(i int) bool { return p.flag && i < p.clearFlagTo }

func (e Enum) MemberAnn() []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range e.Members {
		for k := range m.Ann {
			if k == "wire" {
				continue
			}
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
