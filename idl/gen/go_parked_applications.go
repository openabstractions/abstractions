package main

import (
	"fmt"
	"strings"
)

const (
	parkedApplicationsV2 = "abstraction.facade/applications@2"
	parkedApplicationsV3 = "abstraction.facade/applications@3"
	parkedMessages       = "abstraction.facade/messages@1"
	parkedResponderWait  = "abstraction.asks/responder-wait@1"
)

func goParkedApplicationService(svc Service) bool {
	switch svc.WireName {
	case parkedApplicationsV2, parkedApplicationsV3, parkedMessages, parkedResponderWait:
		return true
	default:
		return false
	}
}

func goHasParkedApplicationService(s *Definition) bool {
	for _, svc := range s.Services {
		if goParkedApplicationService(svc) {
			return true
		}
	}
	return false
}

func goHasParkedEnvelope(s *Definition) bool {
	return goParkedInventory(s) || goHasParkedApplicationService(s)
}

func goParkedHoldWait(svc Service, m Method) string {
	if svc.WireName != parkedApplicationsV3 || m.Name != "Hold" || m.Oneway {
		return ""
	}
	return goParkedApplicationWaitMaximum(svc, m)
}

func goParkedResponderWait(svc Service, m Method) string {
	if svc.WireName != parkedResponderWait || m.Name != "Observe" || m.Oneway {
		return ""
	}
	return goParkedApplicationWaitMaximum(svc, m)
}

func goHasParkedResponderWait(s *Definition) bool {
	for _, svc := range s.Services {
		if svc.WireName == parkedResponderWait {
			return true
		}
	}
	return false
}

func goHasParkedApplicationsObserve(s *Definition) bool {
	for _, svc := range s.Services {
		if svc.WireName == parkedApplicationsV2 || svc.WireName == parkedApplicationsV3 {
			return true
		}
	}
	return false
}

// The complete snapshots and the terminal paged observation have different
// unchanged readings. The Go caller supplies the exact prior reading.
func goParkedApplicationsObserve(svc Service, m Method) string {
	if m.Oneway {
		return ""
	}
	switch svc.WireName + " " + m.Name {
	case parkedApplicationsV3 + " Observe":
		// Query's published bounds predate a codec range on WaitMs.
		return goParkedWaitMaximum("0..30000")
	case parkedApplicationsV2 + " Observe", parkedApplicationsV3 + " ObserveOwn", parkedApplicationsV3 + " ObserveLocalHost":
		return goParkedApplicationWaitMaximum(svc, m)
	default:
		return ""
	}
}

func goApplicationsObserveClient(b *strings.Builder, s *Definition, svc Service, m Method, limit string) {
	method, result, args := goName(m.Name), goType(s, m.Result), argsName(svc, m)
	if svc.WireName == parkedApplicationsV3 && m.Name == "Observe" {
		fmt.Fprintf(b, `
// %[1]sWithPrevious waits from an exact, complete page position. The previous
// reading must be the empty terminal page for the same query, cursor and caller.
// A parked local deadline preserves that reading without receiving a reply.
func(c *ApplicationsClient)%[1]sWithPrevious(query Query,previous %[2]s)(%[2]s,error){
 if query.WaitMs!=%[4]s||query.Limit<1||query.Limit>64||previous.Outcome!=OutcomePage||previous.Cursor==""||len(previous.Cursor)>256||query.Cursor!=previous.Cursor||len(previous.Registrations)!=0||previous.Reason!=""{return %[2]s{},DispatchError("bad_value")}
 return c.send%[1]s(%[3]s{Query:query},&previous)
}
`, method, result, args, limit)
		return
	}
	if svc.WireName == parkedApplicationsV3 && m.Name == "ObserveLocalHost" {
		fmt.Fprintf(b, `
// %[1]sWithPrevious waits from the exact previous page for the same
// application. A parked local deadline preserves that page without a new read.
func(c *ApplicationsClient)%[1]sWithPrevious(application string,previous %[2]s)(%[2]s,error){
 if previous.Outcome!=OutcomePage||previous.Cursor==""||len(previous.Cursor)>256||previous.Reason!=""{return %[2]s{},DispatchError("bad_value")}
 return c.send%[1]s(%[3]s{Application:application,Cursor:previous.Cursor,WaitMs:%[4]s},&previous)
}
`, method, result, args, limit)
		return
	}
	outcome, extra, cursorLimit := "ApplicationOutcomePage", "", 128
	if svc.WireName == parkedApplicationsV3 {
		outcome, extra, cursorLimit = "OutcomePage", `||previous.Reason!=""`, 256
	}
	fmt.Fprintf(b, `
// %[1]sWithPrevious waits from the exact previous page of the same caller and
// runtime. A parked local deadline preserves that page without a new read.
func(c *ApplicationsClient)%[1]sWithPrevious(previous %[2]s)(%[2]s,error){
 if previous.Outcome!=%[5]s||previous.Cursor==""||len(previous.Cursor)>%[6]d%[7]s{return %[2]s{},DispatchError("bad_value")}
 return c.send%[1]s(%[3]s{Cursor:previous.Cursor,WaitMs:%[4]s},&previous)
}
`, method, result, args, limit, outcome, cursorLimit, extra)
}

