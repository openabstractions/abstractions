package main

import (
	"fmt"
	"strconv"
	"strings"
)

// validatePythonNames refuses a definition whose Python spelling would collide
// or would not be an identifier. A collision is a generation error naming both
// contract names; a python.name annotation on the field resolves it.
func validatePythonNames(s *Definition) error {
	valid := func(n string) bool {
		if n == "" || namespaceKeyword("python", n) || strings.Contains(n, ".") {
			return false
		}
		for i := 0; i < len(n); i++ {
			if (i == 0 && !isIdentStart(n[i])) || (i > 0 && !isIdent(n[i])) {
				return false
			}
		}
		return true
	}
	for _, st := range s.Structs {
		attrs := map[string]string{}
		if st.PreservesUnknown() {
			attrs["extras"] = "extras"
		}
		for _, f := range st.Fields {
			n := f.Ident("python")
			if !valid(n) || strings.HasPrefix(n, "__") || n == "dataclasses" {
				return fmt.Errorf("invalid Python field identifier %q for %s.%s", n, st.Name, f.Name)
			}
			if prior, ok := attrs[n]; ok {
				return fmt.Errorf("Python field identifier %q is both %s.%s and %s.%s; add python.name to one", n, st.Name, prior, st.Name, f.Name)
			}
			attrs[n] = f.Name
		}
	}
	for _, en := range s.Enums {
		members := map[string]string{}
		for _, m := range en.Members {
			n := upperSnake(m.Name)
			if o, ok := m.Ann["python.name"]; ok {
				n = o
			}
			if !valid(n) || strings.HasPrefix(n, "_") {
				return fmt.Errorf("invalid Python member identifier %q for %s.%s", n, en.Name, m.Name)
			}
			if prior, ok := members[n]; ok {
				return fmt.Errorf("Python member identifier %s.%s is both %s and %s", pascalCase(en.Name), n, prior, m.Name)
			}
			members[n] = m.Name
		}
	}
	return nil
}

func validatePythonServices(s *Definition) error {
	if err := validatePythonNames(s); err != nil {
		return err
	}
	if len(s.Services) == 0 {
		return nil
	}
	reserved := "bytes bytearray memoryview str int bool list dict set type len isinstance getattr hasattr super object Exception TypeError ValueError UnicodeError NotImplementedError Refusal DispatchError ServiceError dataclasses enum decode encode _refusal_rank _REFUSALS _member _micros_timestamp _wide_timestamp _esc _esc_byte _num _pad _strs _raw _rawmap _strmap _write_list _read_list _derive _Reader _StrEnum _closed_enum _open_enum _service_decode _service_request _service_exchange _service_timed _SERVICE_TIMED _SERVICE_CLIENT_MAX_FRAME _service_response _service_encode _service_check _SERVICE_RECORDS _service_payload _service_reply _service_result _handler_failed _describe_endpoint serve_endpoint CallContext call_context _CALL _call_context _contextvars"
	used := map[string]string{}
	for _, n := range strings.Fields(reserved) {
		used[n] = "the generated module"
	}
	if len(s.Services) > 1 {
		used["service_name"] = "the generated module"
	}
	valid := func(n string) bool {
		if n == "" || namespaceKeyword("python", n) || strings.Contains(n, ".") {
			return false
		}
		for i := 0; i < len(n); i++ {
			if (i == 0 && !isIdentStart(n[i])) || (i > 0 && !isIdent(n[i])) {
				return false
			}
		}
		return true
	}
	claim := func(n, owner string) error {
		if !valid(n) {
			return fmt.Errorf("invalid Python identifier %q for %s", n, owner)
		}
		if prior, ok := used[n]; ok {
			return fmt.Errorf("Python identifier %q is both %s and %s", n, prior, owner)
		}
		used[n] = owner
		return nil
	}
	carriers := serviceTypes(s, usesIntrinsicEndpoint(s, "python"))
	for _, st := range carriers.Structs {
		for _, n := range []string{pyClass(carriers, st.Name), pyReader(st.Name), pyWriter(st.Name)} {
			if e := claim(n, "record "+st.Name); e != nil {
				return e
			}
		}
	}
	for _, en := range s.Enums {
		if e := claim(pascalCase(en.Name), "enum "+en.Name); e != nil {
			return e
		}
		for _, key := range en.MemberAnn() {
			if e := claim(upperSnake(en.Name)+"_"+upperSnake(key), "enum "+en.Name+" annotation "+key); e != nil {
				return e
			}
		}
	}
	for _, c := range s.Consts {
		if e := claim(upperSnake(c.Name), "constant "+c.Name); e != nil {
			return e
		}
	}
	for _, svc := range s.Services {
		for _, n := range []string{pascalCase(svc.Name), pascalCase(svc.Name) + "Client", pascalCase(svc.Name) + "Dispatcher"} {
			if e := claim(n, "service "+svc.Name); e != nil {
				return e
			}
		}
		methods := map[string]string{}
		for _, m := range svc.Methods {
			n := pyKeywordSafe(snakeCase(m.Name))
			if !valid(n) || strings.HasPrefix(n, "_") {
				return fmt.Errorf("invalid Python service method %q for %s", n, m.Name)
			}
			if prior, ok := methods[n]; ok {
				return fmt.Errorf("Python method %s.%s is both %s and %s", pascalCase(svc.Name), n, prior, m.Name)
			}
			methods[n] = m.Name
			args := map[string]string{}
			for _, f := range m.Args {
				a := f.Ident("python")
				if !valid(a) || a == "self" || strings.HasPrefix(a, "__") {
					return fmt.Errorf("invalid Python argument %q for %s.%s; use a python.name alias", a, m.Name, f.Name)
				}
				if prior, ok := args[a]; ok {
					return fmt.Errorf("Python argument %q of %s is both %s and %s; use a python.name alias", a, m.Name, prior, f.Name)
				}
				args[a] = f.Name
			}
		}
	}
	return nil
}

