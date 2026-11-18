package main

import (
	"fmt"
	"strconv"
	"strings"
)

// A method's parked annotation names how its Go client and receiver take a
// parked wait. The words are:
//
//	hook       the dispatcher joins a parked call through a Parked<Method> field
//	preflight  the dispatcher validates the parked frame before any handler
//	unchanged  a caller's own deadline answers parked_answer
//	previous   a caller's own deadline answers the caller's previous page
//	deadline   a caller's own deadline is context.DeadlineExceeded
//	receive    every call is parked; a deadline with nothing acknowledged answers parked_answer
//	headers    the view/revision wait: headers keep the previous page, bodies an empty one
//	route      the package carries the envelope preflight helpers
//	presence=T a resolver keeps the call armed for presence record T
//
// parked_bounds lists argument bounds the client and receiver check beside the
// wait maximum, as name=lo..hi or name=..hi for a string's length; a dotted
// name reaches into a struct argument. A wait_ms entry places the wait check
// and may give its bound. parked_answer lists result fields as name=value: an
// enum member, a bool, or the argument whose value the answer echoes.

type goPark struct {
	receiver, expiry, presence string
	route                      bool
}

func parseParked(v string) (goPark, error) {
	var p goPark
	for _, w := range strings.Fields(v) {
		switch {
		case w == "hook" || w == "preflight":
			if p.receiver != "" {
				return p, fmt.Errorf("parked names two receivers")
			}
			p.receiver = w
		case w == "unchanged" || w == "previous" || w == "deadline" || w == "receive" || w == "headers":
			if p.expiry != "" {
				return p, fmt.Errorf("parked names two expiries")
			}
			p.expiry = w
		case w == "route":
			p.route = true
		case strings.HasPrefix(w, "presence=") && len(w) > len("presence="):
			p.presence = strings.TrimPrefix(w, "presence=")
		default:
			return p, fmt.Errorf("parked takes hook|preflight, unchanged|previous|deadline|receive|headers, route and presence=<record>, not %q", w)
		}
	}
	if p.receiver == "" || p.expiry == "" {
		return p, fmt.Errorf("parked needs a receiver and an expiry")
	}
	if p.presence != "" && p.expiry != "deadline" {
		return p, fmt.Errorf("parked presence belongs to a deadline wait")
	}
	return p, nil
}

func validateParked(m Method) error {
	if m.Parked == "" {
		if m.ParkedBounds != "" || m.ParkedAnswer != "" {
			return fmt.Errorf("parked_bounds and parked_answer need parked")
		}
		return nil
	}
	if m.Oneway {
		return fmt.Errorf("a oneway method cannot park")
	}
	p, err := parseParked(m.Parked)
	if err != nil {
		return err
	}
	if _, err := parkedPairs(m.ParkedBounds); err != nil {
		return err
	}
	if _, err := parkedPairs(m.ParkedAnswer); err != nil {
		return err
	}
	needAnswer := p.expiry == "unchanged" || p.expiry == "receive" || p.presence != ""
	if needAnswer != (m.ParkedAnswer != "") {
		return fmt.Errorf("parked_answer belongs to unchanged, receive and presence waits")
	}
	return nil
}

func parkedPairs(v string) ([][2]string, error) {
	var out [][2]string
	if v == "" {
		return nil, nil
	}
	for _, item := range strings.Split(v, ",") {
		k, val, _ := strings.Cut(strings.TrimSpace(item), "=")
		if k == "" {
			return nil, fmt.Errorf("parked entry %q names nothing", item)
		}
		out = append(out, [2]string{k, val})
	}
	return out, nil
}

func goParkOf(m Method) (goPark, bool) {
	if m.Parked == "" || m.Oneway {
		return goPark{}, false
	}
	p, err := parseParked(m.Parked)
	if err != nil {
		panic(err)
	}
	return p, true
}

func goParkedExpiry(m Method, expiry string) bool {
	p, ok := goParkOf(m)
	return ok && p.expiry == expiry
}

func goParkedAny(s *Definition, match func(Service, Method, goPark) bool) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if p, ok := goParkOf(m); ok && match(svc, m, p) {
				return true
			}
		}
	}
	return false
}

func goParkedServiceAny(svc Service, match func(Method, goPark) bool) bool {
	for _, m := range svc.Methods {
		if p, ok := goParkOf(m); ok && match(m, p) {
			return true
		}
	}
	return false
}

func goHasParkedEnvelope(s *Definition) bool {
	return goParkedAny(s, func(Service, Method, goPark) bool { return true })
}

// goParkedNeedsErrors is whether a client joins a deadline into its error.
func goParkedNeedsErrors(s *Definition) bool {
	return goParkedAny(s, func(_ Service, _ Method, p goPark) bool { return p.expiry == "deadline" || p.expiry == "receive" })
}

func goParkedRoute(svc Service) bool {
	return goParkedServiceAny(svc, func(_ Method, p goPark) bool { return p.route })
}

func goParkedPreflightService(svc Service) bool {
	return goParkedServiceAny(svc, func(_ Method, p goPark) bool { return p.receiver == "preflight" })
}

func goParkedSessionService(svc Service) bool {
	return goParkedServiceAny(svc, func(_ Method, p goPark) bool { return p.expiry == "previous" })
}

