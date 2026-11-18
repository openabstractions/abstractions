package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A generated Go dispatcher answers a handler panic with internal
// "handler failed" and writes the service, method, panic value and stack to
// standard error. A panicking remote admission check does the same. The
// generated file imports runtime/debug and log/slog and nothing else that
// reaches out. A program that installed its own slog handler also receives
// the panic as one ERROR record with the crash attributes (logging LOG-S18);
// with slog's own handler standard error carries the panic once.
func TestGeneratedDispatcherWritesHandlerPanicStack(t *testing.T) {
	s, e := parse(head + replyFixture)
	if e != nil {
		t.Fatal(e)
	}
	code := genGo(s)
	var imports []string
	for _, line := range strings.Split(code, "\n") {
		if strings.HasPrefix(line, "import") {
			imports = append(imports, line)
		}
	}
	if !slices.Equal(imports, []string{`import "time"`, `import "runtime/debug"`, `import "log/slog"`, `import "context"`}) {
		t.Fatalf("generated imports %q", imports)
	}
	if err := checkImports(emitted{def: s, lang: "go", imports: includeImports(backends[0], s), body: code}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for n, b := range map[string]string{"go.mod": "module reply.test\n\ngo 1.22\n", "rec.go": code, "rec_test.go": replyGoTest, "panic_test.go": handlerPanicGoTest} {
		if e = os.WriteFile(filepath.Join(dir, n), []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	c := exec.Command("go", "test", "-run", "^TestHandlerPanic", "-count=1", ".")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off")
	out, e := c.CombinedOutput()
	if e != nil {
		t.Fatalf("%v\n%s", e, out)
	}
}

const handlerPanicGoTest = `package rec
import("context";"errors";"log/slog";"os";"os/exec";"strings";"sync";"testing";"time")
type remoteQuery struct{*QueryDispatcher}
func(remoteQuery)RemoteMethodProfile(string,string)(string,bool){return "call",true}
func TestHandlerPanic(t *testing.T){
 if os.Getenv("HANDLER_PANIC_CHILD")=="1"{
  _,e:=NewQueryClient(&QueryDispatcher{Handler:&handler{}}).Fail("panic");var se *ServiceError
  if !errors.As(e,&se)||se.Code!=ServiceErrorCodeInternal||se.Message!="handler failed"{t.Fatalf("wire reply %#v",e)}
  frame:=[]byte("{\"version\":1,\"service\":\"example.query/query@1\",\"method\":\"Reset\",\"arguments\":{}}")
  b,e:=ServeEndpointRemote(frame,"p","v",func(string,string,string)error{panic(errors.New("admission broke"))},remoteQuery{&QueryDispatcher{Handler:&handler{}}});if e!=nil{t.Fatal(e)}
  _,e=serviceResponse(b,"example.query/query@1","Reset");if !errors.As(e,&se)||se.Code!=ServiceErrorCodeInternal||se.Message!="handler failed"{t.Fatalf("admission reply %#v",e)}
  return
 }
 c:=exec.Command(os.Args[0],"-test.run=^TestHandlerPanic$");c.Env=append(os.Environ(),"HANDLER_PANIC_CHILD=1")
 var stdout,stderr strings.Builder;c.Stdout,c.Stderr=&stdout,&stderr
 if e:=c.Run();e!=nil{t.Fatalf("child %v\n%s\n%s",e,stdout.String(),stderr.String())}
 log:=stderr.String()
 for _,want:=range []string{"example.query/query@1 Fail: handler panic: secret panic\n","goroutine ","(*handler).Fail(","example.query/query@1 Reset admission: handler panic: admission broke\n"}{
  if !strings.Contains(log,want){t.Fatalf("standard error lacks %q:\n%s",want,log)}
 }
 if strings.Contains(stdout.String(),"handler panic"){t.Fatalf("panic written to standard output:\n%s",stdout.String())}
 if n:=strings.Count(log,"Fail: handler panic");n!=1{t.Fatalf("standard error carries the panic %d times:\n%s",n,log)}
}
type capture struct{mu sync.Mutex;records []slog.Record}
func(c *capture)Enabled(context.Context,slog.Level)bool{return true}
func(c *capture)Handle(_ context.Context,r slog.Record)error{c.mu.Lock();c.records=append(c.records,r);c.mu.Unlock();return nil}
func(c *capture)WithAttrs([]slog.Attr)slog.Handler{return c}
func(c *capture)WithGroup(string)slog.Handler{return c}
func TestHandlerPanicSlog(t *testing.T){
 before:=slog.Default();defer slog.SetDefault(before)
 c:=&capture{};slog.SetDefault(slog.New(c))
 _,_=NewQueryClient(&QueryDispatcher{Handler:&handler{}}).Fail("panic")
 n:=0;for deadline:=time.Now().Add(5*time.Second);time.Now().Before(deadline);time.Sleep(time.Millisecond){c.mu.Lock();n=len(c.records);c.mu.Unlock();if n>0{break}}
 if n!=1{t.Fatalf("slog records %d",n)}
 c.mu.Lock();r:=c.records[0];c.mu.Unlock();attrs:=map[string]string{};r.Attrs(func(a slog.Attr)bool{attrs[a.Key]=a.Value.String();return true})
 if r.Level!=slog.LevelError||r.Message!="handler panic"||attrs["crash.kind"]!="panic"||attrs["crash.source"]!="dispatcher"||attrs["crash.service"]!="example.query/query@1"||attrs["crash.method"]!="Fail"||attrs["crash.value"]!="secret panic"||!strings.Contains(attrs["crash.stack"],"(*handler).Fail("){t.Fatalf("record %v %q %v",r.Level,r.Message,attrs)}
}
`
