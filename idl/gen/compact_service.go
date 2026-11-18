package main

// Engine services in a thrift_compact definition ([DEF-E11]; architect
// ruling 2026-12-12, engine interface, ruling 10). A service is the handler
// set an engine author implements with OA's engine SDK. The engine backend
// emits one handler interface per service: records stay typed, and a binary
// parameter becomes the language's stream or a view of mapped memory. The
// channel, its frames and the dispatch belong to the SDK.

import (
	"fmt"
	"strings"
)

// compactParam is one handler parameter as both emitters see it.
type compactParam struct {
	Field
	shape string // record, records_in, records_out, string, i32, i64, bool, in, out, mapped, mapped_list, reserve, loan
	typ   string // a record's name
}

// loanNamespace is the one definition of a lent model (storage lend2.thrift, lend@2).
const loanNamespace = "abstraction.storage.lend2"

func compactParams(s *Definition, m Method) ([]compactParam, error) {
	var out []compactParam
	last := 0
	for _, f := range m.Args {
		if f.ID <= last {
			return nil, fmt.Errorf("line %d: %s.%s: parameters are declared in ascending id order", f.Line, m.Name, f.Name)
		}
		last = f.ID
		stream, view := f.Ann["stream"], f.Ann["view"]
		for k := range f.Ann {
			if k != "stream" && k != "view" && k != "length" && k != "range" {
				return nil, fmt.Errorf("line %d: %s.%s carries %q; an engine parameter takes stream, view, length and range", f.Line, m.Name, f.Name, k)
			}
		}
		if stream != "" && view != "" {
			return nil, fmt.Errorf("line %d: %s.%s: a parameter is a stream or a view, not both", f.Line, m.Name, f.Name)
		}
		p := compactParam{Field: f}
		alias, local, qualified := strings.Cut(f.Type, ".")
		switch {
		case view == "loan":
			owner := includedDefinition(s, alias)
			if !qualified || owner == nil || namespaceFor(owner.Namespaces, "go") != loanNamespace || local != "Loan" {
				return nil, fmt.Errorf("line %d: %s.%s: view = \"loan\" takes storage lend2.thrift's Loan, the one definition of a lent model", f.Line, m.Name, f.Name)
			}
			p.shape = "loan"
		case f.Type == "binary" && stream == "in", f.Type == "binary" && stream == "out":
			p.shape = stream
		case f.Type == "binary" && (view == "mapped" || view == "reserve"):
			p.shape = view
		case f.Type == "list<binary>" && view == "mapped":
			p.shape = "mapped_list"
		case (stream == "in" || stream == "out") && strings.HasPrefix(f.Type, "list<") && s.byName[strings.TrimSuffix(strings.TrimPrefix(f.Type, "list<"), ">")] != nil:
			p.shape, p.typ = "records_"+stream, strings.TrimSuffix(strings.TrimPrefix(f.Type, "list<"), ">")
		case stream != "" || view != "":
			return nil, fmt.Errorf("line %d: %s.%s: stream takes in or out on a binary or on a list of this definition's records; view takes mapped or reserve on a binary, mapped on a list<binary>, or loan on storage's Loan", f.Line, m.Name, f.Name)
		case f.Type == "binary" || f.Type == "list<binary>":
			return nil, fmt.Errorf("line %d: %s.%s: a binary parameter says stream or view, since bytes reach a handler through a stream or mapped memory", f.Line, m.Name, f.Name)
		case f.Type == "string" || f.Type == "i32" || f.Type == "i64" || f.Type == "bool":
			p.shape = f.Type
		case !qualified && s.byName[f.Type] != nil:
			p.shape, p.typ = "record", f.Type
		default:
			return nil, fmt.Errorf("line %d: %s.%s: an engine parameter is a record of this definition, a scalar, a stream or a view, not %s", f.Line, m.Name, f.Name, f.Type)
		}
		_, bounded := f.Ann["length"]
		if bounded && p.shape != "string" && p.shape != "mapped_list" {
			return nil, fmt.Errorf("line %d: %s.%s: length bounds a string or a list of views", f.Line, m.Name, f.Name)
		}
		// Each view of a list rides the call's frame as one reference, so the
		// count has a bound like any list ([DEF-A12]).
		if !bounded && p.shape == "mapped_list" {
			return nil, fmt.Errorf("line %d: %s.%s: a list of views declares length, since each view rides the frame as a reference", f.Line, m.Name, f.Name)
		}
		if _, ok := f.Ann["range"]; ok && p.shape != "i32" && p.shape != "i64" {
			return nil, fmt.Errorf("line %d: %s.%s: range bounds an i32 or i64", f.Line, m.Name, f.Name)
		}
		out = append(out, p)
	}
	return out, nil
}

