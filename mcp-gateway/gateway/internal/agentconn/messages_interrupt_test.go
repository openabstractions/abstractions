package agentconn

import (
	"bytes"
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// olderRuntime serves the actual generated dispatcher under a method name it
// does not know, as a runtime from before InterruptTurn answers that call.
type olderRuntime struct{ dispatcher *wire.MessagesDispatcher }

func (o olderRuntime) ExchangeFrame(frame []byte) ([]byte, error) {
	reply, err := o.dispatcher.ExchangeFrame(bytes.Replace(frame, []byte(`"InterruptTurn"`), []byte(`"InterruptTurnUnknown"`), 1))
	return bytes.ReplaceAll(reply, []byte(`"InterruptTurnUnknown"`), []byte(`"InterruptTurn"`)), err
}

// TestUrgentSendInterruptsOnlyWhereItCanOnOlderRuntime: against a runtime
// whose dispatcher answers InterruptTurn as unknown_method, the interrupt
// reads older_runtime, which the send tool tells as an ordinary message.
func TestUrgentSendInterruptsOnlyWhereItCanOnOlderRuntime(t *testing.T) {
	captureMessagesCause(t)
	b := &messagesBackend{application: "oa-codex-integration", instance: "native-instance", contextName: "kept", native: func(context.Context) (nativeMessages, error) {
		return wire.NewMessagesClient(olderRuntime{dispatcher: &wire.MessagesDispatcher{Handler: &messagesProbe{}}}), nil
	}}
	got, err := b.MessagesInterruptTurn(context.Background(), "message-1")
	if err != nil || got.Outcome != wire.OutcomeUnavailable || got.Reason != "older_runtime" {
		t.Fatal(got, err)
	}
}
