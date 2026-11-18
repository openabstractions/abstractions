package main

import (
	"fmt"
	"strings"
)

func validateRustServices(s *Definition) error {
	if err := validateRustVocabularies(s); err != nil {
		return err
	}
	if len(s.Services) == 0 {
		return nil
	}
	used := map[string]bool{}
	for _, n := range strings.Fields("FrameTransport CallError ServiceError service_decode service_encode") {
		used[n] = true
	}
	for _, st := range s.Structs {
		if used[st.Name] || namespaceKeyword("rust", st.Name) {
			return fmt.Errorf("Rust service identifier collision %q", st.Name)
		}
		used[st.Name] = true
		for _, f := range st.Fields {
			if namespaceKeyword("rust", f.Ident("rust")) || strings.Contains(f.Ident("rust"), ".") {
				return fmt.Errorf("invalid Rust service record field %q", f.Ident("rust"))
			}
		}
	}
	for _, svc := range s.Services {
		for _, n := range []string{svc.Name, svc.Name + "Client"} {
			if used[n] || namespaceKeyword("rust", n) {
				return fmt.Errorf("Rust service identifier collision %q", n)
			}
			used[n] = true
		}
		methods := map[string]string{}
		for _, m := range svc.Methods {
			name := rustIdent(m.Name)
			if name == "new" || name == "transport" {
				return fmt.Errorf("Rust service method collision %q", m.Name)
			}
			if other, ok := methods[name]; ok {
				return fmt.Errorf("Rust service methods %s and %s are both %s", other, m.Name, name)
			}
			methods[name] = m.Name
			// Arguments become generated record fields; a keyword needs rust.name.
			for _, a := range m.Args {
				if namespaceKeyword("rust", a.Ident("rust")) || strings.Contains(a.Ident("rust"), ".") {
					return fmt.Errorf("invalid Rust service argument %q of %s; set rust.name", a.Ident("rust"), m.Name)
				}
			}
		}
	}
	return nil
}

// validateRustVocabularies refuses a vocabulary whose members collide once
// spelled as Rust variants or constants.
func validateRustVocabularies(s *Definition) error {
	for _, en := range s.Enums {
		seen := map[string]string{}
		reserved := "ALL"
		for _, m := range en.Members {
			name := upperCamelName(m.Name)
			if en.Ann["unknown"] != "refuse" {
				name = screamingName(m.Name)
			}
			if other, ok := seen[name]; ok {
				return fmt.Errorf("enum %s: members %s and %s are both %s in Rust", en.Name, other, m.Name, name)
			}
			if name == reserved || name == "Self" {
				return fmt.Errorf("enum %s: member %s is spelled %s in Rust, which the generated vocabulary reserves", en.Name, m.Name, name)
			}
			seen[name] = m.Name
		}
	}
	return nil
}