func includedDefinition(s *Definition, alias string) *Definition {
	for _, imp := range s.Imports {
		if imp.Alias == alias {
			return imp.Def
		}
	}
	return nil
}

// validateCompactServices holds each engine service to the handler shapes the
// engine backend emits.
func validateCompactServices(d *Definition) error {
	for _, s := range d.Services {
		if s.WireName == "" {
			return fmt.Errorf("service %s: an engine service names its wire_name, the name a manifest's serves lists", s.Name)
		}
		if s.ErrorCodesConst != "" || s.Adopt || s.KeyForm != "" {
			return fmt.Errorf("service %s takes wire_name and doc; the SDK reports a call's end with Done", s.Name)
		}
		for _, m := range s.Methods {
			switch {
			case m.Oneway:
				return fmt.Errorf("method %s: every engine handler returns, and the SDK reports its end", m.Name)
			case m.Trait != "" || m.Observe != "" || m.CrashHook || m.Client != "" || m.ResultPresent != "" || m.ResultWhen != "" || m.ResultIs != "":
				return fmt.Errorf("method %s takes doc and events; the SDK owns recovery and delivery", m.Name)
			case m.Result.Type != "void" && d.byName[m.Result.Type] == nil:
				return fmt.Errorf("method %s returns %s; a handler returns a record of this definition or nothing", m.Name, m.Result.Type)
			case m.Events != "" && d.byName[m.Events] == nil:
				return fmt.Errorf("method %s: events names a record of this definition, not %s", m.Name, m.Events)
			}
			if err := compactFitsFrame(d, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// compactFrameBudget is the largest record a frame of the engine channel
// carries: identity's ipc_default_max_frame less the base's frame_reserve,
// kept for the frame's own fields (provider kit KIT-EI3).
const compactFrameBudget = 1048576 - 4096

// compactFitsFrame refuses a handler whose records may outgrow one frame:
// its record parameters together, its result, its events record, and each
// record of a record stream.
func compactFitsFrame(d *Definition, m Method) error {
	params, err := compactParams(d, m)
	if err != nil {
		return err
	}
	structs := map[string]compactStruct{}
	for _, st := range compactStructs(d) {
		structs[st.Name] = st
	}
	fits := func(what string, size encodedSize) error {
		if size.open != "" {
			return fmt.Errorf("method %s: %s has no bound at %s, and every record the engine channel carries fits one frame", m.Name, what, size.open)
		}
		if size.bytes > compactFrameBudget {
			return fmt.Errorf("method %s: %s may encode to %d bytes, past one frame's %d; a larger value travels on a stream or in mapped memory", m.Name, what, size.bytes, compactFrameBudget)
		}
		return nil
	}
	calls := fixedSize(0)
	for _, p := range params {
		switch p.shape {
		case "record":
			calls = calls.plus(compactSize(d, structs[p.typ], p.typ, 0))
		case "records_in", "records_out":
			if err := fits("a record of "+p.Name, compactSize(d, structs[p.typ], p.typ, 0)); err != nil {
				return err
			}
		}
	}
	if err := fits("its record parameters", calls); err != nil {
		return err
	}
	for _, name := range []string{m.Result.Type, m.Events} {
		if st, ok := structs[name]; ok {
			if err := fits(name, compactSize(d, st, name, 0)); err != nil {
				return err
			}
		}
	}
	return nil
}

// compactUses reports whether any handler parameter of s has the shape.
func compactUses(s *Definition, shape string) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			params, _ := compactParams(s, m)
			for _, p := range params {
				if p.shape == shape {
					return true
				}
			}
		}
	}
	return false
}

func goHandlerParam(p compactParam) string {
	switch p.shape {
	case "record":
		return "*" + goName(p.typ)
	case "records_in":
		return "func() (*" + goName(p.typ) + ", error)"
	case "records_out":
		return "func(*" + goName(p.typ) + ") error"
	case "string", "bool":
		return p.shape
	case "i32":
		return "int32"
	case "i64":
		return "int64"
	case "in":
		return "io.Reader"
	case "out":
		return "io.Writer"
	case "mapped":
		return "[]byte"
	case "mapped_list":
		return "[][]byte"
	case "reserve":
		return "Reserver"
	case "loan":
		return "Model"
	}
	panic("unclassified parameter " + p.shape)
}

func emitCompactGoServices(b *strings.Builder, s *Definition) {
	for _, svc := range s.Services {
		fmt.Fprintf(b, "// %s is the handler set of %s. %s\n", goName(svc.Name), svc.WireName, svc.Doc)
		fmt.Fprintf(b, "type %s interface {\n", goName(svc.Name))
		for _, m := range svc.Methods {
			params, _ := compactParams(s, m)
			reserved := map[string]bool{"ctx": true, "emit": true}
			args := []string{"ctx context.Context"}
			for _, p := range params {
				args = append(args, goParam(p.Field, reserved)+" "+goHandlerParam(p))
			}
			if m.Events != "" {
				args = append(args, "emit func(*"+goName(m.Events)+") error")
			}
			result := "error"
			if m.Result.Type != "void" {
				result = "(" + goName(m.Result.Type) + ", error)"
			}
			if m.Doc != "" {
				fmt.Fprintf(b, "\t// %s: %s\n", goName(m.Name), m.Doc)
			}
			fmt.Fprintf(b, "\t%s(%s) %s\n", goName(m.Name), strings.Join(args, ", "), result)
		}
		b.WriteString("}\n\n")
	}
}

const compactGoModel = `// Model is a lent model as a handler sees it: its parts by role, each a
// read-only view of the region OA holds, in the order the engine loads them.
type Model struct {
	Parts []ModelPart
}

// ModelPart is one part of a Model: its manifest role and its bytes in place.
type ModelPart struct {
	Role  string
	Bytes []byte
}

// Part is the bytes of the part with role, or nil.
func (m Model) Part(role string) []byte {
	for _, p := range m.Parts {
		if p.Role == role {
			return p.Bytes
		}
	}
	return nil
}

`

const compactGoReserver = `// Reserver is an output stream that also lends a writable view of its
// region: Reserve(n) returns n bytes the producer fills in place, and those
// bytes are written when the next Reserve or Write begins.
type Reserver interface {
	io.Writer
	Reserve(n int) ([]byte, error)
}

`

func cppHandlerParam(p compactParam) string {
	switch p.shape {
	case "record":
		return "const " + p.typ + "&"
	case "records_in":
		return "::abstraction::engine::Records<" + p.typ + ">&"
	case "records_out":
		return "::abstraction::engine::RecordWriter<" + p.typ + ">&"
	case "string":
		return "const std::string&"
	case "bool":
		return "bool"
	case "i32":
		return "std::int32_t"
	case "i64":
		return "std::int64_t"
	case "in":
		return "std::istream&"
	case "out":
		return "std::ostream&"
	case "mapped":
		return "::abstraction::engine::View"
	case "mapped_list":
		return "const std::vector<::abstraction::engine::View>&"
	case "reserve":
		return "::abstraction::engine::ReserveStream&"
	case "loan":
		return "const ::abstraction::engine::Model&"
	}
	panic("unclassified parameter " + p.shape)
}

// cppDispatchArg is the expression that reads parameter p from the running
// call in for a handler (KIT-EI5's Arg values).
func cppDispatchArg(p compactParam) string {
	one := fmt.Sprintf("::abstraction::engine::detail::one(in, %d)", p.ID)
	switch p.shape {
	case "record", "records_in", "records_out":
		return fmt.Sprintf("a%d", p.ID)
	case "string":
		return "std::string(" + one + ")"
	case "bool":
		return "::abstraction::engine::detail::flag(" + one + ")"
	case "i32":
		return "static_cast<std::int32_t>(::abstraction::engine::detail::integer(" + one + "))"
	case "i64":
		return "::abstraction::engine::detail::integer(" + one + ")"
	case "in":
		return fmt.Sprintf("in.in(%d)", p.ID)
	case "out":
		return fmt.Sprintf("in.out(%d)", p.ID)
	case "mapped":
		return "::abstraction::engine::detail::view(" + one + ")"
	case "mapped_list":
		return fmt.Sprintf("::abstraction::engine::detail::views(in, %d)", p.ID)
	case "reserve":
		return fmt.Sprintf("in.reserve(%d)", p.ID)
	case "loan":
		return fmt.Sprintf("in.model(%d)", p.ID)
	}
	panic("unclassified parameter " + p.shape)
}

// emitCompactCppServices emits each service's handler interface, which
// enters itself in the SDK's registry when constructed, and its dispatch:
// the SDK hands dispatch a running call, and dispatch decodes the call's
// values, runs the handler and answers the result's encoding.
func emitCompactCppServices(b *strings.Builder, s *Definition) {
	for _, svc := range s.Services {
		fmt.Fprintf(b, "struct %s;\ninline std::optional<std::string> dispatch(%s& h, ::abstraction::engine::Invocation& in);\n\n", svc.Name, svc.Name)
		fmt.Fprintf(b, "// %s is the handler set of %s. %s\n", svc.Name, svc.WireName, svc.Doc)
		fmt.Fprintf(b, "struct %s {\n", svc.Name)
		fmt.Fprintf(b, "    %s() : registration_(%q, [this](::abstraction::engine::Invocation& in) { return dispatch(*this, in); }) {}\n", svc.Name, svc.WireName)
		fmt.Fprintf(b, "    %s(const %s&) = delete;\n    %s& operator=(const %s&) = delete;\n    virtual ~%s() = default;\n", svc.Name, svc.Name, svc.Name, svc.Name, svc.Name)
		for _, m := range svc.Methods {
			params, _ := compactParams(s, m)
			var args []string
			for _, p := range params {
				args = append(args, cppHandlerParam(p)+" "+cppIdent(p.Name))
			}
			if m.Events != "" {
				args = append(args, "const std::function<void(const "+m.Events+"&)>& emit")
			}
			args = append(args, "const ::abstraction::engine::Cancellation& cancellation")
			result := "void"
			if m.Result.Type != "void" {
				result = m.Result.Type
			}
			if m.Doc != "" {
				fmt.Fprintf(b, "    // %s\n", m.Doc)
			}
			fmt.Fprintf(b, "    virtual %s %s(%s) = 0;\n", result, cppIdent(m.Name), strings.Join(args, ", "))
		}
		b.WriteString("\nprivate:\n    ::abstraction::engine::Registration registration_;\n};\n\n")
		fmt.Fprintf(b, "inline std::optional<std::string> dispatch(%s& h, ::abstraction::engine::Invocation& in) {\n", svc.Name)
		for _, m := range svc.Methods {
			params, _ := compactParams(s, m)
			fmt.Fprintf(b, "    if (in.method() == %q) {\n", m.Name)
			var args []string
			for _, p := range params {
				switch p.shape {
				case "record":
					fmt.Fprintf(b, "        %s a%d;\n        decode(::abstraction::engine::detail::one(in, %d), a%d);\n", p.typ, p.ID, p.ID, p.ID)
				case "records_in":
					fmt.Fprintf(b, "        ::abstraction::engine::Records<%s> a%d(in, %d);\n", p.typ, p.ID, p.ID)
				case "records_out":
					fmt.Fprintf(b, "        ::abstraction::engine::RecordWriter<%s> a%d(in, %d);\n", p.typ, p.ID, p.ID)
				}
				args = append(args, cppDispatchArg(p))
			}
			if m.Events != "" {
				fmt.Fprintf(b, "        auto emit = [&in](const %s& e) { in.event(encode(e)); };\n", m.Events)
				args = append(args, "emit")
			}
			args = append(args, "in.cancellation()")
			call := fmt.Sprintf("h.%s(%s)", cppIdent(m.Name), strings.Join(args, ", "))
			if m.Result.Type == "void" {
				fmt.Fprintf(b, "        %s;\n        return std::nullopt;\n    }\n", call)
			} else {
				fmt.Fprintf(b, "        return encode(%s);\n    }\n", call)
			}
		}
		b.WriteString("    throw ::abstraction::engine::Unsupported(in.method());\n}\n\n")
	}
}

// compactCppHandlerTypes are the data types a handler meets, in one
// namespace every engine header shares (abstraction::engine, the engine
// SDK's): a read-only view of mapped memory (std::span's shape, which C++17
// lacks), a writable view and the stream that lends one, the running call's
// cancellation, a lent model, and the registry a service's dispatch enters
// for serve. Each generated engine header carries the block behind one
// guard, so an engine serving the base and a type sees one set of types.
const compactCppHandlerTypes = `#ifndef ABSTRACTION_ENGINE_HANDLER_TYPES
#define ABSTRACTION_ENGINE_HANDLER_TYPES
namespace abstraction::engine {

// View is a read-only view of mapped memory, std::span<const std::byte>'s
// shape under C++17. It is the region itself; reading it copies nothing.
struct View {
    const std::byte* data = nullptr;
    std::size_t size = 0;
    const std::byte* begin() const { return data; }
    const std::byte* end() const { return data + size; }
};

// MutableView is a writable view of an output region.
struct MutableView {
    std::byte* data = nullptr;
    std::size_t size = 0;
};

// ReserveStream is an output stream that also lends a writable view of its
// region: reserve(n) returns n bytes the producer fills in place, written
// when the next reserve or stream write begins.
struct ReserveStream : std::ostream {
    using std::ostream::ostream;
    virtual MutableView reserve(std::size_t n) = 0;
};

// Cancellation is the running call's cancellation token. A handler that sees
// cancelled() returns, and the SDK ends the call with Done cancelled.
struct Cancellation {
    virtual ~Cancellation() = default;
    virtual bool cancelled() const = 0;
};

// ModelPart is one part of a lent model: its manifest role and its bytes in place.
struct ModelPart {
    std::string role;
    View bytes;
};

// Model is a lent model as a handler sees it: its parts by role, each a
// read-only view of the region OA holds, in the order the engine loads them.
// The regions stay mapped while any copy of the Model lives.
struct Model {
    std::vector<ModelPart> parts;
    std::shared_ptr<const void> hold;
    View part(std::string_view role) const {
        for (const auto& p : parts) {
            if (p.role == role) return p.bytes;
        }
        return {};
    }
};

// Invocation is one running call as the SDK hands it to a service's
// dispatch: its method, each parameter's values by id, its streams, its
// emitter and its cancellation.
struct Invocation {
    virtual ~Invocation() = default;
    virtual const std::string& method() const = 0;
    virtual std::vector<std::string_view> values(int param) const = 0;
    virtual std::istream& in(int param) = 0;
    virtual bool next_record(int param, std::string& record) = 0;
    virtual bool put_record(int param, const std::string& record) = 0;
    virtual std::ostream& out(int param) = 0;
    virtual ReserveStream& reserve(int param) = 0;
    virtual Model model(int param) = 0;
    virtual void event(const std::string& record) = 0;
    virtual const Cancellation& cancellation() const = 0;
};

// Records is an input stream of records: next fills the next one and
// answers false after the last.
template <class T>
class Records {
public:
    Records(Invocation& in, int param) : in_(in), param_(param) {}
    bool next(T& record) {
        if (!in_.next_record(param_, buf_)) return false;
        record = T{};
        decode(buf_, record);
        return true;
    }

private:
    Invocation& in_;
    int param_;
    std::string buf_;
};

// RecordWriter is an output stream of records: write sends one record to
// the caller as it is written, and answers false once the call is cancelled
// or its channel is gone, when the handler stops writing. A record encodes
// within one frame; a larger one throws, and the call ends failed. The
// stream ends when the handler returns.
template <class T>
class RecordWriter {
public:
    RecordWriter(Invocation& in, int param) : in_(in), param_(param) {}
    bool write(const T& record) { return in_.put_record(param_, encode(record)); }

private:
    Invocation& in_;
    int param_;
};

// Unsupported is a method the called service does not have.
struct Unsupported : std::runtime_error {
    using std::runtime_error::runtime_error;
};

// Dispatch runs one call of a service and answers its result's encoding, or
// nothing for a handler without a result.
using Dispatch = std::function<std::optional<std::string>(Invocation&)>;

namespace detail {
struct Registry {
    std::mutex mu;
    std::map<std::string, std::pair<const void*, Dispatch>, std::less<>> services;
};
inline Registry& registry() {
    static Registry r;
    return r;
}
inline std::string_view one(const Invocation& in, int param) {
    auto v = in.values(param);
    return v.empty() ? std::string_view() : v.front();
}
inline std::int64_t integer(std::string_view s) {
    bool negative = !s.empty() && s.front() == '-';
    if (negative) s.remove_prefix(1);
    std::uint64_t n = 0;
    for (char c : s) {
        if (c < '0' || c > '9' || n > (UINT64_MAX - 9) / 10) throw std::invalid_argument("malformed integer argument");
        n = n * 10 + static_cast<std::uint64_t>(c - '0');
    }
    return negative ? -static_cast<std::int64_t>(n) : static_cast<std::int64_t>(n);
}
inline bool flag(std::string_view s) { return s == "1"; }
inline View view(std::string_view s) { return View{reinterpret_cast<const std::byte*>(s.data()), s.size()}; }
inline std::vector<View> views(const Invocation& in, int param) {
    std::vector<View> out;
    for (auto v : in.values(param)) out.push_back(view(v));
    return out;
}
}  // namespace detail

// Registration enters one service object in the registry serve reads, and
// leaves it when the object ends.
class Registration {
public:
    Registration(std::string_view wire, Dispatch d) : wire_(wire) {
        auto& r = detail::registry();
        std::lock_guard<std::mutex> lock(r.mu);
        r.services[wire_] = {this, std::move(d)};
    }
    Registration(const Registration&) = delete;
    Registration& operator=(const Registration&) = delete;
    ~Registration() {
        auto& r = detail::registry();
        std::lock_guard<std::mutex> lock(r.mu);
        auto it = r.services.find(wire_);
        if (it != r.services.end() && it->second.first == this) r.services.erase(it);
    }

private:
    std::string wire_;
};

}  // namespace abstraction::engine
#endif

`
