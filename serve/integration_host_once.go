package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

// An installed integration answers its declared host's name question at most
// once per account, host and name. The fact is kept in the answered-once
// list admin Connect entries use (adminConnectAnsweredFile), as
// "installed-host:<account and name>:<program>:<integration>", recorded
// before the rule is written. Once it is there, the ordinary question path
// alone decides, whatever becomes of the person's answers or the rule. It
// goes when no installed integration declares the name any more, so a new
// install starts afresh; a repair or an update keeps it.
const installedHostOncePrefix = "installed-host:"

func installedHostNameKey(account, name string) string {
	sum := sha256.Sum256([]byte(account + "\x00" + name))
	return installedHostOncePrefix + hex.EncodeToString(sum[:16]) + ":"
}

func installedHostOnceKey(account, program, name, integration string) string {
	sum := sha256.Sum256([]byte(identity.NormalizeSubjectProgram(program)))
	return installedHostNameKey(account, name) + hex.EncodeToString(sum[:16]) + ":" + filepath.Base(integration)
}

// installedHostOnce is the applications folder's record of the installed
// integrations' one answer.
type installedHostOnce interface {
	// spent reports whether the one answer for account, program and name
	// was given or is over, and the integration it names.
	spent(ctx context.Context, account, program, name string) (bool, error)
	// spend records the one answer as given or over for integration.
	spend(ctx context.Context, account, program, name, integration string) error
	// integrations lists the integrations the records for name name.
	integrations(ctx context.Context, account, name string) ([]string, error)
	// forget drops every record for account and name.
	forget(ctx context.Context, account, name string) error
}

func (d *applicationDirectory) installedHostRecords(ctx context.Context) ([]string, error) {
	if d == nil || d.dir == "" {
		return nil, errors.New("no applications folder")
	}
	raw, err := rawcas.ReadLimitContext(ctx, filepath.Join(d.dir, adminConnectAnsweredFile), adminConnectRecordLimit)
	if err != nil || raw == nil {
		return nil, err
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", adminConnectAnsweredFile, err)
	}
	return list, nil
}

func (d *applicationDirectory) spent(ctx context.Context, account, program, name string) (bool, error) {
	list, err := d.installedHostRecords(ctx)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256([]byte(identity.NormalizeSubjectProgram(program)))
	prefix := installedHostNameKey(account, name) + hex.EncodeToString(sum[:16]) + ":"
	return slices.ContainsFunc(list, func(s string) bool { return strings.HasPrefix(s, prefix) }), nil
}

func (d *applicationDirectory) spend(ctx context.Context, account, program, name, integration string) error {
	return d.adminConnectRecord(ctx, adminConnectAnsweredFile, installedHostOnceKey(account, program, name, integration))
}

func (d *applicationDirectory) integrations(ctx context.Context, account, name string) ([]string, error) {
	list, err := d.installedHostRecords(ctx)
	if err != nil {
		return nil, err
	}
	prefix := installedHostNameKey(account, name)
	var out []string
	for _, s := range list {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			if _, integration, ok := strings.Cut(rest, ":"); ok && !slices.Contains(out, integration) {
				out = append(out, integration)
			}
		}
	}
	return out, nil
}

func (d *applicationDirectory) forget(ctx context.Context, account, name string) error {
	if d == nil || d.dir == "" {
		return errors.New("no applications folder")
	}
	prefix := installedHostNameKey(account, name)
	return rawcas.ChangeLimitContext(ctx, filepath.Join(d.dir, adminConnectAnsweredFile), adminConnectRecordLimit, func(current []byte) ([]byte, error) {
		if current == nil {
			return current, nil
		}
		var list []string
		if err := json.Unmarshal(current, &list); err != nil {
			return nil, fmt.Errorf("%s: %w", adminConnectAnsweredFile, err)
		}
		kept := slices.DeleteFunc(slices.Clone(list), func(s string) bool { return strings.HasPrefix(s, prefix) })
		if len(kept) == len(list) {
			return current, nil
		}
		return json.Marshal(kept)
	})
}