// goParkedHook is the method svc's dispatcher joins through Parked<Method>.
func goParkedHook(svc Service) (Method, bool) {
	var found []Method
	for _, m := range svc.Methods {
		if p, ok := goParkOf(m); ok && p.receiver == "hook" {
			found = append(found, m)
		}
	}
	if len(found) > 1 {
		panic(fmt.Sprintf("%s parks more than one hook method", svc.WireName))
	}
	if len(found) == 1 {
		return found[0], true
	}
	return Method{}, false
}

// goParkedField finds the field a dotted bound name reaches from m's arguments.
func goParkedField(s *Definition, m Method, path string) (Field, string, bool) {
	fields, expr := m.Args, ""
	parts := strings.Split(path, ".")
	for i, part := range parts {
		var hit *Field
		for j := range fields {
			if fields[j].Name == part {
				hit = &fields[j]
				break
			}
		}
		if hit == nil {
			return Field{}, "", false
		}
		if expr != "" {
			expr += "."
		}
		expr += goFieldName(*hit)
		if i == len(parts)-1 {
			return *hit, expr, true
		}
		st := s.byName[hit.Type]
		if st == nil {
			return Field{}, "", false
		}
		fields = st.Fields
	}
	return Field{}, "", false
}

func goFieldName(f Field) string {
	if n := f.Ann["go.name"]; n != "" {
		return n
	}
	return goName(f.Name)
}

func goParkedWaitPath(s *Definition, m Method) string {
	bounds, _ := parkedPairs(m.ParkedBounds)
	for _, b := range bounds {
		if b[0] == "wait_ms" || strings.HasSuffix(b[0], ".wait_ms") {
			return b[0]
		}
	}
	if _, _, ok := goParkedField(s, m, "wait_ms"); ok {
		return "wait_ms"
	}
	return ""
}

// goParkedWait is m's published wait maximum.
func goParkedWait(s *Definition, svc Service, m Method) string {
	path := goParkedWaitPath(s, m)
	f, _, ok := goParkedField(s, m, path)
	if path == "" || !ok {
		panic(fmt.Sprintf("parked %s %s has no wait_ms argument", svc.WireName, m.Name))
	}
	bounds, _ := parkedPairs(m.ParkedBounds)
	bound := ""
	for _, b := range bounds {
		if b[0] == path {
			bound = b[1]
		}
	}
	if bound == "" {
		bound = f.Ann["range"]
	}
	if bound == "" {
		bound = resolveWaitBounds[svc.WireName+" "+m.Name]
	}
	return goParkedWaitMaximum(bound)
}

func goParkedWaitMaximum(bound string) string {
	if len(bound) < 4 || bound[:3] != "0.." {
		panic("parked method has no published wait bound")
	}
	max, err := strconv.ParseInt(bound[3:], 10, 64)
	if err != nil || max <= 0 {
		panic("invalid parked wait bound")
	}
	return strconv.FormatInt(max, 10)
}

// goParkedChecks renders m's bounds against base, as the conditions that hold
// for a valid call (valid) and those that refuse it (invalid). The wait check
// stands where the bounds place it, else at the end; withWait false leaves it out.
func goParkedChecks(s *Definition, svc Service, m Method, base string, withWait bool) (valid, invalid []string) {
	bounds, _ := parkedPairs(m.ParkedBounds)
	waitPath := goParkedWaitPath(s, m)
	placed := false
	for _, b := range bounds {
		f, expr, ok := goParkedField(s, m, b[0])
		if !ok {
			panic(fmt.Sprintf("parked %s %s bounds unknown argument %s", svc.WireName, m.Name, b[0]))
		}
		expr = base + expr
		if b[0] == waitPath {
			placed = true
			if withWait {
				max := goParkedWait(s, svc, m)
				valid, invalid = append(valid, expr+"=="+max), append(invalid, expr+"!="+max)
			}
			continue
		}
		lo, hi, ok := strings.Cut(b[1], "..")
		if !ok || hi == "" {
			panic(fmt.Sprintf("parked %s %s bound %s needs lo..hi or ..hi", svc.WireName, m.Name, b[0]))
		}
		if f.Type == "string" {
			valid, invalid = append(valid, "len("+expr+")<="+hi), append(invalid, "len("+expr+")>"+hi)
			continue
		}
		if lo != "" {
			valid, invalid = append(valid, expr+">="+lo), append(invalid, expr+"<"+lo)
		}
		valid, invalid = append(valid, expr+"<="+hi), append(invalid, expr+">"+hi)
	}
	if withWait && !placed && waitPath != "" {
		_, expr, _ := goParkedField(s, m, waitPath)
		max := goParkedWait(s, svc, m)
		valid, invalid = append(valid, base+expr+"=="+max), append(invalid, base+expr+"!="+max)
	}
	return valid, invalid
}

// goParkedHookChecks are the hook client's and receiver's checks beside the
// leading wait comparison.
func goParkedHookChecks(s *Definition, svc Service, m Method) (valid, invalid string) {
	v, inv := goParkedChecks(s, svc, m, "args.", false)
	for i := range v {
		valid += "&&" + v[i]
		invalid += "||" + inv[i]
	}
	return valid, invalid
}

