package agentconn

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

func commandFlags(output io.Writer, defaultState string) (*flag.FlagSet, *string, *bool, *bool) {
	flags := flag.NewFlagSet("openabstractions-mcp", flag.ContinueOnError)
	flags.SetOutput(output)
	state := flags.String("state-dir", defaultState, "absolute directory for durable opaque job handles")
	check := flags.Bool("check", false, "check MCP and read-only OA applications/models access, then exit (at most 20 seconds)")
	messagesOnly := flags.Bool("messages-only", false, "expose only the six messaging tools; requires an admitted native inbox and explicit inbox-context; grants no rights")
	flags.Usage = func() {
		//unchecked: usage text on a help/error path; a failed write to the flag package's own output writer has nothing further to report
		fmt.Fprintln(output, `usage: openabstractions-mcp [--check] [--state-dir ABSOLUTE_PATH]

Local stdio MCP server. It exposes this fixed tool inventory:
  oa_applications_list       read visible application instances and contexts
  oa_applications_describe   describe permitted AppModel applications and contexts
  oa_applications_enrollment_read read native enrollment under caller permissions
  oa_api_describe       describe projected public OA methods and generated schemas
  oa_api_read           read a public OA method under this native caller's authority
  oa_applications_commands_list list admitted commands for a live instance
  oa_applications_command_call call one command through native OA mediation
  oa_applications_open       open a kept application through its declared verb
  oa_models_list             read servable model families
  oa_models_connect          ask the person for named model setup and read back readiness
  oa_setup_fit               rank the model catalogue for one use on this computer
  oa_logs_follow             follow bounded application or own-request OA log pages
  oa_setup_prepare           ask OA to set up a use; the person answers OA's question
  oa_inference_complete      run one bounded text inference call
  oa_inference_requests      read retained inference selection and placement records
  oa_image_generate          make one picture and save it in the Pictures folder
  oa_video_generate          make one video and save it in the Videos folder
  oa_inference_job_submit    start a video job (advanced; unlisted)
  oa_inference_job_status    read a video job's state and result by its handle
  oa_inference_job_cancel    stop a video job by its handle
  oa_inference_job_diagnose  say why a video job failed, by its handle
  oa_jobs_follow        observe one accepted job with an opaque cursor and bounded wait
  oa_tools_more              add a tool group to this session's list and return its schemas

A session lists the core first: the Messages tools, oa_models_list,
oa_inference_complete, oa_applications_describe and oa_tools_more. Each other
tool joins with its group, the area word of its name, when oa_tools_more adds
that group for the session. Every tool answers a call by its name.
oa_image_generate is listed while the person's picture policy names a local
model when the session starts, and oa_video_generate while the video policy
names one; listing tools asks nothing.

Authority belongs to the OS-bound OpenAbstractions identity of this gateway
executable. MCP clientInfo, request metadata and parent process IDs never grant
or select OA rights. Sessions using the same executable share that configured
integration principal. Application discovery and models are read-only;
application commands, completion, submission and cancellation can cause effects.

For kept agent connections, oa_messages_inboxes_list lists the chats you may
message, by program and title, with when each last exchanged a message with
yours, and local agents that need permission.
When inboxes and needs_permission are both empty, no agent can be messaged. To send, call oa_messages_send with receiver, body and the chat's context. oa_messages_prepare checks reach or permission first and sends nothing; its outcome gives the next step.

Supported MCP protocol versions: 2026-07-28, 2025-11-25.

--check reports MCP connection separately from OA read availability. It uses
temporary state, reads only applications and cached models, and does not activate
the runtime, grant rights or submit work. It exits within a twenty-second budget;
zero requires both reads and confirmed child cleanup. Counts and fixed error
categories omit application/model names and raw service errors.


options:`)
		flags.PrintDefaults()
	}
	return flags, state, check, messagesOnly
}

func newGatewayServer(ctx context.Context, backend gateway.Backend, messagesOnly bool, narrow ...bool) (*mcp.Server, error) {
	server, err := newGatewayServerFor(ctx, backend, messagesOnly, narrow...)
	if err != nil {
		return nil, err
	}
	server.AddReceivingMiddleware(movedImageMiddleware(routeMovedImageCall))
	binding := agentBindingTools
	if hostedApplication() != "" {
		binding = hostedBindingTools()
	}
	for start, end := range binding {
		gateway.DirectOnly(server, start, end)
	}
	return server, nil
}

func newGatewayServerFor(ctx context.Context, backend gateway.Backend, messagesOnly bool, narrow ...bool) (*mcp.Server, error) {
	replyOnly := len(narrow) != 0 && narrow[0]
	if b, ok := backend.(*messagesBackend); ok && b.native != nil && !replyOnly {
		// The process reads the agent names once its chat is admitted, and
		// again after each readmission: nothing reaches the runtime's
		// Messages before admission. Starting the session never waits for
		// them. The reads outlive this call and carry no caller.
		b.agentNames.start(identity.WithoutCallPeer(context.WithoutCancel(ctx)), b.admittedAgentApplications)
		b.status.onReadmitted(b.agentNames.admitted)
	}
	if !messagesOnly && !replyOnly {
		return gateway.NewServer(backend), nil
	}
	receiver, ok := backend.(gateway.MessagesReceiverBackend)
	if !ok {
		return nil, errors.New("messages-only requires an admitted native inbox")
	}
	if replyOnly {
		return gateway.NewMessagesReplyServer(receiver), nil
	}
	return gateway.NewMessagesReceiverServer(receiver), nil
}