// goApplicationsSessionClient uses the same transport shape as the generated
// Messages session client, without introducing an import between contracts.
func goApplicationsSessionClient(b *strings.Builder) {
	b.WriteString(`
// ApplicationsSessionTransport is the context-aware exchange of a retained,
// verified local IPC session. The transport owns its hello and park admission.
type ApplicationsSessionTransport interface{
 ExchangeFrameContext(ctx context.Context,frame []byte)([]byte,error)
 ExchangeFrameParkedContext(ctx context.Context,frame []byte,timed func(int64)([]byte,error),parked func(*int64)([]byte,error))([]byte,bool,error)
}

// NewApplicationsSessionClient uses the given dedicated session until its
// caller closes it. A session that declines parking retains timed exchanges.
func NewApplicationsSessionClient(ctx context.Context,t ApplicationsSessionTransport)*ApplicationsClient{
 return &ApplicationsClient{transport:withContext(t,ctx)}
}
`)
}

func goHasParkedHold(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if goParkedHoldWait(svc, m) != "" {
				return true
			}
		}
	}
	return false
}

func goParkedMessagesWait(svc Service, m Method) string {
	if svc.WireName != parkedMessages || m.Name != "Wait" || m.Oneway {
		return ""
	}
	return goParkedApplicationWaitMaximum(svc, m)
}

func goHasParkedMessagesWait(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if goParkedMessagesWait(svc, m) != "" {
				return true
			}
		}
	}
	return false
}

