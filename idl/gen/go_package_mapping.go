package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Validate in-repository mappings against the producer's declared artifact.
// Reading the generated Go destination would accept a stale or poisoned copy
// and fail the first generation into a clean tree.
func validateGoPackageMappings(source string, s *Definition) error {
	if err := s.GoTypeAliases.validate(s); err != nil {
		return err
	}
	if len(s.GoImports) == 0 && s.GoTypeAliases.path == "" {
		return nil
	}
	root, err := repoRoot(source)
	if err != nil {
		return nil // external packages have no local generation declarations
	}
	data, err := os.ReadFile(filepath.Join(root, "scripts", "generate.targets"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	canonical := s.GoTypeAliases
	if canonical.path != "" {
		if err := checkGoTarget(root, string(data), source, canonical.path, s, canonical.names, true); err != nil {
			return fmt.Errorf("--go-alias: %w", err)
		}
	}
	carriers := importCarriers(s)
	referenced := map[string][]string{}
	for _, record := range carriers.Foreign {
		referenced[record.Alias] = append(referenced[record.Alias], record.Name)
	}
	for _, enum := range carriers.ForeignEnums {
		referenced[enum.Alias] = append(referenced[enum.Alias], enum.Name)
	}
	for _, imp := range s.Imports {
		if len(referenced[imp.Alias]) == 0 {
			continue
		}
		definition := filepath.Join(filepath.Dir(source), imp.Path)
		if err := checkGoTarget(root, string(data), definition, s.GoImports[imp.Alias], imp.Def, referenced[imp.Alias], false); err != nil {
			return fmt.Errorf("--go-import=%s: %w", imp.Alias, err)
		}
	}
	return nil
}

func checkGoTarget(root, targets, source, importPath string, schema *Definition, names []string, canonical bool) error {
	const prefix = "github.com/openabstractions/"
	packagePath, local := strings.CutPrefix(importPath, prefix)
	if !local {
		return nil
	}
	absolute, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil {
		return err
	}
	declaredGo := false
	for _, line := range strings.Split(targets, "\n") {
		text, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(text)
		if len(fields) < 3 || fields[0] != filepath.ToSlash(relative) || !contains(fields[2:], "go") {
			continue
		}
		opts := fields[2:]
		if contains(opts, "--abi-only") || contains(opts, "--adopt-only") ||
			contains(opts, "--queued-only") || contains(opts, "--resolve-only") {
			continue
		}
		declaredGo = true
		namespace := namespaceFor(schema.Namespaces, "go")
		var selection []string
		aliased := false
		for _, opt := range opts {
			switch name, all := strings.CutPrefix(opt, "--namespace=go="); {
			case all:
				namespace = name
			case strings.HasPrefix(opt, "-only="):
				selection = strings.Split(strings.TrimPrefix(opt, "-only="), ",")
			case strings.HasPrefix(opt, "--go-alias="), strings.HasPrefix(opt, "--go-alias-package="):
				aliased = true
			}
		}
		out, _ := namespacedOutput(backend{lang: "go", path: "go/rec/rec.go"}, map[string]string{"go": namespace}, "")
		destination := filepath.ToSlash(filepath.Join(fields[1], filepath.Dir(out)))
		if destination != "openabstractions-flat/"+packagePath || canonical && aliased {
			continue
		}
		var missing []string
		for _, name := range names {
			if len(selection) > 0 && !contains(selection, name) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return fmt.Errorf("generated Go package %s does not declare %s", importPath, strings.Join(missing, ", "))
		}
		return nil
	}
	if declaredGo || canonical {
		return fmt.Errorf("%s is not a declared Go package of %s", importPath, filepath.ToSlash(relative))
	}
	return nil
}
