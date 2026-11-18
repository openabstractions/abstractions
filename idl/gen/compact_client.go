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
// each parameter's values by id, records each record input stream's source,
// which answers one record's encoding per call and io.EOF at the end, in
// each byte input stream, out the output streams, and event receives each
// events record. Each
// chunk frame of an output stream is one Write, so a record stream's writer
// receives one record per Write. It answers the result record's encoding.
type Channel interface {
	Call(ctx context.Context, service, method string, args map[int32][][]byte, records map[int32]func() ([]byte, error), in map[int32]io.Reader, out map[int32]io.Writer, event func([]byte) error) ([]byte, error)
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
		return fmt.Sprintf("if %s != nil {\n\t\trecords[%d] = func() ([]byte, error) {\n\t\t\tv, err := %s()\n\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n\t\t\treturn v.AppendCompact(nil), nil\n\t\t}\n\t}", name, id, name)
	case "string":
		return fmt.Sprintf("args[%d] = [][]byte{[]byte(%s)}", id, name)
	case "bool":
		return fmt.Sprintf("args[%d] = [][]byte{[]byte(\"0\")}\n\tif %s {\n\t\targs[%d] = [][]byte{[]byte(\"1\")}\n\t}", id, name, id)
	case "i32", "i64", "loan":
		return fmt.Sprintf("args[%d] = [][]byte{strconv.AppendInt(nil, int64(%s), 10)}", id, name)
	case "in":
		return fmt.Sprintf("in[%d] = %s", id, name)
	case "records_out":
		return fmt.Sprintf("if %s != nil {\n\t\tout[%d] = recordWriter(func(data []byte) error {\n\t\t\tv := new(%s)\n\t\t\tif err := v.UnmarshalCompact(data); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\treturn %s(v)\n\t\t})\n\t}", name, id, goName(p.typ), name)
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
		// A pull source: one record per call, io.EOF at the end; nil sends
		// none.
		return "func() (*" + goName(p.typ) + ", error)"
	case "reserve":
		return "io.Writer"
	case "loan":
		// The lent loan document's handle in the engine's process.
		return "int64"
	}
	return goHandlerParam(p)
}

// compactGoRecordWriter hands each Write of an output record stream, one
// record, to a client's callback.
const compactGoRecordWriter = `// recordWriter receives an output record stream: each Write is one record.
type recordWriter func([]byte) error

func (w recordWriter) Write(p []byte) (int, error) {
	if err := w(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

`

func emitCompactGoClients(b *strings.Builder, s *Definition) {
	b.WriteString(compactGoChannel)
	if compactUses(s, "records_out") {
		b.WriteString(compactGoRecordWriter)
	}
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
			b.WriteString("\targs, records := map[int32][][]byte{}, map[int32]func() ([]byte, error){}\n\tin, out := map[int32]io.Reader{}, map[int32]io.Writer{}\n")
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
