package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

func (p *parser) serviceDef() error {
	p.i++
	name, e := p.ident()
	if e != nil {
		return e
	}
	s := Service{Name: name}
	if e = p.want("{"); e != nil {
		return e
	}
	for !p.at("}") {
		oneway := p.at("oneway")
		if oneway {
			p.i++
		}
		alias := p.peek().text
		typ := "void"
		var typeAliases map[string]string
		if p.at("void") {
			p.i++
		} else {
			typ, typeAliases, e = p.typeUse()
			if e != nil {
				return e
			}
		}
		if oneway && typ != "void" {
			return fmt.Errorf("oneway methods require void return")
		}
		mn, e := p.ident()
		if e != nil {
			return e
		}
		m := Method{Name: mn, Oneway: oneway, Result: Field{ID: 1, Name: "value", Type: typ, Omit: "never", Alias: alias, Grammar: p.typeGrammar(alias), TypeAliases: typeAliases}}
		if e = p.want("("); e != nil {
			return e
		}
		for !p.at(")") {
			if p.peek().kind != "int" {
				return fmt.Errorf("service argument needs positive field id")
			}
			at := p.i + 2
			if at >= len(p.toks) {
				return fmt.Errorf("truncated argument")
			}
			if p.toks[at].text != "required" && p.toks[at].text != "optional" {
				p.toks = append(p.toks, token{})
				copy(p.toks[at+1:], p.toks[at:])
				p.toks[at] = token{kind: "ident", text: "required", line: p.peek().line}
			}
			f, e := p.field()
			if e != nil {
				return e
			}
			m.Args = append(m.Args, f)
		}
		p.i++
		if p.at("throws") {
			return fmt.Errorf("throws is not supported; handlers return ServiceError with explicit code and message")
		}
		ann, e := p.annotations(false)
		if e != nil {
			return e
		}
		for k := range ann {
			if k != "doc" && k != "idempotent" && k != "readonly" && k != "idempotency_key" && k != "remote" && k != "observe" && k != "observe_next" && k != "observe_gap" && k != "observe_on" && k != "result_present" && k != "result_when" && k != "result_is" && k != "crash_hook" && k != "client" && k != "idempotency_key_from" && k != "events" && k != "waits" && k != "parked" && k != "parked_bounds" && k != "parked_answer" && k != "older" && k != "request" && !listAnnotation(k) {
				return fmt.Errorf("unknown method annotation %s", k)
			}
		}
		if m.Remote, e = remoteAnnotation(ann); e != nil {
			return e
		}
		m.Doc = ann["doc"]
		m.Events = ann["events"]
		m.ResultPresent, m.ResultWhen, m.ResultIs = ann["result_present"], ann["result_when"], ann["result_is"]
		for _, k := range []string{"result_present", "result_when", "result_is"} {
			if v, ok := ann[k]; ok && v == "" {
				return fmt.Errorf("%s requires a nonempty name", k)
			}
		}
		if v, ok := ann["crash_hook"]; ok {
			if v != "true" {
				return fmt.Errorf("crash_hook takes \"true\"")
			}
			m.CrashHook = true
		}
		if v, ok := ann["request"]; ok {
			// [DEF-S5]: the receiver hands the handler a request longer than
			// one frame as it arrives. Only generated dispatchers read it.
			if v != "stream" {
				return fmt.Errorf("method %s: request takes \"stream\"", mn)
			}
			if oneway || len(m.Args) != 1 {
				return fmt.Errorf("method %s: request = \"stream\" belongs to a replying method of one argument", mn)
			}
			m.RequestStream = true
		}
		if v, ok := ann["client"]; ok {
			if v != "queued" {
				return fmt.Errorf("client takes \"queued\"")
			}
			m.Client = v
		}
		m.Parked, m.ParkedBounds, m.ParkedAnswer = ann["parked"], ann["parked_bounds"], ann["parked_answer"]
		m.Older = ann["older"]
		if _, ok := ann["older"]; ok && m.Older == "" {
			return fmt.Errorf("method %s: older names the method an earlier receiver serves instead", mn)
		}
		if e = validateParked(m); e != nil {
			return fmt.Errorf("method %s: %w", mn, e)
		}
		m.Observe, m.ObserveNext = ann["observe"], ann["observe_next"]
		if _, ok := ann["observe"]; ok && m.Observe == "" {
			return fmt.Errorf("observe names an input cursor argument")
		}
		if _, ok := ann["observe_next"]; ok && (m.Observe == "" || m.ObserveNext == "") {
			return fmt.Errorf("observe_next needs observe and a result field")
		}
		if m.Observe != "" && m.ObserveNext == "" {
			m.ObserveNext = "next"
		}
		if e = parseObserveOutcomes(&m, ann); e != nil {
			return e
		}
		if e = parseListAnnotations(&m, ann); e != nil {
			return e
		}
		if m.Trait, m.IdempotencyKey, e = methodTrait(mn, ann); e != nil {
			return e
		}
		m.NonIdempotent = ann["idempotent"] == "false"
		if w, ok := ann["waits"]; ok && w != "true" && w != "false" {
			return fmt.Errorf("method %s: waits takes \"true\" or \"false\"", mn)
		}
		m.Waits = ann["waits"]
		if v, ok := ann["idempotency_key_from"]; ok {
			if v != keyFormCaller {
				return fmt.Errorf("method %s: idempotency_key_from takes only \"caller\"", mn)
			}
			if m.Trait != "keyed" {
				return fmt.Errorf("method %s: idempotency_key_from belongs to a method with idempotency_key", mn)
			}
			m.KeyCaller = true
		}
		if p.at(",") || p.at(";") {
			p.i++
		}
		s.Methods = append(s.Methods, m)
	}
	p.i++
	ann, e := p.annotations(false)
	if e != nil {
		return e
	}
	for k := range ann {
		if k != "wire_name" && k != "doc" && k != "error_codes" && k != "remote" && k != "adopt" && k != "idempotency_key_form" {
			return fmt.Errorf("unknown service annotation %s", k)
		}
	}
	if v, ok := ann["adopt"]; ok {
		if v != "true" {
			return fmt.Errorf("adopt takes \"true\"")
		}
		s.Adopt = true
	}
	if s.RemoteDefault, e = remoteAnnotation(ann); e != nil {
		return e
	}
	if s.RemoteDefault == "" {
		s.RemoteDefault = "local"
	}
	for i := range s.Methods {
		method := &s.Methods[i]
		if method.Remote == "" {
			method.Remote = s.RemoteDefault
		}
		if method.Remote == "see" && method.Trait != "readonly" {
			return fmt.Errorf("method %s: remote see requires readonly", method.Name)
		}
		if method.Remote == "delegate" && method.Trait != "keyed" {
			return fmt.Errorf("method %s: remote delegate requires idempotency_key", method.Name)
		}
	}
	s.Doc = ann["doc"]
	s.WireName = ann["wire_name"]
	if v, ok := ann["idempotency_key_form"]; ok {
		if v != keyFormRandom && v != keyFormTimed {
			return fmt.Errorf("service %s: idempotency_key_form takes \"random\" or \"timed\"", s.Name)
		}
		if !keyedService(s) {
			return fmt.Errorf("service %s: idempotency_key_form belongs to a service with an idempotency_key method", s.Name)
		}
		s.KeyForm = v
	}
	s.ErrorCodesConst = ann["error_codes"]
	p.def.Services = append(p.def.Services, s)
	return nil
}

