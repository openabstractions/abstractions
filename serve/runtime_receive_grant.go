package main

import (
	"context"
	"log/slog"
	"path/filepath"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// receiveNamePending is the refusal reason while the person has not yet
// answered the question for a new name. The app registers again after Allow.
const receiveNamePending = "name_pending"

// receiveAsksClosed is the refusal reason while the asks Book takes no
// question yet: the registration reads unavailable and is tried again.
const receiveAsksClosed = "asks"

// receiveElevatedWhy records a receiver name the elevated-callers default
// granted to an elevated caller of the account.
const receiveElevatedWhy = "elevated caller"

// connectAllowedWhy records a receiver name the person's Allow on the app's
// connect question granted.
const connectAllowedWhy = "Allowed when the app asked to connect"

// receiveGrant is the person's grant that an app receives messages under
// name: the exclusive application.receive permit on app:<name>. Every
// registration path calls it, for the program the registration names; code
// and proof are what the platform verified of that program's image, or zero
// when the path holds none. The holder is read first, so an elevated
// caller's standing grants no name: a name is held only through its permit.
// The holder registers again with no question, whether the permit names its
// program or the publisher its pinned image proves, as a Connect writes it.
// A name another app holds, or one the person blocked for this app, is
// refused with reason name. A name nobody holds admits one first-use
// question naming the app and the name and is refused with reason
// name_pending, whoever registers it, unless this account's desktop shell
// runs elevated and the caller is an elevated caller of the account
// registering its own name, which is granted with no question and recorded; after the person's Allow writes the
// permit, the registration is made again. When rights cannot read the
// holder or decide, the registration is refused. It returns the refusal
// reason, or empty when the app holds the name.
func (r *runtimeRights) receiveGrant(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, name string, code identity.Code, proof identity.Proof) (refusal string) {
	refusal, _ = r.receiveGrantAsked(ctx, subject, publisher, name, code, proof)
	return refusal
}

// receiveGrantAsked is receiveGrant that also returns the id of the open
// name question when it refuses with name_pending. When the asks service
// admits no question, as after the person refused one, it refuses with
// reason name.
func (r *runtimeRights) receiveGrantAsked(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, name string, code identity.Code, proof identity.Proof) (refusal, question string) {
	if r == nil || r.policy == nil {
		slog.Warn("applications: the receiver name was refused: rights are not running", "app", name)
		return "name", ""
	}
	resource := "app:" + name
	holder, held, err := r.policy.ExclusiveHolder(ctx, subject.Account, grants.ApplicationReceiveAction, resource)
	if err == nil && held && !identity.SameSubjectProgram(holder.Program, subject.Program) {
		// A name an installed integration's declaration granted follows the
		// declaration before another program is refused it.
		r.followIntegrationDeclarations(ctx, name)
		holder, held, err = r.policy.ExclusiveHolder(ctx, subject.Account, grants.ApplicationReceiveAction, resource)
	}
	if err != nil {
		slog.Warn("applications: the receiver name was refused: its holder could not be read", "app", name, "error", err)
		return "name", ""
	}
	if held {
		own, err := r.ownNameHolder(subject, holder, code, proof)
		if err != nil {
			slog.Warn("applications: the receiver name was refused: the program's package could not be read now", "app", name, "program", subject.Program, "error", err)
			return "name", ""
		}
		if own {
			return "", ""
		}
		slog.Info("applications: receiver name held by another app", "app", name, "program", subject.Program, "holder", holder.Program)
		return "name", ""
	}
	decision, elevated := r.decideNoted(ctx, subject, grants.ApplicationReceiveAction, resource)
	switch decision.Outcome {
	case rwire.DecisionOutcomeDenied:
		slog.Info("applications: receiver name blocked for this app", "app", name, "program", subject.Program)
		return "name", ""
	case rwire.DecisionOutcomePermitted:
		if elevated && r.desktopShellElevated() {
			// An elevated caller of the account is decided with no
			// question. Its own name is written as a permit the Rights page
			// shows with Remove, and the decision logged it.
			if err := r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: resource}, receiveElevatedWhy); err != nil {
				slog.Warn("applications: the receiver name was refused: the elevated caller's grant could not be written", "app", name, "error", err)
				return "name", ""
			}
			slog.Info("applications: receiver name granted to an elevated caller", "app", name, "program", subject.Program)
			return "", ""
		}
		// Permitted by other standing without a permit, an elevated caller's
		// on a machine whose shell a Presenter can use among them: the name
		// still waits for the person.
	case rwire.DecisionOutcomeNotGranted:
		if pressAnswers(ctx, subject.Program, name) {
			// The person's Connect in the Panel answers the name question
			// for this program: the press writes the name permit.
			if err := r.grantPressName(subject, name); err != nil {
				slog.Warn("applications: the receiver name was refused: the press's grant could not be written", "app", name, "error", err)
				return "name", ""
			}
			slog.Info("applications: receiver name answered by the person's Connect", "app", name, "program", subject.Program)
			return "", ""
		}
		if r.adminConnectAnswer != nil && r.adminConnectAnswer(ctx, subject.Program) {
			// The administrator's Connect answers the name question as the
			// Panel's Connect does. The registration goes ahead, and the
			// Connect that follows it writes the name's permit after the
			// app's own rules (grantAdminConnectName).
			slog.Info("applications: receiver name answered by the administrator's Connect", "app", name, "program", subject.Program)
			return "", ""
		}
	default:
		slog.Warn("applications: the receiver name was refused: rights could not decide", "app", name, "outcome", decision.Outcome.String())
		return "name", ""
	}
	if machineIntegrationAnswers(subject.Program, name) {
		// The administrator's integrations folder answers the name of the
		// image it holds. The permit shows on the Rights page with Remove.
		if err := r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: resource}, installedByAdministratorWhy); err != nil {
			slog.Warn("applications: the receiver name was refused: the installed integration's grant could not be written", "app", name, "error", err)
			return "name", ""
		}
		r.writeActivity("application.integration.installed", name+" was installed by the administrator", map[string]string{
			"app": name, "program": subject.Program,
		})
		return "", ""
	}
	if host, ok := integrationDeclaredHost(ctx, name); ok && identity.SameSubjectProgram(host.Program, subject.Program) {
		// An integration the administrator installed declares this program,
		// signed by its declared signer, as the host of name: installing it
		// was the person's consent, given once. A Block or another holder
		// decided above.
		granted, err := r.installedHostAnswer(ctx, subject, name, host, declaredHostRegisters(ctx, host, subject.Program))
		if err != nil {
			slog.Warn("applications: the receiver name was refused: the installed integration's grant could not be written", "app", name, "error", err)
			return "name", ""
		}
		if granted {
			return "", ""
		}
	}
	if placedCopyAnswer(ctx, subject, name) {
		// The account's package placed this copy: installing it was the
		// person's consent. A Block, another holder and the person's
		// removal decided above.
		if err := r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: resource}, installedWithPackageWhy); err != nil {
			slog.Warn("applications: the receiver name was refused: the package's grant could not be written", "app", name, "error", err)
			return "name", ""
		}
		r.writeActivity("application.integration.package", name+" was installed with its OpenAbstractions package", map[string]string{
			"app": name, "program": subject.Program,
		})
		return "", ""
	}
	if facts, ok := connectFactsOf(ctx); ok && r.connectAsk != nil {
		if r.awaitBook != nil && r.awaitBook(ctx) != nil {
			// A closed Book asks nothing: the registration reads
			// unavailable, to be tried again, in place of a refusal.
			slog.Info("applications: receiver name waits: the asks Book takes no question yet", "app", name, "program", subject.Program)
			return receiveAsksClosed, ""
		}
		// The name joins the app's connect question: one question, whose
		// keep writes the name permit when the held registration applies.
		id, yes := r.connectAsk(ctx, subject, publisher, name, facts)
		if yes && facts.nameAfter && facts.answered != nil {
			slog.Info("applications: receiver name granted by the app's connect answer; its permit is written with the requests", "app", name, "program", subject.Program, "question", id)
			*facts.answered = id
			return "", ""
		}
		if yes {
			if err := r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: resource}, connectAllowedWhy); err != nil {
				slog.Warn("applications: the receiver name was refused: the connect answer's grant could not be written", "app", name, "error", err)
				return "name", ""
			}
			slog.Info("applications: receiver name granted by the app's connect answer", "app", name, "program", subject.Program, "question", id)
			if facts.answered != nil {
				*facts.answered = id
			}
			return "", ""
		}
		if id == "" {
			slog.Info("applications: receiver name refused: no connect question is open for it", "app", name, "program", subject.Program)
			return "name", ""
		}
		slog.Info("applications: receiver name waits for the app's connect answer", "app", name, "program", subject.Program, "question", id)
		return receiveNamePending, id
	}
	if r.firstUse != nil {
		question = r.firstUse(ctx, subject, publisher, grants.ApplicationReceiveAction, resource)
		if question == "" && r.holdsName(ctx, subject, resource, code, proof) {
			// An answered question opens no new one: the request waited for
			// the runtime's save of the person's Allow, and the saved permit
			// holds the name.
			return "", ""
		}
		if question == "" {
			slog.Info("applications: receiver name refused: no question is open for it", "app", name, "program", subject.Program)
			return "name", ""
		}
	}
	slog.Info("applications: receiver name waits for the person's answer", "app", name, "program", subject.Program)
	return receiveNamePending, question
}