// pyServiceType is a service argument or result annotation.
func pyServiceType(s *Definition, f Field) string {
	return pyHint(s, f)
}

func pyMethodName(m Method) string { return pyKeywordSafe(snakeCase(m.Name)) }

func pyServiceParam(s *Definition, f Field) string {
	param := f.Ident("python") + ": " + pyServiceType(s, f)
	if f.Omit == "absent" {
		param += " = " + pyDefault(s, f)
	}
	return param
}

func pySignature(s *Definition, m Method) string {
	var b strings.Builder
	fmt.Fprintf(&b, "    def %s(self", pyMethodName(m))
	for _, f := range m.Args {
		fmt.Fprintf(&b, ", %s", pyServiceParam(s, f))
	}
	fmt.Fprintf(&b, ") -> %s:\n", pyServiceType(s, m.Result))
	return b.String()
}

// pyInterface is a service's abstract shape: one method per contract method,
// each documented and each raising NotImplementedError.
func pyInterface(b *strings.Builder, s *Definition, svc Service) {
	fmt.Fprintf(b, "\n\nclass %s:\n", pascalCase(svc.Name))
	b.WriteString(pyDocstring(svc.Doc, "    "))
	for _, m := range svc.Methods {
		b.WriteString("\n")
		b.WriteString(pySignature(s, legacyServiceMethod(m)))
		b.WriteString(pyDocstring(m.Doc, "        "))
		b.WriteString("        raise NotImplementedError\n")
	}
}