// remoteAnnotation validates explicit metadata independently of recovery traits.
func remoteAnnotation(ann map[string]string) (string, error) {
	value, present := ann["remote"]
	if !present {
		return "", nil
	}
	switch value {
	case "local", "see", "call", "delegate", "person":
		return value, nil
	}
	return "", fmt.Errorf("unknown remote profile %q", value)
}
func argsName(s Service, m Method) string { return "OA" + s.Name + m.Name + "Arguments" }
func (p *parser) validateServices() error {
	if len(p.def.Services) == 0 {
		return nil
	}
	for _, s := range p.def.Services {
		for _, m := range s.Methods {
			if m.Events != "" {
				return fmt.Errorf("method %s: events belongs to a thrift_compact engine service ([DEF-E11])", m.Name)
			}
		}
		if err := validateOlder(s); err != nil {
			return err
		}
	}
	if reindentsOpaque(p.def) {
		return fmt.Errorf("opaque = \"reindent\" lays opaque values out again and a service frame carries them verbatim ([DEF-E6]); a service belongs in a definition that declares opaque = \"verbatim\"")
	}
	used := map[string]bool{}
	normalized := map[string]bool{}
	for _, n := range surfaces(p.def) {
		if used[n] {
			return fmt.Errorf("duplicate declaration %s", n)
		}
		used[n] = true
		normalized[lower(n)] = true
	}
	reserve := func(n string) error {
		if used[n] || normalized[lower(n)] {
			return fmt.Errorf("generated service name collision: %s", n)
		}
		used[n] = true
		normalized[lower(n)] = true
		return nil
	}
	for _, n := range []string{"Reader", "Raw", "Refusal", "OAServiceFrame", "FrameWriter", "DispatchError", "Transport", "FrameExchanger", "ServiceError", "OAServiceReply", "OAServiceError", "ServiceErrorCode", "EndpointContract", "DescribedService", "DescribeEndpoint", "ServedService", "ServeEndpoint", "ServeEndpointRemote", "RemoteMethodProfile", "CallContext", "ServeEndpointContext", "RetimedFrame", "maxTimeoutMs"} {
		if e := reserve(n); e != nil {
			return e
		}
	}
	if hasRequestStream(p.def) {
		for _, n := range requestStreamNames {
			if e := reserve(n); e != nil {
				return e
			}
		}
	}
	for _, n := range append(surfaces(endpointTypes()), "EndpointV2Contract", "DescribeEndpointWithChecks", "ServeEndpointWithChecks") {
		if e := reserve(n); e != nil {
			return e
		}
	}
	for i := range p.def.Services {
		if err := resolveErrorCodes(p.def, &p.def.Services[i]); err != nil {
			return err
		}
	}
	if hasList(p.def) {
		for _, n := range listTypeNames {
			if e := reserve(n); e != nil {
				return e
			}
		}
	}
	wireNames := map[string]bool{}
	if len(p.def.Services) > 1 {
		for _, name := range []string{"ServiceName", "service_name", "ServiceMethod"} {
			if err := reserve(name); err != nil {
				return err
			}
		}
	}
	for _, s := range p.def.Services {
		if strings.TrimSpace(s.WireName) == "" || wireNames[s.WireName] {
			return fmt.Errorf("service %s needs a unique nonempty wire_name", s.Name)
		}
		wireNames[s.WireName] = true
		if goParkedRoute(s) {
			if err := reserve("ParkedServiceMethod"); err != nil {
				return err
			}
			if err := reserve("ServiceReplyOutcome"); err != nil {
				return err
			}
		}
		if !serviceIdentifier(s.Name) {
			return fmt.Errorf("invalid service name %s", s.Name)
		}
		if len(s.Methods) == 0 {
			return fmt.Errorf("service %s has no methods", s.Name)
		}
		if err := validateObserveNames(s); err != nil {
			return err
		}
		if err := validateListNames(s); err != nil {
			return err
		}
		for _, n := range []string{s.Name + "Client", s.Name + "Dispatcher", s.Name + "Transport", s.Name + "Service"} {
			if e := reserve(n); e != nil {
				return e
			}
		}
		methods := map[string]bool{}
		for mi := range s.Methods {
			m := s.Methods[mi]
			post, err := lowerResultPostcondition(p.def, m)
			if err != nil {
				return err
			}
			s.Methods[mi].ResultPostcondition = post
			if !serviceIdentifier(m.Name) || methods[exported(m.Name)] || goName(m.Name) == "RemoteMethodProfile" || goName(m.Name) == "WithContext" || svcHasExtension(s) && goName(m.Name) == "WithDescription" || exported(m.Name) == "DescribeMetadata" || exported(m.Name) == "DescribeServiceMetadata" || m.Name == "transport_" || m.Name == s.Name+"Client" || m.Name == s.Name {
				return fmt.Errorf("invalid or colliding method %s", m.Name)
			}
			if goParkedPreflightService(s) && (goName(m.Name) == "PreflightParkedFrame" || goName(m.Name) == "ExchangeParkedFrame") {
				return fmt.Errorf("invalid or colliding method %s", m.Name)
			}
			methods[exported(m.Name)] = true
			if m.CrashHook {
				if err := validateCrashHook(p.def, s, m); err != nil {
					return fmt.Errorf("%s.%s: %w", s.Name, m.Name, err)
				}
			}
			if m.Observe != "" {
				if err := validateObserve(p.def, m); err != nil {
					return fmt.Errorf("%s.%s: %w", s.Name, m.Name, err)
				}
				name := exported(m.Name) + "Pages"
				if methods[name] {
					return fmt.Errorf("generated observe helper collides with %s", name)
				}
				methods[name] = true
			}
			if m.List != "" {
				if err := validateList(p.def, m); err != nil {
					return fmt.Errorf("%s.%s: %w", s.Name, m.Name, err)
				}
				for _, name := range listHelperNames(m)[0] {
					if methods[name] {
						return fmt.Errorf("generated list helper collides with %s", name)
					}
					methods[name] = true
				}
			}
			if e := reserve(argsName(s, m)); e != nil {
				return e
			}
			if !m.Oneway {
				if e := reserve(resultName(s, m)); e != nil {
					return e
				}
				f := m.Result
				if f.Type != "void" && !scalarTypes[f.Type] && p.def.Enum(f.Type) == nil && p.def.Enum(listElement(f.Type)) == nil && !encodableCollections[f.Type] && !p.def.IsStruct(f.Type) && p.def.Repeated(f.Type) == "" {
					return fmt.Errorf("unsupported service return type %s", f.Type)
				}
				if reindentedOpaque(p.def, f.Type, map[string]bool{}) {
					return fmt.Errorf("service return carries opaque JSON inside a record a definition declaring opaque = \"reindent\" owns; a service frame carries opaque bytes verbatim ([DEF-E6])")
				}
			}
			if len(m.Args) > 32 {
				return fmt.Errorf("at most 32 arguments: generated struct readers track field presence in a 32-bit mask")
			}
			ids := map[int]bool{}
			names := map[string]bool{}
			cppNames := map[string]bool{}
			optionalTail := false
			for _, f := range m.Args {
				if !serviceIdentifier(f.Ident("cpp")) {
					return fmt.Errorf("invalid C++ service argument identifier %q for %s", f.Ident("cpp"), f.Name)
				}
				if !serviceIdentifier(exported(f.Ident("go"))) {
					return fmt.Errorf("invalid Go service argument identifier %q for %s", exported(f.Ident("go")), f.Name)
				}
				if ids[f.ID] || names[exported(f.Ident("go"))] || cppNames[f.Ident("cpp")] {
					return fmt.Errorf("duplicate argument %s", f.Name)
				}
				ids[f.ID] = true
				names[exported(f.Ident("go"))] = true
				cppNames[f.Ident("cpp")] = true
				switch f.Omit {
				case "absent":
					if optionalTail {
						return fmt.Errorf("method %s allows only one trailing optional service argument", m.Name)
					}
					if m.Oneway || m.Client != "" || m.Observe != "" || m.CrashHook {
						return fmt.Errorf("optional service argument %s requires an ordinary request-response method", f.Name)
					}
					if isCollection(f.Type) {
						return fmt.Errorf("optional service argument %s cannot be an absent collection", f.Name)
					}
					optionalTail = true
				case "never":
					if optionalTail {
						return fmt.Errorf("required argument %s follows an optional service argument", f.Name)
					}
				default:
					return fmt.Errorf("optional service argument %s must use omit=\"absent\"", f.Name)
				}
				if reindentedOpaque(p.def, f.Type, map[string]bool{}) {
					return fmt.Errorf("service argument %s carries opaque JSON inside a record a definition declaring opaque = \"reindent\" owns; a service frame carries opaque bytes verbatim ([DEF-E6])", f.Name)
				}
				if !scalarTypes[f.Type] && p.def.Enum(f.Type) == nil && p.def.Enum(listElement(f.Type)) == nil && !encodableCollections[f.Type] && !p.def.IsStruct(f.Type) && p.def.Repeated(f.Type) == "" {
					return fmt.Errorf("unsupported argument type %s", f.Type)
				}
			}
		}
		for _, m := range s.Methods {
			if f, ok := serviceOptionalTail(m); ok {
				name := exported(extendedServiceName(m, f))
				if methods[name] || name == exported(s.Name) || name == exported(s.Name+"Client") {
					return fmt.Errorf("generated extended method collides with %s", name)
				}
				methods[name] = true
			}
		}
	}
	return nil
}
func validateServiceBackend(s *Definition, lang string) error {
	if lang == "jsonschema" {
		// Record schemas only; a service is the bindings' business.
		return validateJSONSchemaBackend(s)
	}
	if lang == "javascript" {
		return validateJSServices(s)
	}
	if lang == "rust" {
		return validateRustServices(s)
	}
	if lang == "python" {
		return validatePythonServices(s)
	}
	if lang == "c" {
		// Records only; the other backends generate a definition's services.
		return validateCServices(s)
	}
	if len(s.Services) > 0 && lang != "go" && lang != "cpp" && lang != "docs" {
		if s.NoIPC {
			return fmt.Errorf("%s --no-ipc service interface generation is not implemented", lang)
		}
		return fmt.Errorf("%s service generation is not implemented; refusing data-only output", lang)
	}
	return nil
}

// dispatcherErrorCodes are the codes a generated dispatcher itself sends on
// the reply error channel: a handler failure, a result its own codec refuses,
// and a request it cannot route.
var dispatcherErrorCodes = []string{"handler_error", "invalid_result", "unknown_version", "unknown_service", "unknown_method", "wrong_mode", "internal"}

var errorCodeWord = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// resolveErrorCodes reads a service's error_codes annotation: the name of a
// const list<string> whose words are the codes its handlers send.
func resolveErrorCodes(def *Definition, svc *Service) error {
	svc.ErrorCodes = nil
	if svc.ErrorCodesConst == "" {
		return nil
	}
	for _, c := range def.Consts {
		if c.Name != svc.ErrorCodesConst {
			continue
		}
		if c.Type != "list<string>" {
			return fmt.Errorf("service %s: error_codes names %s, which is a %s and not a const list<string>", svc.Name, c.Name, c.Type)
		}
		seen := map[string]bool{}
		for _, w := range c.Strings {
			if !errorCodeWord.MatchString(w) || seen[w] {
				return fmt.Errorf("service %s: error code %q in %s is not a distinct snake_case word", svc.Name, w, c.Name)
			}
			seen[w] = true
		}
		svc.ErrorCodes = append([]string(nil), c.Strings...)
		return nil
	}
	return fmt.Errorf("service %s: error_codes names %s, which the definition does not declare as a const", svc.Name, svc.ErrorCodesConst)
}

// serviceErrorCodes is the reply error channel's vocabulary: the dispatcher's
// own codes, then each service's declared codes in declaration order.
func serviceErrorCodes(s *Definition) Enum {
	en := Enum{Name: "ServiceErrorCode", Ann: map[string]string{"unknown": "grant"}}
	seen := map[string]bool{}
	add := func(w string) {
		if !seen[w] {
			seen[w] = true
			en.Members = append(en.Members, Member{ID: len(en.Members) + 1, Name: w, Ann: map[string]string{}})
		}
	}
	for _, w := range dispatcherErrorCodes {
		add(w)
	}
	for _, svc := range s.Services {
		for _, w := range svc.ErrorCodes {
			add(w)
		}
	}
	return en
}

func serviceTypes(s *Definition, endpoint ...bool) *Definition {
	if len(s.Services) == 0 {
		return s
	}
	o := *s
	if hasReplies(s) {
		o.Enums = append(append([]Enum(nil), s.Enums...), serviceErrorCodes(s))
	}
	o.Structs = append([]Struct(nil), s.Structs...)
	if hasReplies(s) && len(endpoint) > 0 && endpoint[0] {
		base := endpointTypes()
		o.Structs = append(o.Structs, base.Structs...)
		o.Enums = append(o.Enums, base.Enums...)
	}
	o.byName = map[string]*Struct{}
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			o.Structs = append(o.Structs, Struct{Name: argsName(svc, m), Fields: serviceFields(m.Args), UnknownFields: "refuse"})
		}
	}
	var fs []Field
	for i, x := range []struct{ n, t string }{{"version", "i32"}, {"service", "string"}, {"method", "string"}, {"arguments", "json"}} {
		fs = append(fs, Field{ID: i + 1, Name: x.n, Type: x.t, Omit: "never"})
	}
	// timeout_ms is the caller's remaining time in milliseconds when it sent
	// the frame (abstraction-ipc IPC-A1). A client carries it only to a peer
	// that advertised it in the session hello (IPC-S6).
	fs = append(fs, Field{ID: 5, Name: "timeout_ms", Type: "i64", Omit: "absent"})
	o.Structs = append(o.Structs, Struct{Name: "OAServiceFrame", Fields: serviceFields(fs), UnknownFields: "refuse"})
	if hasReplies(s) {
		o.Structs = append(o.Structs, Struct{Name: "OAServiceReply", Fields: serviceFields([]Field{
			{ID: 1, Name: "version", Type: "i32", Omit: "never"}, {ID: 2, Name: "service", Type: "string", Omit: "never"}, {ID: 3, Name: "method", Type: "string", Omit: "never"}, {ID: 4, Name: "ok", Type: "bool", Omit: "never"}, {ID: 5, Name: "payload", Type: "json", Omit: "never"}}), UnknownFields: "refuse"},
			Struct{Name: "OAServiceError", Fields: []Field{{ID: 1, Name: "code", Type: "string", Omit: "never"}, {ID: 2, Name: "message", Type: "string", Omit: "never"}}, UnknownFields: "refuse"})
		for _, svc := range s.Services {
			for _, m := range svc.Methods {
				if !m.Oneway {
					var fields []Field
					if m.Result.Type != "void" {
						fields = []Field{m.Result}
					}
					o.Structs = append(o.Structs, Struct{Name: resultName(svc, m), Fields: serviceFields(fields), UnknownFields: "refuse"})
				}
			}
		}
	}
	for i := range o.Structs {
		o.byName[o.Structs[i].Name] = &o.Structs[i]
	}
	return &o
}

// serviceOptionalTail returns the one trailing extension this profile admits.
func serviceOptionalTail(m Method) (Field, bool) {
	if n := len(m.Args); n > 0 && m.Args[n-1].Omit == "absent" {
		return m.Args[n-1], true
	}
	return Field{}, false
}

func legacyServiceMethod(m Method) Method {
	if _, ok := serviceOptionalTail(m); ok {
		m.Args = m.Args[:len(m.Args)-1]
	}
	return m
}

func extendedServiceName(m Method, f Field) string {
	return goName(m.Name) + "With" + goName(f.Name)
}

func serviceArgumentCapability(m Method, f Field) string { return m.Name + "." + f.Name }

func svcHasExtension(svc Service) bool {
	for _, m := range svc.Methods {
		if _, ok := serviceOptionalTail(m); ok {
			return true
		}
	}
	return false
}

func hasServiceExtension(s *Definition) bool {
	for _, svc := range s.Services {
		if svcHasExtension(svc) {
			return true
		}
	}
	return false
}

func appendServiceArgument(args, argument string) string {
	if args == "" {
		return argument
	}
	return args + "," + argument
}

// goArgs is a method's parameter list, named from the contract. Consecutive
// parameters of one type share it, as gofmt users write them.
func goArgs(s *Definition, m Method, named bool) string {
	var a []string
	for i, f := range m.Args {
		t := goType(s, f)
		name := goParam(f, goReservedLocals)
		if i+1 < len(m.Args) && goType(s, m.Args[i+1]) == t {
			a = append(a, name)
			continue
		}
		a = append(a, name+" "+t)
	}
	return strings.Join(a, ", ")
}

// goReservedLocals are the names a generated client or dispatcher method body
// declares itself; a contract parameter spelled the same gains an underscore.
var goReservedLocals = map[string]bool{"c": true, "d": true, "args": true, "v": true, "frame": true, "response": true, "payload": true, "r": true, "decoded": true, "result": true, "err": true, "value": true}

func cppArgs(s *Definition, m Method) string {
	var a []string
	for _, f := range m.Args {
		param := fmt.Sprintf("const %s& %s", cppType(s, f), cppParam(f))
		if f.Omit == "absent" {
			param += " = {}"
		}
		a = append(a, param)
	}
	return strings.Join(a, ",")
}