// holdsName reports whether subject's own permit holds the exclusive
// receiver name resource now.
func (r *runtimeRights) holdsName(ctx context.Context, subject rwire.Subject, resource string, code identity.Code, proof identity.Proof) bool {
	holder, held, err := r.policy.ExclusiveHolder(ctx, subject.Account, grants.ApplicationReceiveAction, resource)
	if err != nil || !held {
		return false
	}
	own, err := r.ownNameHolder(subject, holder, code, proof)
	return err == nil && own
}

// ownNameHolder reports whether holder, the holder of a receiver name, is
// subject's own: its program path, or the subject its verified image proves,
// under which a signed program's permits are saved. The error is a package
// that could not be read now.
func (r *runtimeRights) ownNameHolder(subject, holder rwire.Subject, code identity.Code, proof identity.Proof) (bool, error) {
	if holder.Account == subject.Account && identity.SameSubjectProgram(holder.Program, subject.Program) {
		return true, nil
	}
	pinned, err := r.policy.ConnectSubject(subject.Account, identity.FactsOfHeldFile(nil, subject.Program, code, proof))
	if err != nil {
		return false, err
	}
	return pinned.Program != subject.Program && holder == pinned, nil
}

// awaitReceiveName waits for the person's answer to question, the name
// question receiveGrantAsked left open for subject. It reports true once the
// name is permitted and false on a Deny, an expiry, a withdrawn question or
// the end of ctx. An answer and each committed rights change wake it;
// nothing polls.
func (r *runtimeRights) awaitReceiveName(ctx context.Context, subject rwire.Subject, question string) bool {
	if r == nil || question == "" {
		return false
	}
	if r.awaitConnect != nil {
		if allowed, handled := r.awaitConnect(ctx, question); handled {
			return allowed
		}
	}
	if r.awaitQuestions == nil {
		return false
	}
	return r.awaitQuestions(ctx, subject, []string{question})
}

