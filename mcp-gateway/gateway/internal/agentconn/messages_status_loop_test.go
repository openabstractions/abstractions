package agentconn

import msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

func (*statusMessagesProbe) LoopsForPerson() (msg.LoopPage, error) {
	return msg.LoopPage{Outcome: msg.OutcomeForbidden, Pairs: []msg.LoopPair{}}, nil
}

func (*statusMessagesProbe) SetLoopRepliesForPerson(msg.LoopRepliesEdit) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: msg.OutcomeForbidden}, nil
}

func (*statusMessagesProbe) ContinueLoopForPerson(string, string) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: msg.OutcomeForbidden}, nil
}

func (*messagesProbe) LoopsForPerson() (msg.LoopPage, error) {
	return msg.LoopPage{Outcome: msg.OutcomeForbidden, Pairs: []msg.LoopPair{}}, nil
}

func (*messagesProbe) SetLoopRepliesForPerson(msg.LoopRepliesEdit) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: msg.OutcomeForbidden}, nil
}

func (*messagesProbe) ContinueLoopForPerson(string, string) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: msg.OutcomeForbidden}, nil
}
