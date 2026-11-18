package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go-core/jsonstream"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// The window's Ollama API (rulings 2026-11-22, 0.9.0 polish tickets,
// GATEWAY-OLLAMA-SURFACE): /api/tags, /api/show, /api/ps, /api/chat,
// /api/generate, /api/embed and /api/version on the same window, for programs
// that speak only Ollama's API. A request carries the same chat@3, embed@1,
// rights and audit as the window's other routes.

// ollamaAPIVersion is the Ollama API level the /api routes speak, which
// /api/version reports: clients compare it against the release that added a
// feature they use.
const ollamaAPIVersion = "0.12.0"

// ollamaCatalogPaths are Ollama's model management routes. The window
// answers each with the place OA adds models.
var ollamaCatalogPaths = map[string]bool{"/api/pull": true, "/api/push": true, "/api/create": true, "/api/delete": true}

// ollamaEpoch is the modified_at of a model whose change time OA does not
// report.
const ollamaEpoch = "1970-01-01T00:00:00Z"

// loopbackHost reports whether a request's Host names this machine's loopback
// address: 127.0.0.1, localhost or [::1], with any port.
func loopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

// writeOllamaError answers in Ollama's error shape, which its clients read.
func writeOllamaError(rw http.ResponseWriter, status int, message string) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	//unchecked: terminal write of the response; headers and status are already committed and this package has no logger to report a write failure to
	json.NewEncoder(rw).Encode(map[string]string{"error": message})
}

// writeOllama answers the refusal in Ollama's error shape.
func (f refusal) writeOllama(rw http.ResponseWriter) {
	if f.retryAfter > 0 {
		rw.Header().Set("Retry-After", retryAfterHeader(f.retryAfter))
	}
	writeOllamaError(rw, f.status, f.message)
}

func writeOllamaJSON(rw http.ResponseWriter, v any) {
	rw.Header().Set("Content-Type", "application/json")
	//unchecked: terminal write of the response; headers and status are already committed and this package has no logger to report a write failure to
	json.NewEncoder(rw).Encode(v)
}

// ollamaName is a model name as Ollama spells it, name:tag, with Ollama's
// implicit tag latest when the name carries none.
func ollamaName(name string) string {
	if name == "" || strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		return name
	}
	return name + ":latest"
}

// ollamaModel is one listed name with its router facts, nil when the router
// reports none.
type ollamaModel struct {
	name   string
	family string
	alias  *router.Alias
}

// ollamaModels lists the names Models reports for subject with their facts.
func (w *Window) ollamaModels(ctx context.Context, subject inference.Subject) ([]ollamaModel, error) {
	if w.cfg.Models == nil {
		return nil, nil
	}
	names, err := w.cfg.Models(ctx, subject)
	if err != nil {
		return nil, err
	}
	facts := map[string]ollamaModel{}
	if w.cfg.Families != nil {
		for _, family := range w.cfg.Families(ctx) {
			for i := range family.Names {
				alias := &family.Names[i]
				if known, seen := facts[alias.Name]; !seen || known.alias != nil && !known.alias.Servable && alias.Servable {
					facts[alias.Name] = ollamaModel{name: alias.Name, family: family.Family, alias: alias}
				}
			}
		}
	}
	models := make([]ollamaModel, 0, len(names))
	for _, name := range names {
		m, ok := facts[name]
		if !ok {
			m = ollamaModel{name: name}
		}
		models = append(models, m)
	}
	return models, nil
}

// ollamaFind is the listed model an Ollama name asks for: the name itself, or
// the name without Ollama's implicit tag latest.
func ollamaFind(models []ollamaModel, name string) (ollamaModel, bool) {
	base, implicit := strings.CutSuffix(name, ":latest")
	for _, candidate := range []string{name, base} {
		for _, m := range models {
			if m.name == candidate {
				return m, true
			}
		}
		if !implicit {
			break
		}
	}
	return ollamaModel{}, false
}

// ollamaTarget is the model an Ollama request asks chat@3 or embed@1 for: a
// listed name as listed, and otherwise the name without Ollama's implicit tag
// latest, which the router resolves as an exact alias or a family (F6).
func (w *Window) ollamaTarget(ctx context.Context, subject inference.Subject, name string) (string, ollamaModel) {
	// A list that is not ready leaves the name as asked; the router
	// resolves it.
	listed, _ := w.ollamaModels(ctx, subject)
	if m, ok := ollamaFind(listed, name); ok {
		return m.name, m
	}
	if base, ok := strings.CutSuffix(name, ":latest"); ok && base != "" {
		return base, ollamaModel{name: base}
	}
	return name, ollamaModel{name: name}
}

// contextLength is the context the model serves requests with, 0 when
// unknown.
func (m ollamaModel) contextLength() int64 {
	if m.alias == nil {
		return 0
	}
	if m.alias.EffectiveContextLength > 0 {
		return m.alias.EffectiveContextLength
	}
	return m.alias.ContextLength
}

// details is the API's details object. OA reports the family; a fact it does
// not hold stays empty.
func (m ollamaModel) details() map[string]any {
	families := []string{}
	if m.family != "" {
		families = append(families, m.family)
	}
	return map[string]any{"parent_model": "", "format": "", "family": m.family, "families": families, "parameter_size": "", "quantization_level": ""}
}

