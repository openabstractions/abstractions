package main

import (
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
)

const openCodeOpenUsage = `Usage: openabstractions opencode open --project <absolute folder> --program EXE --plugin DIR --config FILE [options]

Open the installed native OpenCode CLI in its box for the project folder: a
Windows AppContainer for OpenCode and this folder, box:opencode/<workspace>.
OpenCode may change files in the project folder with no question, since you
started it there. It reads nothing else of yours, your home folder and your
keys included. Your home folder and a drive root are refused: start in a
project folder. The box has no network; OA models still need their rights.

  --project DIR         existing absolute local project folder
  --session ID          open this saved conversation without an automatic prompt
  --new-window          open this command in a desktop console
  --program EXE         required: the official program its own installer placed
  --plugin DIR          required: the installed OA plugin folder
  --config FILE         required: the global config that names the OA provider
  --state-dir DIR       explicit runtime state; requires --endpoint and
                        --runtime-program for independent native server proof
  --endpoint EP         the selected runtime's resolver endpoint
  --runtime-program P   verified executable of that explicit same-account runtime

OpenCode asks for one more folder through the installed plugin's
project-access tool. OpenAbstractions asks you; after Allow OpenCode uses the
folder at once, in the same session, and keeps it until you remove it with
'openabstractions box remove opencode <folder> --workspace <project>'. When
OpenCode ends, every folder's access list is restored.
`

type openCodeSessionOptions struct {
	project, conversation, state, endpoint, runtimeProgram string
	program, plugin, config                                string
	newWindow                                              bool
}

func openCodeSessionCommand(args []string, output, diagnostics io.Writer) error {
	if containsHelp(args) {
		_, err := io.WriteString(output, openCodeOpenUsage)
		return err
	}
	var options openCodeSessionOptions
	flags := flag.NewFlagSet("opencode open", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.StringVar(&options.project, "project", "", "absolute local project folder")
	flags.StringVar(&options.conversation, "session", "", "saved conversation")
	flags.StringVar(&options.state, "state-dir", "", "selected runtime state")
	flags.StringVar(&options.endpoint, "endpoint", "", "runtime resolver")
	flags.StringVar(&options.runtimeProgram, "runtime-program", "", "runtime executable for native proof")
	flags.BoolVar(&options.newWindow, "new-window", false, "desktop console")
	flags.StringVar(&options.program, "program", "", "official program")
	flags.StringVar(&options.plugin, "plugin", "", "installed OA plugin folder")
	flags.StringVar(&options.config, "config", "", "global config naming the OA provider")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(options.project) || identity.LocalPath(options.project) != nil {
		return errors.New("opencode open: --project requires an existing absolute local folder")
	}
	if options.state != "" && (!filepath.IsAbs(options.state) || options.endpoint == "" || options.runtimeProgram == "") {
		return errors.New("opencode open: explicit state requires --endpoint and --runtime-program")
	}
	if (options.endpoint == "") != (options.runtimeProgram == "") {
		return errors.New("opencode open: explicit endpoint and runtime program must be supplied together")
	}
	if options.program == "" || options.plugin == "" || options.config == "" {
		return errors.New("--program, --plugin and --config are required together: the official program, the installed OA plugin and the config naming the OA provider")
	}
	if options.conversation != "" && !openCodeWord(options.conversation) {
		return errors.New("opencode open: invalid saved session ID")
	}
	return startOpenCodeSession(options, output, diagnostics)
}

func openCodeWord(value string) bool {
	return len(value) > 0 && len(value) <= 128 && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

// openCodeProjectMessage is the person-facing sentence of one folder
// request's outcome. granted names the folder.
func openCodeProjectMessage(outcome projectwire.ProjectOutcome, folder string) string {
	switch outcome {
	case projectwire.ProjectOutcomeGranted:
		return "You can use " + folder + " now."
	case projectwire.ProjectOutcomePending:
		return "The folder question is waiting for your answer in OpenAbstractions. Access has not changed."
	case projectwire.ProjectOutcomeDenied:
		return "The folder request was refused. Access has not changed."
	case projectwire.ProjectOutcomeExpired:
		return "The folder question expired. Access has not changed."
	case projectwire.ProjectOutcomeConflict:
		return "The request key already names another folder or conversation."
	default:
		return "This folder request is unavailable. Access has not changed."
	}
}

// allowedBoxFolder reports whether content holds the person's own Allow of
// the folder question this launcher asked about its box: the occurrence it
// observed (questionID) with box.folder.change, the box's subject and the
// folder in its retained slots and this launcher as its asker program,
// answered allow by the operator with no responder, between the question's
// creation and its expiry. Only such an answer gives the box a folder
// (ASK-B1, sandboxing ruling O6).
func allowedBoxFolder(content asksclient.QuestionContent, questionID, ownerProgram, subject, folder string, created, expires, now time.Time) bool {
	read := content.Question.Details.Question
	q := read.Question
	if !now.Before(expires) || q.Outcome != asksclient.OperatorQuestionOutcomeFound || q.Record == nil ||
		q.AnsweredBy == nil || *q.AnsweredBy != asksclient.AnswererOperator || read.Answerer != "" {
		return false
	}
	r := q.Record
	if r.ID != questionID || r.Key != asks.BoxFolderChangeKey || r.About != folder || r.Option != "allow" || !r.Yes {
		return false
	}
	if content.Content == nil || content.Content.Slots["box"] != subject || content.Content.Slots["folder"] != folder {
		return false
	}
	if !strings.EqualFold(filepath.Clean(content.Question.Program), filepath.Clean(ownerProgram)) {
		return false
	}
	answered, err := time.Parse(time.RFC3339Nano, r.Answered)
	return err == nil && !answered.Before(created) && answered.Before(expires) && !answered.After(now)
}
