package main

import (
	"fmt"
	"strings"
)

// rustResolveItems are the contract constants and resolve methods of rs in
// Rust: a trait's signatures and its implementation for Machine, or, for the
// core crate, inherent methods.
func rustResolveItems(rs []resolved, names *sdkNames, wireAlias string, core bool) (consts, sigs, impls string, err error) {
	var c, sg, im strings.Builder
	const svcCrate = "abstraction_facade_service::"
	binding, errType, scope := svcCrate+"Binding<C>", svcCrate+"Error<"+svcCrate+"TransportError<C>>", svcCrate+"wire::Scope"
	if core {
		binding, errType, scope = "Binding<C>", "Error<TransportError<C>>", "wire::Scope"
	}
	for _, r := range rs {
		cname, rname := contractName("rust", r), resolverName("rust", r)
		fmt.Fprintf(&c, "/// The contract identity of %s.\npub const %s: &str = %q;\n", rname, cname, r.Svc.WireName)
		alias := wireAlias
		if core {
			alias = "wire"
			if ns := namespaceFor(r.Def.Namespaces, "rust"); ns != "abstraction.facade" {
				parts := strings.Split(ns, ".")
				alias = parts[len(parts)-1]
			}
		}
		ret := fmt.Sprintf("%s::%sClient<%s>", alias, r.Svc.Name, binding)
		body := fmt.Sprintf("Ok(%s::%sClient::new(self.resolve_service(%s, guarantees, scope)?))", alias, r.Svc.Name, cname)
		retErr := errType
		v, row := names.value(r.Svc.WireName, "rust", "client")
		if !row {
			if err := waitBound("rust", r); err != nil {
				return "", "", "", err
			}
		}
		if row {
			spec := strings.Split(v, "|")
			if len(spec) != 2 && len(spec) != 3 {
				return "", "", "", fmt.Errorf("rust client row of %s is Type|expression[|ErrorType]", r.Svc.WireName)
			}
			ret, body = spec[0], strings.ReplaceAll(spec[1], "CONTRACT", cname)
			if len(spec) == 3 {
				retErr = spec[2]
			}
		}
		doc := firstSentence(r.Svc.Doc)
		if doc != "" {
			doc = " " + doc
		}
		if core {
			fmt.Fprintf(&im, "    /// Bind %s.%s\n    pub fn %s(\n        &self,\n        guarantees: Vec<String>,\n        scope: %s,\n    ) -> Result<%s, %s> {\n        %s\n    }\n", r.Svc.WireName, doc, rname, scope, ret, retErr, body)
			continue
		}
		fmt.Fprintf(&sg, "    /// Bind %s.%s\n    fn %s(\n        &self,\n        guarantees: Vec<String>,\n        scope: %s,\n    ) -> Result<%s, %s>;\n", r.Svc.WireName, doc, rname, scope, ret, retErr)
		fmt.Fprintf(&im, "    fn %s(\n        &self,\n        guarantees: Vec<String>,\n        scope: %s,\n    ) -> Result<%s, %s> {\n        %s\n    }\n", rname, scope, ret, retErr, body)
	}
	return c.String(), sg.String(), im.String(), nil
}

// rustRestoreBinding is the Machine's one restore call: restore_service in
// the crate's core checks and authenticates the saved reference.
const rustRestoreBinding = `    /// Binds a reference saved for contract again without asking the
    /// resolver, as Binding::reference returned it before a restart. A
    /// reference that names another service is refused; the reference is
    /// authenticated as resolution authenticates a resolved one.
    pub fn restore_binding(
        &self,
        contract: &str,
        saved: wire::ServiceReference,
    ) -> Result<Binding<C>, Error<TransportError<C>>> {
        self.restore_service(contract, saved)
    }
`

// rustResolveTrait is a crate root's <Capability>Machine trait over rs.
func rustResolveTrait(rs []resolved, names *sdkNames, wireAlias string) (string, error) {
	if err := checkResolveNames("rust", rs, "resolve_service"); err != nil {
		return "", err
	}
	consts, sigs, impls, err := rustResolveItems(rs, names, wireAlias, false)
	if err != nil {
		return "", err
	}
	capability := strings.TrimPrefix(rs[0].Capability, "abstraction.")
	trait := strings.ToUpper(capability[:1]) + capability[1:] + "Machine"
	var b strings.Builder
	b.WriteString(consts)
	fmt.Fprintf(&b, "\n/// The %s services a facade machine resolves: one resolve call per\n/// service, named from its wire name.\npub trait %s<C: abstraction_facade_service::Connector> {\n", rs[0].Capability, trait)
	b.WriteString(sigs)
	fmt.Fprintf(&b, "}\nimpl<C: abstraction_facade_service::Connector> %s<C> for abstraction_facade_service::Machine<C> {\n", trait)
	b.WriteString(impls)
	b.WriteString("}\n")
	return b.String(), nil
}

func genRustResolve(opt resolveOptions, rs []resolved, names *sdkNames) (string, string, error) {
	if len(rs) == 0 {
		return "", "", fmt.Errorf("a Rust resolve line covers no service")
	}
	if opt.rustCrate == "rust" {
		if err := checkResolveNames("rust", rs, "resolve_service"); err != nil {
			return "", "", err
		}
		consts, _, impls, err := rustResolveItems(rs, names, "", true)
		if err != nil {
			return "", "", err
		}
		var b strings.Builder
		b.WriteString("//! Typed resolution of the facade's own services: one resolve call per\n//! service, named from its wire name.\nuse super::*;\n\n")
		b.WriteString(consts)
		b.WriteString("\nimpl<C: Connector> Machine<C> {\n")
		b.WriteString(rustRestoreBinding)
		b.WriteString(impls)
		b.WriteString("}\n")
		return opt.rustCrate + "/src/resolve.rs", b.String(), nil
	}
	if len(opt.rustUses) == 0 {
		return "", "", fmt.Errorf("a Rust crate root names its wire crate with --rust-use")
	}
	trait, err := rustResolveTrait(rs, names, rustUseAlias(opt.rustUses[0]))
	if err != nil {
		return "", "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "//! Typed access to %s through shared resolution.\n", rs[0].Capability)
	for _, m := range opt.rustMods {
		fmt.Fprintf(&b, "pub mod %s;\n", m)
	}
	for _, u := range opt.rustUses {
		fmt.Fprintf(&b, "pub use %s;\n", rustUse(u))
	}
	b.WriteString("\n")
	b.WriteString(trait)
	return opt.rustCrate + "/src/lib.rs", b.String(), nil
}
