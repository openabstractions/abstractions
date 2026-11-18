// Isolated composition of production runtime services; no OS registration.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	runtimehost "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"

	logservice "github.com/openabstractions/abstraction-logging/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type sink struct{ *logstore.FileSink }

func privateRuntimeOptions(endpoint, dir string, log logstore.Sink) runtimehost.Options {
	key := filepath.Join(dir, "config", "user.json")
	return runtimehost.Options{Endpoint: endpoint, LogEndpoint: endpoint + "-log", ConfigEndpoint: endpoint + "-config", Sink: log,
		ConfigStore: casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, ConfigUserKey: key,
		ConfigWithoutMachine: true, ConfigObservationSource: configservice.FileObservation(key),
		OnError: func(err error) { fmt.Fprintln(os.Stderr, err) }}
}

func (s sink) Write(record logstore.Record) error {
	if err := s.FileSink.Write(record); err != nil {
		return err
	}
	data, err := record.Encode()
	if err == nil {
		fmt.Println("RECORD " + string(data))
	}
	return err
}

type forged struct{}

func (r forged) ResolveOnMachine(request wire.ResolveRequest, _ string) (wire.ResolveResult, error) {
	return r.Resolve(request)
}

func (forged) Resolve(request wire.ResolveRequest) (wire.ResolveResult, error) {
	return wire.ResolveResult{Status: wire.ResolutionStatusResolved, Reference: &wire.ServiceReference{Provider: "fixture", Capability: "wrong-capability", Contract: request.Contracts[0], Scope: wire.ScopeLocal, Transport: "oa-framed-local@1", Endpoint: "must-not-connect"}}, nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "bootstrap" {
		endpoint, err := resolution.CheckedDefaultEndpoint()
		if err != nil {
			panic(err)
		}
		fmt.Println(endpoint)
		return
	}
	if len(os.Args) != 3 {
		panic("host <runtime|oversized|quiet> <endpoint>")
	}
	endpoint := os.Args[2]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() { bufio.NewReader(os.Stdin).ReadString('\n'); cancel() }()
	if os.Args[1] != "runtime" {
		listener, err := listen.Listen(endpoint)
		if err != nil {
			panic(err)
		}
		defer listener.Close()
		go func() { <-ctx.Done(); listener.Close() }()
		fmt.Println("READY")
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		go func() { <-ctx.Done(); conn.Close() }()
		if os.Args[1] == "forged" {
			call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
			if err != nil {
				panic(err)
			}
			defer call.Close()
			dispatcher := wire.ResolverDispatcher{Handler: forged{}}
			reply, err := dispatcher.ExchangeFrameContext(listen.CallContext(call), call.Frame)
			if err != nil {
				panic(err)
			}
			if err = call.Reply(reply); err != nil {
				panic(err)
			}
			return
		}
		buf := make([]byte, 4096)
		conn.Read(buf)
		if os.Args[1] == "oversized" {
			conn.Write([]byte{0x7f, 0xff, 0xff, 0xff})
		}
		<-ctx.Done()
		return
	}
	dir, err := os.MkdirTemp("", "oa-rust-history-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	file, err := logstore.OpenFileSink(filepath.Join(dir, "records"))
	if err != nil {
		panic(err)
	}
	defer file.Close()
	options := privateRuntimeOptions(endpoint, dir, sink{file})
	// The consumer writes history-forbidden or history-unavailable into this file to exercise refusal codes.
	if modeFile := os.Getenv("OA_RUST_HISTORY_POLICY"); modeFile != "" {
		options.LogHistoryPolicy = func(ctx context.Context, p *identity.Peer) error {
			mode, _ := os.ReadFile(modeFile)
			switch strings.TrimSpace(string(mode)) {
			case "history-forbidden":
				return errors.New("fixture history refused")
			case "history-unavailable":
				return fmt.Errorf("fixture decision lookup: %w", logservice.ErrHistoryPolicyUnavailable)
			}
			return ctx.Err()
		}
	}
	host, err := runtimehost.Listen(options)
	if err != nil {
		panic(err)
	}
	defer host.Close()
	fmt.Println("READY")
	if err := host.Serve(ctx); err != nil {
		panic(err)
	}
}