func pyService(b *strings.Builder, s *Definition) {
	if len(s.Services) == 0 {
		return
	}
	common := pyServiceCommon
	if hasBinary(s) {
		common = strings.Replace(common, "    if kind == \"string\":", "    if kind == \"binary\":\n        valid = type(value) is bytes\n    elif kind == \"string\":", 1)
	}
	b.WriteString(common)
	if goHasCallWait(s) {
		b.WriteString(pyCallWait)
	}
	pyListTypes(b, s)
	if len(s.Services) > 1 {
		fmt.Fprintf(b, `
def service_name(frame):
    """Validate envelope/version for routing; dispatchers validate typed arguments."""
    value = _service_decode(%s, frame)
    if value.version != 1:
        raise DispatchError("unknown_version")
    return value.service

`, pyReader("OAServiceFrame"))
	}
	if hasReplies(s) {
		b.WriteString(pyServiceResponse)
		b.WriteString(pyServiceDispatch)
	}
	if hasServiceExtension(s) {
		b.WriteString(`
def _session_description_arguments(description, contract):
    if description is None or description.outcome != "described":
        return frozenset()
    services = [service for service in description.services if service.service == contract]
    if len(services) != 1 or services[0].readiness != "ready":
        return frozenset()
    return frozenset(key for key, value in services[0].capabilities.items() if value == "true")
`)
	}
	b.WriteString("\n_SERVICE_RECORDS = {\n")
	for _, st := range s.Structs {
		fmt.Fprintf(b, "    %q: (%s, [", st.Name, pyClass(s, st.Name))
		for _, f := range st.Fields {
			fmt.Fprintf(b, "(%q, %q, %q), ", f.Ident("python"), pyKind(f), f.Omit)
		}
		b.WriteString("]),\n")
	}
	b.WriteString("}\n")
	for _, svc := range s.Services {
		pyInterface(b, s, svc)
		fmt.Fprintf(b, "\n\nclass %sClient(%s):\n", pascalCase(svc.Name), pascalCase(svc.Name))
		fmt.Fprintf(b, "    \"\"\"Calls %s through a transport that exchanges frames.\"\"\"\n\n", svc.WireName)
		b.WriteString("    def __init__(self, transport):\n        self._transport = transport\n")
		if svcHasExtension(svc) {
			b.WriteString("        self._described_arguments = frozenset()\n        self._described_transport = None\n")
			fmt.Fprintf(b, "\n    def with_description(self, description: EndpointDescription):\n        \"\"\"Use the Describe result of this retained session.\"\"\"\n        transport = self._transport\n        client = %sClient(transport)\n        client._described_arguments = _session_description_arguments(description, %q)\n        client._described_transport = transport\n        return client\n", pascalCase(svc.Name), svc.WireName)
		}
		for _, m := range svc.Methods {
			pyClientMethod(b, s, svc, m)
			pyObserve(b, s, svc, m)
			pyList(b, s, svc, m)
		}
		pyCrashHook(b, s, svc)
		pyDispatcher(b, s, svc)
	}
}

