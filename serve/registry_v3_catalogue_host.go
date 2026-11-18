package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

const catalogueHostSource = "operator_catalogue"

type catalogueHostRecord struct {
	Reference    string              `json:"reference"`
	Source       string              `json:"source"`
	Image        applicationV3Source `json:"image"`
	PublisherKey string              `json:"publisher_key,omitempty"`
}

// validCatalogueHosts reports whether each kept host record is well formed. A
// record written before hosts carried their key (0.9.0 and earlier) names a
// signed image outside any catalog; it binds only after its image is proved
// against a trusted declaration's agent_host.signer at use. No compiled vendor
// name is read.
func validCatalogueHosts(hosts map[string]catalogueHostRecord) bool {
	if len(hosts) > 16 {
		return false
	}
	for name, record := range hosts {
		if name == "" || record.Source != catalogueHostSource || !oasetup.AgentHex(record.Reference, 24) || !record.Image.valid() || !record.Image.signed() || record.Image.Code.Catalog {
			return false
		}
		if record.PublisherKey != "" && !validCataloguePublisherKey(record.PublisherKey) {
			return false
		}
	}
	return true
}

func validCataloguePublisherKey(value string) bool {
	return validDeclaredSigner(value)
}

func sameCatalogueHost(existing, current catalogueHostRecord) bool {
	return existing.Image == current.Image && (existing.PublisherKey == "" || existing.PublisherKey == current.PublisherKey)
}

// withKeptCatalogueEffect retains the original host handle until the exact
// effect returns. snapshot must reread native enrollment and target identity
// without taking a Book lock across dispatch.
func withKeptCatalogueEffect(ctx context.Context, held *oasetup.HeldApplicationManifest, expected keptCatalogueEffectIdentity, snapshot func(context.Context) (keptCatalogueEffectIdentity, error), effect func() error) error {
	if held == nil || snapshot == nil || effect == nil || expected.host == "" || expected.enrollment == "" || expected.target == "" {
		return errors.New("applications: kept effect proof unavailable")
	}
	current, err := snapshot(ctx)
	if err != nil {
		return err
	}
	if current != expected {
		return errors.New("applications: kept effect identity changed")
	}
	if err := held.Recheck(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return effect()
}

type keptCatalogueEffectIdentity struct {
	host, enrollment, target string
}
