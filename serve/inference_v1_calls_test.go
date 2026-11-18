package main

import (
	"context"
	"errors"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// The runtime keeps serving chat@1 and image@1 to applications built on
// 0.9.0. These tests call them on the generated clients, as such an
// application does.

// chat1Complete is one chat@1 turn's reply, its text as one text part.
func chat1Complete(ctx context.Context, chat *iwire.ChatClient, request iwire.Request) (iwire.Reply, error) {
	text, reply, err := chat1Turn(ctx, chat, nil, request)
	if err != nil {
		return reply, err
	}
	reply.Message = iwire.Message{Role: iwire.RoleAssistant, Parts: []iwire.Part{}}
	if text != "" {
		reply.Message.Parts = append(reply.Message.Parts, iwire.Part{Kind: iwire.PartKindText, Text: text})
	}
	return reply, nil
}

// chat1 answers Complete with chat1Complete on one generated client.
type chat1 struct{ client *iwire.ChatClient }

func (c chat1) Complete(ctx context.Context, request iwire.Request) (iwire.Reply, error) {
	return chat1Complete(ctx, c.client, request)
}

// image1Generate starts one image@1 request and reads its pages to the end
// delta: the pictures in order and the final reply. A refusal at Start is a
// reply with that outcome and reason.
func image1Generate(ctx context.Context, image *iwire.ImageClient, request iwire.ImageRequest) ([]iwire.ImageResult, iwire.ImageReply, error) {
	a, err := image.WithContext(ctx).Start(request)
	if err != nil {
		return nil, iwire.ImageReply{}, err
	}
	if a.Outcome != iwire.StartOutcomeAccepted {
		outcome, _ := iwire.ParseReplyOutcome(a.Outcome.String())
		return nil, iwire.ImageReply{Outcome: outcome, Reason: a.Reason}, nil
	}
	var results []iwire.ImageResult
	for cursor := int64(0); ; {
		page, err := image.WithContext(ctx).Observe(a.Operation, cursor, 256, 65536, 25000)
		if err != nil {
			return nil, iwire.ImageReply{}, err
		}
		if page.Outcome != iwire.PageOutcomePage {
			return nil, iwire.ImageReply{}, errors.New("image@1 observe: " + page.Outcome.String())
		}
		for _, d := range page.Deltas {
			if d.Kind == iwire.DeltaKindImageResult && d.ImageResult != nil {
				results = append(results, *d.ImageResult)
			}
			if d.Kind == iwire.DeltaKindEnd && d.ImageEnd != nil {
				return results, *d.ImageEnd, nil
			}
		}
		if page.AtEnd {
			return nil, iwire.ImageReply{}, errors.New("image@1: the operation ended with no reply")
		}
		cursor = page.Next
	}
}
