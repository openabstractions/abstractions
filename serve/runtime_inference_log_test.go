package main

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestInferenceLogChat3PreservesObservedUsagePresence(t *testing.T) {
	zero, output := int64(0), int64(12)
	result := inferenceLogRecord(inference.Record{ChatVersion: 3, Model: "actual-model", Outcome: "completed", FinishReason: "other", ChatUsage: &iwire.ChatUsage{Input: &zero, Output: &output, Reasoning: &zero}}, time.Unix(0, 0))
	if result.Msg != inference.ChatV3Contract || result.Attrs["tokens_in"] != "0" || result.Attrs["tokens_out"] != "12" || result.Attrs["reasoning_tokens"] != "0" {
		t.Fatalf("chat3 record %+v", result)
	}
	if _, present := result.Attrs["cache_read_tokens"]; present {
		t.Fatal("absent usage became zero")
	}
	if result.Attrs["gen_ai.usage.output_tokens"] != "12" || result.Attrs["gen_ai.response.finish_reasons"] != `["other"]` || result.Attrs["gen_ai.provider.name"] != "openabstractions" || result.Attrs["gen_ai.request.model"] != "actual-model" {
		t.Fatalf("GenAI mapping %v", result.Attrs)
	}
	absent := inferenceLogRecord(inference.Record{ChatVersion: 3, Outcome: "failed"}, time.Unix(0, 0)).Attrs
	for _, key := range []string{"tokens_in", "tokens_out", "gen_ai.usage.input_tokens", "gen_ai.response.finish_reasons", "oa.inference.chat_input_size"} {
		if _, present := absent[key]; present {
			t.Fatalf("unobserved %s became present", key)
		}
	}
}

// A runtime log record names the contract its call came through. The live
// walkthrough of 2026-10-02 (D12) found image@1 calls logged as
// abstraction.inference/chat@1.
func TestInferenceLogRecordsNameTheirContract(t *testing.T) {
	for _, c := range []struct {
		profile string
		want    string
	}{
		{"", "abstraction.inference/chat@1"},
		{router.ProfileEmbed, "abstraction.inference/embed@1"},
		{"preload", "abstraction.inference/preload@1"},
		{router.ProfileImage, "abstraction.inference/image@1"},
		{router.ProfileVideo, "abstraction.inference/video@1"},
		{router.ProfileSpeech, "abstraction.inference/speech@1"},
		{router.ProfileTranscription, "abstraction.inference/transcription@1"},
		{router.ProfileLive, "abstraction.inference/live@1"},
	} {
		rec := inference.Record{Profile: c.profile, Host: "modelhost", Model: "flux2-klein-4b", Outcome: "forbidden", Reason: "output:forbidden"}
		got := inferenceLogRecord(rec, time.Unix(0, 0))
		if got.Msg != c.want {
			t.Fatalf("profile %q is logged as %q, want %q", c.profile, got.Msg, c.want)
		}
		if got.Attrs["reason"] != "output:forbidden" || got.Attrs["host"] != "modelhost" {
			t.Fatalf("profile %q attributes %v", c.profile, got.Attrs)
		}
		if _, ok := got.Attrs["operation"]; ok {
			t.Fatalf("an empty attribute is kept: %v", got.Attrs)
		}
	}
}

