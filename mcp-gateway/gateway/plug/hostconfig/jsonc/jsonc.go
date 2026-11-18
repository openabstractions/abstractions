// Package jsonc reads and edits JSON with comments (JSONC) the way the
// jsonc-parser package 3.3.1 does with no formatting options: an edit
// replaces exact byte ranges and leaves every other byte of the document,
// its comments, order, line endings and layout, as it was.
//
// Parse accepts JSON plus // and /* */ comments, trailing commas and a
// leading byte-order mark, and refuses everything else, including text that
// is not UTF-8. jsonc-parser refuses the byte-order mark; this package keeps
// it in place and edits the document after it. Values decode
// into ordered objects so a value's JSON text equals JavaScript's
// JSON.stringify of the same document.
package jsonc

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// nodeKind is a node's JSON type.
type nodeKind int

const (
	Object nodeKind = iota
	Array
	propertyNode
	stringNode
	numberNode
	booleanNode
	nullNode
)

// A Node is one value, or one object property, with its byte range. A
// property spans its key through its value; its children are the key and
// the value.
type Node struct {
	Kind     nodeKind
	Offset   int
	Length   int
	Parent   *Node
	Children []*Node
	// Value is the decoded scalar: string, float64, bool or nil.
	Value any
}

// End is the offset after the node.
func (n *Node) End() int { return n.Offset + n.Length }

// A syntaxError says where and why a document is not JSONC.
type syntaxError struct {
	Offset int
	Reason string
}

func (e *syntaxError) Error() string { return fmt.Sprintf("%s at byte %d", e.Reason, e.Offset) }

type parser struct {
	text []byte
	pos  int
}

func (p *parser) fail(reason string) error { return &syntaxError{Offset: p.pos, Reason: reason} }

// whitespace is jsonc-parser's whitespace and its two line breaks.
func whitespace(r rune) bool {
	switch r {
	case ' ', '\t', '\v', '\f', 0xA0, 0x1680, 0x202F, 0x205F, 0x3000, '\r', '\n':
		return true
	}
	return r >= 0x2000 && r <= 0x200B
}