// capabilities are Ollama's capability words for the model: completion
// unless it only embeds, embedding, vision, tools and thinking as its host
// states them.
func (m ollamaModel) capabilities() []string {
	var profiles []string
	var caps *router.ModelCapabilities
	if m.alias != nil {
		profiles, caps = m.alias.Profiles, m.alias.Capabilities
	}
	embeds := slices.Contains(profiles, "embed")
	var out []string
	if !embeds || slices.Contains(profiles, "chat") {
		out = append(out, "completion")
	}
	if embeds {
		out = append(out, "embedding")
	}
	if caps != nil {
		if slices.Contains(caps.Input, "image") {
			out = append(out, "vision")
		}
		if caps.Tools != nil && *caps.Tools {
			out = append(out, "tools")
		}
		if caps.Reasoning != nil {
			out = append(out, "thinking")
		}
	}
	return out
}

func (w *Window) ollamaVersion(rw http.ResponseWriter, _ *http.Request, _ Bound, _ Grant) {
	writeOllamaJSON(rw, map[string]string{"version": ollamaAPIVersion})
}

// listedModels returns the models the window reports for the bound program,
// or answers 503 while that list is not ready.
func (w *Window) listedModels(rw http.ResponseWriter, r *http.Request, b Bound) ([]ollamaModel, bool) {
	models, err := w.ollamaModels(r.Context(), b.Subject())
	if err != nil {
		writeOllamaError(rw, http.StatusServiceUnavailable, modelListNotReadyMessage(err))
		return nil, false
	}
	return models, true
}

// listedModel returns the listed model of name, or answers 503 while the list
// is not ready and 404 when name is not on it.
func (w *Window) listedModel(rw http.ResponseWriter, r *http.Request, b Bound, name string) (ollamaModel, bool) {
	models, ok := w.listedModels(rw, r, b)
	if !ok {
		return ollamaModel{}, false
	}
	m, ok := ollamaFind(models, name)
	if !ok {
		writeOllamaError(rw, http.StatusNotFound, fmt.Sprintf("model '%s' not found", name))
	}
	return m, ok
}

// ollamaTags lists the names the window reports for the bound program, as
// GET /v1/models does.
func (w *Window) ollamaTags(rw http.ResponseWriter, r *http.Request, b Bound, _ Grant) {
	models, ok := w.listedModels(rw, r, b)
	if !ok {
		return
	}
	out := make([]map[string]any, 0, len(models))
	for _, m := range models {
		name := ollamaName(m.name)
		out = append(out, map[string]any{"name": name, "model": name, "modified_at": ollamaEpoch, "size": 0, "digest": "", "details": m.details()})
	}
	writeOllamaJSON(rw, map[string]any{"models": out})
}

// ollamaShow describes one listed model: its details, capabilities and
// context length.
func (w *Window) ollamaShow(rw http.ResponseWriter, r *http.Request, b Bound, _ Grant) {
	var in struct {
		Model   string `json:"model"`
		Name    string `json:"name"`
		Verbose bool   `json:"verbose"`
	}
	if !w.readBody(rw, r, b, &in) {
		return
	}
	name := in.Model
	if name == "" {
		name = in.Name
	}
	m, ok := w.listedModel(rw, r, b, name)
	if !ok {
		return
	}
	info := map[string]any{"general.architecture": "openabstractions", "general.basename": m.family}
	if n := m.contextLength(); n > 0 {
		info["openabstractions.context_length"] = n
	}
	writeOllamaJSON(rw, map[string]any{"license": "", "modelfile": "", "parameters": "", "template": "", "details": m.details(),
		"model_info": info, "capabilities": m.capabilities(), "modified_at": ollamaEpoch})
}