// A local caller's request record carries the caller as its private subject;
// a claim a paired runtime relayed does not (LOG-P9).
func TestInferenceLogStampsOnlyALocalProvenCaller(t *testing.T) {
	sink, closeSink, err := runtimeLogSink(filepath.Join(t.TempDir(), "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink.Close()
	raw := sink.(*logstore.FileSink)
	writer, err := runtimeAttributedLogWriter(raw)
	if err != nil {
		t.Fatal(err)
	}
	caller := filepath.Join(t.TempDir(), "opencode.exe")
	local := inference.Record{Program: caller, Host: "lemonade", Outcome: "unavailable", Reason: "engine:none"}
	relayed := inference.Record{Program: caller, Claim: "remote-app", Domain: "paired", Outcome: "response"}
	// A direct remote caller is named remote:<key hash>, never a local program.
	direct := inference.Record{Program: "remote:" + strings.Repeat("ab", 32), Domain: "paired", Outcome: "response"}
	for _, rec := range []inference.Record{local, relayed, direct} {
		if err := writeInferenceLog(writer, rec, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	history, err := raw.ScanApplicationHistory("")
	if err != nil || len(history.Rows) != 3 || history.Rows[0].Emitter == nil || history.Rows[1].Emitter == nil || history.Rows[2].Emitter == nil {
		t.Fatalf("history %+v %v", history, err)
	}
	if !logstore.SameCaller(history.Rows[0].Emitter.Subject, caller) || history.Rows[1].Emitter.Subject != "" || history.Rows[2].Emitter.Subject != "" {
		t.Fatalf("subjects %q %q %q", history.Rows[0].Emitter.Subject, history.Rows[1].Emitter.Subject, history.Rows[2].Emitter.Subject)
	}
}

// F20: a call a named selection policy routed to a fallback is logged with the
// route that ran and the preferred route known unavailable; an explicit call
// carries no selection attributes.
func TestInferenceLogRecordNamesThePreferredRoute(t *testing.T) {
	rec := inference.Record{Operation: "op-1", Host: "ollama", Model: "local-model", Outcome: "completed",
		Preferred: "cloud-model", PreferredHost: "cloud", Selection: "preferred_route_unavailable"}
	got := inferenceLogRecord(rec, time.Unix(0, 0)).Attrs
	if got["host"] != "ollama" || got["model"] != "local-model" || got["preferred_model"] != "cloud-model" ||
		got["preferred_host"] != "cloud" || got["selection"] != "preferred_route_unavailable" {
		t.Fatalf("selection attributes %v", got)
	}
	explicit := inferenceLogRecord(inference.Record{Host: "ollama", Model: "local-model", Outcome: "completed"}, time.Unix(0, 0)).Attrs
	for _, key := range []string{"preferred_model", "preferred_host", "selection"} {
		if _, ok := explicit[key]; ok {
			t.Fatalf("explicit call logged %s: %v", key, explicit)
		}
	}
}

// An ERROR of a caller persists the records of the engine that served its
// call as context, from the request record's served-by link (LOG-S16, ruling
// C4 of 2026-11-23).
func TestInferenceLogLinksTheServingProgramToTheCallersErrorContext(t *testing.T) {
	sink, closeSink, err := runtimeLogSink(filepath.Join(t.TempDir(), "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink.Close()
	raw := sink.(*logstore.FileSink)
	writer, err := runtimeAttributedLogWriter(raw)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caller, engine := filepath.Join(dir, "opencode.exe"), filepath.Join(dir, "modelhost.exe")
	callerEmitter, err := programLogEmitter(caller)
	if err != nil {
		t.Fatal(err)
	}
	engineEmitter, err := programLogEmitter(engine)
	if err != nil {
		t.Fatal(err)
	}
	providers := &runtimeProviders{report: func(error) {}, supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	providers.supervisors["modelhost"] = &providerSupervisor{p: providers, file: providerFile{Declaration: providerDeclaration{Name: "modelhost", Program: engine}}}
	providers.supervisors["python-host"] = &providerSupervisor{p: providers, file: providerFile{Declaration: providerDeclaration{Name: "python-host", Program: filepath.Join(dir, "python.exe")}}}
	if got := providers.hostProgram("python-host"); got != "" {
		t.Fatalf("a shared interpreter served the call: %q", got)
	}
	rec := inference.Record{Program: caller, Host: "modelhost", Outcome: "failed"}
	if err := writeInferenceLog(writer, rec, time.Now(), providers.hostProgram); err != nil {
		t.Fatal(err)
	}
	info := logstore.Record{Time: logstore.At(time.Now()), Level: logstore.LevelInfo, Msg: "loading the model"}
	if err := raw.AdmitAttributed(info, engineEmitter); err != nil {
		t.Fatal(err)
	}
	failure := logstore.Record{Time: logstore.At(time.Now()), Level: logstore.LevelError, Msg: "the reply did not parse"}
	if err := raw.AdmitAttributed(failure, callerEmitter); err != nil {
		t.Fatal(err)
	}
	if err := raw.Flush(); err != nil {
		t.Fatal(err)
	}
	history, err := raw.ScanApplicationHistory("")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range history.Rows {
		if row.Emitter != nil && row.Emitter.Program == engineEmitter.Program && row.Record.Msg == "loading the model" {
			if row.Record.Attrs[logstore.AttrContext] != "context_other" || row.Record.Attrs[logstore.AttrContextAnchor] == "" {
				t.Fatalf("engine context row %+v", row.Record.Attrs)
			}
			return
		}
	}
	t.Fatalf("the serving engine's record was not persisted: %+v", history.Rows)
}

// A chat@3 record served by a sibling logs the asked name as the request
// model and the served alias as the response model.
func TestInferenceLogChat3NamesAskedAndServedModels(t *testing.T) {
	a := inferenceLogRecord(inference.Record{ChatVersion: 3, Model: "qwen3:8b-q2_K", Preferred: "qwen3:8b", Selection: "explicit_model", Outcome: "completed"}, time.Unix(0, 0)).Attrs
	if a["gen_ai.request.model"] != "qwen3:8b" || a["gen_ai.response.model"] != "qwen3:8b-q2_K" {
		t.Fatalf("GenAI model attributes %v", a)
	}
}

func TestHostedChatLogsReportedCacheReads(t *testing.T) {
	total := int64(100)
	for _, version := range []int{0, 3} {
		for _, hit := range []int64{0, 37} {
			rec := inference.Record{ChatVersion: version, TokensIn: total, ChatUsage: &iwire.ChatUsage{Input: &total, CacheRead: &hit}}
			attrs := inferenceLogRecord(rec, time.Unix(0, 0)).Attrs
			if attrs["cache_read_tokens"] != strconv.FormatInt(hit, 10) || attrs["cache_miss_tokens"] != strconv.FormatInt(total-hit, 10) || attrs["gen_ai.usage.cache_read.input_tokens"] != attrs["cache_read_tokens"] {
				t.Fatal(attrs)
			}
		}
	}
}
