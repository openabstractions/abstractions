package main

import (
	"fmt"
	"strconv"
	"strings"
)

// validateJSNames refuses a definition whose JavaScript spelling would collide.
// Properties may be reserved words; parameters may not, and JavaScript has no
// trailing-underscore convention, so such a contract name needs javascript.name.
func validateJSNames(s *Definition) error {
	for _, st := range s.Structs {
		props := map[string]string{}
		if st.PreservesUnknown() {
			props["extras"] = "extras"
		}
		for _, f := range st.Fields {
			n := f.Ident("javascript")
			if prior, ok := props[n]; ok {
				return fmt.Errorf("JavaScript property %q is both %s.%s and %s.%s; add javascript.name to one", n, st.Name, prior, st.Name, f.Name)
			}
			props[n] = f.Name
		}
	}
	for _, en := range s.Enums {
		members := map[string]string{}
		for _, m := range en.Members {
			n := jsPascal(m.Name)
			if o, ok := m.Ann["javascript.name"]; ok {
				n = o
			}
			if prior, ok := members[n]; ok {
				return fmt.Errorf("JavaScript member %s.%s is both %s and %s", pascalCase(en.Name), n, prior, m.Name)
			}
			members[n] = m.Name
		}
	}
	for _, svc := range s.Services {
		methods := map[string]string{}
		for _, m := range svc.Methods {
			n := camelCase(m.Name)
			if prior, ok := methods[n]; ok {
				return fmt.Errorf("JavaScript method %s.%s is both %s and %s", pascalCase(svc.Name), n, prior, m.Name)
			}
			methods[n] = m.Name
			params := map[string]string{}
			for _, f := range m.Args {
				p := f.Ident("javascript")
				if jsReservedParameter(p) {
					return fmt.Errorf("JavaScript parameter %q of %s is a reserved word; add javascript.name to %s", p, m.Name, f.Name)
				}
				if prior, ok := params[p]; ok {
					return fmt.Errorf("JavaScript parameter %q of %s is both %s and %s; add javascript.name to one", p, m.Name, prior, f.Name)
				}
				params[p] = f.Name
			}
		}
	}
	return nil
}

func validateJSServices(s *Definition) error {
	if err := validateJSNames(s); err != nil {
		return err
	}
	if len(s.Services) == 0 {
		return nil
	}
	if err := validateJSCrashHook(s); err != nil {
		return err
	}
	reserved := "Out Reader Refusal DispatchError ServiceError ENC HEX _serviceRecords _serviceCheck _serviceDecode _serviceEncode _serviceRequest _serviceExchange _serviceResponse"
	if hasBinary(s) {
		reserved += " binaryPresent encodeBinary readBinary BASE64 BASE64_DIGIT ASCII"
	}
	used := map[string]bool{}
	for _, n := range strings.Fields(reserved) {
		used[n] = true
	}
	validProperty := func(n string) bool {
		if n == "" || strings.Contains(n, ".") {
			return false
		}
		for i := 0; i < len(n); i++ {
			if i == 0 && !isIdentStart(n[i]) || i > 0 && !isIdent(n[i]) {
				return false
			}
		}
		return true
	}
	valid := func(n string) bool { return validProperty(n) && !namespaceKeyword("javascript", n) }
	for _, st := range s.Structs {
		if !valid(jsStem(st.Name)) || used[jsStem(st.Name)] {
			return fmt.Errorf("javascript service record name %q is reserved", st.Name)
		}
		for _, f := range st.Fields {
			if !validProperty(f.Ident("javascript")) {
				return fmt.Errorf("javascript field identifier %q is invalid", f.Ident("javascript"))
			}
			if strings.Contains(f.Type, ".") && !jsImportedType(s, f.Type) {
				return fmt.Errorf("javascript service field %s needs unsupported %s codecs", f.Name, f.Type)
			}
		}
	}
	for _, svc := range s.Services {
		if !valid(pascalCase(svc.Name)) || used[pascalCase(svc.Name)] {
			return fmt.Errorf("javascript service name %q is reserved", svc.Name)
		}
		for _, m := range svc.Methods {
			n := camelCase(m.Name)
			if !valid(n) || n == "constructor" || n == "then" || n == "_transport" {
				return fmt.Errorf("javascript service method name %q is reserved", m.Name)
			}
			for _, f := range append(append([]Field{}, m.Args...), m.Result) {
				if strings.Contains(f.Type, ".") && !jsImportedType(s, f.Type) {
					return fmt.Errorf("javascript service value needs unsupported %s codecs", f.Type)
				}
			}
		}
	}
	return nil
}

func jsParams(m Method) string {
	var params []string
	for _, f := range m.Args {
		params = append(params, f.Ident("javascript"))
	}
	return strings.Join(params, ", ")
}

