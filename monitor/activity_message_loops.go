package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
)

type messageLoopOperator interface {
	LoopsForPerson() (msg.LoopPage, error)
	SetLoopRepliesForPerson(msg.LoopRepliesEdit) (msg.LoopEditResult, error)
	ContinueLoopForPerson(conversation, stop string) (msg.LoopEditResult, error)
}

type nativeMessagePersonOperator struct {
	*msg.MessagesClient
	transport listen.FrameClient
	ctx       context.Context
}

type loopPanelFrames func([]byte) ([]byte, error)

func (f loopPanelFrames) ExchangeFrame(frame []byte) ([]byte, error) { return f(frame) }

func (p *nativeMessagePersonOperator) LoopsForPersonWithCursor(cursor *string) (msg.LoopPage, error) {
	session, err := p.transport.OpenSession(p.ctx)
	if err != nil {
		return msg.LoopPage{}, err
	}
	defer session.Close()
	frames := loopPanelFrames(func(frame []byte) ([]byte, error) {
		return session.ExchangeFrameContext(p.ctx, frame)
	})
	described, err := registration.NewEndpointV2Client(frames).Describe()
	if err != nil {
		return msg.LoopPage{}, err
	}
	description := msg.EndpointDescription{Outcome: msg.EndpointDescriptionOutcome(described.Outcome)}
	for _, service := range described.Services {
		description.Services = append(description.Services, msg.EndpointServiceState{
			Service:      service.Service,
			Readiness:    msg.EndpointServiceReadiness(service.Readiness),
			Capabilities: service.Capabilities,
		})
	}
	return msg.NewMessagesClient(frames).WithDescription(description).LoopsForPersonWithCursor(cursor)
}

type activityMessageLoopPage struct {
	Outcome  string                    `json:"outcome"`
	Revision string                    `json:"revision"`
	Cursor   string                    `json:"cursor,omitempty"`
	Replies  int32                     `json:"replies"`
	Pairs    []activityMessageLoopPair `json:"pairs"`
}

type activityMessageLoopPair struct {
	ID      string                  `json:"id"`
	First   string                  `json:"first"`
	Second  string                  `json:"second"`
	Replies *int32                  `json:"replies,omitempty"`
	Stops   []activityLoopStopState `json:"stops"`
}

type activityLoopStopState struct {
	Conversation string `json:"conversation"`
	ID           string `json:"id"`
	StoppedAt    int64  `json:"stoppedAt"`
}

type activityMessageLoopEdit struct {
	Action       string `json:"action"`
	Revision     string `json:"revision"`
	Pair         string `json:"pair"`
	Replies      *int32 `json:"replies"`
	Conversation string `json:"conversation"`
	Stop         string `json:"stop"`
}

func (e activityMessageLoopEdit) valid() bool {
	replies := e.Replies == nil || *e.Replies == 0 || *e.Replies == 6 || *e.Replies == 12 || *e.Replies == 24
	switch e.Action {
	case "global":
		return loopHex(e.Revision, 64) && e.Pair == "" && e.Conversation == "" && e.Stop == "" && replies && e.Replies != nil
	case "pair":
		return loopHex(e.Revision, 64) && loopHex(e.Pair, 64) && e.Conversation == "" && e.Stop == "" && replies
	case "continue":
		return e.Revision == "" && e.Pair == "" && e.Replies == nil && loopHex(e.Conversation, 64) && loopHex(e.Stop, 48)
	}
	return false
}

func loopHex(text string, length int) bool {
	if len(text) != length {
		return false
	}
	for _, c := range text {
		if !(c >= 'a' && c <= 'f' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func (p *servicePanel) activityMessageLoops(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("X-Panel-Key") == "" {
		http.Error(w, "panel key header required", http.StatusForbidden)
		return
	}
	var edit activityMessageLoopEdit
	var cursor string
	switch r.Method {
	case http.MethodGet:
		cursor = r.URL.Query().Get("cursor")
		if len(cursor) > 256 {
			http.Error(w, "invalid reply loop cursor", http.StatusBadRequest)
			return
		}
	case http.MethodPost:
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&edit); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) || !edit.valid() {
			http.Error(w, "invalid reply loop edit", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	reader, err := messagePersonOperator(ctx)
	operator, ok := reader.(messageLoopOperator)
	if err != nil || !ok {
		panelJSON(w, activityMessageLoopPage{Outcome: "unavailable", Pairs: []activityMessageLoopPair{}})
		return
	}
	if r.Method == http.MethodPost {
		result := msg.LoopEditResult{}
		if edit.Action == "continue" {
			result, err = operator.ContinueLoopForPerson(edit.Conversation, edit.Stop)
		} else {
			result, err = operator.SetLoopRepliesForPerson(msg.LoopRepliesEdit{Revision: edit.Revision, Pair: edit.Pair, Replies: edit.Replies})
		}
		outcome := messageLoopOutcome(result.Outcome, err)
		if outcome == "page" {
			outcome = "applied"
		}
		panelJSON(w, struct {
			Outcome string `json:"outcome"`
		}{outcome})
		return
	}
	var state msg.LoopPage
	if cursor == "" {
		state, err = operator.LoopsForPerson()
	} else if pages, ok := operator.(interface {
		LoopsForPersonWithCursor(*string) (msg.LoopPage, error)
	}); ok {
		state, err = pages.LoopsForPersonWithCursor(&cursor)
	}
	page := activityMessageLoopPage{Outcome: messageLoopOutcome(state.Outcome, err), Pairs: []activityMessageLoopPair{}}
	if page.Outcome == "page" {
		page.Revision, page.Replies, page.Cursor = state.Revision, state.Replies, state.Cursor
		names := p.programTitler(ctx)
		for _, pair := range state.Pairs {
			row := activityMessageLoopPair{ID: pair.ID, First: messageActivityLabel(messagePartyTitle(names, "", pair.FirstApplication)),
				Second: messageActivityLabel(messagePartyTitle(names, "", pair.SecondApplication)), Replies: pair.Replies, Stops: []activityLoopStopState{}}
			for _, stop := range pair.Stops {
				row.Stops = append(row.Stops, activityLoopStopState{Conversation: stop.Conversation, ID: stop.ID, StoppedAt: stop.StoppedAtUnixMs})
			}
			page.Pairs = append(page.Pairs, row)
		}
	}
	panelJSON(w, page)
}

func messageLoopOutcome(outcome msg.Outcome, err error) string {
	var service *msg.ServiceError
	if errors.As(err, &service) && service.Code == msg.ServiceErrorCodeUnknownMethod {
		return "unsupported"
	}
	if err == nil {
		switch outcome {
		case msg.OutcomePage, msg.OutcomeGap, msg.OutcomeConflict, msg.OutcomeInvalid, msg.OutcomeForbidden:
			return outcome.String()
		}
	}
	return "unavailable"
}
