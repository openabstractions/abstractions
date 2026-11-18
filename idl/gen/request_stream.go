package main

import (
	"fmt"
	"strings"
)

// A method annotated request = "stream" ([DEF-S5]) takes a request longer
// than one frame as it arrives (abstraction-ipc IPC-S13). Generated Go
// dispatch reads the envelope up to the arguments once (ReadRequestStream)
// and hands the handler the method's one argument as a stream: the handler's
// <Method>Stream(io.Reader). Clients, the wire and the definition hash are
// unchanged; no other backend reads the annotation.

// requestStreamNames are the package names the Go helpers take.
var requestStreamNames = []string{"RequestStream", "ReadRequestStream", "ServeRequestStream", "ErrRequestNotStreamed"}

// hasRequestStream reports a definition with a request = "stream" method.
func hasRequestStream(s *Definition) bool {
	for _, svc := range s.Services {
		if svcRequestStream(svc) {
			return true
		}
	}
	return false
}

func svcRequestStream(svc Service) bool {
	for _, m := range svc.Methods {
		if m.RequestStream {
			return true
		}
	}
	return false
}

// goRequestStreamHelpers is the package's reader of a streamed envelope.
const goRequestStreamHelpers = `
// RequestStream is a request that arrives as a stream, as a request in parts
// does (abstraction-ipc IPC-S13): its envelope up to the arguments, which
// ReadRequestStream reads once, and the rest of its bytes.
type RequestStream struct{
 Service,Method string
 src io.Reader
 buf []byte
 pos,end int
 off int64
 err error
}

// ErrRequestNotStreamed answers a request in parts at a method that takes
// none ([DEF-S5]). The receiver refuses the call as too large.
var ErrRequestNotStreamed=DispatchError("too_large")

// requestStreamToken bounds one envelope member before the arguments.
const requestStreamToken=4096

// ReadRequestStream reads request's envelope up to its arguments: version 1,
// service and method, each once, then arguments. Nothing of the arguments is
// read.
func ReadRequestStream(request io.Reader)(*RequestStream,error){
 s:=&RequestStream{src:request,buf:make([]byte,32<<10)}
 if err:=s.expect('{');err!=nil{return nil,err}
 var seen uint32
 for{
  key,err:=s.token('"')
  if err!=nil{return nil,err}
  r:=&reader{buf:key};name,err:=r.str()
  if err!=nil{return nil,err}
  if err:=s.expect(':');err!=nil{return nil,err}
  bit:=map[string]uint32{"version":1,"service":2,"method":4,"arguments":8}[name]
  if bit==0{return nil,s.refuse("unknown_field")}
  if seen&bit!=0{return nil,s.refuse("duplicate_field")}
  seen|=bit
  if bit==8{if seen!=15{return nil,s.refuse("missing_field")};return s,nil}
  first:=byte('"');if bit==1{first=0}
  raw,err:=s.token(first)
  if err!=nil{return nil,err}
  r=&reader{buf:raw}
  switch bit{
  case 1:n,err:=r.integer(-2147483648,2147483647);if err!=nil{return nil,err};if n!=1{return nil,DispatchError("unknown_version")}
  case 2:if s.Service,err=r.str();err!=nil{return nil,err}
  case 4:if s.Method,err=r.str();err!=nil{return nil,err}
  }
  if err:=s.expect(',');err!=nil{return nil,err}
 }
}

func(s *RequestStream)refuse(word string)error{return &Refusal{Word:word,Offset:int(s.off)}}

// next is the stream's next byte.
func(s *RequestStream)next()(byte,error){
 for s.pos==s.end{
  if s.err!=nil{return 0,s.err}
  n,err:=s.src.Read(s.buf)
  s.pos,s.end,s.err=0,n,err
  if n==0&&err==nil{continue}
 }
 c:=s.buf[s.pos];s.pos++;s.off++
 return c,nil
}

// unexpected is the error of a stream that ended inside its envelope.
func requestStreamUnexpected(err error)error{if err==io.EOF{return io.ErrUnexpectedEOF};return err}

// nonSpace is the next byte that is not JSON white space.
func(s *RequestStream)nonSpace()(byte,error){
 for{c,err:=s.next();if err!=nil{return 0,requestStreamUnexpected(err)};if c!=' '&&c!='\t'&&c!='\n'&&c!='\r'{return c,nil}}
}

func(s *RequestStream)expect(want byte)error{
 c,err:=s.nonSpace();if err!=nil{return err};if c!=want{return s.refuse("malformed")};return nil
}

// token reads one string (first '"') or number (first 0) whole, at most
// requestStreamToken bytes, and the byte after a number.
func(s *RequestStream)token(first byte)([]byte,error){
 c,err:=s.nonSpace();if err!=nil{return nil,err}
 out:=[]byte{c}
 if first=='"'{
  if c!='"'{return nil,s.refuse("wrong_type")}
  for escaped:=false;;{
   if c,err=s.next();err!=nil{return nil,requestStreamUnexpected(err)}
   out=append(out,c)
   if len(out)>requestStreamToken{return nil,s.refuse("malformed")}
   switch{case escaped:escaped=false;case c=='\\':escaped=true;case c=='"':return out,nil}
  }
 }
 for{
  if c,err=s.next();err!=nil{return nil,requestStreamUnexpected(err)}
  if c<'0'&&c!='-'&&c!='+'&&c!='.'||c>'9'&&c!='e'&&c!='E'{s.pos--;s.off--;return out,nil}
  out=append(out,c)
  if len(out)>requestStreamToken{return nil,s.refuse("malformed")}
 }
}

// argument opens the arguments object's one member, name, as a stream of its
// value. The stream ends with io.EOF only after the request's last byte.
func(s *RequestStream)argument(name string)(*requestArgument,error){
 if err:=s.expect('{');err!=nil{return nil,err}
 key,err:=s.token('"');if err!=nil{return nil,err}
 r:=&reader{buf:key};got,err:=r.str();if err!=nil{return nil,err}
 if got!=name{return nil,s.refuse("unknown_field")}
 if err:=s.expect(':');err!=nil{return nil,err}
 c,err:=s.nonSpace();if err!=nil{return nil,err}
 if c!='{'{return nil,s.refuse("wrong_type")}
 s.pos--;s.off--
 return &requestArgument{s:s},nil
}

// requestArgument is one argument's value as it arrives: an object, read to
// its closing brace, then the envelope's end and the stream's.
type requestArgument struct{
 s *RequestStream
 depth int
 inString,escaped,valueDone,ended bool
 err error
}

func(a *requestArgument)Read(p []byte)(int,error){
 if a.err!=nil{return 0,a.err}
 if a.valueDone{a.err=a.end();if a.err==nil{a.err=io.EOF};return 0,a.err}
 s:=a.s
 if s.pos==s.end{
  if s.err!=nil{a.err=requestStreamUnexpected(s.err);return 0,a.err}
  n,err:=s.src.Read(s.buf)
  s.pos,s.end,s.err=0,n,err
  if n==0{if err!=nil{a.err=requestStreamUnexpected(err);return 0,a.err};return 0,nil}
 }
 n:=0
 for n<len(p)&&s.pos<s.end{
  c:=s.buf[s.pos];s.pos++;s.off++
  p[n]=c;n++
  switch{
  case a.inString&&a.escaped:a.escaped=false
  case a.inString&&c=='\\':a.escaped=true
  case a.inString&&c=='"':a.inString=false
  case a.inString:
  case c=='"':a.inString=true
  case c=='{'||c=='[':a.depth++
  case c=='}'||c==']':a.depth--;if a.depth==0{a.valueDone=true;return n,nil}
  }
 }
 return n,nil
}

// end reads the envelope after the argument: the arguments object's close,
// an optional timeout_ms the budget of a request in parts does not read
// (IPC-S13), the envelope's close and the stream's end.
func(a *requestArgument)end()error{
 s:=a.s
 if err:=s.expect('}');err!=nil{return err}
 c,err:=s.nonSpace();if err!=nil{return err}
 if c==','{
  key,err:=s.token('"');if err!=nil{return err}
  r:=&reader{buf:key};name,err:=r.str();if err!=nil{return err}
  if name!="timeout_ms"{return s.refuse("unknown_field")}
  if err:=s.expect(':');err!=nil{return err}
  raw,err:=s.token(0);if err!=nil{return err}
  r=&reader{buf:raw};if _,err:=r.integer(-9223372036854775808,9223372036854775807);err!=nil{return err}
  c,err=s.nonSpace();if err!=nil{return err}
 }
 if c!='}'{return s.refuse("malformed")}
 for{
  c,err:=s.next()
  if err==io.EOF{a.ended=true;return nil}
  if err!=nil{return err}
  if c!=' '&&c!='\t'&&c!='\n'&&c!='\r'{return s.refuse("trailing_bytes")}
 }
}

// drain reads what a handler left of the request, so the reply follows the
// request's end. It reports a request that did not end.
func(a *requestArgument)drain()error{
 if a.ended{return nil}
 var b [4096]byte
 for{_,err:=a.Read(b[:]);if err==io.EOF{return nil};if err!=nil{return err}}
}

// ServeRequestStream answers a request in parts at the one of services its
// envelope names. A service, or method, that takes no request in parts
// answers ErrRequestNotStreamed, before any handler runs.
func ServeRequestStream(ctx context.Context,s *RequestStream,services ...ServedService)([]byte,error){
 for _,service:=range services{
  if service.ServiceContract()!=s.Service{continue}
  if x,ok:=service.(interface{TakesRequestStream(string,string)bool;ExchangeRequestStream(context.Context,*RequestStream)([]byte,error)});ok&&x.TakesRequestStream(s.Service,s.Method){return x.ExchangeRequestStream(ctx,s)}
  break
 }
 return nil,ErrRequestNotStreamed
}
`

