package main

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// App Model jobs belong to the caller whose call the application accepted
// (architect ruling 2026-11-23, FAC-M34). The gateway records the owner when
// it passes the application's accepted answer, and answers every job verb
// naming a job this caller did not start as not_found with reason job, before
// rights questions and without sending anything to the application. A job
// this instance never accepted reads the same answer.
//
// The record lives on the owned session: one runtime epoch and one
// instance. A runtime restart starts every instance anew, and a job id from
// before reads stale (old instance) or not_found (no record).

// applicationV3JobsKept and applicationV3KeysKept bound one instance's
// records. An evicted job reads not_found to everyone. Only keys callers
// chose are recorded; a key the gateway generated cannot collide.
const (
	applicationV3JobsKept = 4096
	applicationV3KeysKept = 4096
)

// applicationV3Party is one caller as job ownership sees it: the rights
// subject and the desktop session it calls from, as a starter-only
// command's start receipt binds it. A caller whose desktop session is unknown owns no job,
// as startedFor refuses it a stop.
type applicationV3Party struct {
	account, program, desktop string
	known                     bool
}

func applicationV3PartyOf(c applicationV3Caller) applicationV3Party {
	desktop, ok := applicationSession(c.peer)
	if !ok {
		desktop = ""
	}
	return applicationV3Party{account: c.subject.Account, program: c.subject.Program, desktop: desktop, known: ok}
}

// heldByOther reports whether another caller already sent key to this
// instance.
func (t *applicationV3JobTable) heldByOther(key string, p applicationV3Party) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	owner, ok := t.keys[key]
	return ok && owner != p
}

// applicationV3JobTable is one owned instance's record of which caller
// started which job and which caller first sent which idempotency key.
type applicationV3JobTable struct {
	mu       sync.Mutex
	jobs     map[string]applicationV3Party
	jobOrder []string
	keys     map[string]applicationV3Party
	keyOrder []string
}

// claimKey records p as the sender of key, and is false when another caller
// already sent it to this instance. The application keeps one answer per key
// for every caller, so a second caller's key would replay the first caller's
// answer, its job id included.
func (t *applicationV3JobTable) claimKey(key string, p applicationV3Party) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if owner, ok := t.keys[key]; ok {
		return owner == p
	}
	if t.keys == nil {
		t.keys = map[string]applicationV3Party{}
	}
	t.keys[key] = p
	t.keyOrder = append(t.keyOrder, key)
	for len(t.keyOrder) > applicationV3KeysKept {
		delete(t.keys, t.keyOrder[0])
		t.keyOrder = t.keyOrder[1:]
	}
	return true
}

// recordJob makes p the owner of job. The first owner stays: it is false when
// the application answered another caller's job id again, or when p's
// desktop session is unknown.
func (t *applicationV3JobTable) recordJob(job string, p applicationV3Party) bool {
	if !p.known {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if owner, ok := t.jobs[job]; ok {
		return owner == p
	}
	if t.jobs == nil {
		t.jobs = map[string]applicationV3Party{}
	}
	t.jobs[job] = p
	t.jobOrder = append(t.jobOrder, job)
	for len(t.jobOrder) > applicationV3JobsKept {
		delete(t.jobs, t.jobOrder[0])
		t.jobOrder = t.jobOrder[1:]
	}
	return true
}

func (t *applicationV3JobTable) ownedBy(job string, p applicationV3Party) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	owner, ok := t.jobs[job]
	return ok && p.known && owner == p
}

// applicationV3JobVerb reports whether tool acts on one job: app_job, or a
// command of the reserved kind job (FAC-M34).
func applicationV3JobVerb(tool string) bool {
	return tool == "app_job" || strings.HasPrefix(tool, "job.")
}

// applicationV3JobNamed is the job a job verb's arguments name: JobRequest's
// job for app_job, and the string argument job for a command of kind job. A
// command of kind job without one reads reason field:job:<missing|type>.
func applicationV3JobNamed(call appmodel.GatewayCall) (string, string) {
	if call.Tool == "app_job" {
		request, err := appmodel.DecodeJobRequest([]byte(call.Arguments))
		if err != nil {
			return "", "field:job:type"
		}
		return request.Job, ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(call.Arguments), &fields) != nil {
		return "", "field:$:type"
	}
	raw, ok := fields["job"]
	if !ok {
		return "", "field:job:missing"
	}
	var job string
	if json.Unmarshal(raw, &job) != nil {
		return "", "field:job:type"
	}
	return job, ""
}