func goParkedStruct(s *Definition, typ string) *Struct {
	if st := s.byName[typ]; st != nil {
		return st
	}
	if r, ok := s.importedRecord(typ); ok {
		return r.Def.byName[r.Name]
	}
	return nil
}

func goParkedEnum(s *Definition, typ string) (Enum, bool) {
	alias, name, qualified := strings.Cut(typ, ".")
	if !qualified {
		name = typ
	}
	defs := []*Definition{s}
	if qualified {
		defs = nil
		for _, imp := range s.Imports {
			if imp.Alias == alias {
				defs = append(defs, imp.Def)
			}
		}
	}
	for _, d := range defs {
		for _, en := range d.Enums {
			if en.Name == name {
				return en, true
			}
		}
	}
	return Enum{}, false
}

// goParkedMember is the Go constant of member in the enum field f carries.
func goParkedMember(s *Definition, f Field, member string) (string, bool) {
	en, ok := goParkedEnum(s, f.Type)
	if f.EnumType != nil {
		en, ok = *f.EnumType, true
	}
	if !ok {
		return "", false
	}
	for _, m := range en.Members {
		if m.Name == member {
			return goName(en.Name) + goName(m.Name), true
		}
	}
	return "", false
}

func goParkedResultField(s *Definition, m Method, name string) (Field, bool) {
	st := goParkedStruct(s, m.Result.Type)
	if st == nil {
		return Field{}, false
	}
	for _, f := range st.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

// goParkedAnswer is the Go literal of m's parked_answer.
func goParkedAnswer(s *Definition, svc Service, m Method) string {
	pairs, _ := parkedPairs(m.ParkedAnswer)
	st := goParkedStruct(s, m.Result.Type)
	if st == nil {
		panic(fmt.Sprintf("parked %s %s answers no local struct", svc.WireName, m.Name))
	}
	return goType(s, m.Result) + goParkedLiteral(s, svc, m, st, pairs, "")
}

func goParkedLiteral(s *Definition, svc Service, m Method, st *Struct, pairs [][2]string, prefix string) string {
	var parts []string
	for _, f := range st.Fields {
		key := prefix + f.Name
		value, set, nested := "", false, false
		for _, p := range pairs {
			if p[0] == key {
				value, set = p[1], true
			} else if strings.HasPrefix(p[0], key+".") {
				nested = true
			}
		}
		name := goFieldName(f)
		switch {
		case nested:
			inner := s.byName[f.Type]
			if inner == nil {
				panic(fmt.Sprintf("parked %s %s answer %s is no struct", svc.WireName, m.Name, key))
			}
			ref := ""
			if f.Omit != "" {
				ref = "&"
			}
			parts = append(parts, name+":"+ref+goName(inner.Name)+goParkedLiteral(s, svc, m, inner, pairs, key+"."))
		case set:
			if c, ok := goParkedMember(s, f, value); ok {
				parts = append(parts, name+":"+c)
			} else if f.Type == "bool" && (value == "true" || value == "false") {
				parts = append(parts, name+":"+value)
			} else if _, expr, ok := goParkedField(s, m, value); ok {
				parts = append(parts, name+":args."+expr)
			} else {
				panic(fmt.Sprintf("parked %s %s answer %s=%s names no member or argument", svc.WireName, m.Name, key, value))
			}
		case f.Omit == "" && strings.HasPrefix(f.Type, "list<"):
			parts = append(parts, name+":"+goType(s, f)+"{}")
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

const goParkedServicePayload = `func servicePayload(frame []byte)(*OAServiceFrame,error){return servicePayloadMode(frame,false)}
func servicePayloadMode(frame []byte,allowPark bool)(*OAServiceFrame,error){r:=&reader{buf:frame};r.ws();v,err:=r.decodeOAServiceFrame();if err!=nil{return nil,err};r.ws();if r.pos!=len(r.buf){return nil,r.refuse("trailing_bytes")};if v.Version!=1{return nil,DispatchError("unknown_version")};if v.Park!=nil{if !allowPark{return nil,DispatchError("unknown_field")};if !*v.Park{return nil,DispatchError("bad_value")}};return v,nil}`

const goParkedClientTransport = `
func(c contextTransport)ExchangeFrameParked(frame []byte,timed func(int64)([]byte,error),parked func(*int64)([]byte,error))([]byte,bool,error){
 if err:=c.ctx.Err();err!=nil{return nil,false,err}
 if t,ok:=c.transport.(interface{ExchangeFrameParkedContext(context.Context,[]byte,func(int64)([]byte,error),func(*int64)([]byte,error))([]byte,bool,error)});ok{return t.ExchangeFrameParkedContext(c.ctx,frame,timed,parked)}
 reply,err:=c.ExchangeFrameTimed(frame,timed);return reply,false,err
}
func exchangeParkedWait(t interface{},frame []byte,v OAServiceFrame)([]byte,bool,error){
 if x,ok:=t.(interface{ExchangeFrameParked([]byte,func(int64)([]byte,error),func(*int64)([]byte,error))([]byte,bool,error)});ok{
  build:=func(park bool,ms *int64)(out []byte,err error){
   defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{out=nil;err=e}else{panic(p)}}}()
   request:=v;request.TimeoutMs=ms;if park{request.Park=&park};out=encOAServiceFrame(nil,&request,0);if _,err=servicePayloadMode(out,park);err!=nil{return nil,err};return out,nil
  }
  return x.ExchangeFrameParked(frame,func(ms int64)([]byte,error){return build(false,&ms)},func(ms *int64)([]byte,error){return build(true,ms)})
 }
 reply,err:=exchangeTimed(t,frame,v);return reply,false,err
}
`

// goParkedClientCall writes the exchange of one parked client method, or
// reports false for a method that does not park.
func goParkedClientCall(b *strings.Builder, s *Definition, svc Service, m Method) bool {
	p, ok := goParkOf(m)
	if !ok {
		return false
	}
	switch p.expiry {
	case "unchanged":
		valid := ""
		if p.receiver == "hook" {
			valid, _ = goParkedHookChecks(s, svc, m)
		}
		b.WriteString("var response []byte\n")
		fmt.Fprintf(b, "if args.WaitMs==%s%s{var expired bool;response,expired,err=exchangeParkedWait(c.transport,frame,v);if expired&&err==nil{return %s,nil}}else{response,err=exchangeTimed(c.transport,frame,v)}\n", goParkedWait(s, svc, m), valid, goParkedAnswer(s, svc, m))
	case "deadline":
		b.WriteString("var response []byte\n")
		fmt.Fprintf(b, "if args.WaitMs==%s{var expired bool;response,expired,err=exchangeParkedWait(c.transport,frame,v);if expired{if err==nil{err=context.DeadlineExceeded}else{err=errors.Join(context.DeadlineExceeded,err)};return}}else{response,err=exchangeTimed(c.transport,frame,v)}\n", goParkedWait(s, svc, m))
	case "receive":
		if len(m.Args) != 1 || m.Args[0].Type != "string" {
			panic(fmt.Sprintf("parked receive %s %s takes one acknowledgement string", svc.WireName, m.Name))
		}
		fmt.Fprintf(b, "var response []byte;var expired bool;response,expired,err=exchangeParkedWait(c.transport,frame,v);if expired{if args.%s==\"\"&&err==nil{return %s,nil};err=errors.Join(context.DeadlineExceeded,err);return}\n", goFieldName(m.Args[0]), goParkedAnswer(s, svc, m))
	case "headers":
		b.WriteString("var response []byte\n")
		fmt.Fprintf(b, "if previous!=nil{var expired bool;args.WaitMs=%s;parkedArgs:=Raw(enc%s(nil,&args,1));response,expired,parked,err=exchangeMessagesWait(c.transport,frame,v,parkedArgs);if expired&&(args.View==ViewHeaders||err==nil){return *previous,parked,err}}else{response,err=exchangeTimed(c.transport,frame,v)}\n", goParkedWait(s, svc, m), argsName(svc, m))
	case "previous":
		b.WriteString("var response []byte; if previous!=nil{var expired bool;response,expired,err=exchangeParkedWait(c.transport,frame,v);if expired&&err==nil{return *previous,nil}}else{response,err=exchangeTimed(c.transport,frame,v)}\n")
	}
	return true
}

// goParkedClientHead writes the helpers before a parked client method and its
// head, or reports false where the ordinary head applies.
func goParkedClientHead(b *strings.Builder, s *Definition, svc Service, m Method) bool {
	p, ok := goParkOf(m)
	if !ok || (p.expiry != "previous" && p.expiry != "headers") {
		return false
	}
	method, result := goName(m.Name), goType(s, m.Result)
	if p.expiry == "headers" {
		goParkedHeadersClient(b, s, svc, m, goParkedWait(s, svc, m))
	} else {
		goParkedPreviousClient(b, s, svc, m, goParkedWait(s, svc, m))
	}
	fmt.Fprintf(b, "func(c *%sClient)%s(%s)%s{\n", svc.Name, method, goArgs(s, legacyServiceMethod(m), true), goReturn(s, m, true))
	goServiceClientArguments(b, svc, m)
	if p.expiry == "headers" {
		b.WriteString("page,_,err:=c.sendWait(args,nil);return page,err\n}\n")
		fmt.Fprintf(b, "func(c *%sClient)sendWait(args %s,previous *%s)(result %s,parked bool,err error){\n", svc.Name, argsName(svc, m), result, result)
	} else {
		fmt.Fprintf(b, "return c.send%s(args,nil)\n}\nfunc(c *%sClient)send%s(args %s,previous *%s)(result %s,err error){\n", method, svc.Name, method, argsName(svc, m), result, result)
	}
	b.WriteString("defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{err=e}else{panic(p)}}}()\n")
	return true
}

// goParkedPreviousClient writes <Method>WithPrevious. Its form follows where
// the cursor stands: inside a struct argument, beside other arguments, or alone.
func goParkedPreviousClient(b *strings.Builder, s *Definition, svc Service, m Method, limit string) {
	method, result, args := goName(m.Name), goType(s, m.Result), argsName(svc, m)
	outcomeField, ok := goParkedResultField(s, m, "outcome")
	if !ok {
		panic(fmt.Sprintf("parked previous %s %s result has no outcome", svc.WireName, m.Name))
	}
	page, ok := goParkedMember(s, outcomeField, "page")
	if !ok {
		panic(fmt.Sprintf("parked previous %s %s outcome has no page", svc.WireName, m.Name))
	}
	extra := ""
	if _, ok := goParkedResultField(s, m, "reason"); ok {
		extra = `||previous.Reason!=""`
	}
	cursorLimit := ""
	bounds, _ := parkedPairs(m.ParkedBounds)
	for _, bd := range bounds {
		if bd[0] == "cursor" {
			_, cursorLimit, _ = strings.Cut(bd[1], "..")
		}
	}
	if cursorLimit == "" {
		if f, ok := goParkedResultField(s, m, "cursor"); ok {
			_, cursorLimit, _ = strings.Cut(f.Ann["length"], "..")
		}
	}
	if cursorLimit == "" {
		panic(fmt.Sprintf("parked previous %s %s states no cursor length", svc.WireName, m.Name))
	}
	waitPath := goParkedWaitPath(s, m)
	if holder, _, nested := strings.Cut(waitPath, "."); nested {
		hf, _, _ := goParkedField(s, m, holder)
		_, invalid := goParkedChecks(s, svc, m, "", true)
		for i := range invalid {
			invalid[i] = holder + strings.TrimPrefix(invalid[i], goFieldName(hf))
		}
		lists := ""
		for _, f := range goParkedStruct(s, m.Result.Type).Fields {
			if f.Omit == "" && strings.HasPrefix(f.Type, "list<") {
				lists += "||len(previous." + goFieldName(f) + ")!=0"
			}
		}
		fmt.Fprintf(b, `
// %[1]sWithPrevious waits from an exact, complete page position. The previous
// reading must be the empty terminal page for the same query, cursor and caller.
// A parked local deadline preserves that reading without receiving a reply.
func(c *%[8]sClient)%[1]sWithPrevious(%[5]s %[6]s,previous %[2]s)(%[2]s,error){
 if %[7]s||previous.Outcome!=%[9]s||previous.Cursor==""||len(previous.Cursor)>%[10]s||%[5]s.Cursor!=previous.Cursor%[11]s%[12]s{return %[2]s{},DispatchError("bad_value")}
 return c.send%[1]s(%[3]s{%[4]s:%[5]s},&previous)
}
`, method, result, args, goFieldName(hf), holder, goType(s, hf), strings.Join(invalid, "||"), svc.Name, page, cursorLimit, lists, extra)
		return
	}
	var params, fields []string
	for _, f := range m.Args {
		switch f.Name {
		case "cursor":
			fields = append(fields, goFieldName(f)+":previous.Cursor")
		case "wait_ms":
			fields = append(fields, goFieldName(f)+":"+limit)
		default:
			params = append(params, f.Name+" "+goType(s, f))
			fields = append(fields, goFieldName(f)+":"+f.Name)
		}
	}
	if len(params) > 0 {
		fmt.Fprintf(b, `
// %[1]sWithPrevious waits from the exact previous page for the same
// application. A parked local deadline preserves that page without a new read.
func(c *%[4]sClient)%[1]sWithPrevious(%[5]s,previous %[2]s)(%[2]s,error){
 if previous.Outcome!=%[6]s||previous.Cursor==""||len(previous.Cursor)>%[7]s%[8]s{return %[2]s{},DispatchError("bad_value")}
 return c.send%[1]s(%[3]s{%[9]s},&previous)
}
`, method, result, args, svc.Name, strings.Join(params, ","), page, cursorLimit, extra, strings.Join(fields, ","))
		return
	}
	fmt.Fprintf(b, `
// %[1]sWithPrevious waits from the exact previous page of the same caller and
// runtime. A parked local deadline preserves that page without a new read.
func(c *%[4]sClient)%[1]sWithPrevious(previous %[2]s)(%[2]s,error){
 if previous.Outcome!=%[5]s||previous.Cursor==""||len(previous.Cursor)>%[6]s%[7]s{return %[2]s{},DispatchError("bad_value")}
 return c.send%[1]s(%[3]s{%[8]s},&previous)
}
`, method, result, args, svc.Name, page, cursorLimit, extra, strings.Join(fields, ","))
}

// goParkedSessionClient builds svc's client over a retained local session.
func goParkedSessionClient(b *strings.Builder, svc Service) {
	fmt.Fprintf(b, `
// %[1]sSessionTransport is the context-aware exchange of a retained,
// verified local IPC session. The transport owns its hello and park admission.
type %[1]sSessionTransport interface{
 ExchangeFrameContext(ctx context.Context,frame []byte)([]byte,error)
 ExchangeFrameParkedContext(ctx context.Context,frame []byte,timed func(int64)([]byte,error),parked func(*int64)([]byte,error))([]byte,bool,error)
}

// New%[1]sSessionClient uses the given dedicated session until its
// caller closes it. A session that declines parking retains timed exchanges.
func New%[1]sSessionClient(ctx context.Context,t %[1]sSessionTransport)*%[1]sClient{
 return &%[1]sClient{transport:withContext(t,ctx)}
}
`, svc.Name)
}

// goParkedHeadersInvalid are the view rules a headers wait checks before its wait.
func goParkedHeadersInvalid() []string {
	return []string{
		`args.View==ViewHeaders&&(args.Instance!=""||args.After!="")`,
		`args.View==ViewBody&&(args.Instance==""||args.Revision!="")`,
	}
}

func goParkedHeadersClient(b *strings.Builder, s *Definition, svc Service, m Method, limit string) {
	for _, name := range []string{"instance", "context", "view", "after", "revision"} {
		if _, _, ok := goParkedField(s, m, name); !ok {
			panic(fmt.Sprintf("parked headers %s %s has no %s argument", svc.WireName, m.Name, name))
		}
	}
	fmt.Fprintf(b, `
// %[1]sSessionTransport is the context-aware exchange of a retained,
// verified local IPC session. The transport owns its hello and park admission.
type %[1]sSessionTransport interface{
 ExchangeFrameContext(ctx context.Context,frame []byte)([]byte,error)
 ExchangeFrameParkedContext(ctx context.Context,frame []byte,timed func(int64)([]byte,error),parked func(*int64)([]byte,error))([]byte,bool,error)
}

// New%[1]sSessionClient uses the given dedicated session until its caller
// closes it. A session that declined parked waits retains timed exchanges.
func New%[1]sSessionClient(ctx context.Context,t %[1]sSessionTransport)*%[1]sClient{
 return &%[1]sClient{transport:withContext(t,ctx)}
}

// WaitHeaders follows the revision of the caller's last headers page. After
// a fully sent park reaches the caller's deadline it returns that page,
// since only the caller knows the snapshot behind the opaque revision.
// The previous page must belong to this context and verified caller.
func(c *%[1]sClient)WaitHeaders(contextName string,previous %[2]s)(%[2]s,error){
 page,_,err:=c.WaitHeadersWithFallback(contextName,previous,%[4]s)
 return page,err
}

// WaitHeadersWithFallback uses fallbackMs for an ordinary Wait and the
// published maximum for a negotiated parked wait. The bool reports the
// selected parked encoding. Handle an error before using either result.
func(c *%[1]sClient)WaitHeadersWithFallback(contextName string,previous %[2]s,fallbackMs int64)(%[2]s,bool,error){
 if previous.Outcome!=OutcomePage||previous.Revision==""||previous.Cursor!=""||len(previous.Messages)!=0||fallbackMs<0||fallbackMs>%[4]s{return %[2]s{},false,DispatchError("bad_value")}
 args:=%[3]s{Context:contextName,View:ViewHeaders,Revision:previous.Revision,WaitMs:fallbackMs}
 return c.sendWait(args,&previous)
}

// WaitBody waits for a new body after the exact verified caller's empty page
// for this inbox. It sends no acknowledgement. A parked local deadline returns
// that empty reading without replaying bodies or asserting delivery.
func(c *%[1]sClient)WaitBody(instance,contextName string,previous %[2]s)(%[2]s,error){
 if instance==""||previous.Outcome!=OutcomePage||previous.Cursor!=""||previous.Revision!=""||len(previous.Messages)!=0||len(previous.Headers)!=0{return %[2]s{},DispatchError("bad_value")}
 page,_,err:=c.sendWait(%[3]s{Instance:instance,Context:contextName,View:ViewBody,WaitMs:%[4]s},&previous)
 return page,err
}

func exchangeMessagesWait(t interface{},frame []byte,v OAServiceFrame,parkedArgs Raw)(response []byte,expired,parked bool,err error){
 if x,ok:=t.(interface{ExchangeFrameParked([]byte,func(int64)([]byte,error),func(*int64)([]byte,error))([]byte,bool,error)});ok{
  build:=func(park bool,ms *int64)(out []byte,err error){
   defer func(){if p:=recover();p!=nil{if e,ok:=p.(*Refusal);ok{out=nil;err=e}else{panic(p)}}}()
   request:=v;request.TimeoutMs=ms
   if park{request.Park=&park;request.Arguments=parkedArgs}
   out=encOAServiceFrame(nil,&request,0);if _,err=servicePayloadMode(out,park);err!=nil{return nil,err}
   parked=park
   return out,nil
  }
  response,expired,err=x.ExchangeFrameParked(frame,func(ms int64)([]byte,error){return build(false,&ms)},func(ms *int64)([]byte,error){return build(true,ms)})
  return
 }
 response,err=exchangeTimed(t,frame,v)
 return
}
`, svc.Name, goType(s, m.Result), argsName(svc, m), limit)
}

const goParkedRouteHelpers = `
// ParkedServiceMethod reads the untrusted envelope for local preflight. It
// leaves transport negotiation and typed argument validation to the receiver.
func ParkedServiceMethod(frame []byte)(service,method string,parked bool,err error){
 v,err:=servicePayloadMode(frame,true);if err!=nil{return "","",false,err};return v.Service,v.Method,v.Park!=nil,nil
}

// ServiceReplyOutcome reads a reply envelope's service, method and outcome
// word. The word is error.code for a failed reply, else the payload's
// top-level outcome member. refused is true for every error code and for the
// outcome words forbidden, unavailable, conflict and not_permitted. A frame
// that is no reply envelope returns empty names and refused false.
func ServiceReplyOutcome(frame []byte)(service,method,word string,refused bool){
 r:=&reader{buf:frame};r.ws();v,err:=r.decodeOAServiceReply();if err!=nil{return "","","",false}
 if !v.Ok{p:=&reader{buf:[]byte(v.Payload),depth:1};p.ws();e,err:=p.decodeOAServiceError();if err!=nil||e.Code==""{return v.Service,v.Method,string(ServiceErrorCodeInternal),true};return v.Service,v.Method,e.Code,true}
 word=serviceReplyOutcomeMember(v.Payload)
 switch word{case "forbidden","unavailable","conflict","not_permitted":refused=true}
 return v.Service,v.Method,word,refused
}
func serviceReplyOutcomeMember(payload Raw)string{
 r:=&reader{buf:[]byte(payload),depth:1};r.ws();if r.at()!='{'{return ""};r.pos++
 for{
  r.ws();if r.at()!='"'{return ""};key,err:=r.str();if err!=nil{return ""};r.ws();if r.at()!=':'{return ""};r.pos++;r.ws()
  if key=="outcome"{if r.at()!='"'{return ""};w,err:=r.str();if err!=nil{return ""};return w}
  if r.skipValue()!=nil{return ""};r.ws();if r.at()!=','{return ""};r.pos++
 }
}
`

// goParkedServiceHelpers writes the per-service helpers ahead of svc's interface.
func goParkedServiceHelpers(b *strings.Builder, svc Service) {
	if goParkedSessionService(svc) {
		goParkedSessionClient(b, svc)
	}
	if goParkedRoute(svc) {
		b.WriteString(goParkedRouteHelpers)
	}
}

// goParkedPreflightInvalid is the typed refusal check of a preflight method.
func goParkedPreflightInvalid(s *Definition, svc Service, m Method, p goPark) string {
	var invalid []string
	if p.expiry == "headers" {
		invalid = goParkedHeadersInvalid()
	}
	if p.expiry != "receive" {
		_, checks := goParkedChecks(s, svc, m, "args.", true)
		invalid = append(invalid, checks...)
	}
	return strings.Join(invalid, "||")
}

func goParkedPreflight(b *strings.Builder, s *Definition, svc Service) {
	fmt.Fprintf(b, `
// PreflightParkedFrame validates a parked envelope and this service's typed
// arguments before any handler or transport lifetime change. The caller must
// still prove native local session negotiation and admit the request.
func(d *%[1]sDispatcher)PreflightParkedFrame(frame []byte)error{
 _,_,err:=d.prepareParkedFrame(frame);return err
}
// ExchangeParkedFrame admits the validated request before constructing a
// handler. Its transport supplies the parked context and owns reply I/O.
func(d *%[1]sDispatcher)ExchangeParkedFrame(frame []byte,admit func(*int64)(context.Context,context.CancelFunc,error))([]byte,error){
 timeout,invoke,err:=d.prepareParkedFrame(frame);if err!=nil{return nil,err}
 if admit==nil||d.HandlerFor==nil{return nil,DispatchError("wrong_mode")}
 ctx,end,err:=admit(timeout);if err!=nil{return nil,err};defer end()
 if err:=ctx.Err();err!=nil{return nil,err}
 return invoke(d.HandlerFor(ctx))
}
func(d *%[1]sDispatcher)prepareParkedFrame(frame []byte)(*int64,func(%[1]s)([]byte,error),error){
 v,err:=servicePayloadMode(frame,true);if err!=nil{return nil,nil,err};if v.Park==nil{return nil,nil,DispatchError("bad_value")};if v.Service!=%[2]q{return nil,nil,DispatchError("unknown_service")};switch v.Method{
`, svc.Name, svc.WireName)
	for _, m := range svc.Methods {
		p, ok := goParkOf(m)
		if !ok || p.receiver != "preflight" {
			continue
		}
		invalid := goParkedPreflightInvalid(s, svc, m, p)
		fmt.Fprintf(b, "case %q:r:=&reader{buf:[]byte(v.Arguments),depth:1};r.ws();args,err:=r.decode%s();if err!=nil{return nil,nil,err};r.ws();if r.pos!=len(r.buf){return nil,nil,r.refuse(\"trailing_bytes\")};", m.Name, argsName(svc, m))
		if invalid != "" {
			fmt.Fprintf(b, "if %s{return nil,nil,DispatchError(\"bad_value\")};", invalid)
		}
		fmt.Fprintf(b, "return v.TimeoutMs,func(h %s)([]byte,error){payload,err:=d.invoke%s(h,args);return serviceReply(v,payload,err)},nil\n", svc.Name, goName(m.Name))
	}
	b.WriteString("default:return nil,nil,DispatchError(\"unknown_field\")}\n}\n")
}

// goParkedPresenceWorkflow binds a deadline wait with a presence record to the
// local resolver's kept session. Its words are filled by goParkedPresence.
const goParkedPresenceWorkflow = `
// presenceHoldWait is the wait each METHOD asks the receiver to park for.
var presenceHoldWait = HOLD_WAIT_MS * time.Millisecond

var errPresenceHoldSender = errors.New("SERVICE_WORD METHOD requires the generated parked sender")

type presenceSessionTransport struct {
	ctx     context.Context
	session *listen.FrameSession
}

func (t presenceSessionTransport) ExchangeFrame([]byte) ([]byte, error) {
	return nil, errPresenceHoldSender
}

func (t presenceSessionTransport) ExchangeFrameParked(frame []byte, timed func(int64) ([]byte, error), parked func(*int64) ([]byte, error)) ([]byte, bool, error) {
	if parked == nil {
		return nil, false, errPresenceHoldSender
	}
	reply, expired, err := t.session.ExchangeFrameParkedContext(t.ctx, frame, timed, parked)
	if expired {
		return nil, false, errors.Join(context.DeadlineExceeded, err)
	}
	return reply, false, err
}

// METHODPresence owns one verified local session for an already announced
// instance. Each applied answer rearms METHOD on that same session. It returns
// the terminal answer or transport error, and the local receipt time of the
// last confirmed renewal if there was one. The caller owns Announce, readmission
// and any legacy renewal for its original instance.
func METHODPresence(ctx context.Context, b Binding, presence PRESENCE) (time.Time, RESULT, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, RESULT{}, err
	}
	if reference := b.Reference(); reference.Contract != CONTRACT_CONST || reference.Scope != ScopeLocal {
		return time.Time{}, RESULT{}, errors.New("METHOD requires a local CONTRACT_WORD binding")
	}
	if PRESENCE_EMPTY {
		return time.Time{}, RESULT{}, errors.New("METHOD requires the application's announced instance")
	}
	transport := b.Transport()
	// A configured limit widens by the METHOD wait. An undated binding stays
	// undated, and the caller's context bounds the open (IPC-D1).
	transport = transport.WithWait(presenceHoldWait)
	session, err := transport.OpenSession(ctx)
	if err != nil {
		return time.Time{}, RESULT{}, err
	}
	defer session.Close()
	// The generated sender lets the kept session choose from its own hello.
	// Its negotiated parked exchange ignores the configured fallback budget.
	client := SERVICE_WIRE.NewSERVICEClient(presenceSessionTransport{ctx: ctx, session: session})
	var lastApplied time.Time
	for ctx.Err() == nil {
		change, err := client.METHOD(CALL_ARGS, presenceHoldWait.Milliseconds())
		if err != nil || change.Outcome != APPLIED {
			return lastApplied, change, err
		}
		if change.Instance != presence.Instance {
			return lastApplied, change, errors.New("METHOD acknowledged a different application instance")
		}
		lastApplied = time.Now()
	}
	return lastApplied, RESULT{}, ctx.Err()
}
`

// goParkedPresence fills the presence workflow of m. alias qualifies m's own
// package; qualify maps a Thrift include alias to its Go package alias.
func goParkedPresence(def *Definition, svc Service, m Method, cname, alias string, qualify func(string) string) string {
	p, _ := goParkOf(m)
	result := m.Result.Type
	ra, rn, ok := strings.Cut(result, ".")
	if !ok {
		ra, rn = "", result
	}
	pa, pn, ok := strings.Cut(p.presence, ".")
	if !ok {
		pa, pn = "", p.presence
	}
	goQual := func(a, n string) string {
		if a == "" {
			return alias + "." + n
		}
		return qualify(a) + "." + n
	}
	pairs, _ := parkedPairs(m.ParkedAnswer)
	outcome, ok := goParkedResultField(def, m, "outcome")
	if !ok || len(pairs) != 1 || pairs[0][0] != "outcome" {
		panic(fmt.Sprintf("parked presence %s %s answers no outcome", svc.WireName, m.Name))
	}
	// The outcome field's type is written in the result record's own
	// definition: an imported result names its enum there.
	enumDef := def
	for _, imp := range def.Imports {
		if ra != "" && imp.Alias == ra {
			enumDef = imp.Def
		}
	}
	applied, ok := goParkedMember(enumDef, outcome, pairs[0][1])
	if !ok {
		panic(fmt.Sprintf("parked presence %s %s has no outcome %s", svc.WireName, m.Name, pairs[0][1]))
	}
	appliedAlias, _, _ := strings.Cut(outcome.Type, ".")
	if !strings.Contains(outcome.Type, ".") {
		appliedAlias = ra
	}
	var args, empty []string
	for _, f := range m.Args {
		if f.Name == "wait_ms" {
			continue
		}
		args = append(args, "presence."+goFieldName(f))
		empty = append(empty, "presence."+goFieldName(f)+` == ""`)
	}
	word := svc.WireName
	if i := strings.LastIndex(word, "/"); i >= 0 {
		word = word[i+1:]
	}
	_ = rn
	return strings.NewReplacer(
		"SERVICE_WORD", strings.ToLower(svc.Name),
		"SERVICE_WIRE.", alias+".",
		"NewSERVICEClient", "New"+svc.Name+"Client",
		"PRESENCE_EMPTY", strings.Join(empty, " || "),
		"PRESENCE", goQual(pa, pn),
		"RESULT", goQual(ra, rn),
		"CONTRACT_CONST", cname,
		"CONTRACT_WORD", word,
		"CALL_ARGS", strings.Join(args, ", "),
		"APPLIED", goQual(appliedAlias, applied),
		"HOLD_WAIT_MS", goParkedWait(def, svc, m),
		"METHOD", goName(m.Name),
	).Replace(goParkedPresenceWorkflow)
}