// jsWhitespace is what JavaScript's String.prototype.trim removes.
func jsWhitespace(r rune) bool {
	switch r {
	case ' ', '\t', '\v', '\f', 0xA0, 0x1680, 0x202F, 0x205F, 0x3000, 0xFEFF, '\r', '\n', 0x2028, 0x2029:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// skip passes whitespace and comments.
func (p *parser) skip() error {
	for p.pos < len(p.text) {
		r, size := utf8.DecodeRune(p.text[p.pos:])
		if whitespace(r) {
			p.pos += size
			continue
		}
		if r == '/' && p.pos+1 < len(p.text) && p.text[p.pos+1] == '/' {
			p.pos += 2
			for p.pos < len(p.text) {
				if c := p.text[p.pos]; c == '\r' || c == '\n' {
					break
				}
				p.pos++
			}
			continue
		}
		if r == '/' && p.pos+1 < len(p.text) && p.text[p.pos+1] == '*' {
			end := bytes.Index(p.text[p.pos+2:], []byte("*/"))
			if end < 0 {
				p.pos = len(p.text)
				return p.fail("unterminated comment")
			}
			p.pos += 2 + end + 2
			continue
		}
		return nil
	}
	return nil
}

// Parse reads a JSONC document. A document that holds anything beyond one
// value, comments, whitespace and trailing commas is refused.
func Parse(text []byte) (*Node, error) {
	root, err := parseOptional(text)
	if err == nil && root == nil {
		return nil, &syntaxError{Offset: len(text), Reason: "empty document"}
	}
	return root, err
}

// parseOptional is Parse that reads a document holding no value as nil.
func parseOptional(text []byte) (*Node, error) {
	if !utf8.Valid(text) {
		return nil, &syntaxError{Offset: bytes.IndexRune(text, utf8.RuneError), Reason: "the file is not UTF-8 text"}
	}
	p := &parser{text: text, pos: markLength(text)}
	if err := p.skip(); err != nil {
		return nil, err
	}
	if p.pos == len(text) {
		return nil, nil
	}
	root, err := p.value(nil)
	if err != nil {
		return nil, err
	}
	if err := p.skip(); err != nil {
		return nil, err
	}
	if p.pos != len(text) {
		return nil, p.fail("content after the document")
	}
	return root, nil
}

// value reads one value with its nested values. Open containers live on an
// explicit stack, so nesting depth is bounded by the document's size and
// memory alone, never by the goroutine stack.
func (p *parser) value(parent *Node) (*Node, error) {
	type open struct {
		node     *Node
		property *Node // the property this container is the value of
	}
	var stack []open
	var property *Node // a property waiting for its value
	// finish attaches a complete value to its container and reports whether
	// it was the outermost one.
	finish := func(node *Node) bool {
		if property != nil {
			property.Children = append(property.Children, node)
			property.Length = node.End() - property.Offset
			stack[len(stack)-1].node.Children = append(stack[len(stack)-1].node.Children, property)
			property = nil
			return false
		}
		if len(stack) > 0 {
			stack[len(stack)-1].node.Children = append(stack[len(stack)-1].node.Children, node)
			return false
		}
		return true
	}
	// close ends the innermost container at its closing byte.
	close := func() *Node {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		p.pos++
		top.node.Length = p.pos - top.node.Offset
		property = top.property
		return top.node
	}
	current := func() *Node {
		if property != nil {
			return property
		}
		if len(stack) > 0 {
			return stack[len(stack)-1].node
		}
		return parent
	}
	for {
		// A value is expected at p.pos.
		node, err := p.scalar(current())
		if err != nil {
			return nil, err
		}
		if node == nil {
			kind, closer := Object, byte('}')
			if p.text[p.pos] == '[' {
				kind, closer = Array, ']'
			}
			stack = append(stack, open{node: &Node{Kind: kind, Offset: p.pos, Parent: current()}, property: property})
			property = nil
			p.pos++
			if err := p.skip(); err != nil {
				return nil, err
			}
			if p.pos < len(p.text) && p.text[p.pos] == closer {
				node = close()
			}
		}
		// After a complete value, close containers or move to the next member.
		for node != nil {
			if finish(node) {
				return node, nil
			}
			node = nil
			top := stack[len(stack)-1].node
			closer := byte('}')
			if top.Kind == Array {
				closer = ']'
			}
			if err := p.skip(); err != nil {
				return nil, err
			}
			if p.pos < len(p.text) && p.text[p.pos] == closer {
				node = close()
				continue
			}
			if p.pos >= len(p.text) || p.text[p.pos] != ',' {
				return nil, p.fail("comma expected")
			}
			p.pos++
			if err := p.skip(); err != nil {
				return nil, err
			}
			if p.pos < len(p.text) && p.text[p.pos] == closer {
				node = close()
			}
		}
		// The next member of the innermost container.
		if top := stack[len(stack)-1].node; top.Kind == Object {
			if p.pos >= len(p.text) || p.text[p.pos] != '"' {
				return nil, p.fail("property name expected")
			}
			property = &Node{Kind: propertyNode, Offset: p.pos, Parent: top}
			keyStart := p.pos
			key, err := p.str()
			if err != nil {
				return nil, err
			}
			property.Children = append(property.Children, &Node{Kind: stringNode, Offset: keyStart, Length: p.pos - keyStart, Parent: property, Value: key})
			if err := p.skip(); err != nil {
				return nil, err
			}
			if p.pos >= len(p.text) || p.text[p.pos] != ':' {
				return nil, p.fail("colon expected")
			}
			p.pos++
			if err := p.skip(); err != nil {
				return nil, err
			}
		}
	}
}

// scalar reads a string, number, boolean or null at p.pos; nil with no
// error when an object or array starts there.
func (p *parser) scalar(parent *Node) (*Node, error) {
	if p.pos >= len(p.text) {
		return nil, p.fail("value expected")
	}
	start := p.pos
	switch c := p.text[p.pos]; {
	case c == '{' || c == '[':
		return nil, nil
	case c == '"':
		s, err := p.str()
		if err != nil {
			return nil, err
		}
		return &Node{Kind: stringNode, Offset: start, Length: p.pos - start, Parent: parent, Value: s}, nil
	case c == '-' || c >= '0' && c <= '9':
		f, err := p.number()
		if err != nil {
			return nil, err
		}
		return &Node{Kind: numberNode, Offset: start, Length: p.pos - start, Parent: parent, Value: f}, nil
	default:
		for word, value := range map[string]any{"true": true, "false": false, "null": nil} {
			if bytes.HasPrefix(p.text[p.pos:], []byte(word)) && !identifierByte(p.text, p.pos+len(word)) {
				p.pos += len(word)
				kind := booleanNode
				if value == nil {
					kind = nullNode
				}
				return &Node{Kind: kind, Offset: start, Length: len(word), Parent: parent, Value: value}, nil
			}
		}
		return nil, p.fail("value expected")
	}
}

func identifierByte(text []byte, at int) bool {
	if at >= len(text) {
		return false
	}
	c := text[at]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$' || c >= 0x80
}

func (p *parser) str() (string, error) {
	p.pos++
	var out strings.Builder
	for {
		if p.pos >= len(p.text) {
			return "", p.fail("unterminated string")
		}
		c := p.text[p.pos]
		switch {
		case c == '"':
			p.pos++
			return out.String(), nil
		case c == '\\':
			if p.pos+1 >= len(p.text) {
				return "", p.fail("unterminated string")
			}
			escape := p.text[p.pos+1]
			p.pos += 2
			switch escape {
			case '"', '\\', '/':
				out.WriteByte(escape)
			case 'b':
				out.WriteByte('\b')
			case 'f':
				out.WriteByte('\f')
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case 'u':
				unit, err := p.hex4()
				if err != nil {
					return "", err
				}
				if unit >= 0xD800 && unit < 0xDC00 && bytes.HasPrefix(p.text[p.pos:], []byte(`\u`)) {
					save := p.pos
					p.pos += 2
					low, err := p.hex4()
					if err == nil && low >= 0xDC00 && low < 0xE000 {
						out.WriteRune(rune((unit-0xD800)<<10 + (low - 0xDC00) + 0x10000))
						continue
					}
					p.pos = save
				}
				// A lone surrogate keeps its code unit as generalized UTF-8 so it stringifies back.
				out.WriteString(encodeUnit(unit))
			default:
				return "", p.fail("invalid escape character")
			}
		case c < 0x20:
			return "", p.fail("control character in string")
		default:
			_, size := utf8.DecodeRune(p.text[p.pos:])
			out.Write(p.text[p.pos : p.pos+size])
			p.pos += size
		}
	}
}

func encodeUnit(unit int) string {
	if unit >= 0xD800 && unit < 0xE000 {
		return string([]byte{0xED, byte(0x80 | (unit>>6)&0x3F), byte(0x80 | unit&0x3F)})
	}
	return string(rune(unit))
}

func (p *parser) hex4() (int, error) {
	if p.pos+4 > len(p.text) {
		return 0, p.fail("invalid unicode escape")
	}
	value, err := strconv.ParseUint(string(p.text[p.pos:p.pos+4]), 16, 32)
	if err != nil {
		return 0, p.fail("invalid unicode escape")
	}
	p.pos += 4
	return int(value), nil
}

func (p *parser) number() (float64, error) {
	start := p.pos
	if p.text[p.pos] == '-' {
		p.pos++
	}
	digits := func() int {
		n := 0
		for p.pos < len(p.text) && p.text[p.pos] >= '0' && p.text[p.pos] <= '9' {
			p.pos++
			n++
		}
		return n
	}
	if p.pos < len(p.text) && p.text[p.pos] == '0' {
		p.pos++
	} else if digits() == 0 {
		return 0, p.fail("invalid number")
	}
	if p.pos < len(p.text) && p.text[p.pos] == '.' {
		p.pos++
		if digits() == 0 {
			return 0, p.fail("invalid number")
		}
	}
	if p.pos < len(p.text) && (p.text[p.pos] == 'e' || p.text[p.pos] == 'E') {
		p.pos++
		if p.pos < len(p.text) && (p.text[p.pos] == '+' || p.text[p.pos] == '-') {
			p.pos++
		}
		if digits() == 0 {
			return 0, p.fail("invalid number")
		}
	}
	f, err := strconv.ParseFloat(string(p.text[start:p.pos]), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, p.fail("invalid number")
	}
	return f, nil
}

// markLength is the length of a leading byte-order mark, which a Windows
// editor may write; it stays first in the file.
func markLength(text []byte) int {
	if bytes.HasPrefix(text, []byte("\uFEFF")) {
		return 3
	}
	return 0
}

// Find follows a path of property names (string) and array indexes (int)
// from n; nil when a step is absent. A repeated property name finds its
// first occurrence, as jsonc-parser's findNodeAtLocation does.
func (n *Node) Find(path ...any) *Node {
	node := n
	for _, segment := range path {
		if node == nil {
			return nil
		}
		switch key := segment.(type) {
		case string:
			if node.Kind != Object {
				return nil
			}
			var found *Node
			for _, property := range node.Children {
				if property.Children[0].Value == key {
					found = property.Children[1]
					break
				}
			}
			node = found
		case int:
			if node.Kind != Array || key < 0 || key >= len(node.Children) {
				return nil
			}
			node = node.Children[key]
		default:
			return nil
		}
	}
	return node
}

// An Ordered object keeps JavaScript's property order: integer-like keys
// ascending, then the rest in first-insertion order; a repeated key keeps
// its first place and its last value.
type Ordered struct {
	Keys   []string
	Values map[string]any
}

// NewOrdered builds an object from alternating keys and values.
func NewOrdered(pairs ...any) *Ordered {
	o := &Ordered{Values: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

// Set adds or replaces a property.
func (o *Ordered) Set(key string, value any) {
	if _, ok := o.Values[key]; !ok {
		o.Keys = append(o.Keys, key)
	}
	o.Values[key] = value
}

// Get reads a property.
func (o *Ordered) Get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	value, ok := o.Values[key]
	return value, ok
}

// Delete removes a property.
func (o *Ordered) Delete(key string) {
	if _, ok := o.Values[key]; !ok {
		return
	}
	delete(o.Values, key)
	for i, k := range o.Keys {
		if k == key {
			o.Keys = append(o.Keys[:i], o.Keys[i+1:]...)
			return
		}
	}
}

func arrayIndex(key string) bool {
	if key == "0" {
		return true
	}
	if key == "" || key[0] == '0' || len(key) > 10 {
		return false
	}
	for _, c := range key {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(key, 10, 64)
	return err == nil && n < math.MaxUint32
}

// order is JavaScript's own-property order of the keys.
func (o *Ordered) order() []string {
	var indexes, names []string
	for _, key := range o.Keys {
		if arrayIndex(key) {
			indexes = append(indexes, key)
		} else {
			names = append(names, key)
		}
	}
	sort.Slice(indexes, func(i, j int) bool {
		a, _ := strconv.ParseUint(indexes[i], 10, 64)
		b, _ := strconv.ParseUint(indexes[j], 10, 64)
		return a < b
	})
	return append(indexes, names...)
}

// Decode turns a node into a value: *Ordered, []any, string, float64, bool or
// nil. It walks with an explicit stack, as the parser does.
func Decode(n *Node) any {
	type open struct {
		node  *Node
		value *Ordered
		items []any
		next  int
	}
	start := func(node *Node) *open {
		if node.Kind == Object {
			return &open{node: node, value: &Ordered{Values: map[string]any{}}}
		}
		return &open{node: node, items: make([]any, 0, len(node.Children))}
	}
	add := func(o *open, value any) {
		if o.value != nil {
			o.value.Set(o.node.Children[o.next-1].Children[0].Value.(string), value)
		} else {
			o.items = append(o.items, value)
		}
	}
	if n.Kind != Object && n.Kind != Array {
		return n.Value
	}
	stack := []*open{start(n)}
	for {
		top := stack[len(stack)-1]
		if top.next == len(top.node.Children) {
			stack = stack[:len(stack)-1]
			var value any = top.items
			if top.value != nil {
				value = top.value
			}
			if len(stack) == 0 {
				return value
			}
			add(stack[len(stack)-1], value)
			continue
		}
		child := top.node.Children[top.next]
		top.next++
		if top.value != nil {
			child = child.Children[1]
		}
		if child.Kind == Object || child.Kind == Array {
			stack = append(stack, start(child))
			continue
		}
		add(top, child.Value)
	}
}

// Stringify is JavaScript's JSON.stringify(value) with no indentation.
func Stringify(value any) []byte { return appendValue(nil, value, "", "") }

// Indent is JSON.stringify(value, null, indent).
func Indent(value any, indent string) []byte { return appendValue(nil, value, indent, "") }

func appendValue(out []byte, value any, indent, current string) []byte {
	type open struct {
		keys  []string
		value *Ordered
		items []any
		next  int
	}
	var stack []*open
	newline := func(depth int) {
		if indent != "" {
			out = append(append(out, '\n'), current...)
			for range depth {
				out = append(out, indent...)
			}
		}
	}
	// emit writes a scalar or an empty container, or opens a container.
	emit := func(value any) {
		switch v := value.(type) {
		case nil:
			out = append(out, "null"...)
		case bool:
			out = strconv.AppendBool(out, v)
		case float64:
			out = append(out, numberText(v)...)
		case int:
			out = strconv.AppendInt(out, int64(v), 10)
		case string:
			out = appendString(out, v)
		case []string:
			items := make([]any, len(v))
			for i, s := range v {
				items[i] = s
			}
			if len(items) == 0 {
				out = append(out, "[]"...)
				return
			}
			out = append(out, '[')
			stack = append(stack, &open{items: items})
		case []any:
			if len(v) == 0 {
				out = append(out, "[]"...)
				return
			}
			out = append(out, '[')
			stack = append(stack, &open{items: v})
		case *Ordered:
			keys := v.order()
			if len(keys) == 0 {
				out = append(out, "{}"...)
				return
			}
			out = append(out, '{')
			stack = append(stack, &open{keys: keys, value: v})
		default:
			panic(fmt.Sprintf("jsonc: cannot stringify %T", value))
		}
	}
	emit(value)
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		depth := len(stack)
		size := len(top.items)
		if top.value != nil {
			size = len(top.keys)
		}
		if top.next == size {
			stack = stack[:len(stack)-1]
			newline(depth - 1)
			if top.value != nil {
				out = append(out, '}')
			} else {
				out = append(out, ']')
			}
			continue
		}
		if top.next > 0 {
			out = append(out, ',')
		}
		newline(depth)
		var item any
		if top.value != nil {
			key := top.keys[top.next]
			out = append(appendString(out, key), ':')
			if indent != "" {
				out = append(out, ' ')
			}
			item = top.value.Values[key]
		} else {
			item = top.items[top.next]
		}
		top.next++
		emit(item)
	}
	return out
}

func numberText(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == 0 {
		return "0"
	}
	abs := math.Abs(f)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	text := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponent, _ := strings.Cut(text, "e")
	sign := exponent[0]
	exponent = strings.TrimLeft(exponent[1:], "0")
	return mantissa + "e" + string(sign) + exponent
}

func appendString(out []byte, s string) []byte {
	out = append(out, '"')
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '"':
			out = append(out, `\"`...)
		case c == '\\':
			out = append(out, `\\`...)
		case c == '\b':
			out = append(out, `\b`...)
		case c == '\f':
			out = append(out, `\f`...)
		case c == '\n':
			out = append(out, `\n`...)
		case c == '\r':
			out = append(out, `\r`...)
		case c == '\t':
			out = append(out, `\t`...)
		case c < 0x20:
			out = append(out, fmt.Sprintf(`\u%04x`, c)...)
		case c == 0xED && i+2 < len(s) && s[i+1] >= 0xA0:
			// A lone surrogate code unit (generalized UTF-8), as JSON.stringify writes it.
			unit := 0xD000 | int(s[i+1]&0x3F)<<6 | int(s[i+2]&0x3F)
			out = append(out, fmt.Sprintf(`\u%04x`, unit)...)
			i += 3
			continue
		default:
			out = append(out, c)
		}
		i++
	}
	return append(out, '"')
}

// Same is JSON.stringify(a) === JSON.stringify(b).
func Same(a, b any) bool { return bytes.Equal(Stringify(a), Stringify(b)) }

// An Edit replaces Length bytes at Offset with Content.
type Edit struct {
	Offset  int
	Length  int
	Content []byte
}

// Apply applies non-overlapping edits as jsonc-parser's applyEdits does.
func Apply(text []byte, edits []Edit) ([]byte, error) {
	sorted := append([]Edit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Offset != sorted[j].Offset {
			return sorted[i].Offset < sorted[j].Offset
		}
		return sorted[i].Length < sorted[j].Length
	})
	out := append([]byte(nil), text...)
	last := len(out)
	for i := len(sorted) - 1; i >= 0; i-- {
		e := sorted[i]
		if e.Offset < 0 || e.Offset+e.Length > last {
			return nil, errors.New("jsonc: overlapping edit")
		}
		out = append(append(append([]byte(nil), out[:e.Offset]...), e.Content...), out[e.Offset+e.Length:]...)
		last = e.Offset
	}
	return out, nil
}