func rsServices(b *strings.Builder, s *Definition) {
	emitDecodedCleanupPrimitive(b, s, "rust")
	if len(s.Services) == 0 {
		return
	}
	if !s.NoIPC {
		for _, st := range s.Structs {
			var body strings.Builder
			emitEqualities(&body, st, "rust", false)
			for _, f := range st.Fields {
				e := "v." + f.Ident("rust")
				if elem := s.Repeated(f.Type); elem != "" {
					fmt.Fprintf(&body, "    for value in &%s {\n        service_check_%s(value)?;\n    }\n", e, rsFn(elem))
				} else if s.IsStruct(f.Type) {
					if f.Omit == "absent" {
						fmt.Fprintf(&body, "    if let Some(value) = &%s {\n        service_check_%s(value)?;\n    }\n", e, rsFn(f.Type))
					} else {
						fmt.Fprintf(&body, "    service_check_%s(&%s)?;\n", rsFn(f.Type), e)
					}
				}
			}
			param := "v"
			if body.Len() == 0 {
				param = "_v"
			}
			fmt.Fprintf(b, "\nfn service_check_%s(%s: &%s) -> ::std::result::Result<(), Refusal> {\n", rsFn(st.Name), param, st.Name)
			if strings.Contains(body.String(), "r.refuse(") {
				b.WriteString("    let r = Reader { buf: &[], pos: 0, depth: 0, proven: Default::default() };\n")
			}
			b.WriteString(body.String())
			b.WriteString("    Ok(())\n}\n")
		}
		if s.SharedRustTransport {
			b.WriteString("\n/// Common generated framing boundary; implementation owns waiting and identity.\npub use abstraction_frame::FrameTransport;\n")
		} else {
			b.WriteString(`
/// The adapter owns waiting budgets and cancellation. Calls are never retried.
pub trait FrameTransport {
    type Error;
    fn write_frame(&self, frame: &[u8]) -> ::std::result::Result<(), Self::Error>;
    fn exchange_frame(&self, frame: &[u8]) -> ::std::result::Result<::std::vec::Vec<u8>, Self::Error>;
}`)
		}
		b.WriteString(strings.Replace(`
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ServiceError {
    pub code: ::std::string::String,
    pub message: ::std::string::String,
}

#[derive(Debug)]
pub enum CallError<E> {
    /// Transport failure does not establish whether the receiver accepted work.
    Transport(E),
    Refusal(Refusal),
    Dispatch(&'static str),
    Service(ServiceError),
}

fn service_decode<T>(data: &[u8], decode: fn(&mut Reader) -> ::std::result::Result<T, Refusal>) -> ::std::result::Result<T, Refusal> {
    let mut r = Reader { buf: data, pos: 0, depth: 0, proven: Default::default() };
    r.skip_ws();
    let value = decode(&mut r)?;
    r.skip_ws();
    if r.pos != data.len() {
        return r.refuse("trailing_bytes");
    }
    Ok(value)
}

fn service_encode<T>(value: &T, check: fn(&T) -> ::std::result::Result<(), Refusal>, encode: fn(&mut ::std::vec::Vec<u8>, &T, i32), decode: fn(&mut Reader) -> ::std::result::Result<T, Refusal>) -> ::std::result::Result<::std::vec::Vec<u8>, Refusal> {
    check(value)?;
    let mut data = ::std::vec::Vec::new();
    encode(&mut data, value, @SERVICE_ENCODE_DEPTH@);
    service_decode(&data, decode)?;
    Ok(data)
}
`, "@SERVICE_ENCODE_DEPTH@", "0", 1))
		rsListTypes(b, s)
		if s.SharedRustTransport && hasReplies(s) {
			b.WriteString(`
/// identity's ipc_client_max_frame: no client binding sends a larger request in
/// one frame, and a request in parts never carries timeout_ms.
const SERVICE_CLIENT_MAX_FRAME: usize = 2097152;

fn service_exchange_timed<T: FrameTransport>(transport: &T, request: OAServiceFrame) -> ::std::result::Result<::std::vec::Vec<u8>, CallError<T::Error>> {
    // One encoded request is the frame that is sent; its arguments go once it is.
    let frame = service_encode(&request, service_check_oa_service_frame, enc_oa_service_frame, decode_oa_service_frame).map_err(CallError::Refusal)?;
    drop(request);
    // The closed, depth-zero envelope writes timeout_ms last, in place of the
    // closing LF and }. A small request shows those bytes up to the value.
    let probe = |timeout_ms: ::std::option::Option<i64>| {
        let request = OAServiceFrame { version: 1, service: "a.b/c@1".into(), method: "M".into(), arguments: b"{}".to_vec(), timeout_ms };
        service_encode(&request, service_check_oa_service_frame, enc_oa_service_frame, decode_oa_service_frame)
    };
    let plain = probe(None).map_err(CallError::Refusal)?;
    let timed = probe(Some(0)).map_err(CallError::Refusal)?;
    let malformed = || CallError::Refusal(Refusal { word: "malformed", offset: frame.len() });
    let cut = plain.len().checked_sub(2).ok_or_else(malformed)?;
    if !plain.ends_with(b"\n}") || !frame.ends_with(b"\n}") || !timed.starts_with(&plain[..cut]) || !timed.ends_with(b"\"timeout_ms\": 0\n}") {
        return Err(malformed());
    }
    let (insert, tail) = (&timed[cut..timed.len() - 3], &timed[timed.len() - 2..]);
    // A transport that reads timeout_ms gets the timed form only for a request
    // that fits one frame.
    if frame.len() + insert.len() + 10 > SERVICE_CLIENT_MAX_FRAME {
        return transport.exchange_frame(&frame).map_err(CallError::Transport);
    }
    let mut head = ::std::vec::Vec::with_capacity(frame.len() - 2 + insert.len());
    head.extend_from_slice(&frame[..frame.len() - 2]);
    head.extend_from_slice(insert);
    transport.exchange_frame_timed(&frame, &head, tail).map_err(CallError::Transport)
}
`)
			if goHasCallWait(s) {
				b.WriteString(`
// A call whose receiver may hold the reply for wait_ms, the wait it declares:
// a transport with a per-call time limit widens it by wait_ms.
fn service_exchange_waiting<T: FrameTransport>(transport: &T, mut request: OAServiceFrame, wait_ms: u64) -> ::std::result::Result<::std::vec::Vec<u8>, CallError<T::Error>> {
    let frame = service_encode(&request, service_check_oa_service_frame, enc_oa_service_frame, decode_oa_service_frame).map_err(CallError::Refusal)?;
    request.timeout_ms = Some(0);
    let timed = service_encode(&request, service_check_oa_service_frame, enc_oa_service_frame, decode_oa_service_frame).map_err(CallError::Refusal)?;
    let prefix = timed.strip_suffix(b"\"timeout_ms\": 0\n}").ok_or_else(|| {
        CallError::Refusal(Refusal { word: "malformed", offset: timed.len() })
    })?;
    let value = prefix.len() + b"\"timeout_ms\": ".len();
    transport.exchange_frame_waiting(&frame, &timed[..value], &timed[value + 1..], wait_ms).map_err(CallError::Transport)
}
`)
			}
		}
	}
	for _, svc := range s.Services {
		if svc.Doc != "" {
			b.WriteString("\n" + rsDocComment(svc.Doc, ""))
		} else {
			b.WriteString("\n")
		}
		fmt.Fprintf(b, "pub trait %s {\n    type Error;\n", svc.Name)
		for _, m := range svc.Methods {
			legacy := legacyServiceMethod(m)
			b.WriteString(rsDocComment(m.Doc, "    "))
			fmt.Fprintf(b, "    fn %s(&self%s) -> ::std::result::Result<%s, Self::Error>;\n", rustIdent(m.Name), rsServiceArgs(s, legacy), rsServiceResult(s, m))
			if f, ok := serviceOptionalTail(m); ok {
				var names []string
				for _, arg := range legacy.Args {
					names = append(names, arg.Ident("rust"))
				}
				fmt.Fprintf(b, "    fn %s(&self%s, _: %s) -> ::std::result::Result<%s, Self::Error> {\n        self.%s(%s)\n    }\n", rustIdent(extendedServiceName(m, f)), rsServiceArgs(s, legacy), rsExtendedOptional(s, f), rsServiceResult(s, m), rustIdent(m.Name), strings.Join(names, ", "))
			}
		}
		b.WriteString("}\n")
		if s.NoIPC {
			continue
		}
		if svcHasExtension(svc) {
			fmt.Fprintf(b, "\npub struct %sClient<T> {\n    transport: T,\n    described_arguments: ::std::collections::BTreeMap<::std::string::String, ::std::string::String>,\n}\n\nimpl<T> %sClient<T> {\n    pub fn new(transport: T) -> Self {\n        Self { transport, described_arguments: Default::default() }\n    }\n\n    pub fn transport(&self) -> &T {\n        &self.transport\n    }\n", svc.Name, svc.Name)
			fmt.Fprintf(b, `
    /// Use the Describe result of this retained session.
    pub fn with_description(mut self, description: &EndpointDescription) -> Self {
        self.described_arguments.clear();
        if description.outcome == EndpointDescriptionOutcome::Described {
            let mut candidates = description.services.iter().filter(|row| row.service == %q);
            if let Some(row) = candidates.next() {
                if candidates.next().is_none() && row.readiness == EndpointServiceReadiness::Ready {
                    self.described_arguments = row.capabilities.clone();
                }
            }
        }
        self
    }
}
`, svc.WireName)
		} else {
			fmt.Fprintf(b, "\npub struct %sClient<T> {\n    transport: T,\n}\n\nimpl<T> %sClient<T> {\n    pub fn new(transport: T) -> Self {\n        Self { transport }\n    }\n\n    pub fn transport(&self) -> &T {\n        &self.transport\n    }\n}\n", svc.Name, svc.Name)
		}
		fmt.Fprintf(b, "\nimpl<T: FrameTransport> %s for %sClient<T> {\n    type Error = CallError<T::Error>;\n", svc.Name, svc.Name)
		for i, m := range svc.Methods {
			if i > 0 {
				b.WriteString("\n")
			}
			legacy := legacyServiceMethod(m)
			fmt.Fprintf(b, "    fn %s(&self%s) -> ::std::result::Result<%s, Self::Error> {\n", rustIdent(m.Name), rsServiceArgs(s, legacy), rsServiceResult(s, m))
			rsServiceClientArguments(b, svc, m, "Default::default()")
			if f, ok := serviceOptionalTail(m); ok {
				send := "send_" + rustIdent(m.Name)
				fmt.Fprintf(b, "        self.%s(args)\n    }\n", send)
				arg := f.Ident("rust")
				fmt.Fprintf(b, "    fn %s(&self%s, %s: %s) -> ::std::result::Result<%s, Self::Error> {\n", rustIdent(extendedServiceName(m, f)), rsServiceArgs(s, legacy), arg, rsExtendedOptional(s, f), rsServiceResult(s, m))
				fmt.Fprintf(b, "        if self.described_arguments.get(%q).map(|value| value.as_str()) != Some(\"true\") {\n            return Err(CallError::Dispatch(\"unknown_field\"));\n        }\n", serviceArgumentCapability(m, f))
				if !rsOptional(s, f) {
					arg += ".unwrap_or_default()"
				}
				rsServiceClientArguments(b, svc, m, arg)
				fmt.Fprintf(b, "        self.%s(args)\n", send)
			} else {
				rsServiceSend(b, s, svc, m)
			}
			b.WriteString("    }\n")
		}
		b.WriteString("}\n")
		if svcHasExtension(svc) {
			fmt.Fprintf(b, "\nimpl<T: FrameTransport> %sClient<T> {\n", svc.Name)
			for _, m := range svc.Methods {
				if _, ok := serviceOptionalTail(m); ok {
					fmt.Fprintf(b, "    fn send_%s(&self, args: %s) -> ::std::result::Result<%s, CallError<T::Error>> {\n", rustIdent(m.Name), argsName(svc, m), rsServiceResult(s, m))
					rsServiceSend(b, s, svc, m)
					b.WriteString("    }\n")
				}
			}
			b.WriteString("}\n")
		}
		rsObserve(b, s, svc)
		rsList(b, s, svc)
		rsCrashHook(b, s, svc)
	}
}