// jsInterface is the method shape a --no-ipc definition offers an implementer.
func jsInterface(b *strings.Builder, svc Service) {
	fmt.Fprintf(b, "\nexport class %s {\n", pascalCase(svc.Name))
	for _, m := range svc.Methods {
		fmt.Fprintf(b, "  async %s(%s) { throw new Error(\"not implemented\"); }\n", camelCase(m.Name), jsParams(legacyServiceMethod(m)))
	}
	b.WriteString("}\n")
}

func jsService(b *strings.Builder, s *Definition) {
	if len(s.Services) == 0 {
		return
	}
	emitDecodedCleanupPrimitive(b, s, "javascript")
	common := jsScalarPresenceChecks(s, jsServiceCommon)
	if jsHasAbsentServiceJSON(s) {
		common = jsMustReplace(common, `const item = value[name];`, `const item = value[name];
      if (omit === "absent" && type === "json" && item === "") continue;`)
	}
	if hasBinary(s) {
		common = strings.Replace(common, `else if (kind === "json")`, `else if (kind === "binary") valid = value instanceof Uint8Array;
  else if (kind === "json")`, 1)
	}
	b.WriteString(common)
	jsListTypes(b, s)
	b.WriteString("\nconst _serviceRecords = Object.create(null);\n")
	for _, st := range s.Structs {
		fmt.Fprintf(b, "_serviceRecords[%q] = [", st.Name)
		for _, f := range st.Fields {
			fmt.Fprintf(b, "[%q,%q,%q],", f.Ident("javascript"), f.Type, f.Omit)
		}
		b.WriteString("];\n")
	}
	b.WriteString(`
function _serviceRequest(service, method, argumentsBytes, timeoutMs) {
  return _serviceEncode(writeOAServiceFrame, {
    version:1, service, method, arguments:new TextDecoder("utf-8",{fatal:true}).decode(argumentsBytes), timeoutMs
  },0);
}
`)
	if hasReplies(s) {
		b.WriteString(`
// identity's ipc_client_max_frame: no client binding sends a larger request in
// one frame, and a request in parts never carries timeout_ms.
const _serviceClientMaxFrame = 2097152;
let _serviceTimed;
// The bytes the depth-zero writer puts in place of a request's closing LF and }
// when it carries timeout_ms, up to the value, and the closing bytes. The
// writer puts timeout_ms last and ends it with 0, LF, and }.
function _serviceTimedParts() {
  if (_serviceTimed === undefined) {
    const empty = new TextEncoder().encode("{}");
    const plain = _serviceRequest("a.b/c@1", "M", empty);
    const timed = _serviceRequest("a.b/c@1", "M", empty, 0n);
    const cut = plain.length - 2, at = timed.length - 3;
    let same = cut >= 0 && plain[cut] === 0x0a && plain[cut+1] === 0x7d &&
      timed[at] === 0x30 && timed[at+1] === 0x0a && timed[at+2] === 0x7d;
    for (let i = 0; same && i < cut; i++) same = plain[i] === timed[i];
    if (!same) throw new Refusal("malformed", Math.max(0,at));
    _serviceTimed = [timed.slice(cut, at), timed.slice(at+1)];
  }
  return _serviceTimed;
}
// The frame is encoded once and is the frame that is sent. Its arguments were
// checked before encoding; the receiver decodes them. A transport that reads
// timeout_ms gets the timed form only for a request that fits one frame.
function _serviceExchange(transport, service, method, argumentsBytes) {
  const frame = _serviceRequest(service, method, argumentsBytes);
  const timedExchange = transport.exchangeFrameTimed;
  if (typeof timedExchange !== "function") return transport.exchangeFrame(frame);
  const [insert, tail] = _serviceTimedParts();
  const max = transport.maxFrame;
  const limit = Number.isInteger(max) && max > 0 && max <= _serviceClientMaxFrame ? max : _serviceClientMaxFrame;
  if (frame.length + insert.length + 10 > limit) return transport.exchangeFrame(frame);
  const cut = frame.length - tail.length;
  if (cut < 0 || frame[cut] !== tail[0] || frame[cut+1] !== tail[1]) throw new Refusal("malformed", Math.max(0,cut));
  const head = new Uint8Array(cut + insert.length);
  head.set(frame.subarray(0,cut));
  head.set(insert, cut);
  return timedExchange.call(transport, frame, head, tail);
}
function _serviceResponse(frame, service, method) {
  if (!(frame instanceof Uint8Array)) throw new TypeError("transport frame must be Uint8Array");
  const reply = _serviceDecode(readOAServiceReply, frame, 0);
  if (reply.version !== 1) throw new DispatchError("unknown_version");
  if (reply.service !== service || reply.method !== method) throw new DispatchError("mismatched_response");
  if (!reply.ok) {
    const error = _serviceDecode(readOAServiceError, reply.payload, 1);
    if (!error.code) throw new DispatchError("invalid_error");
    throw new ServiceError(error.code, error.message);
  }
  return reply.payload;
}
`)
	}
	if goHasCallWait(s) {
		b.WriteString(`
// The transport with its own time limit widened by waitMs, the time the
// receiver may hold this call's reply, when it offers withCallWait as a facade
// Binding does; any other transport is unchanged.
function _withCallWait(transport, waitMs) {
  const widen = transport?.withCallWait;
  return typeof widen === "function" && waitMs > 0 ? widen.call(transport, waitMs) : transport;
}
`)
	}
	if hasServiceExtension(s) {
		b.WriteString(`
function _sessionDescriptionArguments(description, contract) {
  if (description?.outcome !== "described") return new Set();
  const services = description.services.filter(service => service.service === contract);
  if (services.length !== 1 || services[0].readiness !== "ready") return new Set();
  return new Set(Object.entries(services[0].capabilities).filter(([, value]) => value === "true").map(([key]) => key));
}
`)
	}
	for _, svc := range s.Services {
		fmt.Fprintf(b, "\nexport class %sClient {\n  constructor(transport) { this._transport = transport; }\n  /** The frame transport the client calls through, the one its constructor received. */\n  get transport() { return this._transport; }\n", pascalCase(svc.Name))
		if svcHasExtension(svc) {
			fmt.Fprintf(b, "  #describedArguments = new Set();\n  #describedTransport;\n  /** Use the Describe result of this retained session. */\n  withDescription(description) {\n    const transport = this._transport;\n    const client = new %sClient(transport);\n    client.#describedArguments = _sessionDescriptionArguments(description, %q);\n    client.#describedTransport = transport;\n    return client;\n  }\n", pascalCase(svc.Name), svc.WireName)
		}
		for _, m := range svc.Methods {
			legacy := legacyServiceMethod(m)
			args := jsStem(argsName(svc, m))
			fmt.Fprintf(b, "\n  async %s(%s) {\n", camelCase(m.Name), jsParams(legacy))
			transport := "this._transport"
			if f, ok := serviceOptionalTail(m); ok {
				send := "#send" + pascalCase(m.Name)
				used := map[string]bool{}
				for _, arg := range m.Args {
					used[arg.Ident("javascript")] = true
				}
				transport = "_sessionTransport"
				for used[transport] {
					transport += "_"
				}
				fmt.Fprintf(b, "    return this.%s(%s);\n  }\n", send, appendServiceArgument(jsParams(legacy), "undefined, this._transport"))
				fmt.Fprintf(b, "\n  async %s(%s) {\n    if (this._transport !== this.#describedTransport || !this.#describedArguments.has(%q)) throw new DispatchError(\"unknown_field\");\n    return this.%s(%s);\n  }\n", camelCase(extendedServiceName(m, f)), jsParams(m), serviceArgumentCapability(m, f), send, appendServiceArgument(jsParams(m), "this.#describedTransport"))
				fmt.Fprintf(b, "\n  async %s(%s) {\n", send, appendServiceArgument(jsParams(m), transport))
			}
			fmt.Fprintf(b, "    const _args = new%s();\n", args)
			for _, f := range m.Args {
				name := f.Ident("javascript")
				if f.Omit == "absent" {
					if f.Type == "string" && f.EnumType == nil || f.Type == "json" {
						fmt.Fprintf(b, "    if (%s !== undefined) _serviceCheck(%q, %s);\n", name, f.Type, name)
					}
					fmt.Fprintf(b, "    if (%s !== undefined) _args.%s = %s;\n", name, name, name)
				} else {
					fmt.Fprintf(b, "    _args.%s = %s;\n", name, name)
				}
			}
			fmt.Fprintf(b, "    _serviceCheck(%q, _args);\n    const _payload = _serviceEncode(write%s, _args, %s);\n", argsName(svc, m), args, "1")
			if m.Oneway {
				fmt.Fprintf(b, "    await this._transport.writeFrame(_serviceRequest(%q, %q, _payload));\n", svc.WireName, m.Name)
			} else {
				if f := callWaitField(m); f != nil {
					transport = "_withCallWait(" + transport + ", " + f.Ident("javascript") + ")"
				}
				if older, ok := olderMethod(svc, m); ok {
					fmt.Fprintf(b, "    let _reply;\n    try {\n      _reply = _serviceResponse(await _serviceExchange(%s, %q, %q, _payload), %q, %q);\n    } catch (error) {\n      // An earlier receiver answers before it acts; it serves %s once.\n      if (error instanceof ServiceError && error.code === \"unknown_method\") return this.%s(%s);\n      throw error;\n    }\n    const _result = _serviceDecode(read%s, _reply, 1);\n", transport, svc.WireName, m.Name, svc.WireName, m.Name, older.Name, camelCase(older.Name), olderArgs(m, older, func(f Field) string { return f.Ident("javascript") }), jsStem(resultName(svc, m)))
				} else {
					fmt.Fprintf(b, "    const _frame = await _serviceExchange(%s, %q, %q, _payload);\n    const _reply = _serviceResponse(_frame, %q, %q);\n    const _result = _serviceDecode(read%s, _reply, 1);\n", transport, svc.WireName, m.Name, svc.WireName, m.Name, jsStem(resultName(svc, m)))
				}
				if m.Result.Type != "void" {
					emitClientResultPostcondition(b, m, "javascript", "_result.value")
					b.WriteString("    return _result.value;\n")
				}
			}
			b.WriteString("  }\n")
			jsObserve(b, s, svc, m)
			jsList(b, s, svc, m)
		}
		b.WriteString("}\n")
		jsCrashHook(b, s, svc)
		fmt.Fprintf(b, "export const %sService = Object.freeze({wireName:%s,Client:%sClient});\n", pascalCase(svc.Name), strconv.Quote(svc.WireName), pascalCase(svc.Name))
	}
}