// ollamaPS lists the loaded models among the names the window reports for
// the bound program, from the router's host reading (router HostState
// residents).
func (w *Window) ollamaPS(rw http.ResponseWriter, r *http.Request, b Bound, _ Grant) {
	models, ok := w.listedModels(rw, r, b)
	if !ok {
		return
	}
	listed := map[string]ollamaModel{}
	for _, m := range models {
		listed[m.name] = m
	}
	out := []map[string]any{}
	seen := map[string]bool{}
	add := func(resident router.ResidentModel) {
		m, ok := listed[resident.Model]
		if !ok || seen[resident.Model] {
			return
		}
		seen[resident.Model] = true
		name := ollamaName(m.name)
		entry := map[string]any{"name": name, "model": name, "size": resident.Bytes, "digest": "", "details": m.details(), "size_vram": int64(0)}
		if len(resident.Cards) > 0 {
			entry["size_vram"] = resident.Bytes
		}
		if !resident.UnloadAt.IsZero() {
			entry["expires_at"] = resident.UnloadAt.UTC().Format(time.RFC3339Nano)
		}
		if n := m.contextLength(); n > 0 {
			entry["context_length"] = n
		}
		out = append(out, entry)
	}
	if w.cfg.Hosts != nil {
		for _, host := range w.cfg.Hosts(r.Context()) {
			for _, resident := range host.Residents {
				add(resident)
			}
			for _, name := range host.Resident {
				add(router.ResidentModel{Model: name})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	writeOllamaJSON(rw, map[string]any{"models": out})
}

// ollamaReasonFields names the client field behind a provider's unsupported
// reason word.
var ollamaReasonFields = map[string]string{
	"feature:" + inference.FeatureTools:      "tools",
	"feature:" + inference.FeatureJSONSchema: "format",
	"feature:" + inference.FeatureVision:     "images",
	"extension:sampling/top_p":               "options.top_p",
	"extension:sampling/seed":                "options.seed",
	"extension:sampling/frequency_penalty":   "options.frequency_penalty",
	"extension:sampling/presence_penalty":    "options.presence_penalty",
}

// ollamaBookkeeping is the field the window accepts, ignores and names in one
// log line: keep_alive asks how long a model stays loaded, which OA's
// resource policy decides.
var ollamaBookkeeping = map[string]bool{"keep_alive": true}

var ollamaChatModeled = map[string]bool{"model": true, "messages": true, "tools": true, "format": true, "options": true, "stream": true, "think": true}

var ollamaGenerateModeled = map[string]bool{"model": true, "prompt": true, "suffix": true, "images": true, "format": true, "options": true,
	"system": true, "template": true, "context": true, "stream": true, "raw": true, "think": true}

type ollamaToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	Images     []string         `json:"images"`
	ToolCalls  []ollamaToolCall `json:"tool_calls"`
	ToolName   string           `json:"tool_name"`
	ToolCallID string           `json:"tool_call_id"`
}

// ollamaCommon are the fields chat and generate share.
type ollamaCommon struct {
	Model   string                     `json:"model"`
	Format  json.RawMessage            `json:"format"`
	Options map[string]json.RawMessage `json:"options"`
	Stream  *bool                      `json:"stream"`
	Think   json.RawMessage            `json:"think"`
}

type ollamaChatRequest struct {
	ollamaCommon
	Messages []ollamaMessage `json:"messages"`
	Tools    []oaiTool       `json:"tools"`
}

type ollamaGenerateRequest struct {
	ollamaCommon
	Prompt   string          `json:"prompt"`
	Suffix   string          `json:"suffix"`
	Images   []string        `json:"images"`
	System   string          `json:"system"`
	Template string          `json:"template"`
	Context  json.RawMessage `json:"context"`
	Raw      bool            `json:"raw"`
}

// ollamaImages reads a message's images, each base64 or a base64 data URL, as
// image parts.
func ollamaImages(texts []string, images *inlineImages) ([]wire.ChatInputPart, error) {
	var parts []wire.ChatInputPart
	for _, text := range texts {
		var part wire.ChatInputPart
		var err error
		if strings.HasPrefix(strings.ToLower(text), "data:") || strings.HasPrefix(strings.ToLower(text), "http") {
			part, err = images.dataURL("images", text)
		} else {
			part, err = images.base64("images", text)
		}
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// ollamaContent applies the fields chat and generate share to content: the
// options Ollama's clients set, format, and think. model holds the facts the
// router reports for the requested model: its context, 0 when unknown, and
// its default reasoning effort.
func ollamaContent(c *wire.ChatContentV4, in ollamaCommon, model ollamaModel) error {
	contextLength := model.contextLength()
	var unknown []string
	for name, raw := range in.Options {
		if !present(raw) {
			continue
		}
		switch name {
		case "temperature":
			var t float64
			if json.Unmarshal(raw, &t) != nil {
				return errors.New("options.temperature is not a number")
			}
			options(c).Temperature = milli(t)
		case "top_p", "seed", "frequency_penalty", "presence_penalty":
			if err := sampling(c, name, raw, name == "seed"); err != nil {
				return fmt.Errorf("options.%w", err)
			}
		case "num_predict":
			// -1 and -2 ask for no limit of the client's own.
			var n int64
			if json.Unmarshal(raw, &n) != nil {
				return errors.New("options.num_predict is not an integer")
			}
			if n > 0 {
				options(c).MaxOutput = n
			}
		case "stop":
			var stop []string
			if json.Unmarshal(raw, &stop) != nil {
				return errors.New("options.stop is not an array of strings")
			}
			if len(stop) > 0 {
				options(c).Stop = stop
			}
		case "num_ctx":
			// The model serves its own context; a request that fits it is
			// honoured, and one that asks for more than it serves is not.
			var n int64
			if json.Unmarshal(raw, &n) != nil {
				return errors.New("options.num_ctx is not an integer")
			}
			if contextLength > 0 && n > contextLength {
				return unsupported(fmt.Sprintf("options.num_ctx %d above the model's context of %d tokens", n, contextLength))
			}
		default:
			unknown = append(unknown, "options."+name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return unsupported(unknown...)
	}
	if present(in.Format) {
		var word string
		switch {
		case json.Unmarshal(in.Format, &word) == nil && word == "json":
			options(c).JSONSchema = `{"type":"object"}`
		case json.Unmarshal(in.Format, &word) == nil:
			return unsupported(fmt.Sprintf("format %q", word))
		case jsonObject(in.Format):
			options(c).JSONSchema = string(in.Format)
		default:
			return errors.New("format is neither \"json\" nor a JSON schema")
		}
	}
	if present(in.Think) {
		var on bool
		var word string
		switch {
		case json.Unmarshal(in.Think, &on) == nil && on:
			// Thinking at the model's own depth is the level on.
			options(c).Reasoning = &wire.ChatReasoningV4{Level: wire.ChatReasoningLevelOn}
		case json.Unmarshal(in.Think, &on) == nil:
			options(c).Reasoning = &wire.ChatReasoningV4{Level: wire.ChatReasoningLevelNone}
		case json.Unmarshal(in.Think, &word) == nil:
			// Ollama's own think words are low, medium and high.
			switch level := wire.ChatReasoningLevel(word); level {
			case wire.ChatReasoningLevelLow, wire.ChatReasoningLevelMedium, wire.ChatReasoningLevelHigh:
				options(c).Reasoning = &wire.ChatReasoningV4{Level: level}
			default:
				return unsupported(fmt.Sprintf("think %q", word))
			}
		default:
			return errors.New("think is neither a boolean nor an effort")
		}
	}
	return nil
}

func jsonObject(raw json.RawMessage) bool {
	// raw is one JSON value already.
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
}

// fromOllamaChat translates an /api/chat request into chat@3, with the images
// its user messages carry.
func fromOllamaChat(in ollamaChatRequest, model string, facts ollamaModel, images *inlineImages) (wire.RequestV4, error) {
	req := wire.RequestV4{Target: wire.ChatTarget{Model: model}}
	var calls ollamaMessages
	for _, m := range in.Messages {
		message, err := calls.message(m, images)
		if err != nil {
			return req, err
		}
		req.Content.Messages = append(req.Content.Messages, message)
	}
	return req, ollamaChatTail(in, &req.Content, facts)
}

// ollamaMessages reads an /api/chat request's messages in order. A tool call
// without an id gets one; a tool message names its call by tool_call_id, by
// tool_name, or else takes the earliest call not yet answered.
type ollamaMessages struct {
	pending []ollamaCall
	// i is the place of the next message.
	i int
}

type ollamaCall struct{ id, name string }

// message is the next message as a chat@3 message.
func (s *ollamaMessages) message(m ollamaMessage, images *inlineImages) (wire.ChatMessage, error) {
	i := s.i
	s.i++
	if len(m.Images) > 0 && m.Role != "user" {
		return wire.ChatMessage{}, unsupported("images in a " + m.Role + " message")
	}
	switch m.Role {
	case "system":
		return wire.ChatMessage{Role: wire.RoleSystem, Parts: textParts([]string{m.Content})}, nil
	case "user":
		parts := []wire.ChatInputPart{{Kind: wire.PartKindText, Text: m.Content}}
		more, err := ollamaImages(m.Images, images)
		if err != nil {
			return wire.ChatMessage{}, err
		}
		return wire.ChatMessage{Role: wire.RoleUser, Parts: append(parts, more...)}, nil
	case "assistant":
		var parts []wire.ChatInputPart
		if m.Content != "" || len(m.ToolCalls) == 0 {
			parts = append(parts, wire.ChatInputPart{Kind: wire.PartKindText, Text: m.Content})
		}
		s.pending = s.pending[:0]
		for j, tc := range m.ToolCalls {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("call_%d_%d", i, j)
			}
			args := "{}"
			if present(tc.Function.Arguments) {
				args = strings.TrimSpace(string(tc.Function.Arguments))
				var text string
				if json.Unmarshal(tc.Function.Arguments, &text) == nil {
					args = text
				}
			}
			parts = append(parts, wire.ChatInputPart{Kind: wire.PartKindToolCall, CallID: id, Name: tc.Function.Name, Arguments: args})
			s.pending = append(s.pending, ollamaCall{id: id, name: tc.Function.Name})
		}
		return wire.ChatMessage{Role: wire.RoleAssistant, Parts: parts}, nil
	case "tool":
		at := -1
		for k, p := range s.pending {
			if m.ToolCallID != "" && p.id == m.ToolCallID || m.ToolCallID == "" && (m.ToolName == "" || p.name == m.ToolName) {
				at = k
				break
			}
		}
		id := m.ToolCallID
		if at >= 0 {
			id = s.pending[at].id
			s.pending = slices.Delete(s.pending, at, at+1)
		}
		if id == "" {
			return wire.ChatMessage{}, fmt.Errorf("tool message %d answers no tool call before it", i)
		}
		return wire.ChatMessage{Role: wire.RoleTool, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolResult, CallID: id, Text: m.Content}}}, nil
	}
	return wire.ChatMessage{}, fmt.Errorf("message role %q", m.Role)
}

// ollamaChatTail reads an /api/chat request's tools and options into c.
func ollamaChatTail(in ollamaChatRequest, c *wire.ChatContentV4, facts ollamaModel) error {
	for _, t := range in.Tools {
		if t.Type != "" && t.Type != "function" {
			return unsupported(fmt.Sprintf("tool type %q", t.Type))
		}
		params := string(t.Function.Parameters)
		if !present(t.Function.Parameters) {
			params = `{"type":"object","properties":{}}`
		}
		c.Tools = append(c.Tools, wire.ChatTool{Name: t.Function.Name, Description: t.Function.Description, Parameters: params})
	}
	return ollamaContent(c, in.ollamaCommon, facts)
}

// fromOllamaGenerate translates an /api/generate request into chat@3: its
// system text and its prompt with its images. Ollama's raw prompt, template,
// returned context and fill-in-the-middle suffix are refused.
func fromOllamaGenerate(in ollamaGenerateRequest, model string, facts ollamaModel, images *inlineImages) (wire.RequestV4, error) {
	req := wire.RequestV4{Target: wire.ChatTarget{Model: model}}
	c := &req.Content
	var refused []string
	if in.Suffix != "" {
		refused = append(refused, "suffix")
	}
	if in.Template != "" {
		refused = append(refused, "template")
	}
	if in.Raw {
		refused = append(refused, "raw")
	}
	var context []json.RawMessage
	if present(in.Context) && (json.Unmarshal(in.Context, &context) != nil || len(context) > 0) {
		refused = append(refused, "context")
	}
	if len(refused) > 0 {
		return req, unsupported(refused...)
	}
	if in.System != "" {
		c.Messages = append(c.Messages, wire.ChatMessage{Role: wire.RoleSystem, Parts: textParts([]string{in.System})})
	}
	parts := []wire.ChatInputPart{{Kind: wire.PartKindText, Text: in.Prompt}}
	more, err := ollamaImages(in.Images, images)
	if err != nil {
		return req, err
	}
	c.Messages = append(c.Messages, wire.ChatMessage{Role: wire.RoleUser, Parts: append(parts, more...)})
	return req, ollamaContent(c, in.ollamaCommon, facts)
}

// ollamaChatDialect is how an /api/chat body's messages are read as they
// arrive. Ollama matches field names as written.
var ollamaChatDialect = chatDialect{
	picture: func(p []jsonstream.Step) pictureForm {
		if pathIs(p, "images", 0) {
			return pictureEither
		}
		return notPicture
	},
	text: func(p []jsonstream.Step) bool {
		return pathIs(p, "content") || pathIs(p, "tool_calls", 0, "function", "arguments")
	},
	messages: "messages",
	exact:    true,
	decode: func(raw json.RawMessage) (any, error) {
		var in []ollamaMessage
		b := make([]byte, 0, len(raw)+2)
		err := json.Unmarshal(append(append(append(b, '['), raw...), ']'), &in)
		if err != nil || len(in) != 1 {
			return nil, err
		}
		return in[0], nil
	},
	convert: func(c *chatRead, m any) ([]wire.ChatMessage, error) {
		message, err := c.served.message(m.(ollamaMessage), &c.images)
		if err != nil {
			return nil, err
		}
		return []wire.ChatMessage{message}, nil
	},
}

// ollamaGenerateDialect is how an /api/generate body is read as it
// arrives: its pictures and a long prompt or system text are stored while
// read.
var ollamaGenerateDialect = chatDialect{
	exact: true,
	topPicture: func(p []jsonstream.Step) pictureForm {
		if pathIs(p, "images", 0) {
			return pictureEither
		}
		return notPicture
	},
	topText: func(p []jsonstream.Step) bool { return pathIs(p, "prompt") || pathIs(p, "system") },
}

// ollamaRead reads an Ollama request body of at most limit bytes into into,
// after which the top-level fields modeled names are carried and keep_alive
// is logged; any other set field is refused naming it. The body is parsed
// once into its top-level fields, and each field once into its place in
// into.
func (w *Window) ollamaRead(rw http.ResponseWriter, r *http.Request, b Bound, wireName string, modeled map[string]bool, into any, limit int64) (model string, ok bool) {
	var fields map[string]json.RawMessage
	if !w.readBodyWithin(rw, r, b, &fields, limit) {
		return "", false
	}
	if err := decodeFields(fields, reflect.ValueOf(into).Elem(), nil); err != nil {
		writeOllamaError(rw, http.StatusBadRequest, "the request body is not an Ollama "+wireName+" request: "+err.Error())
		return "", false
	}
	//unchecked: a model that is no string reads as empty and is refused below
	json.Unmarshal(fields["model"], &model)
	if model == "" {
		writeOllamaError(rw, http.StatusBadRequest, "model is required")
		return "", false
	}
	kept, unknown := topFields(fields, modeled, ollamaBookkeeping)
	if len(unknown) > 0 {
		w.requestRefusal(b, model, unsupported(unknown...)).writeOllama(rw)
		return "", false
	}
	logBookkeeping("ollama "+wireName, b, model, kept)
	return model, true
}

// ollamaReadChat is ollamaRead for a chat or generate body, read as it
// arrives. The caller releases the read.
func (w *Window) ollamaReadChat(rw http.ResponseWriter, r *http.Request, b Bound, wireName string, dia chatDialect, modeled map[string]bool, into any) (c *chatRead, model string, ok bool) {
	c, ok = w.readChat(rw, r, b, dia)
	if !ok {
		return nil, "", false
	}
	refused := func() (*chatRead, string, bool) {
		c.release()
		return nil, "", false
	}
	if c.notObject != nil {
		within := ""
		if !c.staging() {
			within = fmt.Sprintf(" within %d MiB", maxChatBodyBytes>>20)
		}
		writeOllamaError(rw, http.StatusBadRequest, "the request body is not a JSON object"+within+": "+c.notObject.Error())
		return refused()
	}
	if err := decodeFields(c.fields, reflect.ValueOf(into).Elem(), c.lastMessagesErr()); err != nil {
		writeOllamaError(rw, http.StatusBadRequest, "the request body is not an Ollama "+wireName+" request: "+err.Error())
		return refused()
	}
	//unchecked: a model that is no string reads as empty and is refused below
	json.Unmarshal(c.fields["model"], &model)
	if model == "" {
		writeOllamaError(rw, http.StatusBadRequest, "model is required")
		return refused()
	}
	kept, unknown := topFields(c.fields, modeled, ollamaBookkeeping)
	if len(unknown) > 0 {
		w.requestRefusal(b, model, unsupported(unknown...)).writeOllama(rw)
		return refused()
	}
	logBookkeeping("ollama "+wireName, b, model, kept)
	return c, model, true
}

// decodeFields decodes each top-level field of a request into the field of
// v, a struct, whose json name it carries; the structs v embeds are searched
// too. A field v does not name is left for topFields to judge. messagesErr
// is the type error of messages that were decoded as they arrived.
func decodeFields(fields map[string]json.RawMessage, v reflect.Value, messagesErr error) error {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			if err := decodeFields(fields, v.Field(i), messagesErr); err != nil {
				return err
			}
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		raw, ok := fields[name]
		if name == "" || name == "-" || !ok || !f.IsExported() {
			continue
		}
		if name == "messages" && messagesErr != nil {
			return fmt.Errorf("%s: %w", name, messagesErr)
		}
		if err := json.Unmarshal(raw, v.Field(i).Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func (w *Window) ollamaChat(rw http.ResponseWriter, r *http.Request, b Bound, grant Grant) {
	var in ollamaChatRequest
	c, name, ok := w.ollamaReadChat(rw, r, b, "chat", ollamaChatDialect, ollamaChatModeled, &in)
	if !ok {
		return
	}
	defer c.release()
	model, facts := w.ollamaTarget(r.Context(), b.Subject(), name)
	var req wire.RequestV4
	var images []inlineImage
	var err error
	if c.staging() {
		if c.answerStaged(model, ollamaReasonFields) {
			return
		}
		req = wire.RequestV4{Target: wire.ChatTarget{Model: model}}
		if err = ollamaChatTail(in, &req.Content, facts); err == nil {
			if req, err = c.finish(nil, req); err != nil {
				c.fail(nil, err)
				c.answerStaged(model, ollamaReasonFields)
				return
			}
		}
	} else {
		var inline inlineImages
		req, err = fromOllamaChat(in, model, facts, &inline)
		images = inline.list
	}
	if err != nil {
		w.requestRefusal(b, model, err).writeOllama(rw)
		return
	}
	w.ollamaAnswer(rw, r, b, grant, model, req, images, in.Stream == nil || *in.Stream, false)
}

func (w *Window) ollamaGenerate(rw http.ResponseWriter, r *http.Request, b Bound, grant Grant) {
	var in ollamaGenerateRequest
	c, name, ok := w.ollamaReadChat(rw, r, b, "generate", ollamaGenerateDialect, ollamaGenerateModeled, &in)
	if !ok {
		return
	}
	defer c.release()
	model, facts := w.ollamaTarget(r.Context(), b.Subject(), name)
	if in.Prompt == "" && len(in.Images) == 0 && in.System == "" {
		// An empty prompt is how clients of this API ask for a model to be
		// ready. OA loads a model on its first request, under its resource
		// policy.
		if _, listed := w.listedModel(rw, r, b, name); !listed {
			return
		}
		writeOllamaJSON(rw, map[string]any{"model": ollamaName(model), "created_at": time.Now().UTC().Format(time.RFC3339Nano), "response": "", "done": true, "done_reason": "load"})
		return
	}
	if c.staging() && c.answerStaged(model, ollamaReasonFields) {
		return
	}
	req, err := fromOllamaGenerate(in, model, facts, &c.images)
	if err == nil && c.staging() {
		if err = c.resolve(req.Content.Messages); err == nil {
			front := req.Content.Messages
			req.Content.Messages = nil
			if req, err = c.finish(front, req); err != nil {
				c.fail(nil, err)
				c.answerStaged(model, ollamaReasonFields)
				return
			}
		}
	}
	if err != nil {
		w.requestRefusal(b, model, err).writeOllama(rw)
		return
	}
	w.ollamaAnswer(rw, r, b, grant, model, req, c.images.list, in.Stream == nil || *in.Stream, true)
}

func ollamaDoneReason(end *wire.ChatResult) string {
	if end.FinishReason != nil && (*end.FinishReason == wire.FinishReasonLength || *end.FinishReason == wire.FinishReasonContextWindow) {
		return "length"
	}
	return "stop"
}

// ollamaDone is the closing fields of a reply: the done reason, the token
// counts and the durations in nanoseconds, each duration the serving
// runtime's measure when it reported one.
func ollamaDone(end *wire.ChatResult, started time.Time) map[string]any {
	ns := func(ms *int64) int64 {
		if ms == nil {
			return 0
		}
		return *ms * int64(time.Millisecond)
	}
	done := map[string]any{"done": true, "done_reason": ollamaDoneReason(end), "total_duration": time.Since(started).Nanoseconds(),
		"prompt_eval_count": usageCount(end.Usage.Input), "eval_count": usageCount(end.Usage.Output),
		"load_duration": int64(0), "prompt_eval_duration": int64(0), "eval_duration": int64(0)}
	if t := end.Timing; t != nil {
		done["load_duration"], done["prompt_eval_duration"], done["eval_duration"] = ns(t.LoadMs), ns(t.PrefillMs), ns(t.DecodeMs)
	}
	return done
}

// ollamaCalls is the tool calls of a reply in Ollama's shape, arguments as
// an object.
func ollamaCalls(calls []wire.ChatPart) []map[string]any {
	out := make([]map[string]any, 0, len(calls))
	for i, call := range calls {
		out = append(out, map[string]any{"id": call.CallID, "function": map[string]any{"index": i, "name": call.Name, "arguments": toolInput(call.Arguments)}})
	}
	return out
}

// ollamaAnswer admits req and answers it on Ollama's chat or generate wire:
// one JSON object, or a stream of newline-delimited objects ending with one
// whose done is true.
func (w *Window) ollamaAnswer(rw http.ResponseWriter, r *http.Request, b Bound, grant Grant, model string, req wire.RequestV4, images []inlineImage, stream, generate bool) {
	started := time.Now()
	admission, stored := w.startChat(r, b, grant, req, images, nil)
	if answer, accepted := w.chatRefusal(b, model, admission, stored, ollamaReasonFields); !accepted {
		answer.writeOllama(rw)
		return
	}
	served := ollamaName(admission.Model)
	object := func(text, thinking string, calls []wire.ChatPart) map[string]any {
		out := map[string]any{"model": served, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "done": false}
		if generate {
			out["response"] = text
			if thinking != "" {
				out["thinking"] = thinking
			}
			return out
		}
		message := map[string]any{"role": "assistant", "content": text}
		if thinking != "" {
			message["thinking"] = thinking
		}
		if len(calls) > 0 {
			message["tool_calls"] = ollamaCalls(calls)
		}
		out["message"] = message
		return out
	}
	if !stream {
		reply, ok := w.foldChat(r, b, model, admission.Request)
		if !ok {
			return
		}
		if reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
			resultRefusal(&reply.Result).writeOllama(rw)
			return
		}
		var text, thinking strings.Builder
		var calls []wire.ChatPart
		for _, part := range reply.Blocks {
			switch part.Kind {
			case wire.ChatPartKindText, wire.ChatPartKindModelRefusal:
				//unchecked: strings.Builder.WriteString never returns a non-nil error
				text.WriteString(part.Text)
			case wire.ChatPartKindReasoning, wire.ChatPartKindReasoningSummary:
				//unchecked: strings.Builder.WriteString never returns a non-nil error
				thinking.WriteString(part.Text)
			case wire.ChatPartKindToolCall:
				calls = append(calls, wire.ChatPart{CallID: part.CallID, Name: part.Name, Arguments: part.Arguments})
			}
		}
		out := object(text.String(), thinking.String(), calls)
		for k, v := range ollamaDone(&reply.Result, started) {
			out[k] = v
		}
		writeOllamaJSON(rw, out)
		return
	}
	stall := streamStall(r, admission)
	rw.Header().Set("Content-Type", "application/x-ndjson")
	rw.WriteHeader(http.StatusOK)
	out := newStreamWriter(w, rw, stall, admission.Request)
	defer out.done()
	send := func(v any) bool {
		raw, err := json.Marshal(v)
		if err != nil {
			return false
		}
		return out.frame(string(raw) + "\n")
	}
	// Ollama sends a tool call whole: the window collects each call's
	// argument deltas and sends the calls before the closing object.
	var calls []wire.ChatPart
	at := map[int64]int{}
	end, ok := w.observeChat(r, b, model, admission.Request, streamWaitMS, 0, func(e wire.ChatEvent) bool {
		if e.Kind != wire.ChatEventKindPart || e.Part == nil {
			return true
		}
		p := e.Part
		switch p.Kind {
		case wire.ChatPartKindText, wire.ChatPartKindModelRefusal:
			if p.Text == "" {
				return true
			}
			return send(object(p.Text, "", nil))
		case wire.ChatPartKindReasoning, wire.ChatPartKindReasoningSummary:
			if p.Text == "" {
				return true
			}
			return send(object("", p.Text, nil))
		case wire.ChatPartKindToolCall:
			i, seen := at[p.Block]
			if !seen {
				at[p.Block] = len(calls)
				calls = append(calls, wire.ChatPart{CallID: p.CallID, Name: p.Name, Arguments: p.Arguments})
				return true
			}
			calls[i].Arguments += p.Arguments
		}
		return true
	}, nil)
	if !ok {
		return
	}
	if end.Outcome != wire.ChatResultOutcomeCompleted {
		send(map[string]string{"error": resultRefusal(end).message})
		return
	}
	if len(calls) > 0 && !generate {
		send(object("", "", calls))
	}
	closing := object("", "", nil)
	for k, v := range ollamaDone(end, started) {
		closing[k] = v
	}
	send(closing)
}

// ollamaEmbed translates POST /api/embed to embed@1: input is one text or a
// list of texts, and the reply's vectors are number arrays.
func (w *Window) ollamaEmbed(rw http.ResponseWriter, r *http.Request, b Bound, grant Grant) {
	embedder, _ := w.cfg.Chat.(Embedder)
	var in struct {
		Model      string                     `json:"model"`
		Input      json.RawMessage            `json:"input"`
		Truncate   *bool                      `json:"truncate"`
		Options    map[string]json.RawMessage `json:"options"`
		Dimensions int64                      `json:"dimensions"`
	}
	name, ok := w.ollamaRead(rw, r, b, "embed", map[string]bool{"model": true, "input": true, "truncate": true, "options": true, "dimensions": true}, &in, w.bodyShare())
	if !ok {
		return
	}
	model, _ := w.ollamaTarget(r.Context(), b.Subject(), name)
	inputs, err := embeddingsInputs(in.Input)
	if err == nil {
		var set []string
		for key, raw := range in.Options {
			if present(raw) {
				set = append(set, "options."+key)
			}
		}
		if len(set) > 0 {
			sort.Strings(set)
			err = unsupported(set...)
		}
	}
	if err != nil {
		w.requestRefusal(b, model, err).writeOllama(rw)
		return
	}
	started := time.Now()
	req := wire.EmbedRequest{Model: model, Inputs: inputs, Dimensions: in.Dimensions}
	if grant.Credential != "" {
		req.Guarantees, req.Credential = []wire.RequestGuarantee{wire.RequestGuaranteeHostedAllowed}, grant.Credential
	} else {
		req.Guarantees = []wire.RequestGuarantee{}
	}
	var reply wire.Embeddings
	reason, bound := w.holdForQuestions(r, routed(r.Context(), b), b, model, "embed", func(ctx context.Context) (bool, string) {
		reply = embedInBatches(ctx, embedder, b.Subject(), req)
		return reply.Outcome == wire.EmbedOutcomeNotPermitted || reply.Outcome == wire.EmbedOutcomeForbidden, reply.Reason
	})
	if !bound {
		reply = wire.Embeddings{Outcome: wire.EmbedOutcomeForbidden}
	}
	reply.Reason = reason
	if reply.Outcome != wire.EmbedOutcomeCompleted {
		refusalOf(reply.Outcome.String(), reply.Reason).writeOllama(rw)
		return
	}
	vectors, err := decodeVectors(reply)
	if err != nil {
		writeOllamaError(rw, http.StatusBadGateway, "the provider returned a malformed vector")
		return
	}
	writeOllamaJSON(rw, map[string]any{"model": ollamaName(reply.Model), "embeddings": vectors,
		"total_duration": time.Since(started).Nanoseconds(), "load_duration": int64(0), "prompt_eval_count": reply.Usage.Input})
}

// windowProtocol is the served protocol every window speaks: Ollama's API
// (GATEWAY-OLLAMA-SURFACE).
var windowProtocol servedProtocol = ollamaProtocol{}

// servedMessages is the message state of a served protocol's chat body.
type servedMessages = ollamaMessages

type ollamaProtocol struct{}

func (ollamaProtocol) prefix() string { return "/api/" }

func (ollamaProtocol) writeError(rw http.ResponseWriter, status int, message string) {
	writeOllamaError(rw, status, message)
}

func (ollamaProtocol) writeRefusal(rw http.ResponseWriter, f refusal) { f.writeOllama(rw) }

// liveness is Ollama's own liveness answer, which its clients probe before
// any call. It carries no data.
func (ollamaProtocol) liveness(rw http.ResponseWriter) {
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	//unchecked: terminal write of a fixed liveness answer; there is no caller to report a failed write to
	io.WriteString(rw, "Ollama is running")
}

func (ollamaProtocol) onlyRefusal(rw http.ResponseWriter) {
	writeOllamaError(rw, http.StatusNotFound, "this address answers Ollama's API only: the /api routes, HEAD / and GET /")
}

func (ollamaProtocol) catalogPath(path string) bool { return ollamaCatalogPaths[path] }

func (ollamaProtocol) route(w *Window, method, path string) func(http.ResponseWriter, *http.Request, Bound, Grant) {
	switch {
	case method == http.MethodGet && path == "/api/tags":
		return w.ollamaTags
	case method == http.MethodPost && path == "/api/show":
		return w.ollamaShow
	case method == http.MethodGet && path == "/api/ps":
		return w.ollamaPS
	case method == http.MethodPost && path == "/api/chat":
		return w.ollamaChat
	case method == http.MethodPost && path == "/api/generate":
		return w.ollamaGenerate
	case method == http.MethodPost && path == "/api/embed" && w.embeds():
		return w.ollamaEmbed
	case method == http.MethodGet && path == "/api/version":
		return w.ollamaVersion
	}
	return nil
}

func (ollamaProtocol) routeList() string {
	return "Ollama's GET /api/tags, POST /api/show, GET /api/ps, POST /api/chat, POST /api/generate, POST /api/embed and GET /api/version"
}