// pyDispatcher is a service's receiving side, as Go's and C++'s
// <Service>Dispatcher: it decodes and validates a request frame before it
// calls the handler (IPC-L1), answers an unknown service or method with its
// code (IPC-L2) and abstraction.facade/endpoint@1 Describe (IPC-L3), and
// writes the reply envelope the generated clients read. The handler is any
// object with the service's methods, usually a subclass of the service class.
func pyDispatcher(b *strings.Builder, s *Definition, svc Service) {
	name := pascalCase(svc.Name)
	fmt.Fprintf(b, "\n\nclass %sDispatcher:\n", name)
	fmt.Fprintf(b, "    \"\"\"Answers %s frames with handler, an object with %s's methods.\n\n", svc.WireName, name)
	b.WriteString("    Every argument is decoded and validated before the handler is called.\n")
	if hasReplies(s) {
		b.WriteString("    A handler's ServiceError becomes the reply's code and message; any other\n")
		b.WriteString("    exception reads internal and is written to standard error, and a\n")
		b.WriteString("    result the contract refuses reads invalid_result. A handler method\n")
		b.WriteString("    ready() returning (bool, str), and describe_metadata() returning\n")
		b.WriteString("    (guarantees, capabilities), feed endpoint@1 Describe.\n")
	}
	b.WriteString("    \"\"\"\n\n    def __init__(self, handler):\n        self.handler = handler\n")
	if hasReplies(s) {
		fmt.Fprintf(b, `
    def service_contract(self):
        """The wire name serve_endpoint routes this dispatcher's frames by."""
        return %[1]q

    def describe_service(self):
        """(contract, ready, why) as abstraction.facade/endpoint@1 Describe lists it."""
        ready = getattr(self.handler, "ready", None)
        if ready is None:
            return %[1]q, True, ""
        ok, why = ready()
        return %[1]q, bool(ok), "" if ok else why

    def describe_service_metadata(self):
        """The handler's optional (guarantees, capabilities) display facts."""
        metadata = getattr(self.handler, "describe_metadata", None)
        return metadata() if metadata is not None else ([], {})
`, svc.WireName)
	}
	b.WriteString("\n    def write_frame(self, frame):\n        request = _service_payload(frame)\n")
	fmt.Fprintf(b, "        if request.service != %q:\n            raise DispatchError(\"unknown_service\")\n", svc.WireName)
	for _, m := range svc.Methods {
		fmt.Fprintf(b, "        if request.method == %q:\n", m.Name)
		if !m.Oneway {
			b.WriteString("            raise DispatchError(\"wrong_mode\")\n")
			continue
		}
		fmt.Fprintf(b, "            args = _service_decode(%s, request.arguments, 1)\n", pyReader(argsName(svc, m)))
		fmt.Fprintf(b, "            self.handler.%s(%s)\n            return None\n", pyMethodName(m), pyCallArgs(m))
	}
	b.WriteString("        raise DispatchError(\"unknown_method\")\n")
	if !svcReplies(svc) {
		return
	}
	b.WriteString("\n    def exchange_frame(self, frame, closed=None):\n        \"\"\"Answers frame. closed, a threading.Event the receiver sets when the\n        caller's connection closes, and the frame's timeout_ms make the\n        CallContext the handler reads through call_context().\"\"\"\n        request = _service_payload(frame)\n")
	fmt.Fprintf(b, "        if request.service == \"abstraction.facade/endpoint@1\":\n            return _describe_endpoint(request, \"\", \"\", (self,))\n")
	fmt.Fprintf(b, "        if request.service != %q:\n            return _service_reply(request, \"\", DispatchError(\"unknown_service\"))\n        token = _CALL.set(_call_context(request, closed))\n        try:\n", svc.WireName)
	for _, m := range svc.Methods {
		fmt.Fprintf(b, "            if request.method == %q:\n", m.Name)
		if m.Oneway {
			b.WriteString("                raise DispatchError(\"wrong_mode\")\n")
			continue
		}
		fmt.Fprintf(b, "                args = _service_decode(%s, request.arguments, 1)\n", pyReader(argsName(svc, m)))
		fmt.Fprintf(b, "                return _service_reply(request, self._invoke_%s(args))\n", pyMethodName(m))
	}
	b.WriteString("            raise DispatchError(\"unknown_method\")\n        except (ServiceError, DispatchError, Refusal) as error:\n            failure = error\n        finally:\n            _CALL.reset(token)\n        return _service_reply(request, \"\", failure)\n")
	for _, m := range svc.Methods {
		if m.Oneway {
			continue
		}
		fmt.Fprintf(b, "\n    def _invoke_%s(self, args):\n        try:\n", pyMethodName(m))
		legacy := pyCallArgs(legacyServiceMethod(m))
		indent := "            "
		if f, ok := serviceOptionalTail(m); ok {
			name := pyMethodName(Method{Name: extendedServiceName(m, f)})
			field := "args." + f.Ident("python")
			fmt.Fprintf(b, "            extended = getattr(self.handler, %q, None)\n            if callable(extended):\n", name)
			value := field + " if " + pyPresent(s, f, field) + " else None"
			fmt.Fprintf(b, "                result = extended(%s)\n            else:\n", appendServiceArgument(legacy, value))
			indent += "    "
		}
		fmt.Fprintf(b, "%sresult = self.handler.%s(%s)\n", indent, pyMethodName(m), legacy)
		fmt.Fprintf(b, "        except ServiceError:\n            raise\n        except Exception:\n            _handler_failed(%q, %q)\n            raise ServiceError(\"internal\", \"handler failed\") from None\n", svc.WireName, m.Name)
		kind := "None"
		if m.Result.Type != "void" {
			kind = strconv.Quote(pyKind(m.Result))
		}
		fmt.Fprintf(b, "        payload = _service_result(%s, %s, %s, %s, result)\n", pyClass(s, resultName(svc, m)), pyWriter(resultName(svc, m)), pyReader(resultName(svc, m)), kind)
		emitResultPostcondition(b, m, "python", "result")
		b.WriteString("        return payload\n")
	}
}

// pyDispatchImports are the standard modules a replying dispatcher's
// _handler_failed imports when a handler raises.
func pyDispatchImports(s *Definition) []string {
	if s.NoIPC || !hasReplies(s) {
		return nil
	}
	return []string{"sys", "traceback", "contextvars", "threading", "time", "inspect"}
}

// pyCallArgs passes a decoded arguments record to a handler method.
func pyCallArgs(m Method) string {
	var args []string
	for _, f := range m.Args {
		args = append(args, "args."+f.Ident("python"))
	}
	return strings.Join(args, ", ")
}