func jsHasAbsentServiceJSON(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			for _, f := range m.Args {
				if f.Type == "json" && f.Omit == "absent" {
					return true
				}
			}
		}
	}
	return false
}

const jsServiceCommon = `
export class DispatchError extends Error {
  constructor(code) { super(code); this.name = "DispatchError"; this.code = code; }
}
export class ServiceError extends Error {
  constructor(code, message = "") { super(message || code); this.name = "ServiceError"; this.code = code; }
}
function _serviceDecode(decoder, frame, depth) {
  const reader = new Reader(typeof frame === "string" ? ENC.encode(frame) : frame);
  reader.depth = depth; reader.ws();
  const value = decoder(reader); reader.ws();
  if (reader.pos !== reader.buf.length) throw reader.refuse("trailing_bytes");
  return value;
}
function _serviceEncode(encoder, value, depth) {
  const out = new Out(); encoder(out, value, depth); return out.bytes();
}
function _serviceCheck(kind, value, depth = 0) {
  if (depth > DEPTH_LIMIT) throw new Refusal("depth_exceeded", 0);
  let valid = false;
  if (kind === "string") {
    valid = typeof value === "string";
    if (valid && typeof value.isWellFormed === "function") {
      if (!value.isWellFormed()) throw new Refusal("bad_string", 0);
    } else if (valid) for (const ch of value) {
      const cp = ch.codePointAt(0);
      if (cp >= 0xd800 && cp <= 0xdfff) throw new Refusal("bad_string", 0);
    }
  } else if (kind === "i32") {
    valid = typeof value === "number" && Number.isInteger(value) && value >= -2147483648 && value <= 2147483647;
  } else if (kind === "i64") {
    valid = typeof value === "bigint" && value >= -9223372036854775808n && value <= 9223372036854775807n;
  } else if (kind === "bool") valid = typeof value === "boolean";
  else if (kind === "json") {
    valid = typeof value === "string" || value instanceof Uint8Array;
    if (valid) { const r = new Reader(typeof value === "string" ? ENC.encode(value) : value); r.depth = depth; r.ws(); r.rawValue(); r.ws(); if (r.pos !== r.buf.length) throw r.refuse("trailing_bytes"); }
  } else if (kind.startsWith("list<")) {
    valid = Array.isArray(value);
    if (valid) for (const item of value) _serviceCheck(kind.slice(5,-1), item, depth + 1);
  } else if (kind.startsWith("map<string,")) {
    valid = value !== null && typeof value === "object" && !Array.isArray(value);
    if (valid) for (const [key,item] of Object.entries(value)) { _serviceCheck("string",key,depth+1); _serviceCheck(kind.slice(11,-1),item,depth+1); }
  } else {
    const fields = _serviceRecords[kind];
    valid = fields !== undefined && value !== null && typeof value === "object" && !Array.isArray(value);
    if (valid) for (const [name,type,omit] of fields) {
      if (!Object.hasOwn(value,name)) throw new Refusal("missing_field",0);
      const item = value[name];
      if (omit === "absent" && item === null) continue;
      _serviceCheck(type,item,depth+1);
    }
  }
  if (!valid) throw new Refusal("wrong_type", 0);
}
`
