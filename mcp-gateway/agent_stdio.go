package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// agentStdioLineLimit is the longest stdin line the helper accepts, as the
// SDK transport's MaxLineLength was.
const agentStdioLineLimit = 1 << 20

// guardStdioLines passes the host's stdin to the MCP transport one whole
// JSON-RPC line at a time. A line that is not a JSON-RPC message, or a batch
// of them, or that is longer than the limit, is answered through answer with
// a JSON-RPC error response and reported. The SDK's reader ends the whole
// connection on one such line; the helper keeps serving for the life of
// stdio instead. EOF passes through.
func guardStdioLines(in io.Reader, answer func([]byte) error, report func(string)) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		writer.CloseWithError(copyJSONRPCLines(in, writer, answer, report))
	}()
	return reader
}

// guardedStdio is an MCP stdio transport over in and out. The SDK writes
// each message in one Write, and the guard's error responses take the same
// lock, so the host reads whole lines.
func guardedStdio(in io.Reader, out io.WriteCloser, report func(string)) *mcp.IOTransport {
	host := &stdioHostOut{out: out}
	return &mcp.IOTransport{Reader: guardStdioLines(in, host.writeLine, report), Writer: host, MaxLineLength: agentStdioLineLimit + 1}
}

// stdioHostOut is the host's stdout, shared by the transport and the guard.
type stdioHostOut struct {
	mu  sync.Mutex
	out io.WriteCloser
}

func (h *stdioHostOut) Write(data []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.out.Write(data)
}

func (h *stdioHostOut) writeLine(line []byte) error {
	_, err := h.Write(line)
	return err
}

func (h *stdioHostOut) Close() error { return h.out.Close() }

func copyJSONRPCLines(in io.Reader, out io.Writer, answer func([]byte) error, report func(string)) error {
	lines := bufio.NewReaderSize(in, 64<<10)
	var line []byte
	for {
		chunk, err := lines.ReadSlice('\n')
		if len(line)+len(chunk) > agentStdioLineLimit+1 {
			// Only the prefix kept so far is read for the request's id; the
			// rest of the line is discarded up to its newline.
			id := prefixRequestID(line)
			line = line[:0]
			for err == bufio.ErrBufferFull {
				_, err = lines.ReadSlice('\n')
			}
			rejectHostLine(answer, report, stdioRejection{id: id, code: jsonrpc.CodeInvalidRequest, message: fmt.Sprintf("the line is longer than %d bytes", agentStdioLineLimit)})
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			continue
		}
		line = append(line, chunk...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if len(bytes.TrimSpace(line)) != 0 {
			if rejection := checkJSONRPCLine(line); rejection != nil {
				rejectHostLine(answer, report, *rejection)
			} else if _, werr := out.Write(append(bytes.TrimSpace(line), '\n')); werr != nil {
				// The SDK accepts only a newline after the JSON value; host
				// whitespace is stripped after the entire line is validated.
				return nil
			}
		}
		line = line[:0]
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// stdioRejection is the JSON-RPC error the guard answers a host line with.
// A nil id is written as null.
type stdioRejection struct {
	id      json.RawMessage
	code    int64
	message string
}

// rejectHostLine answers one rejected host line through answer and reports
// it. The connection stays open.
func rejectHostLine(answer func([]byte) error, report func(string), rejection stdioRejection) {
	id := rejection.id
	if id == nil {
		id = json.RawMessage("null")
	}
	response, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   *jsonrpc.Error  `json:"error"`
	}{"2.0", id, &jsonrpc.Error{Code: rejection.code, Message: rejection.message}})
	if err == nil && answer != nil {
		err = answer(append(response, '\n'))
	}
	if report == nil {
		return
	}
	if err != nil {
		report(fmt.Sprintf("a stdin line was refused with error %d (id %s): %s; the error response was not written: %v", rejection.code, id, rejection.message, err))
		return
	}
	report(fmt.Sprintf("a stdin line was answered with error %d (id %s): %s", rejection.code, id, rejection.message))
}

// checkJSONRPCLine returns why line is not exactly one JSON-RPC message, or
// nil when it is one.
func checkJSONRPCLine(line []byte) *stdioRejection {
	line = bytes.TrimSpace(line)
	// DecodeMessage accepts a JSON prefix. Unmarshal first ensures there is
	// exactly one complete value. Batches are unsupported by current MCP
	// versions and would terminate the SDK connection.
	var value json.RawMessage
	if err := json.Unmarshal(line, &value); err != nil {
		return &stdioRejection{code: jsonrpc.CodeParseError, message: "the line is not one JSON value: " + err.Error()}
	}
	switch line[0] {
	case '{':
	case '[':
		return &stdioRejection{code: jsonrpc.CodeInvalidRequest, message: "JSON-RPC batches are not supported"}
	default:
		return &stdioRejection{code: jsonrpc.CodeInvalidRequest, message: "the line is not a JSON-RPC object"}
	}
	if _, err := jsonrpc.DecodeMessage(line); err != nil {
		var fields struct {
			ID     json.RawMessage `json:"id"`
			Method json.RawMessage `json:"method"`
		}
		var id json.RawMessage
		if json.Unmarshal(line, &fields) == nil && len(fields.Method) != 0 {
			id = requestID(fields.ID)
		}
		return &stdioRejection{id: id, code: jsonrpc.CodeInvalidRequest, message: "the line is not a JSON-RPC message: " + err.Error()}
	}
	return nil
}

// prefixRequestID reads a request's id from the start of an overlong line:
// the top-level "id" member, when it and "method" both come before the cut.
// It returns nil otherwise.
func prefixRequestID(prefix []byte) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(prefix))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	var id json.RawMessage
	method := false
	for (id == nil || !method) && decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil
		}
		switch key {
		case "id":
			id = value
		case "method":
			method = true
		}
	}
	if !method {
		return nil
	}
	return requestID(id)
}

// requestID returns raw, compacted, when it is a valid JSON-RPC request id
// (a string or a number), and nil otherwise.
func requestID(raw json.RawMessage) json.RawMessage {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == nil {
		return nil
	}
	if _, err := jsonrpc.MakeID(value); err != nil {
		return nil
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return nil
	}
	return compact.Bytes()
}

// guardedStdioTransport is the helper's stdio: stdin through the line guard,
// stdout shared with the guard's answers and never closed by the transport.
// A dedicated helper's stdio can hand the connection to a successor
// (agent_handover.go).
func guardedStdioTransport() *mcp.IOTransport {
	if s := currentProcessAgentStdio(); s != nil {
		return s.transport()
	}
	return guardedStdio(os.Stdin, stdoutCloser{os.Stdout}, reportStdioLine)
}

type stdoutCloser struct{ io.Writer }

func (stdoutCloser) Close() error { return nil }

func reportStdioLine(problem string) {
	//unchecked: diagnostic for a refused host line; stderr has no fallback destination
	fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: %s\n", os.Getpid(), problem)
}