func pyClientMethod(b *strings.Builder, s *Definition, svc Service, m Method) {
	legacy := legacyServiceMethod(m)
	used := map[string]bool{}
	for _, f := range m.Args {
		used[f.Ident("python")] = true
	}
	local := func(n string) string {
		for used[n] {
			n += "_"
		}
		used[n] = true
		return n
	}
	args, arguments, request, payload, result := local("_args"), local("_arguments"), local("_request"), local("_payload"), local("_result")
	b.WriteString("\n")
	b.WriteString(pySignature(s, legacy))
	optional, extended := serviceOptionalTail(m)
	transport := "self._transport"
	if extended {
		var params, names []string
		for _, f := range legacy.Args {
			params = append(params, pyServiceParam(s, f))
			names = append(names, f.Ident("python"))
		}
		send := "_send_" + pyMethodName(m)
		arguments := strings.Join(names, ", ")
		parameter := optional.Ident("python")
		transport = local("_session_transport")
		fmt.Fprintf(b, "        return self.%s(%s)\n\n", send, appendServiceArgument(arguments, "None, self._transport"))
		name := pyMethodName(Method{Name: extendedServiceName(m, optional)})
		optionalType := pyServiceType(s, optional)
		if !strings.HasSuffix(optionalType, " | None") {
			optionalType += " | None"
		}
		sig := strings.Join(append(params, parameter+": "+optionalType), ", ")
		fmt.Fprintf(b, "    def %s(self, %s) -> %s:\n        if self._transport is not self._described_transport or %q not in self._described_arguments:\n            raise DispatchError(\"unknown_field\")\n        return self.%s(%s)\n\n", name, sig, pyServiceType(s, m.Result), serviceArgumentCapability(m, optional), send, appendServiceArgument(arguments, parameter+", self._described_transport"))
		fmt.Fprintf(b, "    def %s(self, %s):\n", send, appendServiceArgument(arguments, parameter+", "+transport))
	}
	for _, f := range legacy.Args {
		name := f.Ident("python")
		if f.Omit == "absent" && pyDefault(s, f) == "None" {
			fmt.Fprintf(b, "        if %s is not None: _service_check(%q, %s)\n", name, pyKind(f), name)
		} else {
			fmt.Fprintf(b, "        _service_check(%q, %s)\n", pyKind(f), name)
		}
	}
	fmt.Fprintf(b, "        %s = %s()\n", args, pyClass(s, argsName(svc, m)))
	for _, f := range legacy.Args {
		fmt.Fprintf(b, "        %s.%s = %s\n", args, f.Ident("python"), f.Ident("python"))
	}
	if extended {
		name := optional.Ident("python")
		fmt.Fprintf(b, "        if %s is not None:\n            _service_check(%q, %s)\n            %s.%s = %s\n", name, pyKind(optional), name, args, name, name)
	}
	fmt.Fprintf(b, "        %s = _service_encode(%s, %s, %s)\n        _service_decode(%s, %s, 1)\n", arguments, pyWriter(argsName(svc, m)), args, "1", pyReader(argsName(svc, m)), arguments)
	if m.Oneway {
		fmt.Fprintf(b, "        %s = _service_request(%q, %q, %s)\n", request, svc.WireName, m.Name, arguments)
		fmt.Fprintf(b, "        self._transport.write_frame(%s)\n        return None\n", request)
		return
	}
	if f := callWaitField(m); f != nil {
		transport = "_with_call_wait(" + transport + ", " + f.Ident("python") + ")"
	}
	if older, ok := olderMethod(svc, m); ok {
		fmt.Fprintf(b, "        try:\n            %s = _service_response(_service_exchange(%s, %q, %q, %s), %q, %q)\n", payload, transport, svc.WireName, m.Name, arguments, svc.WireName, m.Name)
		fmt.Fprintf(b, "        except ServiceError as _older:\n            if _older.code != \"unknown_method\":\n                raise\n            # An earlier receiver answers before it acts; it serves %s once.\n            return self.%s(%s)\n", older.Name, pyMethodName(older), olderArgs(m, older, func(f Field) string { return f.Ident("python") }))
		fmt.Fprintf(b, "        %s = _service_decode(%s, %s, 1)\n", result, pyReader(resultName(svc, m)), payload)
	} else {
		fmt.Fprintf(b, "        %s = _service_response(_service_exchange(%s, %q, %q, %s), %q, %q)\n        %s = _service_decode(%s, %s, 1)\n", payload, transport, svc.WireName, m.Name, arguments, svc.WireName, m.Name, result, pyReader(resultName(svc, m)), payload)
	}
	if m.Result.Type == "void" {
		b.WriteString("        return None\n")
	} else {
		emitClientResultPostcondition(b, m, "python", result+".value")
		fmt.Fprintf(b, "        return %s.value\n", result)
	}
}

