package main

// The launcher's side of an engine service ([DEF-E11]; architect ruling
// 2026-12-12, engine interface, ruling 10): a client per service that a
// host such as modelhost calls a running engine with. The client encodes the
// call's values and hands them to a Channel, the provider kit's
// enginechannel, which owns the frames.

import (
	"fmt"
	"strings"
)

const compactGoChannel = `// Channel is the launcher's end of an engine channel (the provider kit's
// enginechannel.Channel). Call runs one call of service's method: args are
// each parameter's values by id, records each record stream's records, in
// and out the byte streams, and event receives each events record. It
// answers the result record's encoding.
type Channel interface {
	Call(ctx context.Context, service, method string, args, records map[int32][][]byte, in map[int32]io.Reader, out map[int32]io.Writer, event func([]byte) error) ([]byte, error)
}

`

// goClientArg is the statement that places parameter p, named name, in the
// call's maps.
func goClientArg(p compactParam, name string) string {
	id := p.ID
	switch p.shape {
	case "record":
		return fmt.Sprintf("args[%d] = [][]byte{%s.AppendCompact(nil)}", id, name)
	case "records_in":
		return fmt.Sprintf("records[%d] = make([][]byte, 0, len(%s))\n\tfor _, r := range %s {\n\t\trecords[%d] = append(records[%d], r.AppendCompact(nil))\n\t}", id, name, name, id, id)
	case "string":
		return fmt.Sprintf("args[%d] = [][]byte{[]byte(%s)}", id, name)
	case "bool":
		return fmt.Sprintf("args[%d] = [][]byte{[]byte(\"0\")}\n\tif %s {\n\t\targs[%d] = [][]byte{[]byte(\"1\")}\n\t}", id, name, id)
	case "i32", "i64", "loan":
		return fmt.Sprintf("args[%d] = [][]byte{strconv.AppendInt(nil, int64(%s), 10)}", id, name)
	case "in":
		return fmt.Sprintf("in[%d] = %s", id, name)
	case "out", "reserve":
		return fmt.Sprintf("out[%d] = %s", id, name)
	case "mapped":
		return fmt.Sprintf("args[%d] = [][]byte{%s}", id, name)
	case "mapped_list":
		return fmt.Sprintf("args[%d] = %s", id, name)
	}
	panic("unclassified parameter " + p.shape)
}

// goClientParam is the client's type for parameter p.
func goClientParam(p compactParam) string {
	switch p.shape {
	case "records_in":
		return "[]*" + goName(p.typ)
	case "reserve":
		return "io.Writer"
	case "loan":
		// The lent loan document's handle in the engine's process.
		return "int64"
	}
	return goHandlerParam(p)
}

func emitCompactGoClients(b *strings.Builder, s *Definition) {
	b.WriteString(compactGoChannel)
	for _, svc := range s.Services {
		name := goName(svc.Name) + "Client"
		fmt.Fprintf(b, "// %s calls the %s handlers of a running engine over its channel.\ntype %s struct {\n\tChannel Channel\n}\n\n", name, svc.WireName, name)
		for _, m := range svc.Methods {
			params, _ := compactParams(s, m)
			reserved := map[string]bool{"ctx": true, "emit": true, "args": true, "records": true, "in": true, "out": true, "event": true, "result": true, "err": true, "r": true, "c": true}
			sig := []string{"ctx context.Context"}
			var body []string
			for _, p := range params {
				n := goParam(p.Field, reserved)
				sig = append(sig, n+" "+goClientParam(p))
				body = append(body, goClientArg(p, n))
			}
			if m.Events != "" {
				sig = append(sig, "emit func(*"+goName(m.Events)+") error")
			}
			ret := "error"
			if m.Result.Type != "void" {
				ret = "(*" + goName(m.Result.Type) + ", error)"
			}
			fmt.Fprintf(b, "// %s calls %s's %s handler.\n", goName(m.Name), svc.WireName, m.Name)
			fmt.Fprintf(b, "func (c %s) %s(%s) %s {\n", name, goName(m.Name), strings.Join(sig, ", "), ret)
			b.WriteString("\targs, records := map[int32][][]byte{}, map[int32][][]byte{}\n\tin, out := map[int32]io.Reader{}, map[int32]io.Writer{}\n")
			for _, line := range body {
				b.WriteString("\t" + line + "\n")
			}
			b.WriteString("\tvar event func([]byte) error\n")
			if m.Events != "" {
				fmt.Fprintf(b, "\tif emit != nil {\n\t\tevent = func(data []byte) error {\n\t\t\tv := new(%s)\n\t\t\tif err := v.UnmarshalCompact(data); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\treturn emit(v)\n\t\t}\n\t}\n", goName(m.Events))
			}
			call := fmt.Sprintf("c.Channel.Call(ctx, %q, %q, args, records, in, out, event)", svc.WireName, m.Name)
			if m.Result.Type == "void" {
				fmt.Fprintf(b, "\t_, err := %s\n\treturn err\n}\n\n", call)
				continue
			}
			fmt.Fprintf(b, "\tdata, err := %s\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\tresult := new(%s)\n\tif err := result.UnmarshalCompact(data); err != nil {\n\t\treturn nil, err\n\t}\n\treturn result, nil\n}\n\n", call, goName(m.Result.Type))
		}
	}
}
