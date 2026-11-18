package handover

import (
	"encoding/json"
	"io"
)

// pingAnswerer is a fixture successor's stdin that answers the hand-over's
// ping on out at once and passes every other line to next.
type pingAnswerer struct {
	next io.WriteCloser
	out  io.Writer
}

func (p pingAnswerer) Write(line []byte) (int, error) {
	var message RPC
	if json.Unmarshal(line, &message) == nil && message.Method == "ping" {
		go func() {
			_, _ = p.out.Write([]byte(`{"jsonrpc":"2.0","id":` + string(message.ID) + `,"result":{}}` + "\n"))
		}()
		return len(line), nil
	}
	return p.next.Write(line)
}

func (p pingAnswerer) Close() error { return p.next.Close() }