func messagesReplyOnlyFlag(flags *flag.FlagSet) *bool {
	return flags.Bool("messages-reply-only", false, "expose only Messages wait/reply for an admitted native inbox; grants no rights")
}

func validateMessagesReplyOnlyOptions(replyOnly, messagesOnly, check bool, inboxContext string) error {
	if replyOnly && messagesOnly {
		return errors.New("choose one Messages subset")
	}
	return validateMessagesReceiverOptions(replyOnly || messagesOnly, check, inboxContext)
}

func validateMessagesReceiverOptions(messagesOnly, check bool, inboxContext string) error {
	if messagesOnly && (check || inboxContext == "") {
		return errors.New("messages-only requires explicit inbox-context and cannot be used with check")
	}
	return nil
}

// gatewayMachine selects the runtime the gateway serves. The shipped binary
// discovers the installed runtime; only the journey fixture compiled into this
// package's test binary replaces it with an isolated runtime it names
// (release/testing/journeys.py).
var gatewayMachine = facade.Discover

func main() {
	// A successor after a connector update starts as this process started.
	startArgs, startEnvironment := append([]string(nil), os.Args[1:]...), os.Environ()
	stateDir, err := layout.GatewayState()
	if err != nil {
		//unchecked: last diagnostic before os.Exit; a failed write to stderr has no fallback destination
		fmt.Fprintln(os.Stderr, "openabstractions-mcp:", err)
		os.Exit(1)
	}
	flags, state, check, messagesOnly := commandFlags(os.Stderr, stateDir)
	replyOnly := messagesReplyOnlyFlag(flags)
	inboxContext := flags.String("inbox-context", "", "explicit recipe routing context; native inbox admission remains required")
	if err := flags.Parse(startArguments(os.Args[1:])); err != nil {
		if err == flag.ErrHelp {
			return
		}
		os.Exit(2)
	}
	if flags.NArg() != 0 {
		//unchecked: last diagnostic before os.Exit; a failed write to stderr has no fallback destination
		fmt.Fprintln(os.Stderr, "openabstractions-mcp: unexpected arguments")
		os.Exit(2)
	}
	if *inboxContext != "" && !chatpresence.RoutingContext.MatchString(*inboxContext) {
		//unchecked: final error diagnostic before exit
		fmt.Fprintln(os.Stderr, "openabstractions-mcp: invalid inbox context")
		os.Exit(2)
	}
	if err := validateMessagesReplyOnlyOptions(*replyOnly, *messagesOnly, *check, *inboxContext); err != nil {
		fmt.Fprintln(os.Stderr, "openabstractions-mcp:", err)
		os.Exit(2)
	}
	program, programErr := os.Executable()
	mode := agentStdioOrdinary
	if *check {
		os.Exit(connectionCheck(os.Stdout))
	}
	machine := gatewayMachine()
	backend, err := gateway.NewOA(machine, *state)
	if err != nil {
		//unchecked: last diagnostic before os.Exit; a failed write to stderr has no fallback destination
		fmt.Fprintln(os.Stderr, "openabstractions-mcp:", err)
		os.Exit(1)
	}
	if !*messagesOnly && !*replyOnly {
		// A video job that ended while no gateway ran gets its clip saved.
		backend.WatchUnsavedVideos()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	serve := func(ctx context.Context, backend gateway.Backend) error {
		server, err := newGatewayServer(ctx, backend, *messagesOnly, *replyOnly)
		if err != nil {
			return err
		}
		return runNativeMCPServer(ctx, server, backend, *state)
	}
	if programErr != nil {
		err = programErr
	} else if application := dedicatedAgentApplication(program); application != "" {
		record := diagnostic.New(ctx, *state, recordProgram(program))
		record.SetParent(ctx)
		defer record.Close()
		ctx = diagnostic.With(ctx, record)
		recovery := startAgentRuntimeChanges(ctx, nil)
		ctx = endWithAgentHost(ctx, startAgentStdio(ctx, program, startArgs, startEnvironment, backend.ApplicationsEnrollmentRead, mode, recovery))
		contextName, contextErr := agentContext(*inboxContext)
		if contextErr != nil {
			err = contextErr
		} else {
			status := &messagesInboxStatus{admission: newAgentToolAdmission(), recovery: recovery}
			var messages gateway.Backend
			messages, err = newMessagesBackendWithStatus(backend, machine, application, "", contextName, status)
			if err == nil {
				owned := messages.(*messagesBackend)
				owned.agentNames = sessionAgentNames
				err = serveAgentConnection(ctx, func(ctx context.Context) {
					superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
						return runNativeAgentPresenceAttempt(ctx, machine, owned.app(), contextName, ready, status, readmit, stop)
					}, status, time.After, time.Now)
				}, messages, serve)
			}
			status.admission.Retire()
		}
		diagnostic.Observe(ctx, "connection_end", err)
	} else {
		err = serve(ctx, backend)
	}
	if err != nil && ctx.Err() == nil {
		//unchecked: last diagnostic before os.Exit; a failed write to stderr has no fallback destination
		fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: %v\n", os.Getpid(), err)
		os.Exit(1)
	}
}
