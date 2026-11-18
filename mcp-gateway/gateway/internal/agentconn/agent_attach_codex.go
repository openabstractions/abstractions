package agentconn

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// codexDesktopRunning is the production check that the person's Codex Desktop
// runs; while it does, it owns its conversations and OA queues into them.
var codexDesktopRunning = nativecli.CodexDesktopRunning

// codexAppServerRun starts the selected CLI's `app-server` with input as its
// standard input and out as its standard output, and returns when it exits.
type codexAppServerRun func(ctx context.Context, input *os.File, out io.Writer) error

// codexSummaryRPC sends initialize, initialized and one bounded request to
// the app-server, then closes input. No conversation content is requested.
func codexSummaryRPC(ctx context.Context, run codexAppServerRun, method string, params map[string]any) (json.RawMessage, error) {
	var result json.RawMessage
	err := codexAppServerSession(ctx, run, false, sessionRefusal("session_discovery_unavailable"), func(call codexAppServerCall) error {
		var err error
		result, err = call(method, params)
		return err
	})
	return result, err
}

// codexAppServerCall sends one request on an initialized app-server session
// and returns its result.
type codexAppServerCall func(method string, params any) (json.RawMessage, error)

// codexAppServerSession starts the app-server through run, sends initialize
// and initialized, lets body make its requests in order, then closes input
// and joins the server. experimental opts into the protocol's experimental
// methods. Every failure is unavailable.
func codexAppServerSession(ctx context.Context, run codexAppServerRun, experimental bool, unavailable error, body func(codexAppServerCall) error) error {
	input, feed, err := os.Pipe()
	if err != nil {
		return unavailable
	}
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := run(ctx, input, writer)
		writer.CloseWithError(err)
		done <- err
	}()
	// Cancellation ends input and unblocks a pending read, so a server that
	// never answers cannot hold the session past its budget.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			feed.Close()
			reader.CloseWithError(ctx.Err())
		case <-stop:
		}
	}()
	finish := func(err error) error {
		// End of input ends the server; drain its output until it exits so
		// the supervised copy completes, then join it.
		feed.Close()
		_, _ = io.Copy(io.Discard, reader)
		runErr := <-done
		input.Close()
		if err == nil && runErr != nil {
			err = unavailable
		}
		return err
	}
	lines := bufio.NewScanner(reader)
	lines.Buffer(make([]byte, 64<<10), 4<<20)
	send := func(message map[string]any) error {
		message["jsonrpc"] = "2.0"
		raw, err := json.Marshal(message)
		if err != nil {
			return err
		}
		_, err = feed.Write(append(raw, '\n'))
		return err
	}
	await := func(id int) (json.RawMessage, error) {
		for lines.Scan() {
			var reply struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(lines.Bytes(), &reply) != nil || reply.ID == nil || *reply.ID != id {
				continue // notifications and unrelated lines
			}
			if len(reply.Error) != 0 {
				return nil, fmt.Errorf("%w: request %d answered error %s", unavailable, id, reply.Error)
			}
			if len(reply.Result) == 0 {
				return nil, unavailable
			}
			return reply.Result, nil
		}
		return nil, unavailable
	}
	initialize := map[string]any{"clientInfo": map[string]any{"name": "openabstractions", "title": "OpenAbstractions", "version": "0.8"}}
	if experimental {
		initialize["capabilities"] = map[string]any{"experimentalApi": true}
	}
	if send(map[string]any{"id": 1, "method": "initialize", "params": initialize}) != nil {
		return finish(unavailable)
	}
	if _, err := await(1); err != nil {
		return finish(err)
	}
	if send(map[string]any{"method": "initialized"}) != nil {
		return finish(unavailable)
	}
	id := 1
	return finish(body(func(method string, params any) (json.RawMessage, error) {
		id++
		if send(map[string]any{"id": id, "method": method, "params": params}) != nil {
			return nil, unavailable
		}
		return await(id)
	}))
}

