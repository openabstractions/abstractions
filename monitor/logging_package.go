package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// packageContract is the logging service's debug packages (LOG-K1).
const packageContract = "abstraction.logging/package@1"

// packageReadWait is how long one package@1 Read waits for a preparation.
const packageReadWait = 25 * time.Second

// packageWait bounds one preparation and download.
const packageWait = 10 * time.Minute

// nativeLogSources are the native sources a debug package holds on this
// platform (architect ruling C3 of 2026-11-23).
func nativeLogSources() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"windows/application", "windows/system"}
	case "linux":
		return []string{"linux/system-journal", "linux/user-journal"}
	case "darwin":
		return []string{"macos/oslog"}
	}
	return []string{}
}

// loggingPackage is the Panel's Save of a debug package (LOG-K5): the
// logging service prepares it for the window and program the page shows,
// and the Panel hands it to the browser as a download, which the person
// saves where they choose. since and until default to the last hour;
// program, when given, narrows it to one program. Every refusal is one plain
// sentence in text, which the page shows in its status line
// (packageSaveScript): the Panel opens no error page.
func (p *servicePanel) loggingPackage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "A debug package is read with GET.", 405)
		return
	}
	q := r.URL.Query()
	now := time.Now()
	since, until := now.Add(-time.Hour), now
	if text := q.Get("since"); text != "" {
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			http.Error(w, "The start of the window is not a valid time.", 400)
			return
		}
		since = t
	}
	if text := q.Get("until"); text != "" {
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			http.Error(w, "The end of the window is not a valid time.", 400)
			return
		}
		until = t
	}
	request := wire.PackageRequest{AllPrograms: true, Programs: []string{}, Since: since.UTC().Format(time.RFC3339Nano), Until: until.UTC().Format(time.RFC3339Nano),
		Sources: nativeLogSources(), PrivateValues: q.Get("private") == "1"}
	if program := q.Get("program"); program != "" {
		request.AllPrograms, request.Programs = false, []string{program}
	}
	ctx, cancel := context.WithTimeout(r.Context(), packageWait)
	defer cancel()
	binding, err := panelMachine().ResolveService(ctx, packageContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		packageUnreachable(w, err)
		return
	}
	transport := binding.Transport()
	transport.Timeout = packageReadWait + 5*time.Second
	packages := wire.NewPackagerClient(transport)
	prepared, err := packages.Prepare(request)
	if err != nil {
		packageUnreachable(w, err)
		return
	}
	if prepared.Outcome != wire.PackageOutcomeAccepted {
		http.Error(w, packageRefusal(prepared.Outcome), http.StatusConflict)
		return
	}
	var offset int64
	started := false
	unavailable := 0
	for {
		chunk, err := packages.Read(prepared.ID, offset, packageReadWait.Milliseconds())
		if err != nil {
			if started {
				panic(http.ErrAbortHandler)
			}
			packageUnreachable(w, err)
			return
		}
		switch chunk.Outcome {
		case wire.PackageReadOutcomePreparing, wire.PackageReadOutcomeUnavailable:
			if chunk.Outcome == wire.PackageReadOutcomeUnavailable {
				// A retryable read: a pause, and at most ten in a row.
				if unavailable++; unavailable < 10 {
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
				} else if !started {
					http.Error(w, "OpenAbstractions logging could not read the debug package.", http.StatusServiceUnavailable)
					return
				} else {
					panic(http.ErrAbortHandler)
				}
			}
			if ctx.Err() != nil {
				if started {
					panic(http.ErrAbortHandler)
				}
				http.Error(w, "The debug package took too long to prepare.", http.StatusGatewayTimeout)
				return
			}
			continue
		case wire.PackageReadOutcomeData:
			unavailable = 0
		default:
			if started {
				panic(http.ErrAbortHandler)
			}
			slog.Info("read outcome {outcome}", "component", "debug package", "outcome", chunk.Outcome)
			http.Error(w, "OpenAbstractions logging could not prepare the debug package.", http.StatusConflict)
			return
		}
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", `attachment; filename="`+packageFileName(now)+`"`)
			w.Header().Set("Content-Length", strconv.FormatInt(chunk.Total, 10))
		}
		if _, err := w.Write(chunk.Data); err != nil {
			panic(http.ErrAbortHandler)
		}
		offset += int64(len(chunk.Data))
		if chunk.EOF {
			return
		}
		if len(chunk.Data) == 0 {
			panic(http.ErrAbortHandler)
		}
	}
}

// packageFileName is the suggested name of a saved debug package.
func packageFileName(at time.Time) string {
	return "oa-debug-package-" + at.Format("20060102-150405") + ".zip"
}

// packageUnreachable answers a failed resolution or call with one sentence
// and writes the detail to the Panel's log. An absent runtime reads as the
// shell's runtime banner sentence, which shows the banner.
func packageUnreachable(w http.ResponseWriter, err error) {
	var resolution *facade.ResolutionError
	if errors.As(err, &resolution) && resolution.Status == facade.RuntimeUnavailable {
		http.Error(w, "OpenAbstractions is not running.", http.StatusServiceUnavailable)
		return
	}
	slog.Warn("debug package failed", "component", "debug package", "cause", err)
	http.Error(w, "OpenAbstractions logging cannot prepare a debug package now.", http.StatusServiceUnavailable)
}

// packageSaveScript is the pages' Prepare debug package: it fetches
// /logging/package for the query in params and hands the package to the
// browser as a download named by the reply. A refusal is one sentence in the
// status line status; the page stays where it is.
const packageSaveScript = `
function oaSavePanelBlob(blob,name){
 const link=document.createElement('a');link.href=URL.createObjectURL(blob);link.download=name;link.hidden=true;
 document.body.append(link);link.click();link.remove();setTimeout(()=>URL.revokeObjectURL(link.href),60e3);
}
async function oaSavePackage(status,params){oaSetStatus(status,'loading','Preparing the debug package…');
 let reply;try{reply=await fetch('/logging/package?'+params,{headers:{'X-Panel-Key':key}})}catch(e){oaSetStatus(status,'error','The Panel could not reach OpenAbstractions logging.');return}
 if(!reply.ok){let text='';try{text=(await reply.text()).trim().split(/\r?\n/)[0]}catch(e){}oaSetStatus(status,'error',text||'OpenAbstractions logging cannot prepare a debug package now.');return}
 const name=(/filename="([^"]+)"/.exec(reply.headers.get('Content-Disposition')||'')||[])[1]||'oa-debug-package.zip';
 let blob;try{blob=await reply.blob()}catch(e){oaSetStatus(status,'error','The download stopped before the package was complete.');return}
 oaSavePanelBlob(blob,name);
 oaSetStatus(status,'ok','The debug package is in your downloads.')}
`

func packageRefusal(outcome wire.PackageOutcome) string {
	switch outcome {
	case wire.PackageOutcomeBusy:
		return "A debug package is already being prepared. Try again when it is saved."
	case wire.PackageOutcomeInvalid:
		return "OpenAbstractions logging refused this window: a package covers at most 7 days."
	}
	return "OpenAbstractions logging cannot prepare a debug package now."
}