// pyCallWait widens a transport's own time limit by the wait a call declares.
const pyCallWait = `

def _with_call_wait(transport, wait_ms):
    # The transport with its own time limit widened by wait_ms, the time the
    # receiver may hold this call's reply, when it offers with_call_wait as
    # abstraction.ipc.FrameTransport does; any other transport is unchanged.
    widen = getattr(transport, "with_call_wait", None)
    if widen is None or type(wait_ms) is not int or wait_ms <= 0:
        return transport
    return widen(wait_ms)
`

const pyServiceCommon = `

class DispatchError(ValueError):
    """A frame that names no version, service or method this module speaks."""

    def __init__(self, code):
        super().__init__(code)
        self.code = code


def _service_decode(decoder, frame, depth=0):
    if not isinstance(frame, (bytes, bytearray, memoryview)):
        raise TypeError("transport frame must be bytes")
    r = _Reader(bytes(frame))
    r.depth = depth
    r.ws()
    value = decoder(r)
    r.ws()
    if r.pos != len(r.buf):
        raise r.refuse("trailing_bytes")
    return value


def _service_encode(encoder, value, depth):
    out = bytearray()
    try:
        encoder(out, value, depth)
    except UnicodeError:
        raise Refusal("bad_string", 0) from None
    return bytes(out)


def _service_payload(frame):
    value = _service_decode(_read_oa_service_frame, frame)
    if value.version != 1:
        raise DispatchError("unknown_version")
    return value


def _service_request(service, method, arguments, timeout_ms=None):
    v = _ServiceFrame(version=1, service=service, method=method, arguments=arguments, timeout_ms=timeout_ms)
    frame = _service_encode(_write_oa_service_frame, v, 0)
    _service_decode(_read_oa_service_frame, frame)
    return frame


# identity's ipc_client_max_frame: no client binding sends a larger request in
# one frame, and a request in parts never carries timeout_ms.
_SERVICE_CLIENT_MAX_FRAME = 2097152
_SERVICE_TIMED = []


def _service_timed():
    """The bytes the encoder writes in place of a request's closing LF and }
    when it carries timeout_ms, up to the value, and the closing bytes."""
    if not _SERVICE_TIMED:
        plain = _service_request("a.b/c@1", "M", b"{}")
        timed = _service_request("a.b/c@1", "M", b"{}", timeout_ms=0)
        # The encoder writes timeout_ms last; split its known final zero only.
        if not (plain.endswith(b"\n}") and timed.startswith(plain[:-2]) and timed.endswith(b'"timeout_ms": 0\n}')):
            raise Refusal("missing_field", 0)
        _SERVICE_TIMED.extend((timed[len(plain) - 2:-3], timed[-2:]))
    return _SERVICE_TIMED


def _service_exchange(transport, service, method, arguments):
    # One encoded request is the frame that is sent. A transport that reads
    # timeout_ms gets its timed form only for a request that fits one frame.
    frame = _service_request(service, method, arguments)
    exchange = getattr(transport, "_exchange_frame_timed", None)
    if exchange is None:
        return transport.exchange_frame(frame)
    insert, tail = _service_timed()
    limit = getattr(transport, "max_frame", None)
    if type(limit) is not int or not 0 < limit <= _SERVICE_CLIENT_MAX_FRAME:
        limit = _SERVICE_CLIENT_MAX_FRAME
    if len(frame) + len(insert) + 10 > limit:
        return transport.exchange_frame(frame)
    if not frame.endswith(tail):
        raise Refusal("missing_field", 0)
    return exchange(frame, frame[:-len(tail)] + insert, tail)


def _service_check(kind, value, depth=0):
    # Python coercions must not silently change typed service arguments.
    if depth >= _DEPTH_LIMIT and (kind.startswith(("list<", "map<")) or kind in _SERVICE_RECORDS):
        raise Refusal("depth_exceeded", 0)
    if kind == "string":
        valid = type(value) is str
    elif kind == "enum":
        valid = value is None or isinstance(value, str)
    elif kind in ("i32", "i64"):
        valid = type(value) is int
        if valid:
            limit = 1 << (31 if kind == "i32" else 63)
            if not -limit <= value < limit:
                raise Refusal("number_spelling", 0)
    elif kind == "bool":
        valid = type(value) is bool
    elif kind == "json":
        valid = isinstance(value, (str, bytes, bytearray, memoryview))
    elif kind.startswith("list<"):
        valid = type(value) is list
        if valid:
            for item in value:
                _service_check(kind[5:-1], item, depth + 1)
    elif kind.startswith("map<string,"):
        valid = type(value) is dict
        if valid:
            for key, item in value.items():
                _service_check("string", key, depth + 1)
                _service_check(kind[11:-1], item, depth + 1)
    else:
        cls, fields = _SERVICE_RECORDS[kind]
        valid = isinstance(value, cls)
        if valid:
            for name, field_kind, omit in fields:
                if not hasattr(value, name):
                    raise Refusal("missing_field", 0)
                item = getattr(value, name)
                if omit == "absent" and item is None:
                    continue
                _service_check(field_kind, item, depth + 1)
    if not valid:
        raise Refusal("wrong_type", 0)
`
const pyServiceResponse = `

class ServiceError(Exception):
    """The service answered the call with an error code and message."""

    def __init__(self, code, message=""):
        super().__init__(message if message else code)
        self.code = code
        self.message = message


def _service_response(frame, service, method):
    reply = _service_decode(_read_oa_service_reply, frame)
    if reply.version != 1:
        raise DispatchError("unknown_version")
    if reply.service != service or reply.method != method:
        raise DispatchError("mismatched_response")
    if not reply.ok:
        error = _service_decode(_read_oa_service_error, reply.payload, 1)
        if not error.code:
            raise DispatchError("invalid_error")
        raise ServiceError(error.code, error.message)
    return reply.payload
`