func cppExtendedOptional(s *Definition, f Field) string {
	name := cppType(s, f)
	if strings.HasPrefix(name, "std::optional<") {
		return name
	}
	return "std::optional<" + name + ">"
}

func cppServiceInterface(b *strings.Builder, s *Definition, svc Service) {
	fmt.Fprintf(b, "struct %s{virtual ~%s()=default;\n", svc.Name, svc.Name)
	for _, m := range svc.Methods {
		fmt.Fprintf(b, "virtual %s %s(%s)=0;\n", cppReturn(s, m), cppMethod(m), cppArgs(s, legacyServiceMethod(m)))
	}
	for _, m := range svc.Methods {
		if f, ok := serviceOptionalTail(m); ok {
			legacy := legacyServiceMethod(m)
			var names []string
			for _, arg := range legacy.Args {
				names = append(names, cppParam(arg))
			}
			params := appendServiceArgument(cppArgs(s, legacy), "const "+cppExtendedOptional(s, f)+"&")
			fmt.Fprintf(b, "virtual %s %s(%s){return %s(%s);}\n", cppReturn(s, m), cppIdent(extendedServiceName(m, f)), params, cppMethod(m), strings.Join(names, ","))
		}
	}
	b.WriteString("};\n")
}

const cppDescriptionCapabilities = `
namespace detail {
inline std::map<std::string,std::string> description_arguments(const EndpointDescription& description, std::string_view contract) {
	if (description.outcome != EndpointDescriptionOutcome::Described) return {};
	const EndpointServiceState* selected = nullptr;
	for (const auto& service : description.services) {
		if (service.service != contract) continue;
		if (selected) return {};
		selected = &service;
	}
	if (!selected || selected->readiness != EndpointServiceReadiness::Ready) return {};
	return selected->capabilities;
}
inline bool description_supports(const std::map<std::string,std::string>& arguments, const std::string& member) {
	auto capability = arguments.find(member);
	return capability != arguments.end() && capability->second == "true";
}
}
`

func cppServiceClientArguments(b *strings.Builder, m Method) {
	for _, f := range m.Args {
		fmt.Fprintf(b, "args.%s=%s;\n", f.Ident("cpp"), cppParam(f))
	}
}

func cppExtendedClient(b *strings.Builder, s *Definition, svc Service, m Method, f Field) {
	send := "send_" + cppMethod(m)
	fmt.Fprintf(b, "return %s(args);}\n", send)
	legacy := legacyServiceMethod(m)
	arg := cppParam(f)
	params := appendServiceArgument(cppArgs(s, legacy), "const "+cppExtendedOptional(s, f)+"& "+arg)
	fmt.Fprintf(b, "%s %s(%s)override{if(!detail::description_supports(described_arguments_,%q))throw DispatchError(\"unknown_field\");detail::%s args;\n", cppReturn(s, m), cppIdent(extendedServiceName(m, f)), params, serviceArgumentCapability(m, f), argsName(svc, m))
	cppServiceClientArguments(b, legacy)
	if strings.HasPrefix(cppType(s, f), "std::optional<") {
		fmt.Fprintf(b, "args.%s=%s;\n", f.Ident("cpp"), arg)
	} else {
		fmt.Fprintf(b, "if(%s)args.%s=*%s;\n", arg, f.Ident("cpp"), arg)
	}
	fmt.Fprintf(b, "return %s(args);}\nprivate:\n%s %s(const detail::%s& args){\n", send, cppReturn(s, m), send, argsName(svc, m))
}

// Service carriers retain raw argument tokens verbatim. Ordinary document
// encoders keep their existing whitespace policy.
func serviceFields(fields []Field) []Field {
	out := append([]Field(nil), fields...)
	for i := range out {
		ann := map[string]string{}
		for k, v := range out[i].Ann {
			ann[k] = v
		}
		ann["service_raw"] = "true"
		out[i].Ann = ann
	}
	return out
}

func serviceIdentifier(name string) bool {
	if name == "" || strings.Contains(name, ".") {
		return false
	}
	// Generated C++ identifiers share the core language's reserved words, and
	// service type names must not shadow Go's predeclared scalar types.
	if namespaceKeyword("cpp", name) || namespaceKeyword("go", name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if (i == 0 && !isIdentStart(name[i])) || (i > 0 && !isIdent(name[i])) {
			return false
		}
	}
	for _, word := range strings.Fields("string byte rune error int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 uintptr complex64 complex128 float32 float64 any comparable") {
		if name == word {
			return false
		}
	}
	return true
}

func serviceNestedOpaque(s *Definition, t string, seen map[string]bool) bool {
	if imp, ok := s.importedRecord(t); ok {
		return serviceNestedOpaque(imp.Def, imp.Name, map[string]bool{})
	}
	if t == "json" || t == "map<string,json>" || t == "list<json>" {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	if elem := s.Repeated(t); elem != "" {
		return serviceNestedOpaque(s, elem, seen)
	}
	if st := s.Struct(t); st != nil {
		for _, f := range st.Fields {
			if serviceNestedOpaque(s, f.Type, seen) {
				return true
			}
		}
	}
	return false
}

func resultName(s Service, m Method) string { return "OA" + s.Name + m.Name + "Result" }
func hasReplies(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if !m.Oneway {
				return true
			}
		}
	}
	return false
}
func svcReplies(s Service) bool {
	for _, m := range s.Methods {
		if !m.Oneway {
			return true
		}
	}
	return false
}
func svcOneways(s Service) bool {
	for _, m := range s.Methods {
		if m.Oneway {
			return true
		}
	}
	return false
}
func goReturn(s *Definition, m Method, named bool) string {
	if m.Oneway || m.Result.Type == "void" {
		if named {
			return "(err error)"
		}
		return "error"
	}
	t := goType(s, m.Result)
	if named {
		return "(result " + t + ",err error)"
	}
	return "(" + t + ",error)"
}
func cppReturn(s *Definition, m Method) string {
	if m.Oneway || m.Result.Type == "void" {
		return "void"
	}
	return cppType(s, m.Result)
}
func callArgs(m Method, lang string) string {
	var args []string
	for _, f := range m.Args {
		n := f.Ident(lang)
		if lang == "go" {
			n = exported(n)
		}
		args = append(args, "args."+n)
	}
	return strings.Join(args, ",")
}

