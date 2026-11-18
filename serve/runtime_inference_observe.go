package main

import (
	"context"
	"encoding/json"
	"errors"

	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// operator@1 ObserveOperator (INF-P6): one gate the operator's changes
// advance, and a stamp of what the Hosts, Keys, Requests, Gateway and
// standard-port reads would answer. Its wakes are a key issued or revoked (IssueKey, RevokeKey and
// the holder's local-key changes), a written gateway or standard-port setting
// (the gateway and standard-port writes), each router renewal (a declaration, pairing or
// standard-port change reaches it through refreshHosts), each retained request record (Journal.OnAppend) and each rights
// change, which can change what a caller may read.

var errOperatorDecision = errors.New("inference: operator decision unavailable")

// operatorGate is the gate ObserveOperator waits on, made at first use.
func (o *inferenceOperator) operatorGate() *watch.Gate {
	o.observeOnce.Do(func() { o.observed = watch.NewGate(watch.DefaultWaiters) })
	return o.observed
}

// operatorChanged wakes every ObserveOperator wait to read again.
func (o *inferenceOperator) operatorChanged() {
	if o != nil {
		o.operatorGate().Advance()
	}
}

// followOperatorChanges advances the gate on each request record, each
// local-key change in the holder and each rights change for the runtime's
// lifetime.
func (o *inferenceOperator) followOperatorChanges() {
	if o.journal != nil {
		o.journal.OnAppend(o.operatorChanged)
	}
	if o.credentials == nil {
		return
	}
	if o.credentials.holder != nil {
		o.credentials.holder.OnLocalKeyChange(func() error { o.operatorChanged(); return nil })
	}
	if o.credentials.runtimeRights != nil && o.credentials.runtimeRights.policy != nil {
		o.credentials.runtimeRights.policy.OnChange(o.operatorChanged)
	}
}

// followRouter advances the gate at each router renewal until stop closes.
func (o *inferenceOperator) followRouter(stop, renewed <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-renewed:
		}
		renewed = o.router.Renewed()
		o.operatorChanged()
	}
}

func (o *inferenceOperator) OperatorChanges() *watch.Gate { return o.operatorGate() }

// OperatorReads decides host.manage, key.issue and audit.read for caller.
func (o *inferenceOperator) OperatorReads(ctx context.Context, caller inference.Subject) (inferenceservice.OperatorReads, error) {
	var reads inferenceservice.OperatorReads
	for _, rule := range []struct {
		action string
		held   *bool
	}{{inference.ActionHostManage, &reads.Hosts}, {inference.ActionKeyIssue, &reads.Keys}, {inference.ActionAuditRead, &reads.Requests}} {
		switch word, _ := o.admits(ctx, caller, rule.action); word {
		case "":
			*rule.held = true
		case "unavailable":
			return inferenceservice.OperatorReads{}, errOperatorDecision
		}
	}
	return reads, nil
}

// operatorStamp is what the permitted reads answer. Hosts reads the router's
// last reading and starts no survey, the standard-port read asks no port, and Requests is the
// journal's end: its retained entries never change.
type operatorStamp struct {
	Hosts    *iwire.HostList     `json:"hosts,omitempty"`
	Gateway  *iwire.GatewayState `json:"gateway,omitempty"`
	Port     *portState          `json:"port,omitempty"`
	Keys     *iwire.KeyList      `json:"keys,omitempty"`
	Requests *int64              `json:"requests,omitempty"`
}

func (o *inferenceOperator) OperatorStamp(ctx context.Context, reads inferenceservice.OperatorReads) ([]byte, error) {
	var stamp operatorStamp
	if reads.Hosts {
		hosts, gateway, port := o.hostList(ctx, false), o.gatewayState(), o.standardPortState(false)
		stamp.Hosts, stamp.Gateway, stamp.Port = &hosts, &gateway, &port
	}
	if reads.Keys {
		keys := o.keyList()
		stamp.Keys = &keys
	}
	if reads.Requests && o.journal != nil {
		end := o.journal.Next()
		stamp.Requests = &end
	}
	return json.Marshal(stamp)
}