func rsServiceClientArguments(b *strings.Builder, svc Service, m Method, value string) {
	var names []string
	for _, f := range legacyServiceMethod(m).Args {
		names = append(names, f.Ident("rust"))
	}
	if f, ok := serviceOptionalTail(m); ok {
		if value == f.Ident("rust") {
			// A field set from the parameter of its own name uses Rust's
			// shorthand, which clippy requires.
			names = append(names, value)
		} else {
			names = append(names, f.Ident("rust")+": "+value)
		}
	}
	if len(names) == 0 {
		fmt.Fprintf(b, "        let args = %s {};\n", argsName(svc, m))
		return
	}
	fmt.Fprintf(b, "        let args = %s { %s };\n", argsName(svc, m), strings.Join(names, ", "))
}

func rsServiceSend(b *strings.Builder, s *Definition, svc Service, m Method) {
	fmt.Fprintf(b, "        let arguments = service_encode(&args, service_check_%s, enc_%s, decode_%s).map_err(CallError::Refusal)?;\n", rsFn(argsName(svc, m)), rsFn(argsName(svc, m)), rsFn(argsName(svc, m)))
	fmt.Fprintf(b, "        let request = OAServiceFrame { version: 1, service: %q.into(), method: %q.into(), arguments, timeout_ms: None };\n", svc.WireName, m.Name)
	if m.Oneway || !s.SharedRustTransport {
		b.WriteString("        let frame = service_encode(&request, service_check_oa_service_frame, enc_oa_service_frame, decode_oa_service_frame).map_err(CallError::Refusal)?;\n")
	}
	if m.Oneway {
		b.WriteString("        self.transport.write_frame(&frame).map_err(CallError::Transport)\n")
		return
	}
	if s.SharedRustTransport {
		if f := callWaitField(m); f != nil {
			fmt.Fprintf(b, "        let reply = service_exchange_waiting(&self.transport, request, u64::try_from(args.%s).unwrap_or(0))?;\n", f.Ident("rust"))
		} else {
			b.WriteString("        let reply = service_exchange_timed(&self.transport, request)?;\n")
		}
	} else {
		b.WriteString("        let reply = self.transport.exchange_frame(&frame).map_err(CallError::Transport)?;\n")
	}
	b.WriteString("        let reply = service_decode(&reply, decode_oa_service_reply).map_err(CallError::Refusal)?;\n        if reply.version != 1 {\n            return Err(CallError::Dispatch(\"unknown_version\"));\n        }\n")
	fmt.Fprintf(b, "        if reply.service != %q || reply.method != %q {\n            return Err(CallError::Dispatch(\"mismatched_response\"));\n        }\n", svc.WireName, m.Name)
	b.WriteString("        if !reply.ok {\n            let error = service_decode(&reply.payload, decode_oa_service_error).map_err(CallError::Refusal)?;\n            if error.code.is_empty() {\n                return Err(CallError::Dispatch(\"invalid_error\"));\n            }\n")
	if older, ok := olderMethod(svc, m); ok {
		fmt.Fprintf(b, "            if error.code == \"unknown_method\" {\n                // An earlier receiver answers before it acts; it serves %s once.\n                return self.%s(%s);\n            }\n", older.Name, rustIdent(older.Name), olderArgs(m, older, func(f Field) string { return "args." + f.Ident("rust") }))
	}
	b.WriteString("            return Err(CallError::Service(ServiceError { code: error.code, message: error.message }));\n        }\n")
	if m.Result.Type == "void" {
		fmt.Fprintf(b, "        service_decode(&reply.payload, decode_%s).map_err(CallError::Refusal)?;\n        Ok(())\n", rsFn(resultName(svc, m)))
		return
	}
	mutable := ""
	if m.ResultPostcondition != nil && m.ResultPostcondition.Cleanup != nil {
		mutable = "mut "
	}
	fmt.Fprintf(b, "        let %sresult = service_decode(&reply.payload, decode_%s).map_err(CallError::Refusal)?;\n", mutable, rsFn(resultName(svc, m)))
	emitClientResultPostcondition(b, m, "rust", "result.value")
	b.WriteString("        Ok(result.value)\n")
}

func rsExtendedOptional(s *Definition, f Field) string {
	name := rsType(s, f)
	if rsOptional(s, f) {
		return name
	}
	return "::std::option::Option<" + name + ">"
}

func rsServiceArgs(s *Definition, m Method) string {
	var b strings.Builder
	for _, f := range m.Args {
		fmt.Fprintf(&b, ", %s: %s", f.Ident("rust"), rsType(s, f))
	}
	return b.String()
}

// rsDocComment renders a definition doc annotation as /// lines.
func rsDocComment(doc, indent string) string {
	if strings.TrimSpace(doc) == "" {
		return ""
	}
	return structDoc(Struct{Ann: map[string]string{"doc": doc}}, indent+"/// ")
}

func rsServiceResult(s *Definition, m Method) string {
	if m.Result.Type == "void" {
		return "()"
	}
	return rsType(s, m.Result)
}