func goService(b *strings.Builder, s *Definition) {
	if len(s.Services) == 0 {
		return
	}
	emitDecodedCleanupPrimitive(b, s, "go")
	emitSecretFrames(b, s)
	const plainPayload = `func servicePayload(frame []byte)(*OAServiceFrame,error){r:=&reader{buf:frame};r.ws();v,err:=r.decodeOAServiceFrame();if err!=nil{return nil,err};r.ws();if r.pos!=len(r.buf){return nil,r.refuse("trailing_bytes")};if v.Version!=1{return nil,DispatchError("unknown_version")};return v,nil}`
	payload := plainPayload
	if goHasParkedEnvelope(s) {
		payload = goParkedServicePayload
	}
	b.WriteString(secretService(s, `
// A transport consumes or copies frames before returning. WriteFrame is one-way.
type FrameWriter interface{WriteFrame(frame []byte)error}
type DispatchError string
func(e DispatchError)Error()string{return string(e)}
` + payload + `
// CallContext is the context a handler of frame runs under: parent, the
// transport's call context, which ends when the caller's connection closes,
// ending also when the caller's remaining time the envelope carries runs out
// (timeout_ms, abstraction-ipc IPC-A1). A frame without timeout_ms keeps
// parent's own deadline, the server's documented default.
func CallContext(parent context.Context,frame []byte)(context.Context,context.CancelFunc){v,err:=servicePayload(frame);if err!=nil{return context.WithCancel(parent)};return callContext(parent,v)}
// maxTimeoutMs is 100 years: a timeout_ms above it reads as absent (IPC-A1).
const maxTimeoutMs=int64(100*365*24*3600*1000)
func callContext(parent context.Context,v *OAServiceFrame)(context.Context,context.CancelFunc){
 if v.TimeoutMs==nil||*v.TimeoutMs>maxTimeoutMs{return context.WithCancel(parent)}
 ms:=*v.TimeoutMs;if ms<0{ms=0}
 return context.WithTimeout(parent,time.Duration(ms)*time.Millisecond)
}
// RetimedFrame is frame with its timeout_ms set to timeoutMs, or removed when
// timeoutMs is nil, for a relay that forwards a frame it received
// (abstraction-ipc IPC-D2): the remainder to a peer that reads it, nothing to
// one that did not advertise it (IPC-S6).
func RetimedFrame(frame []byte,timeoutMs *int64)(out []byte,err error){
 defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{out=nil;err=e}else{panic(p)}}}()
 v,err:=servicePayload(frame);if err!=nil{return nil,err};v.TimeoutMs=timeoutMs
 out=encOAServiceFrame(nil,v,0);if _,err=servicePayload(out);err!=nil{return nil,err};return out,nil
}
// exchangeTimed sends a client's frame. A transport whose peer reads
// timeout_ms (IPC-S6) has it rebuilt with the call's remaining milliseconds
// when it writes; any other transport sends frame as it is.
func exchangeTimed(t interface{},frame []byte,v OAServiceFrame)([]byte,error){
 if x,ok:=t.(interface{ExchangeFrameTimed([]byte,func(int64)([]byte,error))([]byte,error)});ok{
  return x.ExchangeFrameTimed(frame,func(ms int64)(out []byte,err error){
   defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{out=nil;err=e}else{panic(p)}}}()
   v.TimeoutMs=&ms;out=encOAServiceFrame(nil,&v,0);if _,err=servicePayload(out);err!=nil{return nil,err};return out,nil
  })
 }
 x,ok:=t.(interface{ExchangeFrame([]byte)([]byte,error)});if !ok{return nil,DispatchError("wrong_mode")};return x.ExchangeFrame(frame)
}
`))
	if len(s.Services) > 1 {
		b.WriteString(`
// ServiceName validates the request envelope and version for routing. The chosen
// generated dispatcher validates service, method and typed arguments before use.
func ServiceName(frame []byte)(string,error){v,err:=servicePayload(frame);if err!=nil{return "",err};return v.Service,nil}
// ServiceMethod validates the complete request envelope and version and returns
// its untrusted routing pair. Dispatchers retain method and typed argument checks.
// It exposes no arguments and supplies no caller authority or handler outcome.
func ServiceMethod(frame []byte)(service string,method string,err error){v,err:=servicePayload(frame);if err!=nil{return "","",err};return v.Service,v.Method,nil}
`)
	}
	if hasReplies(s) {
		b.WriteString(secretService(s, `
// ExchangeFrame returns the response associated with this call. Correlation,
// serialization and deadlines belong to the transport, not this codec.
type FrameExchanger interface{ExchangeFrame(frame []byte)([]byte,error)}
// ServiceError is a reply on the error channel. Code is a ServiceErrorCode
// constant or a word this package has never heard.
type ServiceError struct{Code ServiceErrorCode;Message string}
func(e *ServiceError)Error()string{if e.Message!=""{return e.Message};return string(e.Code)}
func serviceResponse(frame []byte,service,method string)(Raw,error){
 r:=&reader{buf:frame};r.ws();v,err:=r.decodeOAServiceReply();if err!=nil{return "",err};r.ws();if r.pos!=len(r.buf){return "",r.refuse("trailing_bytes")}
 if v.Version!=1{return "",DispatchError("unknown_version")};if v.Service!=service||v.Method!=method{return "",DispatchError("mismatched_response")}
 if !v.Ok{r=&reader{buf:[]byte(v.Payload),depth:1};r.ws();e,err:=r.decodeOAServiceError();if err!=nil{return "",err};r.ws();if r.pos!=len(r.buf){return "",r.refuse("trailing_bytes")};if e.Code==""{return "",DispatchError("invalid_error")};return "",&ServiceError{Code:ServiceErrorCode(e.Code),Message:e.Message}}
 return v.Payload,nil
}
func serviceReply(v *OAServiceFrame,payload Raw,err error)(frame []byte,outErr error){
 defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{frame=nil;outErr=e}else{panic(p)}}}()
 reply:=OAServiceReply{Version:1,Service:v.Service,Method:v.Method,Ok:err==nil,Payload:payload}
 if err!=nil{e:=OAServiceError{Code:string(ServiceErrorCodeInternal),Message:"handler failed"};switch x:=err.(type){case *ServiceError:if x.Code!=""{e.Code=string(x.Code);e.Message=x.Message};case DispatchError:e.Code=string(x);e.Message="";case *Refusal:e.Code=x.Word;e.Message=""};reply.Payload=Raw(encOAServiceError(nil,&e,1))}
 frame=encOAServiceReply(nil,&reply,0)
 // Validate even error diagnostics before making them visible on the wire.
 r:=&reader{buf:frame};r.ws();if _,e:=r.decodeOAServiceReply();e!=nil{return nil,e};return frame,nil
}
`))
	}
	if hasReplies(s) {
		b.WriteString(goHandlerPanic)
		b.WriteString(goEndpoint)
		goEndpointRemote(b, s)
	}
	b.WriteString(goRemoteProfile)
	b.WriteString(goContextTransport)
	if goHasCallWait(s) {
		b.WriteString(goCallWaitTransport)
	}
	goListTypes(b, s)
	if goHasParkedEnvelope(s) {
		b.WriteString(secretService(s, goParkedClientTransport))
	}
	if hasServiceExtension(s) {
		b.WriteString(goDescriptionCapabilities)
	}
	if hasReplies(s) && hasRequestStream(s) {
		b.WriteString(goRequestStreamHelpers)
	}
	for _, svc := range s.Services {
		goParkedServiceHelpers(b, svc)
		fmt.Fprintf(b, "type %s interface{\n", svc.Name)
		for _, m := range svc.Methods {
			fmt.Fprintf(b, "%s(%s)%s\n", goName(m.Name), goArgs(s, legacyServiceMethod(m), false), goReturn(s, m, false))
		}
		b.WriteString("}\n")
		fmt.Fprintf(b, "type %sTransport interface{\n", svc.Name)
		if svcOneways(svc) {
			b.WriteString("FrameWriter\n")
		}
		if svcReplies(svc) {
			b.WriteString("FrameExchanger\n")
		}
		b.WriteString("}\n")
		fmt.Fprintf(b, "type %sClient struct{transport %sTransport", svc.Name, svc.Name)
		if svcHasExtension(svc) {
			b.WriteString(";describedArguments map[string]bool")
		}
		parkHook := ""
		if o, ok := goParkedHook(svc); ok {
			parkHook = fmt.Sprintf("\n// Parked%[1]s joins a validated local parked observation to its call.\nParked%[1]s func(context.Context,*int64)(%[2]s,error)\n", goName(o.Name), svc.Name)
		}
		fmt.Fprintf(b, "}\nfunc New%sClient(t %sTransport)*%sClient{return &%sClient{transport:t}}\ntype %sDispatcher struct{Handler %s\n// HandlerFor, when set, makes the handler of each call, under a context that\n// ends when the caller's connection closes or its timeout_ms runs out\n// (CallContext). It answers in place of Handler.\nHandlerFor func(ctx context.Context)%s%s}\n", svc.Name, svc.Name, svc.Name, svc.Name, svc.Name, svc.Name, svc.Name, parkHook)
		fmt.Fprintf(b, "func(d *%sDispatcher)handler(ctx context.Context,v *OAServiceFrame)(%s,context.CancelFunc){if d.HandlerFor==nil{return d.Handler,func(){}};ctx,cancel:=callContext(ctx,v);return d.HandlerFor(ctx),cancel}\n", svc.Name, svc.Name)
		if svcHasExtension(svc) {
			fmt.Fprintf(b, "// WithDescription returns a client using the Describe result of its retained session.\n// A new session requires a new Describe and client.\nfunc(c *%sClient)WithDescription(description EndpointDescription)*%sClient{return &%sClient{transport:c.transport,describedArguments:descriptionCapabilities(description,%q)}}\n", svc.Name, svc.Name, svc.Name, svc.WireName)
			fmt.Fprintf(b, "// WithContext returns a client that sends each call under ctx.\nfunc(c *%sClient)WithContext(ctx context.Context)*%sClient{return &%sClient{transport:withContext(c.transport,ctx),describedArguments:c.describedArguments}}\n", svc.Name, svc.Name, svc.Name)
		} else {
			fmt.Fprintf(b, "// WithContext returns a client that sends each call under ctx.\nfunc(c *%sClient)WithContext(ctx context.Context)*%sClient{return &%sClient{transport:withContext(c.transport,ctx)}}\n", svc.Name, svc.Name, svc.Name)
		}
		fmt.Fprintf(b, "func(d *%sDispatcher)RemoteMethodProfile(contract,method string)(string,bool){\n", svc.Name)
		if svcReplies(svc) && svc.WireName != endpointWireName {
			fmt.Fprintf(b, "if contract==%q&&method==\"Describe\"{return \"see\",true}\n", endpointWireName)
		}
		if svcReplies(svc) && svc.WireName != "abstraction.facade/endpoint@2" {
			fmt.Fprintf(b, "if contract==%q&&method==\"Describe\"{return \"see\",true}\n", "abstraction.facade/endpoint@2")
		}
		if hasReplies(s) {
			b.WriteString("if contract!=d.ServiceContract(){return \"local\",false};switch method{\n")
		} else {
			fmt.Fprintf(b, "if contract!=%q{return \"local\",false};switch method{\n", svc.WireName)
		}
		for _, m := range svc.Methods {
			fmt.Fprintf(b, "case %q:return %q,true\n", m.Name, m.Remote)
		}
		b.WriteString("};return \"local\",false}\n")
		for _, m := range svc.Methods {
			legacy := legacyServiceMethod(m)
			if goParkedClientHead(b, s, svc, m) {
			} else if f, ok := serviceOptionalTail(m); ok {
				fmt.Fprintf(b, "func(c *%sClient)%s(%s)%s{\n", svc.Name, goName(m.Name), goArgs(s, legacy, true), goReturn(s, m, true))
				goExtendedClient(b, s, svc, m, f)
				b.WriteString("defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{err=e}else{panic(p)}}}()\n")
			} else {
				fmt.Fprintf(b, "func(c *%sClient)%s(%s)%s{\n", svc.Name, goName(m.Name), goArgs(s, legacy, true), goReturn(s, m, true))
				b.WriteString("defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{err=e}else{panic(p)}}}()\n")
				goServiceClientArguments(b, svc, m)
			}
			secret := !m.Oneway && s.methodCarriesSecret(m)
			if secret {
				fmt.Fprintf(b, "secret:=&secretFrames{transport:c.transport};defer secret.clear();defer func(){err=secretError(err)}();buf:=secret.buffer(secretSize(reflect.ValueOf(args),1));arguments:=secret.encoded(buf,enc%s(buf,&args,1));v:=OAServiceFrame{Version:1,Service:%q,Method:%q,Arguments:secretRaw(arguments)};buf=secretFrameBuffer(secret,&v);frame:=secret.encoded(buf,encOAServiceFrame(buf,&v,0));if _,err=secretPayload(frame,false,secret);err!=nil{return}\n", argsName(svc, m), svc.WireName, m.Name)
			} else {
				fmt.Fprintf(b, "v:=OAServiceFrame{Version:1,Service:%q,Method:%q,Arguments:Raw(enc%s(nil,&args,%s))};frame:=encOAServiceFrame(nil,&v,0);if _,err=servicePayload(frame);err!=nil{return}\n", svc.WireName, m.Name, argsName(svc, m), "1")
			}
			if m.Oneway {
				b.WriteString("err=c.transport.WriteFrame(frame);return\n}\n")
				continue
			}
			var call strings.Builder
			if goParkedClientCall(&call, s, svc, m) {
			} else {
				call.WriteString("var response []byte;response,err=exchangeTimed(c.transport,frame,v);")
			}
			text := call.String()
			if wait, ok := goCallWait(m); ok {
				text = strings.ReplaceAll(text, "(c.transport,", "(withCallWait(c.transport,"+wait+"),")
			}
			if secret {
				text = clearSecretFrames(text)
			}
			b.WriteString(text)
			older := ""
			if o, ok := olderMethod(svc, m); ok {
				// An earlier receiver answers unknown_method before it acts; it serves the older method once.
				older = fmt.Sprintf("if e,ok:=err.(*ServiceError);ok&&e.Code==ServiceErrorCodeUnknownMethod{return c.%s(%s)};", goName(o.Name), olderArgs(m, o, func(f Field) string { return "args." + goFieldName(f) }))
			}
			if secret {
				b.WriteString("if err!=nil{return};var payload Raw;payload,err=secretResponse(response,v.Service,v.Method,secret);" + older + "if err!=nil{return};r:=&reader{buf:secretBytes(payload),depth:1,secret:secret};r.ws();\n")
			} else {
				b.WriteString("if err!=nil{return};var payload Raw;payload,err=serviceResponse(response,v.Service,v.Method);" + older + "if err!=nil{return};r:=&reader{buf:[]byte(payload),depth:1};r.ws();\n")
			}
			fmt.Fprintf(b, "var decoded *%s;decoded,err=r.decode%s();if err!=nil{return};_ = decoded;r.ws();if r.pos!=len(r.buf){err=r.refuse(\"trailing_bytes\");return}\n", resultName(svc, m), resultName(svc, m))
			if m.Result.Type != "void" {
				emitClientResultPostcondition(b, m, "go", "decoded.Value")
				b.WriteString("result=decoded.Value\n")
			}
			if secret {
				b.WriteString("secret.answered=true\n")
			}
			b.WriteString("return\n}\n")
			goObserve(b, s, svc, m)
			goList(b, s, svc, m)
		}
		goCrashHook(b, s, svc)
		if hasReplies(s) {
			fmt.Fprintf(b, "// DescribeService is this dispatcher's service as %s Describe lists it:\n// ready unless its handler implements Ready() (bool, string) and reports otherwise.\nfunc(d *%sDispatcher)DescribeService()(contract string,ready bool,why string){if h,ok:=d.Handler.(interface{Ready()(bool,string)});ok{if ready,why=h.Ready();ready{why=\"\"};return %q,ready,why};return %q,true,\"\"}\n// DescribeServiceMetadata returns optional handler display facts for Describe.\n// They grant no authority and do not change service admission.\nfunc(d *%sDispatcher)DescribeServiceMetadata()(guarantees []string,capabilities map[string]string){if h,ok:=d.Handler.(interface{DescribeMetadata()([]string,map[string]string)});ok{return h.DescribeMetadata()};return nil,nil}\n// ServiceContract is the wire name ServeEndpoint routes this dispatcher's frames by.\nfunc(d *%sDispatcher)ServiceContract()string{return %q}\n", endpointWireName, svc.Name, svc.WireName, svc.WireName, svc.Name, svc.Name, svc.WireName)
		}
		if hasReplies(s) {
			fmt.Fprintf(b, "// DescribeServiceDefinitionHash is gen --hash over the canonical service definition.\nfunc(d *%sDispatcher)DescribeServiceDefinitionHash()string{return %q}\n", svc.Name, s.EndpointHashes[svc.WireName])
		}
		fmt.Fprintf(b, "func(d *%sDispatcher)WriteFrame(frame []byte)error{v,err:=servicePayload(frame);if err!=nil{return err};if v.Service!=%q{return DispatchError(\"unknown_service\")};switch v.Method{\n", svc.Name, svc.WireName)
		for _, m := range svc.Methods {
			fmt.Fprintf(b, "case %q:\n", m.Name)
			if !m.Oneway {
				b.WriteString("return DispatchError(\"wrong_mode\")\n")
				continue
			}
			fmt.Fprintf(b, "r:=&reader{buf:[]byte(v.Arguments),depth:1};r.ws();args,err:=r.decode%s();if err!=nil{return err};r.ws();if r.pos!=len(r.buf){return r.refuse(\"trailing_bytes\")};_ = args;h,done:=d.handler(context.Background(),v);defer done();return h.%s(%s)\n", argsName(svc, m), goName(m.Name), callArgs(m, "go"))
		}
		b.WriteString("default:return DispatchError(\"unknown_method\")}\n}\n")
		if !svcReplies(svc) {
			continue
		}
		describe := ""
		if svc.WireName != endpointWireName {
			describe = "if v.Service==EndpointContract{return DescribeEndpoint(frame,\"\",\"\",d)};"
		}
		if svc.WireName != "abstraction.facade/endpoint@2" {
			describe += "if v.Service==EndpointV2Contract{return DescribeEndpoint(frame,\"\",\"\",d)};"
		}
		fmt.Fprintf(b, "// ExchangeFrame answers one request frame outside any transport call.\nfunc(d *%sDispatcher)ExchangeFrame(frame []byte)([]byte,error){return d.ExchangeFrameContext(context.Background(),frame)}\n", svc.Name)
		decode := "servicePayload(frame)"
		guardPark := ""
		if o, ok := goParkedHook(svc); ok {
			decode = "servicePayloadMode(frame,d.Parked" + goName(o.Name) + "!=nil)"
			guardPark = "if v.Park!=nil&&(v.Service!=" + strconv.Quote(svc.WireName) + "||v.Method!=" + strconv.Quote(o.Name) + "){return nil,DispatchError(\"unknown_field\")};"
		}
		fmt.Fprintf(b, "// ExchangeFrameContext answers one request frame. ctx is the transport's call\n// context, which ends when the caller's connection closes; HandlerFor's handler\n// runs under it, ending also at the caller's timeout_ms.\nfunc(d *%sDispatcher)ExchangeFrameContext(ctx context.Context,frame []byte)([]byte,error){v,err:=%s;if err!=nil{return nil,err};%s%sif v.Service!=%q{return serviceReply(v,\"\",DispatchError(\"unknown_service\"))};switch v.Method{\n", svc.Name, decode, guardPark, describe, svc.WireName)
		for _, m := range svc.Methods {
			fmt.Fprintf(b, "case %q:\n", m.Name)
			if m.Oneway {
				b.WriteString("return serviceReply(v,\"\",DispatchError(\"wrong_mode\"))\n")
				continue
			}
			fmt.Fprintf(b, "r:=&reader{buf:[]byte(v.Arguments),depth:1};r.ws();args,err:=r.decode%s();if err!=nil{return serviceReply(v,\"\",err)};r.ws();if r.pos!=len(r.buf){return serviceReply(v,\"\",r.refuse(\"trailing_bytes\"))};", argsName(svc, m))
			if p, ok := goParkOf(m); ok && p.receiver == "hook" {
				_, invalid := goParkedHookChecks(s, svc, m)
				fmt.Fprintf(b, "if v.Park!=nil{if args.WaitMs!=%[1]s%[2]s{return serviceReply(v,\"\",DispatchError(\"bad_value\"))};h,e:=d.Parked%[3]s(ctx,v.TimeoutMs);if e!=nil{return serviceReply(v,\"\",e)};payload,err:=d.invoke%[3]s(h,args);return serviceReply(v,payload,err)};", goParkedWait(s, svc, m), invalid, goName(m.Name))
			}
			if limit, ok := goDeclaredWait(m); ok {
				fmt.Fprintf(b, "if w,ok:=ctx.Value(\"openabstractions.declared-wait\").(interface{DeclaredWait(time.Duration,func(bool)error)error});ok{var payload Raw;err=w.DeclaredWait(%s,func(expired bool)error{%sh,done:=d.handler(ctx,v);defer done();var e error;payload,e=d.invoke%s(h,args);return e});return serviceReply(v,payload,err)};", limit.duration, limit.expire, goName(m.Name))
			}
			fmt.Fprintf(b, "h,done:=d.handler(ctx,v);defer done();payload,err:=d.invoke%s(h,args);return serviceReply(v,payload,err)\n", goName(m.Name))
		}
		b.WriteString("default:return serviceReply(v,\"\",DispatchError(\"unknown_method\"))}\n}\n")
		if goParkedPreflightService(svc) {
			goParkedPreflight(b, s, svc)
		}
		for _, m := range svc.Methods {
			if m.Oneway {
				continue
			}
			fmt.Fprintf(b, "func(d *%sDispatcher)invoke%s(h %s,args *%s)(payload Raw,err error){\n", svc.Name, goName(m.Name), svc.Name, argsName(svc, m))
			fmt.Fprintf(b, "defer func(){if p:=recover();p!=nil{payload=\"\";if _,ok:=p.(*Refusal);ok{err=&ServiceError{Code:ServiceErrorCodeInvalidResult}}else{handlerPanic(%q,%q,p);err=&ServiceError{Code:ServiceErrorCodeInternal,Message:\"handler failed\"}}}}()\n", svc.WireName, m.Name)
			goInvokeHandler(b, s, m)
			b.WriteString("if err!=nil{return}\n")
			emitResultPostcondition(b, m, "go", "result")
			fmt.Fprintf(b, "value:=%s{", resultName(svc, m))
			if m.Result.Type != "void" {
				b.WriteString("Value:result,")
			}
			b.WriteString("}\n")
			fmt.Fprintf(b, "payload=Raw(enc%s(nil,&value,%s));r:=&reader{buf:[]byte(payload),depth:1};r.ws();if _,e:=r.decode%s();e!=nil{payload=\"\";err=&ServiceError{Code:ServiceErrorCodeInvalidResult};return};r.ws();if r.pos!=len(r.buf){payload=\"\";err=&ServiceError{Code:ServiceErrorCodeInvalidResult}};return\n}\n", resultName(svc, m), "1", resultName(svc, m))
		}
		goRequestStreamDispatch(b, s, svc)
	}
}

