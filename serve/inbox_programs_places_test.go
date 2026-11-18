package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// inboxProgramsAnswers are the functions that answer whether a program
// counts at a chat's inbox.
var inboxProgramsAnswers = map[string]bool{
	"inboxPrograms": true, "inboxProgramCounts": true, "inboxProgramsInclude": true,
	"sendRecord": true, "inboxReceiverRunning": true, "messageEventReceiverFor": true, "remoteReceiverCurrent": true,
}

// inboxProgramsPlaces names every place that decides whether a waiting
// record of one program belongs to a caller of another, by file and
// function. Each answers through inboxProgramsAnswers.
var inboxProgramsPlaces = map[string][]string{
	"messages.go":                 {"send", "bodySnapshot"},
	"messages_delivery.go":        {"queueCandidates", "headerQueueCandidates", "deliveryRun", "acknowledgePointers"},
	"messages_event_scope.go":     {"messageEventReceiverFor"},
	"messages_headers.go":         {"headerPermitted", "headerSnapshot"},
	"messages_launcher_roster.go": {"retireChatQueue"},
	"messages_loop_store.go":      {"prepareMessageLoop"},
	"messages_notifications.go":   {"progressMessageNotifications"},
	"messages_progress.go":        {"reconcileMessageStateIn"},
	"messages_queue.go":           {"heldCandidates"},
	"messages_receipt.go":         {"projectSendReceipt"},
	"messages_remote.go":          {"reconcileRemoteMessage", "sendPairedMessageWithChat"},
	"messages_reply.go":           {"awaitedReply"},
	"messages_simple_reply.go":    {"Reply", "noteReplyThread", "reconcileExpiredSimpleReply"},
	"messages_start.go":           {"againMessageStart", "progressMessageStart"},
	"messages_state.go":           {"checkScopedEvent"},
	"messages_store.go":           {"acceptReply", "lookupReceipt"},
	"messages_warm_send.go":       {"warmChatNote"},
}

// inboxProgramsOwnQueue are the functions that compare a record's receiver
// with the one program whose queue file they read.
var inboxProgramsOwnQueue = map[string]bool{"retireQueueFile": true, "finishRetiringMessage": true, "launcherRoster": true}

func serveSourceFuncs(t *testing.T) map[string]map[string]*ast.FuncDecl {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]map[string]*ast.FuncDecl{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, raw, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		funcs := map[string]*ast.FuncDecl{}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs[fn.Name.Name] = fn
			}
		}
		out[path] = funcs
	}
	return out
}

func callsInboxPrograms(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			switch f := call.Fun.(type) {
			case *ast.SelectorExpr:
				found = found || inboxProgramsAnswers[f.Sel.Name]
			case *ast.Ident:
				found = found || inboxProgramsAnswers[f.Name]
			}
		}
		return !found
	})
	return found
}

// receiverSelector reports whether e reads a record's Receiver field. A
// query's or a prepare request's Receiver names an app and is left out.
func receiverSelector(e ast.Expr) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != "Receiver" {
		return false
	}
	base, ok := s.X.(*ast.Ident)
	return !ok || base.Name != "query" && base.Name != "in"
}

// programExpr reports whether e names a program: a Program field or a
// variable called program or receiver.
func programExpr(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		return v.Sel.Name == "Program"
	case *ast.Ident:
		return v.Name == "program" || v.Name == "receiver"
	}
	return false
}

// Every place that decides whether a waiting record belongs to the caller
// asks the receiver programs of the chat's inbox, and no other function of
// serve compares a record's receiver with a program another way. A new
// place is added to inboxProgramsPlaces and answers the same way.
func TestInboxProgramsAnswerAtEveryPlace(t *testing.T) {
	funcs := serveSourceFuncs(t)
	for file, names := range inboxProgramsPlaces {
		for _, name := range names {
			fn := funcs[file][name]
			if fn == nil {
				t.Errorf("%s: %s is gone; name the place that took its check", file, name)
				continue
			}
			if !callsInboxPrograms(fn) {
				t.Errorf("%s: %s decides a record's program without the inbox's receiver programs", file, name)
			}
		}
	}
	var other []string
	for file, byName := range funcs {
		for name, fn := range byName {
			if inboxProgramsAnswers[name] || inboxProgramsOwnQueue[name] {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.BinaryExpr:
					if (v.Op == token.EQL || v.Op == token.NEQ) &&
						(receiverSelector(v.X) && programExpr(v.Y) || receiverSelector(v.Y) && programExpr(v.X)) {
						other = append(other, file+": "+name)
					}
				case *ast.CallExpr:
					if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "samePrograms" && len(v.Args) == 2 &&
						(receiverSelector(v.Args[0]) || receiverSelector(v.Args[1])) && !callsInboxPrograms(fn) {
						other = append(other, file+": "+name)
					}
				}
				return true
			})
		}
	}
	sort.Strings(other)
	for _, place := range other {
		t.Errorf("%s compares a record's receiver with a program outside the inbox's receiver programs", place)
	}
}