func goMessagesHeadersClient(b *strings.Builder, s *Definition, svc Service, m Method, limit string) {
	fmt.Fprintf(b, `
// MessagesSessionTransport is the context-aware exchange of a retained,
// verified local IPC session. The transport owns its hello and park admission.
type MessagesSessionTransport interface{
 ExchangeFrameContext(ctx context.Context,frame []byte)([]byte,error)
 ExchangeFrameParkedContext(ctx context.Context,frame []byte,timed func(int64)([]byte,error),parked func(*int64)([]byte,error))([]byte,bool,error)
}

// New%[1]sSessionClient uses the given dedicated session until its caller
// closes it. A session that declined parked waits retains timed exchanges.
func New%[1]sSessionClient(ctx context.Context,t MessagesSessionTransport)*%[1]sClient{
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

const goParkedApplicationRoute = `
// ParkedServiceMethod reads the untrusted envelope for local preflight. It
// leaves transport negotiation and typed argument validation to the receiver.
func ParkedServiceMethod(frame []byte)(service,method string,parked bool,err error){
 v,err:=servicePayloadMode(frame,true);if err!=nil{return "","",false,err};return v.Service,v.Method,v.Park!=nil,nil
}
`

func goParkedSetupReceive(svc Service, m Method) bool {
	return svc.WireName == parkedApplicationsV3 && m.Name == "ReceiveSetupRequest" && !m.Oneway
}

func goHasParkedSetupReceive(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if goParkedSetupReceive(svc, m) {
				return true
			}
		}
	}
	return false
}

// These routes are the local observation cohorts with typed preflight.
// OpenRequest.wait_ms is an activation budget and belongs to ordinary dispatch.
func goParkedApplicationInvalid(svc Service, m Method) string {
	var invalid []string
	switch svc.WireName + " " + m.Name {
	case parkedApplicationsV2 + " Observe":
		invalid = append(invalid, "len(args.Cursor)>128")
	case parkedApplicationsV3 + " Observe":
		// Published Query describes these bounds without codec range checks.
		return "args.Query.WaitMs!=" + goParkedWaitMaximum("0..30000") + "||args.Query.Limit<1||args.Query.Limit>64"
	case parkedApplicationsV3 + " ObserveOwn", parkedApplicationsV3 + " ObserveLocalHost", parkedApplicationsV3 + " Hold", parkedResponderWait + " Observe":
	case parkedMessages + " Wait":
		invalid = append(invalid,
			`args.View==ViewHeaders&&(args.Instance!=""||args.After!="")`,
			`args.View==ViewBody&&(args.Instance==""||args.Revision!="")`)
	default:
		return ""
	}
	invalid = append(invalid, "args.WaitMs!="+goParkedApplicationWaitMaximum(svc, m))
	return strings.Join(invalid, "||")
}

func goParkedApplicationWaitMaximum(svc Service, m Method) string {
	for _, field := range m.Args {
		if field.Name == "wait_ms" {
			bound := field.Ann["range"]
			if bound == "" {
				bound = resolveWaitBounds[svc.WireName+" "+m.Name]
			}
			return goParkedWaitMaximum(bound)
		}
	}
	panic(fmt.Sprintf("parked %s %s has no wait_ms argument", svc.WireName, m.Name))
}

func goParkedApplicationPreflight(b *strings.Builder, svc Service) {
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
		if m.Oneway {
			continue
		}
		invalid := goParkedApplicationInvalid(svc, m)
		if invalid == "" && !goParkedSetupReceive(svc, m) {
			continue
		}
		fmt.Fprintf(b, "case %q:r:=&reader{buf:[]byte(v.Arguments),depth:1};r.ws();args,err:=r.decode%s();if err!=nil{return nil,nil,err};r.ws();if r.pos!=len(r.buf){return nil,nil,r.refuse(\"trailing_bytes\")};", m.Name, argsName(svc, m))
		if invalid != "" {
			fmt.Fprintf(b, "if %s{return nil,nil,DispatchError(\"bad_value\")};", invalid)
		}
		fmt.Fprintf(b, "return v.TimeoutMs,func(h %s)([]byte,error){payload,err:=d.invoke%s(h,args);return serviceReply(v,payload,err)},nil\n", svc.Name, goName(m.Name))
	}
	b.WriteString("default:return nil,nil,DispatchError(\"unknown_field\")}\n}\n")
}

// goHoldPresenceWorkflow binds the generated Hold to the local resolver's kept session.
const goHoldPresenceWorkflow = `
// presenceHoldWait is the wait each Hold asks the receiver to park for.
var presenceHoldWait = HOLD_WAIT_MS * time.Millisecond

var errPresenceHoldSender = errors.New("applications Hold requires the generated parked sender")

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

// HoldPresence owns one verified local session for an already announced
// instance. Each applied answer rearms Hold on that same session. It returns
// the terminal answer or transport error, and the local receipt time of the
// last confirmed renewal if there was one. The caller owns Announce, readmission
// and any legacy renewal for its original instance.
func HoldPresence(ctx context.Context, b Binding, presence FACADE_WIRE.ApplicationPresence) (time.Time, FACADE_WIRE.ApplicationChange, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, FACADE_WIRE.ApplicationChange{}, err
	}
	if reference := b.Reference(); reference.Contract != ApplicationsV3Contract || reference.Scope != ScopeLocal {
		return time.Time{}, FACADE_WIRE.ApplicationChange{}, errors.New("Hold requires a local applications@3 binding")
	}
	if presence.Application == "" || presence.Instance == "" {
		return time.Time{}, FACADE_WIRE.ApplicationChange{}, errors.New("Hold requires the application's announced instance")
	}
	transport := b.Transport()
	// A configured limit widens by the Hold wait. An undated binding stays
	// undated, and the caller's context bounds the open (IPC-D1).
	transport = transport.WithWait(presenceHoldWait)
	session, err := transport.OpenSession(ctx)
	if err != nil {
		return time.Time{}, FACADE_WIRE.ApplicationChange{}, err
	}
	defer session.Close()
	// The generated sender lets the kept session choose from its own hello.
	// Its negotiated parked exchange ignores the configured fallback budget.
	client := APPLICATIONS_WIRE.NewApplicationsClient(presenceSessionTransport{ctx: ctx, session: session})
	var lastApplied time.Time
	for ctx.Err() == nil {
		change, err := client.Hold(presence.Application, presence.Instance, presenceHoldWait.Milliseconds())
		if err != nil || change.Outcome != FACADE_WIRE.ApplicationOutcomeApplied {
			return lastApplied, change, err
		}
		if change.Instance != presence.Instance {
			return lastApplied, change, errors.New("Hold acknowledged a different application instance")
		}
		lastApplied = time.Now()
	}
	return lastApplied, FACADE_WIRE.ApplicationChange{}, ctx.Err()
}
`
