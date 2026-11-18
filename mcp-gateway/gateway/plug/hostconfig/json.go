package hostconfig

import (
	"bytes"
	"fmt"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/hostconfig/jsonc"
)

// JSONDocument is a JSON file's bytes, with comments and trailing commas
// allowed. An edit replaces exact byte ranges; what it adds is compact plain
// JSON. A missing or blank file is an empty object.
type JSONDocument struct {
	raw  []byte
	root *jsonc.Node
}

// JSON reads raw as one JSON object. Text that is not JSON with comments,
// or whose top value is not an object, is ErrShape.
func JSON(raw []byte) (*JSONDocument, error) {
	d := &JSONDocument{raw: raw}
	if len(bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\uFEFF")))) == 0 {
		return d, nil
	}
	root, err := jsonc.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrShape, err)
	}
	if root.Kind != jsonc.Object {
		return nil, fmt.Errorf("%w: the top value is not an object", ErrShape)
	}
	d.root = root
	return d, nil
}

// Bytes is the document's text.
func (d *JSONDocument) Bytes() []byte { return d.raw }

func steps(path []string) []any {
	out := make([]any, len(path))
	for i, p := range path {
		out[i] = p
	}
	return out
}

// node returns the value at path, nil when a step is missing. A step that
// an object holds more than once is ErrShape: the host reads the last one.
func (d *JSONDocument) node(path []string) (*jsonc.Node, error) {
	n := d.root
	for i, step := range path {
		if n == nil || n.Kind != jsonc.Object {
			return nil, nil
		}
		var found *jsonc.Node
		for _, property := range n.Children {
			if property.Children[0].Value == step {
				if found != nil {
					return nil, fmt.Errorf("%w: %v is repeated; the host reads the last one", ErrShape, path[:i+1])
				}
				found = property.Children[1]
			}
		}
		n = found
	}
	return n, nil
}

// Find returns the value at path: *jsonc.Ordered, []any, string, float64,
// bool or nil, and whether it is there. A step an object holds twice is
// ErrShape.
func (d *JSONDocument) Find(path ...string) (any, bool, error) {
	n, err := d.node(path)
	if n == nil || err != nil {
		return nil, false, err
	}
	return jsonc.Decode(n), true, nil
}

// With returns the bytes with the member at path set to value, creating the
// objects on the way that are missing. A new member is written compact,
// after the object's last member. A step through a value that is not an
// object is ErrShape.
func (d *JSONDocument) With(path []string, value any) ([]byte, error) {
	if len(path) == 0 {
		return nil, fmt.Errorf("%w: empty member path", ErrShape)
	}
	if d.root == nil {
		text := append(append([]byte{}, d.raw...), jsonc.Stringify(nest(path, value))...)
		return append(text, '\n'), nil
	}
	if _, err := d.node(path); err != nil {
		return nil, err
	}
	parent := d.root
	for i, step := range path {
		if parent.Kind != jsonc.Object {
			return nil, fmt.Errorf("%w: %v is not an object", ErrShape, path[:i])
		}
		n := parent.Find(step)
		if n == nil {
			member := append(append(jsonc.Stringify(step), ':'), jsonc.Stringify(nest(path[i+1:], value))...)
			if k := len(parent.Children); k > 0 {
				end := parent.Children[k-1].End()
				return splice(d.raw, end, end, append([]byte(","), member...)), nil
			}
			return splice(d.raw, parent.Offset+1, parent.Offset+1, member), nil
		}
		if i == len(path)-1 {
			return splice(d.raw, n.Offset, n.End(), jsonc.Stringify(value)), nil
		}
		parent = n
	}
	return d.raw, nil
}

// nest wraps value in one object per step of path.
func nest(path []string, value any) any {
	for i := len(path) - 1; i >= 0; i-- {
		value = jsonc.NewOrdered(path[i], value)
	}
	return value
}

// Without returns the bytes without the member at path and one comma next
// to it: the comma before it, or for a first member the comma after it. A
// missing member leaves the bytes as they are.
func (d *JSONDocument) Without(path []string) ([]byte, error) {
	n, err := d.node(path)
	if err != nil || n == nil {
		return d.raw, err
	}
	property := n.Parent
	siblings := property.Parent.Children
	i := 0
	for siblings[i] != property {
		i++
	}
	return d.cut(siblings, i), nil
}

// cut returns the bytes without item i of a container's items and one
// comma next to it.
func (d *JSONDocument) cut(items []*jsonc.Node, i int) []byte {
	if i > 0 {
		return splice(d.raw, items[i-1].End(), items[i].End(), nil)
	}
	end := items[0].End()
	after := end
	for after < len(d.raw) && (d.raw[after] == ' ' || d.raw[after] == '\t' || d.raw[after] == '\r' || d.raw[after] == '\n') {
		after++
	}
	if after < len(d.raw) && d.raw[after] == ',' {
		end = after + 1
	} else if len(items) > 1 {
		end = items[1].Offset
	}
	return splice(d.raw, items[0].Offset, end, nil)
}

// list returns the list at path, nil when it is missing, and ErrShape when
// the value there is not a list.
func (d *JSONDocument) list(path []string) (*jsonc.Node, error) {
	n, err := d.node(path)
	if err != nil {
		return nil, err
	}
	if n != nil && n.Kind != jsonc.Array {
		return nil, fmt.Errorf("%w: %v is not a list", ErrShape, path)
	}
	return n, nil
}

// WithEntry returns the bytes with value added at the end of the list at
// path, creating the list and the objects on the way that are missing.
func (d *JSONDocument) WithEntry(path []string, value any) ([]byte, error) {
	n, err := d.list(path)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return d.With(path, []any{value})
	}
	text := jsonc.Stringify(value)
	if len(n.Children) == 0 {
		return splice(d.raw, n.Offset+1, n.Offset+1, text), nil
	}
	end := n.Children[len(n.Children)-1].End()
	return splice(d.raw, end, end, append([]byte(","), text...)), nil
}

// WithoutEntry returns the bytes without the first entry of the list at
// path that equals value, and one comma next to it; a first entry goes up
// to the next entry. A missing entry leaves
// the bytes as they are.
func (d *JSONDocument) WithoutEntry(path []string, value any) ([]byte, error) {
	n, err := d.list(path)
	if err != nil || n == nil {
		return d.raw, err
	}
	for i, child := range n.Children {
		if !jsonc.Same(jsonc.Decode(child), value) {
			continue
		}
		if e := n.Children; i == 0 && len(e) > 1 {
			// A first entry goes up to the next one, which takes its place.
			return splice(d.raw, e[0].Offset, e[1].Offset, nil), nil
		}
		return d.cut(n.Children, i), nil
	}
	return d.raw, nil
}