const goDescriptionCapabilities = `
func descriptionCapabilities(description EndpointDescription, contract string) map[string]bool {
	if description.Outcome != EndpointDescriptionOutcomeDescribed { return nil }
	var selected *EndpointServiceState
	for i := range description.Services {
		service := &description.Services[i]
		if service.Service != contract { continue }
		if selected != nil { return nil }
		selected = service
	}
	if selected == nil || selected.Readiness != EndpointServiceReadinessReady { return nil }
	arguments := make(map[string]bool)
	for key, value := range selected.Capabilities { if value == "true" { arguments[key] = true } }
	return arguments
}
`

func goServiceClientArguments(b *strings.Builder, svc Service, m Method) {
	fmt.Fprintf(b, "args:=%s{", argsName(svc, m))
	for _, f := range legacyServiceMethod(m).Args {
		fmt.Fprintf(b, "%s:%s,", exported(f.Ident("go")), goParam(f, goReservedLocals))
	}
	b.WriteString("}\n")
}

func goExtendedOptional(s *Definition, f Field) (string, bool) {
	t := goType(s, f)
	if strings.HasPrefix(t, "*") || f.Type == "binary" {
		return t, false
	}
	return "*" + t, true
}

func goExtendedClient(b *strings.Builder, s *Definition, svc Service, m Method, f Field) {
	send := "send" + goName(m.Name)
	goServiceClientArguments(b, svc, m)
	fmt.Fprintf(b, "return c.%s(args)\n}\n", send)

	t, wrap := goExtendedOptional(s, f)
	argument := goParam(f, goReservedLocals)
	params := appendServiceArgument(goArgs(s, legacyServiceMethod(m), true), argument+" "+t)
	fmt.Fprintf(b, "// %s requires the extension in the retained session's Describe result.\nfunc(c *%sClient)%s(%s)%s{\n", extendedServiceName(m, f), svc.Name, extendedServiceName(m, f), params, goReturn(s, m, true))
	fmt.Fprintf(b, "if !c.describedArguments[%q]{err=DispatchError(\"unknown_field\");return}\n", serviceArgumentCapability(m, f))
	goServiceClientArguments(b, svc, m)
	field := exported(f.Ident("go"))
	if wrap {
		fmt.Fprintf(b, "if %s!=nil{args.%s=*%s}\n", argument, field, argument)
	} else {
		fmt.Fprintf(b, "args.%s=%s\n", field, argument)
	}
	fmt.Fprintf(b, "return c.%s(args)\n}\nfunc(c *%sClient)%s(args %s)%s{\n", send, svc.Name, send, argsName(svc, m), goReturn(s, m, true))
}

func goInvokeHandler(b *strings.Builder, s *Definition, m Method) {
	assign := "err="
	if m.Result.Type != "void" {
		fmt.Fprintf(b, "var result %s;", goType(s, m.Result))
		assign = "result,err="
	}
	legacy := legacyServiceMethod(m)
	call := callArgs(legacy, "go")
	if f, ok := serviceOptionalTail(m); ok {
		name := extendedServiceName(m, f)
		field := "args." + exported(f.Ident("go"))
		optType, wrap := goExtendedOptional(s, f)
		value := field
		if wrap {
			value = "optional"
			fmt.Fprintf(b, "var optional %s;if %s{optional=&%s};", optType, goPresent(s, f, field), field)
		}
		params := appendServiceArgument(goArgs(s, legacy, false), "_ "+optType)
		fmt.Fprintf(b, "if extended,ok:=h.(interface{%s(%s)%s});ok{%sextended.%s(%s)}else{", name, params, goReturn(s, m, false), assign, name, appendServiceArgument(call, value))
	}
	fmt.Fprintf(b, "%sh.%s(%s);", assign, goName(m.Name), call)
	if _, ok := serviceOptionalTail(m); ok {
		b.WriteString("};")
	}
}

// goHandlerPanic is emitted with every replying dispatcher. A recovered
// handler panic answers internal "handler failed" and
// writes the service, method, panic value and stack to standard error, which
// the runtime captures as the process log. When the program installed its own
// log/slog handler, the same panic also goes to that handler as one ERROR
// record with the crash attributes of logging LOG-S18, on its own goroutine
// so a slow handler never delays the reply. A program that adopted OA logging
// sends it to the logging service; the OA runtime installs its own handler
// for the same (serve/runtime_crash.go). A handler a package's dependency
// installs during its own init, before this package's init, is not seen.
// The builtin print needs no import; runtime/debug and log/slog are the
// imports it adds (goImports).
const goHandlerPanic = `
// handlerPanicSlog is log/slog's handler as this package found it; a program
// that replaces it receives handler panics (logging LOG-S18).
var handlerPanicSlog = slog.Default().Handler()

// handlerPanic writes a recovered handler panic and its stack to standard
// error, and to the program's own slog handler when it installed one.
func handlerPanic(service,method string,p interface{}){
 value:="a value that is neither a string nor an error"
 func(){defer func(){_=recover()}();switch v:=p.(type){case string:value=v;case error:value=v.Error();case interface{String()string}:value=v.String()}}()
 stack:=string(debug.Stack())
 print(service," ",method,": handler panic: ",value,"\n",stack)
 go func(){defer func(){_=recover()}();if slog.Default().Handler()!=handlerPanicSlog{slog.Error("handler panic","crash.kind","panic","crash.source","dispatcher","crash.service",service,"crash.method",method,"crash.value",value,"crash.stack",stack)}}()
}
`

// Optional metadata lookup leaves ServedService and wire carriers unchanged.
const goRemoteProfile = `
// RemoteMethodProfile reads generated dispatch metadata. Missing or unknown metadata is local.
// The profile grants no authority and promises no retry safety.
func RemoteMethodProfile(service interface{},contract,method string)string{
 if provider,ok:=service.(interface{RemoteMethodProfile(string,string)(string,bool)});ok{
  profile,known:=provider.RemoteMethodProfile(contract,method)
  if known{switch profile{case "local","see","call","delegate","person":return profile}}
 }
 return "local"
}
`

// goContextTransport is emitted once with a definition's services. Every
// generated client's WithContext sends its calls through it.
const goContextTransport = `
// contextTransport sends each frame under one context. A context already done
// sends nothing; otherwise the frame goes through the transport's
// ExchangeFrameContext or WriteFrameContext when it has them, as
// listen.FrameClient does, or its ExchangeFrame or WriteFrame.
type contextTransport struct{transport interface{};ctx context.Context}
func withContext(transport interface{},ctx context.Context)contextTransport{if c,ok:=transport.(contextTransport);ok{transport=c.transport};return contextTransport{transport:transport,ctx:ctx}}
func(c contextTransport)ExchangeFrame(frame []byte)([]byte,error){
 if err:=c.ctx.Err();err!=nil{return nil,err}
 if t,ok:=c.transport.(interface{ExchangeFrameContext(context.Context,[]byte)([]byte,error)});ok{return t.ExchangeFrameContext(c.ctx,frame)}
 t,ok:=c.transport.(interface{ExchangeFrame([]byte)([]byte,error)});if !ok{return nil,DispatchError("wrong_mode")};return t.ExchangeFrame(frame)
}
func(c contextTransport)ExchangeFrameTimed(frame []byte,timed func(int64)([]byte,error))([]byte,error){
 if err:=c.ctx.Err();err!=nil{return nil,err}
 if t,ok:=c.transport.(interface{ExchangeFrameTimedContext(context.Context,[]byte,func(int64)([]byte,error))([]byte,error)});ok{return t.ExchangeFrameTimedContext(c.ctx,frame,timed)}
 return c.ExchangeFrame(frame)
}
func(c contextTransport)WriteFrame(frame []byte)error{
 if err:=c.ctx.Err();err!=nil{return err}
 if t,ok:=c.transport.(interface{WriteFrameContext(context.Context,[]byte)error});ok{return t.WriteFrameContext(c.ctx,frame)}
 t,ok:=c.transport.(interface{WriteFrame([]byte)error});if !ok{return DispatchError("wrong_mode")};return t.WriteFrame(frame)
}
`

