package main

import (
	"embed"
	"fmt"
	"regexp"
	"strings"
)

// The JavaScript App Model binding: javascript/appmodel's Node-API addon, its
// three modules and their declarations. The addon's wrappers and its export
// table are written from the abi block, one wrapper per function whose
// parameters are handles, integers, spans, projections, outputs and at most
// one buffer. The template text holds the scheduling: the ready watcher, the
// handle objects and the calls whose answers are records of several members.

//go:embed abi_javascript/*.tmpl abi_rust/*.tmpl
var abiTemplates embed.FS

func init() {
	abiEmitters["javascript"] = abiEmitter{files: []abiFile{
		{path: "javascript/appmodel/addon.cpp", emit: jsAbiTemplate("addon.cpp.tmpl")},
		{path: "javascript/appmodel/index.mjs", emit: jsAbiTemplate("index.mjs.tmpl")},
		{path: "javascript/appmodel/index.d.mts", emit: jsAbiTemplate("index.d.mts.tmpl")},
		{path: "javascript/appmodel/mcp.mjs", emit: jsAbiTemplate("mcp.mjs.tmpl")},
		{path: "javascript/appmodel/native.mjs", emit: jsAbiTemplate("native.mjs.tmpl")},
	}}
}

// jsAbiTemplated are the functions the addon template answers itself, by
// their export names; submit_from_call is submit's fifth argument.
var jsAbiTemplated = map[string]string{
	"create": "create", "destroy": "dispose", "wait_handle": "watch", "proposal_at": "proposalAt",
	"apply_proposal": "applyProposal", "job_start": "jobStart", "submit": "submit", "submit_from_call": "submit",
	"next": "next", "complete": "complete", "session_create": "sessionCreate", "session_accept": "sessionAccept",
	"session_next": "sessionNext", "session_destroy": "sessionDestroy",
}

// jsAbiExport is the JavaScript name of a generated wrapper.
func jsAbiExport(name string) string {
	if name == "context_open" {
		return "context"
	}
	c := abiCamel(name)
	return strings.ToLower(c[:1]) + c[1:]
}

var abiToken = regexp.MustCompile(`\{\{[A-Za-z_.]+\}\}`)

func jsAbiTemplate(name string) func(*Definition) (string, error) {
	return func(def *Definition) (string, error) {
		raw, err := abiTemplates.ReadFile("abi_javascript/" + name)
		if err != nil {
			return "", err
		}
		a := def.Abi
		pairs := []string{"{{version}}", fmt.Sprint(a.Version)}
		for _, en := range a.Enums {
			for _, m := range en.Members {
				pairs = append(pairs, "{{"+en.Name+"."+m.Name+"}}", fmt.Sprint(m.Value))
			}
		}
		if name == "addon.cpp.tmpl" {
			wrappers, methods, err := jsAbiWrappers(a)
			if err != nil {
				return "", err
			}
			pairs = append(pairs, "{{wrappers}}", wrappers, "{{methods}}", methods)
		}
		text := strings.NewReplacer(pairs...).Replace(string(raw))
		if t := abiToken.FindString(text); t != "" {
			return "", fmt.Errorf("the JavaScript App Model binding leaves token %s in %s", t, name)
		}
		return text, nil
	}
}

// jsAbiWrappers writes one Node-API wrapper per function the template does
// not answer, and the export table rows that name them.
func jsAbiWrappers(a *Abi) (string, string, error) {
	var wrappers, methods strings.Builder
	var rows []string
	for _, fn := range a.Funcs {
		if _, ok := jsAbiTemplated[fn.Name]; ok || strings.HasSuffix(fn.Name, "_p") {
			continue
		}
		body, err := jsAbiWrapper(a, fn)
		if err != nil {
			return "", "", fmt.Errorf("abi %s: %s%s: %w", a.Name, a.Prefix, fn.Name, err)
		}
		fmt.Fprintf(&wrappers, "napi_value abi_%s(napi_env env, napi_callback_info info) { return call(env, info, [&](Args& a) { %s }); }\n", fn.Name, jsAbiLine(body))
		rows = append(rows, fmt.Sprintf("{%q, nullptr, abi_%s}", jsAbiExport(fn.Name), fn.Name))
	}
	for i := 0; i < len(rows); i += 6 {
		end := min(i+6, len(rows))
		fmt.Fprintf(&methods, "        %s,\n", strings.Join(rows[i:end], ", "))
	}
	return wrappers.String(), strings.TrimSuffix(methods.String(), "\n"), nil
}

