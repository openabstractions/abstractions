//go:build windows

package main

import (
	"context"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
)

// appsProcessDirectory serves one applications page on listener.
type appsProcessDirectory struct {
	fwire.Applications
	listener listen.Listener
	page     fwire.ApplicationPage
}

func (d *appsProcessDirectory) Observe(string, int64) (fwire.ApplicationPage, error) {
	return d.page, nil
}

func (d *appsProcessDirectory) Serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { d.listener.Close() })
	defer stop()
	dispatch := &fwire.ApplicationsDispatcher{Handler: d}
	for {
		conn, err := d.listener.Accept()
		if err != nil {
			return nil
		}
		go func() {
			defer conn.Close()
			call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
			if call != nil {
				defer call.Close()
			}
			if err == nil {
				if reply, err := dispatch.ExchangeFrame(call.Frame); err == nil {
					call.Reply(reply)
				}
			}
		}()
	}
}

func (d *appsProcessDirectory) Close() error { return d.listener.Close() }