// goCallWaitTransport widens a transport's own time limit by the wait a call
// declares, as a resolver widens it by the longest (resolve_go.go).
const goCallWaitTransport = `
// withCallWait is t with its own time limit widened by wait, the time the
// receiver may hold this call's reply: a transport offering WithCallWait, as
// listen.FrameClient does, gains the wait; any other is unchanged, and the
// caller's context deadline stays the whole budget.
func withCallWait(t interface{},wait time.Duration)interface{}{if w,ok:=t.(interface{WithCallWait(time.Duration)any});ok&&wait>0{return w.WithCallWait(wait)};return t}
func(c contextTransport)WithCallWait(wait time.Duration)any{return contextTransport{transport:withCallWait(c.transport,wait),ctx:c.ctx}}
`

// goCallWait is the Go expression of the wait m declares: its i64 wait_ms
// argument, the argument a resolver widens a service's limit by (resolve.go).
func goCallWait(m Method) (string, bool) {
	if callWaitField(m) == nil {
		return "", false
	}
	return "time.Duration(args.WaitMs)*time.Millisecond", true
}

func goHasCallWait(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if callWaitField(m) != nil {
				return true
			}
		}
	}
	return false
}

// endpointWireName is the base-protocol service every generated dispatcher
// answers beside its own (idl/LANGUAGE.md DEF-S2).
const endpointWireName = "abstraction.facade/endpoint@1"

// goEndpoint answers abstraction.facade/endpoint@1 Describe for any generated
// dispatcher. Its reply is written here, in the record shape facade.thrift
// declares, so no generated package depends on the facade's.
const goEndpoint = `
// EndpointContract is abstraction.facade/endpoint@1, which every dispatcher
// answers beside its own service.
const EndpointContract = "abstraction.facade/endpoint@1"
const EndpointV2Contract = "abstraction.facade/endpoint@2"

// DescribedService is a dispatcher of any generated package, as
// abstraction.facade/endpoint@1 Describe lists it.
type DescribedService interface{DescribeService()(contract string,ready bool,why string)}

// DescribeEndpoint answers an abstraction.facade/endpoint@1 Describe frame for
// an endpoint hosting services, in that order. program and version are the
// provider's own display name and version, never authority. A frame for another
// service reads unknown_service.
func DescribeEndpoint(frame []byte,program,version string,services ...DescribedService)([]byte,error){
 return DescribeEndpointWithChecks(frame,program,version,nil,services...)
}

// DescribeEndpointWithChecks projects already captured producer observations.
// It performs no verification, reconciliation or readiness inference.
func DescribeEndpointWithChecks(frame []byte,program,version string,checks []EndpointProducerCheck,services ...DescribedService)([]byte,error){
 v,err:=servicePayload(frame);if err!=nil{return nil,err}
 if v.Service!=EndpointContract&&v.Service!=EndpointV2Contract{return serviceReply(v,"",DispatchError("unknown_service"))}
 if v.Method!="Describe"{return serviceReply(v,"",DispatchError("unknown_method"))}
 r:=&reader{buf:[]byte(v.Arguments)};r.ws();empty:=false;if r.pos<len(r.buf)&&r.buf[r.pos]=='{'{r.pos++;r.ws();if r.pos<len(r.buf)&&r.buf[r.pos]=='}'{r.pos++;r.ws();empty=r.pos==len(r.buf)}}
 if !empty{return serviceReply(v,"",&Refusal{Word:"unknown_field"})}
 if v.Service==EndpointV2Contract{return describeEndpointV2(v,program,version,checks,services...)}
 out:=append([]byte(nil),"{\"value\":{\"outcome\":\"described\",\"program\":"...);out=esc(out,program);out=append(out,",\"version\":"...);out=esc(out,version);out=append(out,",\"services\":["...)
 for i,service:=range services{
  contract,ready,why:=service.DescribeService();readiness:="ready";if ready{why=""}else{readiness="not_ready"}
  var guarantees []string;var capabilities map[string]string
  if described,ok:=service.(interface{DescribeServiceMetadata()([]string,map[string]string)});ok{guarantees,capabilities=described.DescribeServiceMetadata()}
  if i>0{out=append(out,',')};out=append(out,"{\"contract\":"...);out=esc(out,contract);out=append(out,",\"readiness\":\""+readiness+"\",\"why\":"...);out=esc(out,why)
  out=append(out,",\"guarantees\":["...);for j,guarantee:=range guarantees{if j>0{out=append(out,',')};out=esc(out,guarantee)}
  out=append(out,"],\"capabilities\":{"...);for j,key:=range sortedKeys(capabilities){if j>0{out=append(out,',')};out=esc(out,key);out=append(out,':' );out=esc(out,capabilities[key])};out=append(out,"}}"...)
 }
 return serviceReply(v,Raw(append(out,"]}}"...)),nil)
}

// ServedService is a dispatcher of any generated package that ServeEndpoint
// routes frames to by its wire name.
type ServedService interface{DescribedService;ServiceContract()string}

// ServeEndpoint answers one request-response frame for an endpoint hosting
// services. A Describe frame lists all of them in the order given; any other
// frame goes to the service it names. A service that takes only one-way frames
// reads wrong_mode, and a frame naming none of them reads unknown_service.
func ServeEndpoint(frame []byte,program,version string,services ...ServedService)([]byte,error){
 return ServeEndpointWithChecks(frame,program,version,nil,services...)
}

// ServeEndpointWithChecks supplies one program-level observation list.
func ServeEndpointWithChecks(frame []byte,program,version string,checks []EndpointProducerCheck,services ...ServedService)([]byte,error){
 return serveEndpoint(context.Background(),frame,program,version,checks,services...)
}

// ServeEndpointContext is ServeEndpoint under the transport's call context,
// which ends when the caller's connection closes. Each service answers
// through its ExchangeFrameContext, whose handler runs under ctx ending also
// at the caller's timeout_ms.
func ServeEndpointContext(ctx context.Context,frame []byte,program,version string,services ...ServedService)([]byte,error){
 return serveEndpoint(ctx,frame,program,version,nil,services...)
}

func serveEndpoint(ctx context.Context,frame []byte,program,version string,checks []EndpointProducerCheck,services ...ServedService)([]byte,error){
 v,err:=servicePayload(frame);if err!=nil{return nil,err}
 if v.Service==EndpointContract||v.Service==EndpointV2Contract{described:=make([]DescribedService,len(services));for i,service:=range services{described[i]=service};return DescribeEndpointWithChecks(frame,program,version,checks,described...)}
 for _,service:=range services{
  if service.ServiceContract()!=v.Service{continue}
  if exchanger,ok:=service.(interface{ExchangeFrameContext(context.Context,[]byte)([]byte,error)});ok{return exchanger.ExchangeFrameContext(ctx,frame)}
  if exchanger,ok:=service.(interface{ExchangeFrame([]byte)([]byte,error)});ok{return exchanger.ExchangeFrame(frame)}
  return serviceReply(v,"",DispatchError("wrong_mode"))
 }
 return serviceReply(v,"",DispatchError("unknown_service"))
}

func describeEndpointV2(v *OAServiceFrame,program,version string,checks []EndpointProducerCheck,services ...DescribedService)(out []byte,err error){
 bounded:=func()([]byte,error){description:=EndpointDescription{Outcome:EndpointDescriptionOutcomeUnavailable,Reason:"bound:reply_bytes"};payload:=encEndpointDescriptionResult(nil,&EndpointDescriptionResult{Value:description},1);return serviceReply(v,Raw(payload),nil)}
 defer func(){if p:=recover();p!=nil{if _,ok:=p.(*Refusal);ok{out,err=bounded();return};panic(p)}}()
 description:=EndpointDescription{Outcome:EndpointDescriptionOutcomeDescribed,Program:program,Version:version,Checks:checks}
 for _,service:=range services{
  contract,ready,why:=service.DescribeService();readiness:=EndpointServiceReadinessNotReady;if ready{readiness=EndpointServiceReadinessReady;why=""}
  state:=EndpointServiceState{Service:contract,Readiness:readiness,Reason:why}
  if metadata,ok:=service.(interface{DescribeServiceMetadata()([]string,map[string]string)});ok{state.Guarantees,state.Capabilities=metadata.DescribeServiceMetadata()}
  if hashed,ok:=service.(interface{DescribeServiceDefinitionHash()string});ok{state.DefinitionHash=hashed.DescribeServiceDefinitionHash()}else{description=EndpointDescription{Outcome:EndpointDescriptionOutcomeUnsupported,Reason:"unsupported:not_implemented"};break}
  description.Services=append(description.Services,state)
 }
 payload:=encEndpointDescriptionResult(nil,&EndpointDescriptionResult{Value:description},1)
 r:=&reader{buf:payload,depth:1};if _,err:=r.decodeEndpointDescriptionResult();err!=nil{return bounded()}
 out,err=serviceReply(v,Raw(payload),nil);if err==nil&&len(out)>1048576{return bounded()};return out,err
}
`

// The opt-in remote boundary uses the same frame/reply owners as local serving.
// Only a definition that owns endpoint@1 can supply implicit Describe metadata.
func goEndpointRemote(b *strings.Builder, s *Definition) {
	b.WriteString(`
// ServeEndpointRemote admits a validated request before its selected handler.
// The receiving runtime supplies trusted services and the live authority check.
// Missing metadata is local. This helper grants no authority and retries nothing.
func ServeEndpointRemote(frame []byte,program,version string,admit func(contract,method,profile string)error,services ...ServedService)([]byte,error){
 v,err:=servicePayload(frame);if err!=nil{return nil,err}
 authorize:=func(profile string)(err error){
  switch profile{case "see","call","delegate":case "person":return &ServiceError{Code:"forbidden",Message:"remote:person_only"};default:return &ServiceError{Code:"unsupported",Message:"remote:local_only"}}
  if admit==nil{return &ServiceError{Code:"forbidden",Message:"remote admission required"}}
  defer func(){if p:=recover();p!=nil{handlerPanic(v.Service,v.Method+" admission",p);err=&ServiceError{Code:ServiceErrorCodeInternal,Message:"handler failed"}}}()
  return admit(v.Service,v.Method,profile)
 }
 if v.Service==EndpointContract||v.Service==EndpointV2Contract{
  if v.Method!="Describe"{return serviceReply(v,"",DispatchError("unknown_method"))}
  profile:="local";selected:=false
  for _,service:=range services{if service.ServiceContract()==v.Service{profile=RemoteMethodProfile(service,v.Service,v.Method);selected=true;break}}
`)
	for _, service := range s.Services {
		if service.WireName == endpointWireName || service.WireName == "abstraction.facade/endpoint@2" {
			fmt.Fprintf(b, "if !selected&&v.Service==%q{profile=RemoteMethodProfile(&%sDispatcher{},v.Service,v.Method)}\n", service.WireName, service.Name)
		}
	}
	b.WriteString(`
  _=selected
  if err:=authorize(profile);err!=nil{return serviceReply(v,"",err)}
  described:=make([]DescribedService,len(services));for i,service:=range services{described[i]=service}
  return DescribeEndpoint(frame,program,version,described...)
 }
 for _,service:=range services{
  if service.ServiceContract()!=v.Service{continue}
  exchanger,ok:=service.(interface{ExchangeFrame([]byte)([]byte,error)});if !ok{return serviceReply(v,"",DispatchError("wrong_mode"))}
  if err:=authorize(RemoteMethodProfile(service,v.Service,v.Method));err!=nil{return serviceReply(v,"",err)}
  return exchanger.ExchangeFrame(frame)
 }
 return serviceReply(v,"",DispatchError("unknown_service"))
}
`)
}

