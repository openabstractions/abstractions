package main

import msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

func (*messagesCodecOwner) LoopsForPerson() (msg.LoopPage, error) {
	return msg.LoopPage{Outcome: msg.OutcomeForbidden, Pairs: []msg.LoopPair{}}, nil
}

func (*messagesCodecOwner) SetLoopRepliesForPerson(msg.LoopRepliesEdit) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: msg.OutcomeForbidden}, nil
}

func (*messagesCodecOwner) ContinueLoopForPerson(string, string) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: msg.OutcomeForbidden}, nil
}