// codexAttachThreads lists existing Codex conversations through the vendor's
// app-server `thread/list`.
func codexAttachThreads(ctx context.Context, run codexAppServerRun) ([]agentAttachSession, error) {
	raw, err := codexSummaryRPC(ctx, run, "thread/list", map[string]any{"limit": agentAttachSessions})
	if err != nil {
		return nil, err
	}
	var page struct {
		Data []struct {
			ID        string  `json:"id"`
			Cwd       string  `json:"cwd"`
			UpdatedAt int64   `json:"updatedAt"`
			Name      *string `json:"name"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &page) != nil {
		return nil, sessionRefusal("session_discovery_unavailable")
	}
	var found []agentAttachSession
	for _, thread := range page.Data {
		if !codexQueueThread.MatchString(thread.ID) || thread.UpdatedAt <= 0 {
			continue
		}
		updated := thread.UpdatedAt
		if updated < 1e12 { // the protocol reports seconds
			updated *= 1000
		}
		folder := filepath.Base(filepath.Clean(thread.Cwd))
		if thread.Cwd == "" || strings.IndexFunc(folder, unicode.IsControl) >= 0 {
			folder = ""
		}
		cwd := ""
		if filepath.IsAbs(thread.Cwd) && strings.IndexFunc(thread.Cwd, unicode.IsControl) < 0 {
			cwd = filepath.Clean(thread.Cwd)
		}
		title := ""
		if thread.Name != nil {
			title = hostChatTitle(*thread.Name)
		}
		found = append(found, agentAttachSession{Agent: "codex", Session: thread.ID, Folder: folder, Title: title, Updated: updated, cwd: cwd})
		if len(found) == agentAttachSessions {
			break
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Updated > found[j].Updated })
	return found, nil
}

// Only the vendor's explicit summary name supplies a title. Missing or
// oversized names remain unnamed; paths and prompt excerpts supply no fallback.
func hostChatTitle(value string) string {
	title, _ := appservice.NormalizeChatTitle(value)
	return title
}

// errCodexSignInUnavailable refuses a Codex whose account is known and is
// not a ChatGPT sign-in.
var errCodexSignInUnavailable = errors.New("subscription_signin_unavailable")

// codexAccountType is the account type the app-server's `account/read`
// reports, as its published schema (app-server-protocol v2
// GetAccountResponse) names it. Empty means the sign-in state is unknown.
type codexAccountType string

const (
	codexAccountUnknown codexAccountType = ""
	codexAccountNone    codexAccountType = "none"
	codexAccountChatGPT codexAccountType = "chatgpt"
)

// codexReadAccount asks the app-server's `account/read`, which performs no
// login and no token refresh. An app-server without the method, or an
// answer outside the schema, leaves the account unknown with its cause.
func codexReadAccount(ctx context.Context, run codexAppServerRun) (codexAccountType, error) {
	raw, err := codexSummaryRPC(ctx, run, "account/read", map[string]any{"refreshToken": false})
	if err != nil {
		return codexAccountUnknown, err
	}
	var answer struct {
		Account *struct {
			Type string `json:"type"`
		} `json:"account"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return codexAccountUnknown, err
	}
	if answer.Account == nil {
		return codexAccountNone, nil
	}
	if answer.Account.Type == "" {
		return codexAccountUnknown, errors.New("account/read named no account type")
	}
	return codexAccountType(answer.Account.Type), nil
}

// codexSubscriptionSignIn reads the installed program's account through its
// app-server. It accepts a ChatGPT sign-in and refuses a known other account
// or none, an API-key backend among them. An account it cannot read is
// unknown, and the attach goes ahead with a log line. The caller's context
// bounds the read.
func codexSubscriptionSignIn(ctx context.Context, p startprofile.Profile, selected agentStartCLI, environment []string) error {
	account, err := codexReadAccount(ctx, func(ctx context.Context, input *os.File, out io.Writer) error {
		return runOwnedAgentStartInput(ctx, selected.Program(), p.Folder, []string{"app-server"}, environment, input, out, io.Discard, p.MemoryBytes, nil)
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	switch account {
	case codexAccountChatGPT:
		return nil
	case codexAccountUnknown:
		log.Printf("codex: the sign-in state is unknown (%v); the attach goes ahead", err)
		return nil
	}
	return errCodexSignInUnavailable
}
