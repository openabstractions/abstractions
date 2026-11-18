package main

import "strconv"

// The Go WAIT-PUSH observation cohorts: one method per contract whose
// receiver parks a local observation. Other backends and service definitions
// keep their existing closed request envelope until their own receive.
const (
	parkedInventoryContract = "abstraction.storage/inventory-source@1"
	parkedLeasesContract    = "abstraction.resource/leases@1"
	parkedConfigObserver    = "abstraction.config/observer@2"
	parkedModelsContract    = "abstraction.inference/models@1"
)

// goParkedObservation is one cohort method. valid and invalid are the
// argument checks beside the wait maximum, as the client and the receiver
// spell them; unchanged is the answer at a parked caller's own deadline.
type goParkedObservation struct {
	method, valid, invalid, unchanged string
}

var goParkedObservations = map[string]goParkedObservation{
	parkedInventoryContract: {"Observe", "&&args.MaxChanges>=1&&args.MaxChanges<=256&&len(args.Cursor)<=256",
		"||args.MaxChanges<1||args.MaxChanges>256||len(args.Cursor)>256", goParkedInventoryUnchanged},
	parkedLeasesContract: {"Observe", "", "", goParkedLeasesUnchanged},
	parkedConfigObserver: {"ObserveKeys", "", "", goParkedConfigUnchanged},
	parkedModelsContract: {"Observe", "", "", goParkedModelsUnchanged},
}

func goParkedInventory(s *Definition) bool {
	for _, svc := range s.Services {
		if _, ok := goParkedObservations[svc.WireName]; ok {
			return true
		}
	}
	return false
}

// goParkedObservationOf is svc's cohort method when svc has one.
func goParkedObservationOf(svc Service) (goParkedObservation, bool) {
	o, ok := goParkedObservations[svc.WireName]
	return o, ok
}

func goParkedInventoryWait(svc Service, m Method) string {
	if o, ok := goParkedObservationOf(svc); !ok || m.Name != o.method {
		return ""
	}
	// A published method that predates Thrift range decoding has its maximum
	// recorded by the resolver generator, and it remains a method check.
	return goParkedApplicationWaitMaximum(svc, m)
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

const goParkedInventoryUnchanged = `SourcePage{Outcome:SourcePageOutcomePage,Stores:[]Store{},Manifests:[]ManifestHolders{},Objects:[]ObjectHolders{},Dangling:[]Dangling{},Changes:[]SourceChange{},Complete:true,Cursor:args.Cursor}`

const goParkedConfigUnchanged = `ConfigObservationV2{Outcome:ObservationOutcomeV2Unchanged,Cursor:args.Cursor}`

const goParkedModelsUnchanged = `ModelListObservation{Outcome:ModelListObservationOutcomeUnchanged,Version:args.Version}`

const goParkedLeasesUnchanged = `ObserveResult{Outcome:ResourceCallOutcomeOk,Page:&YieldPage{Requests:[]YieldRequest{},Next:args.Cursor}}`
