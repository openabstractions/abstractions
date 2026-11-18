package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// resolveOptions are the flags of a --resolve-only run.
type resolveOptions struct {
	only      bool
	from      []string // further definitions of an aggregate, repository-relative
	rustCrate string   // the Rust crate directory below the output root
	rustUses  []string // the Rust crate root's re-exports, the first naming the wire crate
	rustMods  []string // hand-written modules the Rust crate root declares
}

// runResolve writes the typed resolvers of one artefact: the Go, Python and
// C++ aggregates over every listed definition, or one Rust crate root.
func runResolve(defPath, out string, def *Definition, want []string, opt resolveOptions, stdout io.Writer) error {
	if len(want) == 0 {
		return fmt.Errorf("--resolve-only names its languages")
	}
	root, err := repoRoot(defPath)
	if err != nil {
		return err
	}
	names, err := readSDKNames(filepath.Join(root, "idl", "sdk_names.tsv"))
	if err != nil {
		return err
	}
	type artifact struct{ path, body string }
	var artifacts []artifact
	for _, lang := range want {
		switch lang {
		case "go", "python", "cpp":
			if opt.rustCrate != "" || len(opt.rustUses) > 0 || len(opt.rustMods) > 0 {
				return fmt.Errorf("--rust-crate-dir and --rust-use belong to a Rust resolve line")
			}
			rs, err := resolveSet(lang, root, def, defPath, opt.from, names)
			if err != nil {
				return err
			}
			var body, path string
			switch lang {
			case "go":
				path = goResolvePath
				body, err = genGoResolve(root, rs, names)
			case "python":
				path = pyResolvePath
				body, err = genPyResolve(rs, names)
			case "cpp":
				path = cppResolvePath
				body, err = genCppResolve(rs, names)
			}
			if err != nil {
				return err
			}
			artifacts = append(artifacts, artifact{path, body})
		case "rust":
			if opt.rustCrate == "" {
				return fmt.Errorf("a Rust resolve line names its crate with --rust-crate-dir")
			}
			rs, err := resolveSet(lang, root, def, defPath, opt.from, names)
			if err != nil {
				return err
			}
			path, body, err := genRustResolve(opt, rs, names)
			if err != nil {
				return err
			}
			artifacts = append(artifacts, artifact{path, body})
		default:
			return fmt.Errorf("--resolve-only emits go, python, cpp and rust; JavaScript packages take --resolve on their own line")
		}
	}
	for i, lang := range want {
		a := artifacts[i]
		if out == "--paths" {
			fmt.Fprintln(stdout, a.path)
			continue
		}
		text := banner(lang, defPath, a.body)
		p := filepath.Join(out, a.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%-12s %-16s %5d lines  typed resolution\n", lang, a.path, strings.Count(text, "\n"))
	}
	return nil
}

// ---- Python: the private mixin the facade's Machine inherits.

const pyResolvePath = "py/abstraction/facade/_resolvers.py"

func genPyResolve(rs []resolved, names *sdkNames) (string, error) {
	if err := checkResolveNames("python", rs, "resolve_service"); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("\"\"\"Typed resolution: one resolve call per service, named from its wire name.\n\nclient.Machine inherits _Resolvers; each method binds its contract through\nresolve_service and constructs the service's client.\"\"\"\nfrom abstraction.facade import Scope\n\n")
	for _, r := range rs {
		fmt.Fprintf(&b, "%s = %q\n", contractName("python", r), r.Svc.WireName)
	}
	b.WriteString("\n\nclass _Resolvers:\n    \"\"\"The typed resolvers of the facade Machine.\"\"\"\n")
	b.WriteString(pyRestoreBinding)
	for _, r := range rs {
		module, name, expr := namespaceFor(r.Def.Namespaces, "python"), r.Svc.Name+"Client", ""
		if v, ok := names.value(r.Svc.WireName, "python", "client"); ok {
			spec := strings.SplitN(v, "|", 2)
			mod := strings.SplitN(spec[0], ":", 2)
			if len(spec) != 2 || len(mod) != 2 || mod[0] == "" || mod[1] == "" {
				return "", fmt.Errorf("python client row of %s is module:Name|expression", r.Svc.WireName)
			}
			module, name, expr = mod[0], mod[1], spec[1]
		}
		doc := firstSentence(r.Svc.Doc)
		if doc != "" {
			doc = " " + doc
		}
		fmt.Fprintf(&b, "\n    def %s(self, *, guarantees=(), scope: Scope = Scope.ANY):\n        \"\"\"Bind %s.%s\"\"\"\n", resolverName("python", r), r.Svc.WireName, strings.ReplaceAll(doc, "\"", "'"))
		fmt.Fprintf(&b, "        from %s import %s\n", module, name)
		wait := ""
		if expr == "" {
			if err := waitBound("python", r); err != nil {
				return "", err
			}
			if r.WaitMax > 0 {
				// The call budget plus the longest wait a method takes.
				wait = fmt.Sprintf(", wait_ms=%d", r.WaitMax)
			}
		}
		fmt.Fprintf(&b, "        binding = self.resolve_service(%s, guarantees=guarantees, scope=scope%s)\n", contractName("python", r), wait)
		if expr == "" {
			expr = name + "(binding)"
		}
		fmt.Fprintf(&b, "        return %s\n", expr)
	}
	return b.String(), nil
}

// pyRestoreBinding is the Machine's one restore call: the shared core checks
// and authenticates the saved reference, so the generated side adds no rule.
const pyRestoreBinding = `
    def restore_binding(self, contract, saved):
        """Bind a reference saved for contract again without asking the
        resolver, as Binding.reference returned it before a restart. A
        reference that names another service is refused. The reference is
        authenticated as resolution would authenticate it: the machine's
        server, the installed runtime it selects, or its provider_trust."""
        return self._restore(contract, saved)
`

// cppRestoreBinding is the Machine's one restore call: restore_service in the
// shared resolution header checks and authenticates the saved reference.
const cppRestoreBinding = `    // restore_binding binds a saved reference to Service again without asking
    // the resolver, as reference() returned it before a restart, authenticated
    // as resolution authenticates a resolved one.
    template<class Service>
    auto restore_binding(const ServiceReference& saved, const std::vector<std::string>& guarantees = {}) const {
        return restore_service<Service>(resolver(), saved, guarantees);
    }
`

// ---- C++: client.hpp, the free functions and the Machine over MachineCore.

const cppResolvePath = "cpp/include/abstraction/facade/client.hpp"

func cppNamespace(r resolved) string {
	return "::" + strings.ReplaceAll(namespaceFor(r.Def.Namespaces, "cpp"), ".", "::")
}

func genCppResolve(rs []resolved, names *sdkNames) (string, error) {
	if err := checkResolveNames("cpp", rs, "resolve_service"); err != nil {
		return "", err
	}
	includes := map[string]bool{"abstraction/facade/resolution.hpp": true, "abstraction/facade/status.hpp": true}
	var free, members, consts strings.Builder
	for _, r := range rs {
		cname, rname := contractName("cpp", r), resolverName("cpp", r)
		fmt.Fprintf(&consts, "inline constexpr std::string_view %s = %q;\n", cname, r.Svc.WireName)
		doc := firstSentence(r.Svc.Doc)
		if doc != "" {
			doc = " " + doc
		}
		fmt.Fprintf(&free, "\n// %s binds %s.%s\n", rname, r.Svc.WireName, doc)
		if v, ok := names.value(r.Svc.WireName, "cpp", "client"); ok {
			spec := strings.Split(v, "|")
			if len(spec) != 3 {
				return "", fmt.Errorf("cpp client row of %s is header|expression|expression-with-deadline", r.Svc.WireName)
			}
			includes[spec[0]] = true
			chain := ".with_cancellation(resolver.cancellation()).with_server_expectation(resolver.server())"
			fmt.Fprintf(&free, "inline auto %s(const ResolutionClient& resolver, std::vector<std::string> guarantees = {}, Scope scope = Scope::Any) {\n    const auto request = detail::typed_request(%q, %s, std::move(guarantees), scope);\n    const auto ref = resolver.bind_local(request);\n    return %s%s;\n}\n", rname, r.Capability, cname, spec[1], chain)
			fmt.Fprintf(&free, "inline auto %s(const ResolutionClient& resolver, std::vector<std::string> guarantees, Scope scope, ipc::Deadline deadline) {\n    const auto request = detail::typed_request(%q, %s, std::move(guarantees), scope);\n    const auto ref = resolver.bind_local(request, deadline);\n    return %s%s;\n}\n", rname, r.Capability, cname, spec[2], chain)
		} else {
			includes[strings.ReplaceAll(namespaceFor(r.Def.Namespaces, "cpp"), ".", "/")+"/rec.h"] = true
			service := cppNamespace(r) + "::" + r.Svc.Name + "Service"
			if err := waitBound("cpp", r); err != nil {
				return "", err
			}
			wait := ""
			if r.WaitMax > 0 {
				// The call budget plus the longest wait a method takes.
				wait = fmt.Sprintf(", std::uint32_t{%d}", r.WaitMax)
			}
			fmt.Fprintf(&free, "inline auto %s(const ResolutionClient& resolver, std::vector<std::string> guarantees = {}, Scope scope = Scope::Any) {\n    return resolve_service<%s>(resolver, guarantees, scope%s);\n}\n", rname, service, wait)
			fmt.Fprintf(&free, "inline auto %s(const ResolutionClient& resolver, std::vector<std::string> guarantees, Scope scope, ipc::Deadline deadline) {\n    return resolve_service<%s>(resolver, guarantees, scope, deadline);\n}\n", rname, service)
		}
		fmt.Fprintf(&members, "    auto %s(std::vector<std::string> guarantees = {}, Scope scope = Scope::Any) const {\n        return facade::%s(resolver(), std::move(guarantees), scope);\n    }\n", rname, rname)
		fmt.Fprintf(&members, "    auto %s(std::vector<std::string> guarantees, Scope scope, ipc::Deadline deadline) const {\n        return facade::%s(resolver(), std::move(guarantees), scope, deadline);\n    }\n", rname, rname)
	}
	var b strings.Builder
	b.WriteString("// Typed resolution: one resolve call per service, named from its wire name.\n#pragma once\n")
	for _, inc := range sortedKeys(includes) {
		fmt.Fprintf(&b, "#include <%s>\n", inc)
	}
	b.WriteString("#include <string_view>\n\nnamespace abstraction::facade {\n// Contract identities: the exact versioned service each resolver requests.\n")
	b.WriteString(consts.String())
	b.WriteString("\nnamespace detail {\ninline ResolveRequest typed_request(std::string_view capability, std::string_view contract,\n                                     std::vector<std::string> guarantees, Scope scope) {\n    ResolveRequest request;\n    request.capability = std::string(capability);\n    request.contracts = {std::string(contract)};\n    request.guarantees = std::move(guarantees);\n    request.scope = scope;\n    return request;\n}\n}  // namespace detail\n")
	b.WriteString(free.String())
	b.WriteString(`
// Accessors resolve a sufficient binding before creating a capability client.
// One shared waiting token follows resolution into every resulting client.
class Machine : public detail::MachineCore<Machine> {
public:
    using detail::MachineCore<Machine>::MachineCore;
    RuntimeObservationResult observe(
        const std::vector<ResolveRequest>& requests = default_status_requests(),
        const BootstrapObservation& bootstrap = unknown_bootstrap()) const {
        return observe(requests, bootstrap, ipc::Clock::now() + std::chrono::seconds(5));
    }
    RuntimeObservationResult observe(const std::vector<ResolveRequest>& requests,
                                     const BootstrapObservation& bootstrap,
                                     ipc::Deadline deadline) const {
        return observe_runtime(resolver(), requests, bootstrap, deadline);
    }
`)
	b.WriteString(cppRestoreBinding)
	b.WriteString(members.String())
	b.WriteString("};\ninline Machine discover() { return Machine{}; }\n}  // namespace abstraction::facade\n")
	return b.String(), nil
}

// ---- Rust: a crate root with its <Capability>Machine trait, or the core's resolve.rs.

// rustUse is one --rust-use value as Rust: crate=alias re-exports the crate
// under alias, anything else as written.
func rustUse(use string) string {
	if i := strings.Index(use, "="); i >= 0 {
		return use[:i] + " as " + use[i+1:]
	}
	return use
}

func rustUseAlias(use string) string {
	if i := strings.Index(use, "="); i >= 0 {
		return use[i+1:]
	}
	parts := strings.Split(use, "::")
	return parts[len(parts)-1]
}
