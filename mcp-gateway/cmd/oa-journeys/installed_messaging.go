//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
)

type messagingPin struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type installedMessagingImages struct {
	Runtime messagingPin `json:"runtime"`
	Helper  messagingPin `json:"helper"`
	Signer  string       `json:"signer"`
}

func validInstalledMessagingAttempt(attempt string) bool {
	if len(attempt) != 32 || strings.ToLower(attempt) != attempt {
		return false
	}
	_, err := hex.DecodeString(attempt)
	return err == nil
}

func messagingImagePin(program string) (messagingPin, error) {
	file, err := os.Open(program)
	if err != nil {
		return messagingPin{}, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	return messagingPin{hex.EncodeToString(hash.Sum(nil)), size}, err
}

func selectInstalledMessaging(ctx context.Context, tools, selection, pending string) (*installedMessagingImages, error) {
	names := strings.Split(selection, ",")
	slices.Sort(names)
	if pending != "" || !slices.Equal(names, []string{"J-MSG-LOAD", "J-MSG-TRIO", "J-MSG-WAKE"}) {
		return nil, errors.New("installed messaging requires J-MSG-TRIO, J-MSG-WAKE and J-MSG-LOAD with zero allowances")
	}
	installed, err := bootstrap.SelectInstalled(ctx)
	if err != nil {
		return nil, err
	}
	runtime := filepath.Join(tools, "openabstractions.exe")
	if !identity.SamePathName(identity.CanonicalProgramPath(runtime), identity.CanonicalProgramPath(installed.Server.Program)) {
		return nil, errors.New("messaging tools must come from the registered runtime installation")
	}
	images := &installedMessagingImages{}
	for _, row := range []struct {
		program string
		pin     *messagingPin
	}{
		{runtime, &images.Runtime},
		{filepath.Join(tools, "openabstractions-mcp.exe"), &images.Helper},
	} {
		before, err := messagingImagePin(row.program)
		if err != nil {
			return nil, err
		}
		code, proof, signer, err := identity.VerifyFilePublisher(row.program, nil)
		if err != nil || proof != identity.ProofBound || !code.Trusted || signer == "" {
			return nil, fmt.Errorf("a trusted signed image is required for %s: %v", row.program, err)
		}
		after, err := messagingImagePin(row.program)
		if err != nil || before != after || (images.Signer != "" && signer != images.Signer) {
			return nil, fmt.Errorf("installed messaging image or signer differs: %s", row.program)
		}
		*row.pin, images.Signer = after, signer
	}
	return images, nil
}

// The strict run uses the runtime selected by production helpers. The test
// process is the operator only of this isolated runtime, with its own state
// and endpoint. It gives the same native answers as the fixture Panel to Keep
// and named-agent messaging questions.
func (a *answerer) pollMessagingConsent(ctx context.Context) {
	need := facade.Requirements{Scope: facade.ScopeLocal}
	operator, err := a.e.machine.ResolveAsksOperator(ctx, need)
	if err == nil {
		page, err := operator.ListQuestionsContext(ctx, "", 16)
		if err == nil {
			for _, r := range page.Records {
				if r.Key != asks.AgentEnrollmentKey && r.Key != asks.ConnectKey || r.Option != "" || !slices.Contains(r.Options, "keep") {
					continue
				}
				q := a.note("questions", r.ID, r.Key, r.About, r.Text)
				if q == nil || time.Since(q.Seen) < a.delay {
					continue
				}
				answer, err := operator.AnswerQuestionIfPendingContext(ctx, r.ID, "keep")
				a.answered(q, "keep", err, map[string]any{"outcome": answer.Outcome.String()})
			}
		}
	}
	permissions, err := a.e.machine.ResolveAsksPermissionOperator(ctx, need)
	if err != nil {
		return
	}
	page, err := permissions.ListPermissionsContext(ctx, "", 16)
	if err != nil || len(page.Records) == 0 {
		return
	}
	rules, err := a.e.machine.ResolveRightsOperatorV2(ctx, need)
	if err != nil {
		return
	}
	who, err := identity.Self()
	if err != nil {
		return
	}
	account, err := who.Account()
	if err != nil {
		return
	}
	for _, r := range page.Records {
		if r.Option != "" || !slices.Contains(r.Options, "allow") {
			continue
		}
		details, err := permissions.ReadPermissionDetailsContext(ctx, r.ID)
		if err != nil || details.Effect == nil {
			continue
		}
		if _, _, message := grants.AgentMessageLegacyEffect(*details.Effect); !message {
			continue
		}
		q := a.note("permissions", r.ID, r.Key, r.About, r.Text)
		if q == nil || time.Since(q.Seen) < a.delay {
			continue
		}
		answer, err := grants.AnswerPermissionQuestion(ctx, permissions, rules, account, r.ID, "allow")
		a.answered(q, "allow", err, map[string]any{"outcome": answer.Decision.Outcome.String(), "rule_outcome": answer.RuleOutcome})
	}
}