func cppService(b *strings.Builder, s *Definition) {
	if len(s.Services) == 0 {
		return
	}
	emitDecodedCleanupPrimitive(b, s, "cpp")
	b.WriteString(`
struct FrameWriter{virtual ~FrameWriter()=default;virtual void write_frame(std::string_view frame)=0;};
struct DispatchError:std::runtime_error{using std::runtime_error::runtime_error;};
namespace detail {
inline OAServiceFrame service_payload(std::string_view frame){Reader r{frame};r.skip_ws();auto v=decode_oa_service_frame(r);r.skip_ws();if(r.pos!=r.buf.size())r.refuse("trailing_bytes");if(v.version!=1)throw DispatchError("unknown_version");return v;}
}  // namespace detail
`)
	if len(s.Services) > 1 {
		b.WriteString("// Validates the request envelope and version; dispatchers validate typed arguments.\ninline std::string service_name(std::string_view frame){return detail::service_payload(frame).service;}\n")
	}
	if hasReplies(s) {
		b.WriteString(`
struct FrameExchanger{virtual ~FrameExchanger()=default;virtual std::string exchange_frame(std::string_view frame)=0;};
struct ServiceError:std::runtime_error{std::string code,message;ServiceError(std::string c,std::string m):std::runtime_error(m.empty()?c:m),code(c),message(m){}};
namespace detail {
// The bytes the encoder writes in place of a request's closing LF and } when
// it carries timeout_ms, up to the value, and the closing bytes: the
// depth-zero envelope writes timeout_ms last.
inline const std::pair<std::string,std::string>& service_timed(){
 static const std::pair<std::string,std::string> parts=[]{
  OAServiceFrame v;v.version=1;v.service="a.b/c@1";v.method="M";v.arguments="{}";
  std::string plain,timed;enc_oa_service_frame(plain,v,0);v.timeout_ms=0;enc_oa_service_frame(timed,v,0);
  const auto cut=plain.size()-2;
  if(plain.size()<2||plain.compare(cut,2,"\n}")!=0||timed.compare(0,cut,plain,0,cut)!=0||timed.size()<cut+3||timed.compare(timed.size()-3,3,"0\n}")!=0)throw DispatchError("malformed");
  return std::pair<std::string,std::string>(timed.substr(cut,timed.size()-3-cut),timed.substr(timed.size()-2));
 }();
 return parts;
}
// Rebuilds the one encoded request with the remaining milliseconds when the
// transport writes it to a peer that reads timeout_ms.
struct ServiceRetime {
 std::string_view frame;
 void operator()(std::uint32_t remaining_ms,std::string& rebuilt) const {
  const auto& [insert,tail]=service_timed();
  if(frame.size()<tail.size()||frame.substr(frame.size()-tail.size())!=tail)throw DispatchError("malformed");
  rebuilt.assign(frame.data(),frame.size()-tail.size());
  rebuilt+=insert;rebuilt+=std::to_string(remaining_ms);rebuilt+=tail;
 }
};
template<class Transport,class Access=::abstraction::ipc::detail::GeneratedFrameCall>
auto exchange_service_frame(Transport& transport,std::string_view frame,OAServiceFrame&,int)
 -> decltype(Access::exchange(transport,frame,ServiceRetime{frame})) {
 return Access::exchange(transport,frame,ServiceRetime{frame});
}
template<class Transport>
decltype(auto) exchange_service_frame(Transport& transport,std::string_view frame,OAServiceFrame&,long) {
 return transport.exchange_frame(frame);
}
inline Raw service_response(std::string_view frame,std::string_view service,std::string_view method){
 Reader r{frame};r.skip_ws();auto v=decode_oa_service_reply(r);r.skip_ws();if(r.pos!=r.buf.size())r.refuse("trailing_bytes");if(v.version!=1)throw DispatchError("unknown_version");if(v.service!=service||v.method!=method)throw DispatchError("mismatched_response");
 if(!v.ok){Reader e{v.payload};e.depth=1;e.skip_ws();auto error=decode_oa_service_error(e);e.skip_ws();if(e.pos!=e.buf.size())e.refuse("trailing_bytes");if(error.code.empty())throw DispatchError("invalid_error");throw ServiceError(error.code,error.message);}return v.payload;
}
inline std::string service_reply(const OAServiceFrame& request,const Raw& payload,const ServiceError* error=nullptr){
 OAServiceReply reply;reply.version=1;reply.service=request.service;reply.method=request.method;reply.ok=error==nullptr;reply.payload=payload;
 if(error){OAServiceError e;e.code=error->code.empty()?"internal":error->code;e.message=error->code.empty()?"handler failed":error->message;reply.payload.clear();enc_oa_service_error(reply.payload,e,1);}
 std::string frame;enc_oa_service_reply(frame,reply,0);Reader r{frame};r.skip_ws();decode_oa_service_reply(r);return frame;
}
}  // namespace detail
// The context a handler call runs under (abstraction-ipc IPC-A1, IPC-D5):
// the caller's remaining time the frame carried as timeout_ms, and a flag the
// receiver sets when the caller's connection closes. A handler reads it
// through call_context() and stops its work once done().
struct CallContext{
 std::optional<std::chrono::steady_clock::time_point> deadline;
 const std::atomic<bool>* closed=nullptr;
 // Time left before the deadline, never below zero; none without one.
 std::optional<std::chrono::milliseconds> remaining()const{if(!deadline)return std::nullopt;auto left=std::chrono::duration_cast<std::chrono::milliseconds>(*deadline-std::chrono::steady_clock::now());return left.count()<0?std::chrono::milliseconds(0):left;}
 // Whether the caller's deadline passed or its connection closed.
 bool done()const{if(closed&&closed->load())return true;return deadline&&std::chrono::steady_clock::now()>=*deadline;}
};
namespace detail {
inline thread_local const CallContext* current_call=nullptr;
struct CallScope{const CallContext* prior;explicit CallScope(const CallContext* c):prior(current_call){current_call=c;}~CallScope(){current_call=prior;}CallScope(const CallScope&)=delete;CallScope& operator=(const CallScope&)=delete;};
inline CallContext call_context_of(const OAServiceFrame& v,const std::atomic<bool>* closed){CallContext c;c.closed=closed;if(v.timeout_ms&&*v.timeout_ms<=std::int64_t(86400000)*36500){auto ms=*v.timeout_ms<0?0:*v.timeout_ms;c.deadline=std::chrono::steady_clock::now()+std::chrono::milliseconds(ms);}return c;}
}  // namespace detail
// The CallContext of the handler call running on this thread; outside one, a
// context with no deadline that never closes.
inline CallContext call_context(){return detail::current_call?*detail::current_call:CallContext{};}
`)
	}
	if hasReplies(s) {
		b.WriteString(cppEndpoint)
	}
	if hasServiceExtension(s) {
		b.WriteString(cppDescriptionCapabilities)
	}
	if goHasCallWait(s) {
		b.WriteString(`
namespace detail {
// The transport with its own time limit widened by wait_ms, the time the
// receiver may hold this call's reply, when it offers with_call_wait as
// ipc::FrameTransport does; any other transport is used as it is.
template<class Transport>
auto with_call_wait(Transport& transport,std::int64_t wait_ms,int)->decltype(transport.with_call_wait(std::uint32_t{})){return transport.with_call_wait(wait_ms<=0?0u:wait_ms>std::int64_t(UINT32_MAX)?UINT32_MAX:std::uint32_t(wait_ms));}
template<class Transport>
Transport& with_call_wait(Transport& transport,std::int64_t,long){return transport;}
}  // namespace detail
`)
	}
	cppListTypes(b, s)
	for _, svc := range s.Services {
		cppServiceInterface(b, s, svc)
		fmt.Fprintf(b, "template<class Transport>struct %sClient:%s{Transport& transport_;explicit %sClient(Transport&t):transport_(t){}\n", svc.Name, svc.Name, svc.Name)
		if svcHasExtension(svc) {
			fmt.Fprintf(b, "private:\nstd::map<std::string,std::string> described_arguments_;\npublic:\n// with_description uses the Describe result of this retained session.\n%sClient with_description(const EndpointDescription& description)const{%sClient client(transport_);client.described_arguments_=detail::description_arguments(description,%q);return client;}\n", svc.Name, svc.Name, svc.WireName)
		}
		for _, m := range svc.Methods {
			legacy := legacyServiceMethod(m)
			fmt.Fprintf(b, "%s %s(%s)override{detail::%s args;\n", cppReturn(s, m), cppMethod(m), cppArgs(s, legacy), argsName(svc, m))
			cppServiceClientArguments(b, legacy)
			f, optional := serviceOptionalTail(m)
			if optional {
				cppExtendedClient(b, s, svc, m, f)
			}
			fmt.Fprintf(b, "detail::OAServiceFrame v;v.version=1;v.service=%s;v.method=%s;detail::enc_%s(v.arguments,args,%s);std::string frame;detail::enc_oa_service_frame(frame,v,0);Raw().swap(v.arguments);detail::service_payload(frame);\n", strconv.Quote(svc.WireName), strconv.Quote(m.Name), cppFn(argsName(svc, m)), "1")
			if m.Oneway {
				b.WriteString("transport_.write_frame(frame);}\n")
				continue
			}
			exchange := "auto response=detail::exchange_service_frame(transport_,frame,v,0);"
			if f := callWaitField(m); f != nil {
				exchange = "auto&& waiting=detail::with_call_wait(transport_,args." + f.Ident("cpp") + ",0);auto response=detail::exchange_service_frame(waiting,frame,v,0);"
			}
			payload := "auto payload=detail::service_response(response,v.service,v.method);"
			if older, ok := olderMethod(svc, m); ok {
				// An earlier receiver answers before it acts; it serves the older method once.
				payload = fmt.Sprintf("Raw payload;try{payload=detail::service_response(response,v.service,v.method);}catch(const ServiceError& older){if(older.code!=\"unknown_method\")throw;return %s(%s);}", cppMethod(older), olderArgs(m, older, func(f Field) string { return "std::move(args." + f.Ident("cpp") + ")" }))
			}
			fmt.Fprintf(b, "%s%sdetail::Reader r{payload};r.depth=1;r.skip_ws();auto result=detail::decode_%s(r);r.skip_ws();if(r.pos!=r.buf.size())r.refuse(\"trailing_bytes\");\n", exchange, payload, cppFn(resultName(svc, m)))
			if m.Result.Type != "void" {
				emitClientResultPostcondition(b, m, "cpp", "result.value")
				b.WriteString("return result.value;\n")
			}
			b.WriteString("}\n")
			if optional {
				b.WriteString("public:\n")
			}
		}
		cppObserve(b, s, svc)
		cppList(b, s, svc)
		b.WriteString("};\n")
		cppCrashHook(b, s, svc)
		capability := ""
		if prefix, profile, ok := strings.Cut(svc.WireName, "/"); ok && prefix != "" && profile != "" && !strings.ContainsAny(prefix, " \t\r\n\x00") {
			capability = prefix
		}
		fmt.Fprintf(b, "struct %sService{inline static constexpr std::string_view kWireName=%s;inline static constexpr std::string_view kCapability=%s;template<class Transport>using Client=%sClient<Transport>;};\n", svc.Name, strconv.Quote(svc.WireName), strconv.Quote(capability), svc.Name)
		base := "FrameWriter"
		if svcReplies(svc) {
			base += ",FrameExchanger"
		}
		fmt.Fprintf(b, "struct %sDispatcher:%s{%s&handler;explicit %sDispatcher(%s&h):handler(h){}\n", svc.Name, base, svc.Name, svc.Name, svc.Name)
		if hasReplies(s) {
			fmt.Fprintf(b, "// A handler whose own type has ready(), returning a pair of bool and std::string, reports its readiness through describe_service.\ntemplate<class H,class=decltype(static_cast<%s&>(*static_cast<H*>(nullptr)))>explicit %sDispatcher(H&h):handler(h),ready_self_(&h),ready_hook_(detail::ready_hook<H>(0)),metadata_hook_(detail::metadata_hook<H>(0)){}\n", svc.Name, svc.Name)
			fmt.Fprintf(b, "// This dispatcher's service as abstraction.facade/endpoint@1 Describe lists it.\nDescribedService describe_service()const{DescribedService s{%s,true,std::string()};if(ready_hook_){s.ready=ready_hook_(ready_self_,s.why);if(s.ready)s.why.clear();}return s;}\n", strconv.Quote(svc.WireName))
		}
		if hasReplies(s) {
			fmt.Fprintf(b, "std::string describe_service_definition_hash()const{return %q;}\n", s.EndpointHashes[svc.WireName])
			b.WriteString("std::pair<std::vector<std::string>,std::map<std::string,std::string>> describe_service_metadata()const{if(metadata_hook_)return metadata_hook_(ready_self_);return {};}\n")
		}
		fmt.Fprintf(b, "void write_frame(std::string_view frame)override{auto v=detail::service_payload(frame);if(v.service!=%q)throw DispatchError(\"unknown_service\");\n", svc.WireName)
		for _, m := range svc.Methods {
			fmt.Fprintf(b, "if(v.method==%q){\n", m.Name)
			if !m.Oneway {
				b.WriteString("throw DispatchError(\"wrong_mode\");}\n")
				continue
			}
			fmt.Fprintf(b, "detail::Reader r{v.arguments};r.depth=1;r.skip_ws();auto args=detail::decode_%s(r);r.skip_ws();if(r.pos!=r.buf.size())r.refuse(\"trailing_bytes\");", cppFn(argsName(svc, m)))
			if len(m.Args) == 0 {
				b.WriteString("(void)args;")
			}
			fmt.Fprintf(b, "handler.%s(%s);return;}\n", cppMethod(m), callArgs(m, "cpp"))
		}
		b.WriteString("throw DispatchError(\"unknown_method\");}\n")
		if svcReplies(svc) {
			describe := ""
			if svc.WireName != endpointWireName {
				describe = "if(v.service==kEndpointContract)return describe_endpoint(frame,std::string(),std::string(),*this);"
			}
			if svc.WireName != "abstraction.facade/endpoint@2" {
				describe += "if(v.service==kEndpointV2Contract)return describe_endpoint(frame,std::string(),std::string(),*this);"
			}
			b.WriteString("std::string exchange_frame(std::string_view frame)override{return exchange_frame(frame,nullptr);}\n")
			fmt.Fprintf(b, "// Answers frame. closed, a flag the receiver sets when the caller's connection\n// closes, and the frame's timeout_ms make the CallContext the handler reads\n// through call_context().\nstd::string exchange_frame(std::string_view frame,const std::atomic<bool>* closed){auto v=detail::service_payload(frame);%sif(v.service!=%q){ServiceError e(\"unknown_service\",\"\");return detail::service_reply(v,\"\",&e);}\nconst CallContext call=detail::call_context_of(v,closed);detail::CallScope scope(&call);\ntry{\n", describe, svc.WireName)
			for _, m := range svc.Methods {
				fmt.Fprintf(b, "if(v.method==%q){\n", m.Name)
				if m.Oneway {
					b.WriteString("throw ServiceError(\"wrong_mode\",\"\");}\n")
					continue
				}
				fmt.Fprintf(b, "detail::Reader r{v.arguments};r.depth=1;r.skip_ws();auto args=detail::decode_%s(r);r.skip_ws();if(r.pos!=r.buf.size())r.refuse(\"trailing_bytes\");auto payload=invoke_%s(args);return detail::service_reply(v,payload);}\n", cppFn(argsName(svc, m)), cppMethod(m))
			}
			b.WriteString("throw ServiceError(\"unknown_method\",\"\");}catch(const ServiceError&e){return detail::service_reply(v,\"\",&e);}catch(const Refusal&e){ServiceError error(e.word,\"\");return detail::service_reply(v,\"\",&error);}\n}\n")
			b.WriteString("private:\n")
			for _, m := range svc.Methods {
				if m.Oneway {
					continue
				}
				fmt.Fprintf(b, "Raw invoke_%s(const detail::%s&args){\n", cppMethod(m), argsName(svc, m))
				if len(m.Args) == 0 {
					b.WriteString("(void)args;\n")
				}
				if m.Result.Type != "void" {
					fmt.Fprintf(b, "%s result{};\n", cppReturn(s, m))
				}
				b.WriteString("try{\n")
				if m.Result.Type != "void" {
					b.WriteString("result=")
				}
				method, call := cppMethod(m), callArgs(legacyServiceMethod(m), "cpp")
				if f, ok := serviceOptionalTail(m); ok {
					method = cppIdent(extendedServiceName(m, f))
					field := "args." + f.Ident("cpp")
					value := field
					if typeName := cppType(s, f); !strings.HasPrefix(typeName, "std::optional<") {
						value = cppPresent(s, f, field) + "?" + cppExtendedOptional(s, f) + "{" + field + "}:std::nullopt"
					}
					call = appendServiceArgument(call, value)
				}
				fmt.Fprintf(b, "handler.%s(%s);\n", method, call)
				b.WriteString("}catch(const ServiceError&){throw;}catch(...){throw ServiceError(\"internal\",\"handler failed\");}\ntry{\n")
				emitResultPostcondition(b, m, "cpp", "result")
				fmt.Fprintf(b, "detail::%s value;\n", resultName(svc, m))
				if m.Result.Type != "void" {
					b.WriteString("value.value=result;\n")
				}
				fmt.Fprintf(b, "Raw payload;detail::enc_%s(payload,value,%s);detail::Reader r{payload};r.depth=1;r.skip_ws();detail::decode_%s(r);r.skip_ws();if(r.pos!=r.buf.size())r.refuse(\"trailing_bytes\");return payload;\n", cppFn(resultName(svc, m)), "1", cppFn(resultName(svc, m)))
				b.WriteString("}catch(...){throw ServiceError(\"invalid_result\",\"\");}\n}\n")
			}
		}
		if hasReplies(s) {
			b.WriteString("private:\nvoid* ready_self_=nullptr;\nbool(*ready_hook_)(void*,std::string&)=nullptr;\nstd::pair<std::vector<std::string>,std::map<std::string,std::string>>(*metadata_hook_)(void*)=nullptr;\n")
		}
		b.WriteString("};\n")
	}
}