// goRequestStreamDispatch emits svc's dispatch of requests in parts.
func goRequestStreamDispatch(b *strings.Builder, s *Definition, svc Service) {
	if !svcRequestStream(svc) {
		return
	}
	streamed := func(m Method) string {
		return fmt.Sprintf("interface{%sStream(io.Reader)%s}", goName(m.Name), goReturn(s, m, false))
	}
	fmt.Fprintf(b, "// TakesRequestStream reports a method of %s that takes a request in parts\n// (abstraction-ipc IPC-S13): one annotated request = \"stream\" whose handler\n// implements <Method>Stream.\nfunc(d *%sDispatcher)TakesRequestStream(service,method string)bool{if service!=%q{return false};switch method{\n", svc.WireName, svc.Name, svc.WireName)
	for _, m := range svc.Methods {
		if m.RequestStream {
			fmt.Fprintf(b, "case %q:if d.HandlerFor!=nil{return true};_,ok:=d.Handler.(%s);return ok\n", m.Name, streamed(m))
		}
	}
	b.WriteString("};return false}\n")
	fmt.Fprintf(b, "// ExchangeRequestStream answers a request in parts whose envelope s has read.\n// The handler reads its argument to io.EOF, which comes only after the\n// request's last byte, and acts only then. A handler's *Refusal is an\n// argument that does not decode: the call ends with it and no reply, as a\n// request in one frame whose envelope does not decode ends.\nfunc(d *%sDispatcher)ExchangeRequestStream(ctx context.Context,s *RequestStream)([]byte,error){v:=&OAServiceFrame{Version:1,Service:s.Service,Method:s.Method};if v.Service!=%q{return serviceReply(v,\"\",DispatchError(\"unknown_service\"))};switch v.Method{\n", svc.Name, svc.WireName)
	for _, m := range svc.Methods {
		if !m.RequestStream {
			continue
		}
		fmt.Fprintf(b, "case %q:args,err:=s.argument(%q);if err!=nil{return nil,err};h,done:=d.handler(ctx,v);defer done();payload,err:=d.invoke%sStream(h,args);if e:=args.drain();e!=nil{return nil,e};if r,ok:=err.(*Refusal);ok{return nil,r};return serviceReply(v,payload,err)\n", m.Name, m.Args[0].Name, goName(m.Name))
	}
	b.WriteString("};return nil,ErrRequestNotStreamed}\n")
	for _, m := range svc.Methods {
		if !m.RequestStream {
			continue
		}
		fmt.Fprintf(b, "func(d *%sDispatcher)invoke%sStream(h %s,request io.Reader)(payload Raw,err error){\n", svc.Name, goName(m.Name), svc.Name)
		fmt.Fprintf(b, "defer func(){if p:=recover();p!=nil{payload=\"\";if _,ok:=p.(*Refusal);ok{err=&ServiceError{Code:ServiceErrorCodeInvalidResult}}else{handlerPanic(%q,%q,p);err=&ServiceError{Code:ServiceErrorCodeInternal,Message:\"handler failed\"}}}}()\n", svc.WireName, m.Name)
		fmt.Fprintf(b, "streamed,ok:=h.(%s);if !ok{err=ErrRequestNotStreamed;return}\n", streamed(m))
		assign := "err="
		if m.Result.Type != "void" {
			fmt.Fprintf(b, "var result %s;", goType(s, m.Result))
			assign = "result,err="
		}
		fmt.Fprintf(b, "%sstreamed.%sStream(request)\n", assign, goName(m.Name))
		b.WriteString("if err!=nil{return}\n")
		emitResultPostcondition(b, m, "go", "result")
		fmt.Fprintf(b, "value:=%s{", resultName(svc, m))
		if m.Result.Type != "void" {
			b.WriteString("Value:result,")
		}
		b.WriteString("}\n")
		fmt.Fprintf(b, "payload=Raw(enc%s(nil,&value,%s));r:=&reader{buf:[]byte(payload),depth:1};r.ws();if _,e:=r.decode%s();e!=nil{payload=\"\";err=&ServiceError{Code:ServiceErrorCodeInvalidResult};return};r.ws();if r.pos!=len(r.buf){payload=\"\";err=&ServiceError{Code:ServiceErrorCodeInvalidResult}};return\n}\n", resultName(svc, m), "1", resultName(svc, m))
	}
}