// pyServiceDispatch is the receiving half every replying definition carries
// beside its dispatchers: the reply envelope, a handler result's validation,
// endpoint@1 Describe and serve_endpoint, as goEndpoint and cppEndpoint give
// Go and C++. Describe's reply is written in the record shape facade.thrift
// declares, so no generated package depends on the facade's.
const pyServiceDispatch = `

import contextvars as _contextvars


class CallContext:
    """The context a handler call runs under (abstraction-ipc IPC-A1, IPC-D5).

    deadline is a time.monotonic() value, the caller's remaining time the frame
    carried as timeout_ms, or None when it carried none. closed is a
    threading.Event the receiver sets when the caller's connection closes."""

    def __init__(self, deadline=None, closed=None):
        import threading
        self.deadline = deadline
        self.closed = closed if closed is not None else threading.Event()

    def remaining(self):
        """Seconds until the deadline, never below zero, or None without one."""
        if self.deadline is None:
            return None
        import time
        return max(0.0, self.deadline - time.monotonic())

    def done(self):
        """Whether the caller's deadline passed or its connection closed."""
        left = self.remaining()
        return self.closed.is_set() or (left is not None and left <= 0)

    def wait(self, timeout=None):
        """Blocks until done() or timeout seconds pass, and answers done()."""
        import threading
        left = self.remaining()
        if left is not None and (timeout is None or left < timeout):
            timeout = left
        if timeout is not None:
            timeout = min(timeout, threading.TIMEOUT_MAX)
        self.closed.wait(timeout)
        return self.done()


_CALL = _contextvars.ContextVar("call")


def call_context():
    """The CallContext of the handler call running now; outside one, a context
    with no deadline that never closes."""
    return _CALL.get(None) or CallContext()


def _call_context(request, closed):
    # A timeout_ms above 100 years reads as absent (abstraction-ipc IPC-A1).
    deadline = None
    if request.timeout_ms is not None and request.timeout_ms <= 100 * 365 * 24 * 3600 * 1000:
        import time
        deadline = time.monotonic() + max(0, request.timeout_ms) / 1000.0
    return CallContext(deadline, closed)


def _service_reply(request, payload, error=None):
    # The reply to request: payload on success, else error's code. Even an
    # error's diagnostic is validated before it reaches the wire.
    reply = _ServiceReply(version=1, service=request.service, method=request.method,
                          ok=error is None, payload=payload)
    if error is not None:
        if isinstance(error, ServiceError):
            if error.code:
                failure = _ServiceError(code=error.code, message=error.message or "")
            else:
                failure = _ServiceError(code="internal", message="handler failed")
        elif isinstance(error, Refusal):
            failure = _ServiceError(code=error.word)
        else:
            failure = _ServiceError(code=error.code)
        reply.payload = _service_encode(_write_oa_service_error, failure, 1)
    frame = _service_encode(_write_oa_service_reply, reply, 0)
    _service_decode(_read_oa_service_reply, frame)
    return frame


def _service_result(cls, writer, reader, kind, result):
    # A handler's result as the reply payload; a result the contract refuses
    # reads invalid_result.
    try:
        if kind is None:
            value = cls()
        else:
            _service_check(kind, result)
            value = cls(value=result)
        payload = _service_encode(writer, value, 1)
        _service_decode(reader, payload, 1)
    except Exception:
        raise ServiceError("invalid_result", "") from None
    return payload


def _handler_failed(service, method):
    # The reply stays internal; the exception goes to standard error,
    # which the runtime keeps as the process log.
    import sys
    import traceback
    try:
        sys.stderr.write("%s %s: handler failed\n%s" % (service, method, traceback.format_exc()))
    except Exception:
        pass


def _describe_endpoint(request, program, version, services):
    if request.method != "Describe":
        return _service_reply(request, "", DispatchError("unknown_method"))
    arguments = request.arguments.encode("utf-8") if isinstance(request.arguments, str) else bytes(request.arguments)
    inner = arguments.strip(bytes(_WS))
    if inner[:1] != b"{" or inner[-1:] != b"}" or inner[1:-1].strip(bytes(_WS)):
        return _service_reply(request, "", Refusal("unknown_field", 0))
    out = bytearray(b'{"value":{"outcome":"described","program":')
    _esc(out, program)
    out += b',"version":'
    _esc(out, version)
    out += b',"services":['
    for i, service in enumerate(services):
        contract, ready, why = service.describe_service()
        guarantees, capabilities = service.describe_service_metadata()
        if i:
            out += b","
        out += b'{"contract":'
        _esc(out, contract)
        out += b',"readiness":"ready","why":' if ready else b',"readiness":"not_ready","why":'
        _esc(out, "" if ready else why)
        out += b',"guarantees":['
        for j, guarantee in enumerate(guarantees or []):
            if j:
                out += b","
            _esc(out, guarantee)
        out += b'],"capabilities":{'
        for j, key in enumerate(sorted(capabilities or {}, key=lambda k: k.encode("utf-8"))):
            if j:
                out += b","
            _esc(out, key)
            out += b":"
            _esc(out, capabilities[key])
        out += b"}}"
    out += b"]}}"
    return _service_reply(request, bytes(out))


def serve_endpoint(frame, program, version, *services, closed=None):
    """Answer one request-response frame for an endpoint hosting services,
    each a generated dispatcher of any package. An abstraction.facade/endpoint@1
    Describe frame lists them in the order given, with program and version as
    the provider's own display name and version, never authority. Any other
    frame goes to the dispatcher of the service it names; a frame naming none
    reads unknown_service, and a service that takes only one-way frames reads
    wrong_mode. A malformed envelope raises Refusal or DispatchError. closed,
    a threading.Event the receiver sets when the caller's connection closes,
    reaches each dispatcher that takes it (CallContext)."""
    request = _service_payload(frame)
    if request.service == "abstraction.facade/endpoint@1":
        return _describe_endpoint(request, program, version, services)
    for service in services:
        if service.service_contract() != request.service:
            continue
        exchange = getattr(service, "exchange_frame", None)
        if exchange is None:
            return _service_reply(request, "", DispatchError("wrong_mode"))
        if closed is not None:
            import inspect
            try:
                takes = "closed" in inspect.signature(exchange).parameters
            except (TypeError, ValueError):
                takes = False
            if takes:
                return exchange(frame, closed=closed)
        return exchange(frame)
    return _service_reply(request, "", DispatchError("unknown_service"))
`
