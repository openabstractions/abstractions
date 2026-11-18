package main

import (
	"fmt"
	"regexp"
	"strings"
)

// carriesSecret reports whether a value of typ holds a field marked
// secret="true", directly or through a list, set, map key or value, typedef
// or record it reaches.
func (s *Definition) carriesSecret(typ string, seen map[*Struct]bool) bool {
	typ = strings.TrimSpace(typ)
	for _, prefix := range []string{"list<", "set<"} {
		if strings.HasPrefix(typ, prefix) && strings.HasSuffix(typ, ">") {
			return s.carriesSecret(typ[len(prefix):len(typ)-1], seen)
		}
	}
	if strings.HasPrefix(typ, "map<") && strings.HasSuffix(typ, ">") {
		inner := typ[len("map<") : len(typ)-1]
		depth := 0
		for i, r := range inner {
			switch r {
			case '<':
				depth++
			case '>':
				depth--
			case ',':
				if depth == 0 {
					return s.carriesSecret(inner[:i], seen) || s.carriesSecret(inner[i+1:], seen)
				}
			}
		}
		return false
	}
	for _, td := range s.Typedefs {
		if td.Alias == typ {
			return td.Ann["secret"] == "true" || s.carriesSecret(td.Base, seen)
		}
	}
	st, owner := s.reachedStruct(typ)
	if st == nil || seen[st] {
		return false
	}
	seen[st] = true
	defer delete(seen, st)
	for _, field := range st.Fields {
		if field.Ann["secret"] == "true" || owner.carriesSecret(field.Type, seen) {
			return true
		}
	}
	return false
}

// methodCarriesSecret reports whether a call of m sends or receives a secret
// field.
func (s *Definition) methodCarriesSecret(m Method) bool {
	for _, arg := range m.Args {
		if arg.Ann["secret"] == "true" || s.carriesSecret(arg.Type, map[*Struct]bool{}) {
			return true
		}
	}
	return m.Result.Ann["secret"] == "true" || s.carriesSecret(m.Result.Type, map[*Struct]bool{})
}

func (s *Definition) hasSecretMethod() bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if !m.Oneway && s.methodCarriesSecret(m) {
				return true
			}
		}
	}
	return false
}

var parkedArgsBuilt = regexp.MustCompile(`parkedArgs:=Raw\([^;]*\);`)

// clearSecretFrames routes one secret call's exchange through its
// secretFrames, which keeps every frame built and reply received for the
// clear when the call returns, and keeps the parked arguments too.
func clearSecretFrames(call string) string {
	call = strings.ReplaceAll(call, "c.transport", "secret")
	return parkedArgsBuilt.ReplaceAllStringFunc(call, func(built string) string {
		return built + "secret.kept=append(secret.kept,parkedArgs);"
	})
}

// secretReader is the text a secret placeholder of the Go reader becomes. In
// a package with a call that sends or receives a secret field, the reader of
// such a call reads an envelope's arguments or payload in place, keeps every
// buffer it makes for the call's clear and keeps a binary field's text only
// until the call returns. Other packages and calls read as before.
func secretReader(s *Definition, part string) string {
	if !s.hasSecretMethod() {
		return ""
	}
	switch part {
	case "reader":
		return "\t// secret is the clear of the call this reader reads for, in a call that\n\t// sends or receives a secret field.\n\tsecret *secretFrames\n"
	case "str":
		return "\t\tif r.secret != nil {\n\t\t\treturn secretString(r.secret.own(append([]byte(nil), r.buf[start:end-1]...))), nil\n\t\t}\n"
	case "escaped":
		return "\tif r.secret != nil {\n\t\tr.secret.own(out)\n\t}\n"
	case "escview":
		return "\tif r.secret != nil {\n\t\treturn secretString(out), nil\n\t}\n"
	case "raw":
		return "\t// An envelope's members sit at depth 1 and a payload decodes from depth 1,\n\t// so only an envelope's arguments or payload is read in place.\n\tif r.secret != nil {\n\t\tif r.depth == 1 {\n\t\t\treturn secretRaw(r.buf[start:r.pos]), nil\n\t\t}\n\t\treturn Raw(secretString(r.secret.own(append([]byte(nil), r.buf[start:r.pos]...)))), nil\n\t}\n"
	case "text":
		return " if r.secret!=nil{r.secret.kept=append(r.secret.kept,secretBytes(text))}\n"
	case "binary":
		return " if r.secret!=nil{r.secret.own(out)}\n"
	}
	panic("secret reader part " + part)
}