func jsAbiWrapper(a *Abi, fn AbiFunc) (string, error) {
	var decls, args []string
	var outs []string
	var outTypes []string
	hasError, buffers := false, 0
	arg := 0
	for _, p := range fn.Params {
		kind := a.Kind(p.Type)
		switch {
		case p.Type == "error":
			hasError = true
			decls = append(decls, "oa_appmodel_error e{};")
			args = append(args, "@error")
		case p.Type == "buffer":
			buffers++
			args = append(args, "out")
		case p.Mode == "out":
			base := p.Type
			if kind == "typedef" {
				base = "uint64_t"
			}
			if base != "uint64_t" && base != "int" {
				return "", fmt.Errorf("output %s %s needs template text", p.Type, p.Name)
			}
			v := fmt.Sprintf("o%d", len(outs))
			decls = append(decls, fmt.Sprintf("%s %s=0;", base, v))
			args = append(args, "&"+v)
			outs = append(outs, v)
			outTypes = append(outTypes, base)
		case p.Mode != "":
			return "", fmt.Errorf("%s parameter %s needs template text", p.Mode, p.Name)
		case kind == "handle":
			if arg != 0 {
				return "", fmt.Errorf("handle %s is not the first argument", p.Name)
			}
			if p.Type == "Session" {
				args = append(args, "a.session()->value")
			} else {
				args = append(args, "a.model()->value")
			}
			arg++
		case kind == "typedef" || p.Type == "uint64_t":
			args = append(args, fmt.Sprintf("a.id(%d)", arg))
			arg++
		case p.Type == "size_t":
			args = append(args, fmt.Sprintf("static_cast<size_t>(a.id(%d))", arg))
			arg++
		case p.Type == "int":
			args = append(args, fmt.Sprintf("(a.id(%d)!=0?1:0)", arg))
			arg++
		case p.Type == "bytes":
			decls = append(decls, fmt.Sprintf("auto s%d=a.text(%d);", arg, arg))
			args = append(args, fmt.Sprintf("span(s%d)", arg))
			arg++
		case p.Type == "Projection":
			decls = append(decls, fmt.Sprintf("auto s%d=a.text(%d), s%d=a.text(%d);", arg, arg, arg+1, arg+1))
			args = append(args, fmt.Sprintf("oa_appmodel_projection{span(s%d), span(s%d)}", arg, arg+1))
			arg += 2
		default:
			return "", fmt.Errorf("parameter %s of type %s needs template text", p.Name, p.Type)
		}
	}
	if buffers > 1 || buffers == 1 && (len(outs) > 0 || fn.Result != "Status") {
		return "", fmt.Errorf("a buffer beside other outputs needs template text")
	}
	invoke := func(errArg string) string {
		list := make([]string, len(args))
		for i, s := range args {
			list[i] = strings.ReplaceAll(s, "@error", errArg)
		}
		return fmt.Sprintf("oa_appmodel_%s(%s)", fn.Name, strings.Join(list, ", "))
	}
	var b strings.Builder
	for _, d := range decls {
		if buffers == 1 && d == "oa_appmodel_error e{};" {
			continue
		}
		b.WriteString("    " + d + "\n")
	}
	switch {
	case fn.Result == "uint64_t":
		fmt.Fprintf(&b, "    return integer(env, %s);\n", invoke("&e"))
		return b.String(), nil
	case fn.Result == "uint32_t":
		fmt.Fprintf(&b, "    return number(env, static_cast<int>(%s));\n", invoke("&e"))
		return b.String(), nil
	case fn.Result != "Status":
		return "", fmt.Errorf("result %s needs template text", fn.Result)
	case buffers == 1:
		fmt.Fprintf(&b, "    return output(env, [&](auto out, auto ep) { (void)ep; return %s; });\n", invoke("ep"))
		return b.String(), nil
	}
	if hasError {
		fmt.Fprintf(&b, "    status(%s, e);\n", invoke("&e"))
	} else {
		fmt.Fprintf(&b, "    status(%s);\n", invoke("&e"))
	}
	switch {
	case len(outs) == 0:
		b.WriteString("    return undefined(env);\n")
	case len(outs) == 1 && outTypes[0] == "int":
		fmt.Fprintf(&b, "    napi_value v; check(napi_get_boolean(env, %s!=0, &v)); return v;\n", outs[0])
	case len(outs) == 1:
		fmt.Fprintf(&b, "    return integer(env, %s);\n", outs[0])
	default:
		return "", fmt.Errorf("several outputs need template text")
	}
	return b.String(), nil
}

// jsAbiLine joins a wrapper body's statements on one line.
func jsAbiLine(body string) string {
	var parts []string
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, " ")
}