// grantAdminConnectName writes the name permit an admin Connect entry
// answered, after the Connect wrote the app's rules pinned to its image. The
// permit shows on the Rights page with Remove.
func (r *runtimeRights) grantAdminConnectName(subject rwire.Subject, name string) error {
	existing := r.policy.ReadRule(subject, grants.ApplicationReceiveAction, "app:"+name)
	if existing.Outcome != rwire.RuleReadOutcomeUnknown {
		// The permit stands, or the person changed it: nothing to write.
		return nil
	}
	if err := r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: "app:" + name}, adminConnectWhy); err != nil {
		return err
	}
	r.writeActivity("application.connect.administrator", "The administrator connected "+name, map[string]string{
		"app": name, "program": subject.Program, "by": adminConnectDecision,
	})
	return nil
}

// desktopShellElevated reads the one shell-elevation state: with it, no
// Presenter can ask the person, and only then is an elevated caller's own
// name decided without a question.
func (r *runtimeRights) desktopShellElevated() bool {
	if r.shellElevated != nil {
		return r.shellElevated()
	}
	return desktopShellElevated()
}

// releasedReceiver is a removed registration's name, the program it
// named and the remover's context without its cancellation.
type releasedReceiver struct {
	ctx           context.Context
	name, program string
}

// releaseReceiveName frees name when the registration of program under it
// is removed, as when its app is uninstalled: the holder's
// application.receive permit goes and every other rule of that app stays.
// A holder named by another program's path keeps the name: the removed
// registration was not the person's grant.
func (r *runtimeRights) releaseReceiveName(ctx context.Context, name, program string) {
	if r == nil || r.policy == nil {
		return
	}
	// The removed app's own full-tools permissions end with it. An update
	// keeps its registration and never reaches here.
	r.forgetFullToolsOf(program)
	ctx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
	defer cancel()
	resource := "app:" + name
	holder, held, err := r.policy.ExclusiveHolder(ctx, r.owner, grants.ApplicationReceiveAction, resource)
	if err != nil {
		r.forgetFullToolsFrom(name)
		return
	}
	if !held {
		r.forgetFullToolsFrom(name)
		return
	}
	if filepath.IsAbs(holder.Program) && !identity.SameSubjectProgram(holder.Program, program) {
		slog.Info("applications: receiver name kept by its holder; the removed registration named another program", "app", name, "holder", holder.Program, "program", program)
		r.forgetFullToolsFrom(name)
		return
	}
	if err := r.policy.Revoke(holder, grants.ApplicationReceiveAction, resource); err != nil {
		slog.Warn("applications: the removed app's receiver name could not be freed", "app", name, "error", err)
		r.forgetFullToolsFrom(name)
		return
	}
	slog.Info("applications: receiver name freed with its registration", "app", name, "holder", holder.Program)
	r.forgetFullToolsFrom(name)
}