// secretWord is at least the length of every field name and enum word a
// secret call of s encodes, and of every number or timestamp.
func secretWord(s *Definition) int {
	longest := 64
	var walk func(d *Definition, typ string, seen map[*Struct]bool)
	walk = func(d *Definition, typ string, seen map[*Struct]bool) {
		typ = strings.TrimSpace(typ)
		for _, prefix := range []string{"list<", "set<", "map<"} {
			if strings.HasPrefix(typ, prefix) && strings.HasSuffix(typ, ">") {
				for _, part := range strings.Split(typ[len(prefix):len(typ)-1], ",") {
					walk(d, part, seen)
				}
				return
			}
		}
		for _, td := range d.Typedefs {
			if td.Alias == typ {
				walk(d, td.Base, seen)
				return
			}
		}
		st, owner := d.reachedStruct(typ)
		if st == nil || seen[st] {
			return
		}
		seen[st] = true
		for _, f := range st.Fields {
			longest = max(longest, len(f.Name), len(f.Alias))
			if f.EnumType != nil {
				for _, m := range f.EnumType.Members {
					longest = max(longest, len(m.Name))
				}
			}
			walk(owner, f.Type, seen)
		}
	}
	for _, e := range s.Enums {
		for _, m := range e.Members {
			longest = max(longest, len(m.Name))
		}
	}
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if !m.Oneway && s.methodCarriesSecret(m) {
				for _, arg := range m.Args {
					longest = max(longest, len(arg.Name), len(arg.Alias))
					walk(s, arg.Type, map[*Struct]bool{})
				}
			}
		}
	}
	return longest
}

// secretService gives a secret call's readers its secretFrames: the frame
// checks, every rebuilt frame's check and the reply. The plain functions keep
// their names and read as before.
func secretService(s *Definition, code string) string {
	if !s.hasSecretMethod() {
		return code
	}
	const secretPayload = "func secretPayload(frame []byte,allowPark bool,secret *secretFrames)(*OAServiceFrame,error){r:=&reader{buf:frame,secret:secret};"
	return strings.NewReplacer(
		"func servicePayload(frame []byte)(*OAServiceFrame,error){r:=&reader{buf:frame};",
		"func servicePayload(frame []byte)(*OAServiceFrame,error){return secretPayload(frame,false,nil)}\n"+secretPayload,
		"func servicePayloadMode(frame []byte,allowPark bool)(*OAServiceFrame,error){r:=&reader{buf:frame};",
		"func servicePayloadMode(frame []byte,allowPark bool)(*OAServiceFrame,error){return secretPayload(frame,allowPark,nil)}\n"+secretPayload,
		"out=encOAServiceFrame(nil,&v,0);if _,err=servicePayload(out)",
		"out=encOAServiceFrame(secretFrameBuffer(t,&v),&v,0);if _,err=secretPayload(out,false,secretOf(t))",
		"out=encOAServiceFrame(nil,&request,0);if _,err=servicePayloadMode(out,park)",
		"out=encOAServiceFrame(secretFrameBuffer(t,&request),&request,0);if _,err=secretPayload(out,park,secretOf(t))",
		"func serviceResponse(frame []byte,service,method string)(Raw,error){\n r:=&reader{buf:frame};",
		"func serviceResponse(frame []byte,service,method string)(Raw,error){return secretResponse(frame,service,method,nil)}\nfunc secretResponse(frame []byte,service,method string,secret *secretFrames)(Raw,error){\n r:=&reader{buf:frame,secret:secret};",
		"if !v.Ok{r=&reader{buf:[]byte(v.Payload),depth:1};",
		"if !v.Ok{r=&reader{buf:secretPayloadBytes(v.Payload,secret),depth:1,secret:secret};",
	).Replace(code)
}