// cppEndpoint answers abstraction.facade/endpoint@1 Describe for any generated
// C++ dispatcher, in the record shape facade.thrift declares.
const cppEndpoint = `
// The base-protocol service every dispatcher answers beside its own.
inline constexpr std::string_view kEndpointContract="abstraction.facade/endpoint@1";
inline constexpr std::string_view kEndpointV2Contract="abstraction.facade/endpoint@2";
// One service an endpoint hosts, as a dispatcher of any generated namespace
// reports it to describe_endpoint.
struct DescribedService{std::string contract;bool ready;std::string why;};
namespace detail {
template<class H>auto ready_hook(int)->decltype((void)static_cast<H*>(nullptr)->ready(),static_cast<bool(*)(void*,std::string&)>(nullptr)){return [](void* h,std::string& why)->bool{auto r=static_cast<H*>(h)->ready();why=r.second;return r.first;};}
template<class H>bool(*ready_hook(long))(void*,std::string&){return nullptr;}
using EndpointMetadata=std::pair<std::vector<std::string>,std::map<std::string,std::string>>;
template<class H>auto metadata_hook(int)->decltype((void)static_cast<H*>(nullptr)->describe_metadata(),static_cast<EndpointMetadata(*)(void*)>(nullptr)){return [](void*h)->EndpointMetadata{return static_cast<H*>(h)->describe_metadata();};}
template<class H>EndpointMetadata(*metadata_hook(long))(void*){return nullptr;}
template<class S>auto described_hash(const S&s,int)->decltype(s.describe_service_definition_hash()){return s.describe_service_definition_hash();}
template<class S>std::string described_hash(const S&,long){return std::string();}
template<class S>auto described_metadata(const S&s,int)->decltype(s.describe_service_metadata()){return s.describe_service_metadata();}
template<class S>std::pair<std::vector<std::string>,std::map<std::string,std::string>> described_metadata(const S&,long){return {};}
}  // namespace detail
// Answers an abstraction.facade/endpoint@1 Describe frame for an endpoint
// hosting services, in that order: each is a dispatcher of any generated
// namespace. program and version are the provider's own display name and
// version, never authority. A frame for another service reads unknown_service.
template<class... Services>std::string describe_endpoint_with_checks(std::string_view frame,const std::string& program,const std::string& version,const std::vector<EndpointProducerCheck>& checks,const Services&... services){
 auto v=detail::service_payload(frame);
 if(v.service!=kEndpointContract&&v.service!=kEndpointV2Contract){ServiceError e("unknown_service","");return detail::service_reply(v,"",&e);}
 if(v.method!="Describe"){ServiceError e("unknown_method","");return detail::service_reply(v,"",&e);}
 detail::Reader r{v.arguments};r.skip_ws();bool empty=false;
 if(r.pos<r.buf.size()&&r.buf[r.pos]=='{'){r.pos++;r.skip_ws();if(r.pos<r.buf.size()&&r.buf[r.pos]=='}'){r.pos++;r.skip_ws();empty=r.pos==r.buf.size();}}
 if(!empty){ServiceError e("unknown_field","");return detail::service_reply(v,"",&e);}
 if(v.service==kEndpointV2Contract){
  auto bounded=[&](){EndpointDescriptionResult result;result.value.outcome=EndpointDescriptionOutcome::Unavailable;result.value.reason="bound:reply_bytes";Raw payload;detail::enc_endpoint_description_result(payload,result,1);return detail::service_reply(v,payload);};
  try{
   EndpointDescriptionResult result;auto& description=result.value;description.outcome=EndpointDescriptionOutcome::Described;description.program=program;description.version=version;description.checks=checks;
   bool supported=true;auto add=[&](const auto& service){auto s=service.describe_service();EndpointServiceState state;state.service=s.contract;state.readiness=s.ready?EndpointServiceReadiness::Ready:EndpointServiceReadiness::NotReady;state.reason=s.ready?std::string():s.why;state.definition_hash=detail::described_hash(service,0);if(state.definition_hash.empty())supported=false;auto metadata=detail::described_metadata(service,0);state.guarantees=metadata.first;state.capabilities=metadata.second;description.services.push_back(state);};
   (void)add;(add(services),...);
   if(!supported){description={};description.outcome=EndpointDescriptionOutcome::Unsupported;description.reason="unsupported:not_implemented";}
   Raw payload;detail::enc_endpoint_description_result(payload,result,1);detail::Reader reader{payload};reader.depth=1;detail::decode_endpoint_description_result(reader);
   auto reply=detail::service_reply(v,payload);if(reply.size()>1048576)return bounded();return reply;
  }catch(const Refusal&){return bounded();}
 }
 try{
  Raw out="{\"value\":{\"outcome\":\"described\",\"program\":";detail::esc(out,program);out+=",\"version\":";detail::esc(out,version);out+=",\"services\":[";
  bool first=true;
  auto add=[&](const auto& s){if(!first)out+=',';first=false;out+="{\"contract\":";detail::esc(out,s.contract);out+=",\"readiness\":\"";out+=s.ready?"ready":"not_ready";out+="\",\"why\":";detail::esc(out,s.why);out+=",\"guarantees\":[],\"capabilities\":{}}";};
  (void)add;
  (add(services.describe_service()),...);
  out+="]}}";
  return detail::service_reply(v,out);
 }catch(const Refusal&e){ServiceError error(e.word,"");return detail::service_reply(v,"",&error);}
}
template<class... Services>std::string describe_endpoint(std::string_view frame,const std::string& program,const std::string& version,const Services&... services){return describe_endpoint_with_checks(frame,program,version,std::vector<EndpointProducerCheck>{},services...);}
`

// cppMethod is a service method's C++ name.
func cppMethod(m Method) string { return cppIdent(m.Name) }

// cppParam is a service argument's C++ parameter name. One the generated
// method body already uses gains a trailing underscore.
func cppParam(f Field) string {
	n := f.Ident("cpp")
	switch n {
	case "args", "v", "frame", "response", "payload", "r", "result", "transport_", "handler", "value", "e", "error":
		return n + "_"
	}
	return n
}

// declaredWait is how generated dispatch runs a method declared as a wait:
// the longest it waits for room, and what it sets when that time ends.
type declaredWait struct{ duration, expire string }

// goDeclaredWait reports whether m is a declared wait: an i64 wait_ms
// argument or waits="true", and not waits="false". A wait_ms method waits for
// room at most wait_ms and then runs with wait_ms 0; another waits for room
// for the caller's time.
func goDeclaredWait(m Method) (declaredWait, bool) {
	if m.Waits == "false" {
		return declaredWait{}, false
	}
	for _, f := range m.Args {
		if f.Name == "wait_ms" && f.Type == "i64" {
			return declaredWait{duration: "time.Duration(args.WaitMs)*time.Millisecond", expire: "if expired{args.WaitMs=0};"}, true
		}
	}
	if m.Waits == "true" {
		return declaredWait{duration: "0"}, true
	}
	return declaredWait{}, false
}