// Modify is jsonc-parser's modify(text, path, value, {}): the edits that set
// the value at path, or remove it when remove is true. In a text that holds
// no value the new document goes in at its start.
func Modify(text []byte, path []any, value any, remove bool) ([]Edit, error) {
	root, err := parseOptional(text)
	if err != nil {
		return nil, err
	}
	rest := append([]any(nil), path...)
	var parent *Node
	var last any
	for len(rest) > 0 {
		last = rest[len(rest)-1]
		rest = rest[:len(rest)-1]
		parent = root.Find(rest...)
		if parent == nil && !remove {
			if key, ok := last.(string); ok {
				value = NewOrdered(key, value)
			} else {
				value = []any{value}
			}
			continue
		}
		break
	}
	if parent == nil {
		if remove {
			return nil, errors.New("jsonc: cannot delete in an empty document")
		}
		if root == nil {
			return []Edit{{Offset: markLength(text), Content: Stringify(value)}}, nil
		}
		return []Edit{{Offset: root.Offset, Length: root.Length, Content: Stringify(value)}}, nil
	}
	switch key := last.(type) {
	case string:
		if parent.Kind != Object {
			return nil, fmt.Errorf("jsonc: cannot add a property to a %v", parent.Kind)
		}
		existing := parent.Find(key)
		if existing != nil {
			if remove {
				property := existing.Parent
				index := -1
				for i, child := range parent.Children {
					if child == property {
						index = i
					}
				}
				begin, end := 0, property.End()
				if index > 0 {
					begin = parent.Children[index-1].End()
				} else {
					begin = parent.Offset + 1
					if len(parent.Children) > 1 {
						end = parent.Children[1].Offset
					}
				}
				return []Edit{{Offset: begin, Length: end - begin}}, nil
			}
			return []Edit{{Offset: existing.Offset, Length: existing.Length, Content: Stringify(value)}}, nil
		}
		if remove {
			return nil, nil
		}
		property := append(append(appendString(nil, key), ": "...), Stringify(value)...)
		if n := len(parent.Children); n > 0 {
			return []Edit{{Offset: parent.Children[n-1].End(), Content: append([]byte(","), property...)}}, nil
		}
		return []Edit{{Offset: parent.Offset + 1, Content: property}}, nil
	default:
		return nil, errors.New("jsonc: array paths are not supported")
	}
}

// TrimJS is JavaScript's String.prototype.trim.
func TrimJS(text []byte) []byte {
	return bytes.TrimFunc(text, jsWhitespace)
}