// emitSecretFrames writes the transport wrapper and error filter of the calls
// that send or receive a secret field.
func emitSecretFrames(b *strings.Builder, s *Definition) {
	if !s.hasSecretMethod() {
		return
	}
	fmt.Fprintf(b, "\n// secretWord is at least the length of every field name and enum word a\n// secret call encodes, and of every number or timestamp.\nconst secretWord = %d\n\nconst secretIndent = %d\n", secretWord(s), s.Encoding.Indent)
	b.WriteString(`
// secretFrames is the transport of one call that sends or receives a secret
// field. It keeps the call's arguments, its frame, every frame a timed or
// parked send builds and every reply, which the call's readers read in place,
// and every buffer those readers make. clear zeroes them when the call
// returns, after its last send; a call that answers keeps what its readers
// made, which is the caller's own copy of the answer.
type secretFrames struct {
	transport interface{}
	kept      [][]byte
	decoded   [][]byte
	answered  bool
}

func (t *secretFrames) keep(b []byte, err error) ([]byte, error) {
	if b != nil {
		t.kept = append(t.kept, b)
	}
	return b, err
}

// own keeps b, a buffer one of the call's readers made, for the clear of a
// call that does not answer.
func (t *secretFrames) own(b []byte) []byte {
	t.decoded = append(t.decoded, b[:cap(b)])
	return b
}

// buffer is a buffer of capacity n that the call keeps. An encoder that writes
// at most n bytes into it leaves no other copy behind.
func (t *secretFrames) buffer(n int) []byte {
	b := make([]byte, 0, n)
	t.kept = append(t.kept, b[:n])
	return b
}

// encoded is out, which an encoder wrote starting from buf. An encoder that
// outgrew buf left its earlier arrays to the collector, where no clear
// reaches them; out is kept as well. secretSize keeps that from happening, and
// the generator's test build fails any secret encoding that outgrows buf.
func (t *secretFrames) encoded(buf, out []byte) []byte {
	if cap(out) > 0 && unsafe.SliceData(out) != unsafe.SliceData(buf) {
		t.kept = append(t.kept, out[:cap(out)])
	}
	return out
}

// secretSize is at least the encoded size of v at depth: every string byte as
// an escape, every byte slice as base64, and every field name, enum word,
// number or timestamp as secretWord bytes.
func secretSize(v reflect.Value, depth int) int {
	line := 4 + secretIndent*(depth+1)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return 4
		}
		return secretSize(v.Elem(), depth)
	case reflect.String:
		return 2 + 6*v.Len()
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return 2 + 4*((v.Len()+2)/3)
		}
		n := 3 + secretIndent*depth
		for i := 0; i < v.Len(); i++ {
			n += line + secretSize(v.Index(i), depth+1)
		}
		return n
	case reflect.Map:
		n := 3 + secretIndent*depth
		for it := v.MapRange(); it.Next(); {
			n += line + secretSize(it.Key(), depth+1) + secretSize(it.Value(), depth+1)
		}
		return n
	case reflect.Struct:
		if v.Type().PkgPath() == "time" {
			break
		}
		n := 3 + secretIndent*depth
		for i := 0; i < v.NumField(); i++ {
			n += line + 2 + secretWord + secretSize(v.Field(i), depth+1)
		}
		return n
	}
	return 2 + secretWord
}

// secretFrameBuffer is a buffer the call keeps for v's frame when t is a
// secret call's transport, and nil for any other.
func secretFrameBuffer(t interface{}, v *OAServiceFrame) []byte {
	if s := secretOf(t); s != nil {
		return s.buffer(secretSize(reflect.ValueOf(*v), 0))
	}
	return nil
}

// appendBinary writes value into out as a quoted base64 string, with no copy
// of its own.
func appendBinary(out []byte, value []byte) []byte {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	out = append(reserve(out, 2+4*((len(value)+2)/3)), '"')
	for i := 0; i < len(value); i += 3 {
		n := len(value) - i
		v := uint32(value[i]) << 16
		if n > 1 {
			v |= uint32(value[i+1]) << 8
		}
		if n > 2 {
			v |= uint32(value[i+2])
		}
		out = append(out, alphabet[v>>18], alphabet[(v>>12)&63])
		if n > 1 {
			out = append(out, alphabet[(v>>6)&63])
		} else {
			out = append(out, '=')
		}
		if n > 2 {
			out = append(out, alphabet[v&63])
		} else {
			out = append(out, '=')
		}
	}
	return append(out, '"')
}

func (t *secretFrames) clear() {
	for _, b := range t.kept {
		clear(b)
	}
	if !t.answered {
		for _, b := range t.decoded {
			clear(b)
		}
	}
}

func (t *secretFrames) ExchangeFrame(frame []byte) ([]byte, error) {
	x, ok := t.transport.(interface{ ExchangeFrame([]byte) ([]byte, error) })
	if !ok {
		return nil, DispatchError("wrong_mode")
	}
	return t.keep(x.ExchangeFrame(frame))
}

func (t *secretFrames) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	x, ok := t.transport.(interface {
		ExchangeFrameTimed([]byte, func(int64) ([]byte, error)) ([]byte, error)
	})
	if !ok {
		return t.ExchangeFrame(frame)
	}
	return t.keep(x.ExchangeFrameTimed(frame, func(ms int64) ([]byte, error) { return t.keep(timed(ms)) }))
}

func (t *secretFrames) ExchangeFrameParked(frame []byte, timed func(int64) ([]byte, error), parked func(*int64) ([]byte, error)) ([]byte, bool, error) {
	x, ok := t.transport.(interface {
		ExchangeFrameParked([]byte, func(int64) ([]byte, error), func(*int64) ([]byte, error)) ([]byte, bool, error)
	})
	if !ok {
		reply, err := t.ExchangeFrameTimed(frame, timed)
		return reply, false, err
	}
	reply, expired, err := x.ExchangeFrameParked(frame, func(ms int64) ([]byte, error) { return t.keep(timed(ms)) }, func(ms *int64) ([]byte, error) { return t.keep(parked(ms)) })
	t.keep(reply, nil)
	return reply, expired, err
}

// secretOf is the secretFrames a client exchange sends through, or nil.
func secretOf(t interface{}) *secretFrames {
	s, _ := t.(*secretFrames)
	return s
}

// secretRaw is b, a buffer the call keeps, as a Raw without a copy, so the
// clear reaches every byte the frame's arguments or a reply's payload holds.
// Zeroing the bytes behind that string is safe: nothing keeps the frame, its
// arguments or the timed callback after the call returns.
func secretRaw(b []byte) Raw {
	return Raw(secretString(b))
}

// secretString is b as a string without a copy. Zeroing the bytes behind it is
// safe only because nothing keeps such a string after a call that does not
// answer.
func secretString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(&b[0], len(b))
}

func secretBytes(s string) []byte {
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// secretPayloadBytes is a reply's payload as bytes: in place for a secret
// call, a copy for any other.
func secretPayloadBytes(payload Raw, secret *secretFrames) []byte {
	if secret != nil {
		return secretBytes(payload)
	}
	return []byte(payload)
}

// secretError keeps a copy of a service error's code alone: a call that
// carries a secret passes on no text from the service.
func secretError(err error) error {
	if se, ok := err.(*ServiceError); ok && se != nil {
		return &ServiceError{Code: ServiceErrorCode(append([]byte(nil), se.Code...))}
	}
	return err
}
`)
}
