// Package catalogue holds the generated Messages host catalogue and reads
// its wake prompt templates for every agent connection.
package catalogue

import (
	_ "embed"
	"encoding/json"
	"errors"
)

//go:embed messages-tools.json
var messagesCatalogue []byte

type WakeTemplates struct {
	First      string `json:"first"`
	Repeat     string `json:"repeat"`
	Anonymous  string `json:"anonymous"`
	Unticketed string `json:"unticketed"`
	Legacy     string `json:"legacy"`
	// Asks is the fixed pointer for an answerable Asks occurrence (ASK-R14).
	Asks           string `json:"asks"`
	Summary        string `json:"summary"`
	AnswerableAsks string `json:"answerable_asks"`
	WaitingAsks    string `json:"waiting_asks"`
	AwaitedReplies string `json:"awaited_replies"`
	// Read holds the pointer forms that name oa_messages_read; validators
	// accept them alongside the forms above.
	Read ReadTemplates `json:"read"`
	// Wait holds the oa_messages_wait forms earlier releases emitted.
	Wait WaitTemplates `json:"wait"`
}

// WaitTemplates are the wake pointers that name oa_messages_wait. A pointer
// queued before an update still validates against them.
type WaitTemplates struct {
	First          string `json:"first"`
	Anonymous      string `json:"anonymous"`
	Unticketed     string `json:"unticketed"`
	Summary        string `json:"summary"`
	AwaitedReplies string `json:"awaited_replies"`
}

// ReadTemplates are the wake pointers that name oa_messages_read. Delivery
// announces news about a message the chat sent.
type ReadTemplates struct {
	First          string `json:"first"`
	Anonymous      string `json:"anonymous"`
	Unticketed     string `json:"unticketed"`
	Summary        string `json:"summary"`
	AwaitedReplies string `json:"awaited_replies"`
	Delivery       string `json:"delivery"`
}

// WakePrompt reads the catalogue producer's generated metadata. Every agent
// connection and every projected host module consume these exact bytes.
func WakePrompt() (WakeTemplates, error) {
	var catalogue struct {
		WakePrompt WakeTemplates `json:"wake_prompt"`
	}
	if err := json.Unmarshal(messagesCatalogue, &catalogue); err != nil {
		return WakeTemplates{}, err
	}
	t := catalogue.WakePrompt
	if t.First == "" || t.Repeat == "" || t.Anonymous == "" || t.Unticketed == "" || t.Legacy == "" || t.Asks == "" ||
		t.Summary == "" || t.AnswerableAsks == "" || t.WaitingAsks == "" || t.AwaitedReplies == "" ||
		t.Read.First == "" || t.Read.Anonymous == "" || t.Read.Unticketed == "" || t.Read.Summary == "" || t.Read.AwaitedReplies == "" || t.Read.Delivery == "" ||
		t.Wait.First == "" || t.Wait.Anonymous == "" || t.Wait.Unticketed == "" || t.Wait.Summary == "" || t.Wait.AwaitedReplies == "" {
		return WakeTemplates{}, errors.New("generated wake prompt missing")
	}
	return catalogue.WakePrompt, nil
}
