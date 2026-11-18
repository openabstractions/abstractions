package main

import (
	"fmt"
	"os"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// recordOf is one version-1 record of msg at level 0, as an application's
// handler builds it.
func recordOf(msg string, attrs map[string]string) wire.Record {
	return wire.Record{Schema: 1, Time: wire.FormatTimestamp(time.Now()), Msg: msg, Attrs: attrs,
		Identity: []wire.Attestation{{By: "self", UID: -1, GID: -1, PID: -1}}}
}

func main() {
	// This capability fixture supplies its provider explicitly, from the
	// endpoint its runner hands it, through the generated sink@1 client. The
	// separate facade fixture proves runtime resolution.
	c := wire.NewSinkClient(listen.FrameClient{Endpoint: os.Getenv("ABSTRACTION_LOG_ENDPOINT")})
	switch os.Args[1] {
	case "write":
		if err := c.Write(recordOf("from go\nsecond line ☃", map[string]string{"language": "go", "empty": ""})); err != nil {
			panic(err)
		}
	case "bad-schema":
		err := c.Write(wire.Record{Schema: 2, Time: "2026-09-11T12:00:00.000000Z", Msg: "must not be written"})
		if err == nil {
			panic("invalid schema accepted")
		}
	case "absent":
		if err := c.Write(recordOf("must not create local state", nil)); err == nil {
			panic("absent service reported success")
		}
	default:
		panic("unknown case")
	}
	fmt.Println("PASS: Go", os.Args[1])
}
