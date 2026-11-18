package hostconfig

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// TOMLDocument is a TOML file's bytes with the place of each table and each
// key. It reads only the structure it needs: table headers, keys, strings,
// comments and bracket depth. A member path names a table's key parts and
// then the key, such as ["mcp_servers", "oa", "tool_timeout_sec"].
type TOMLDocument struct {
	raw    []byte
	tables []*tomlTable
}

type tomlTable struct {
	key   []string
	array bool
	eol   string
	// lastValueEnd is just past the last line that holds a value.
	lastValueEnd int
	keys         []tomlKey
}

// tomlKey is one key line: [start, end) spans the line through the end of
// its value, and value is the value's text without a trailing comment.
type tomlKey struct {
	key        []string
	start, end int
	// at is where value starts in the file.
	at    int
	value []byte
}

// TOML reads raw as a TOML document. Anything it does not recognise is
// ErrShape.
func TOML(raw []byte) (*TOMLDocument, error) {
	d := &TOMLDocument{raw: raw}
	current := &tomlTable{eol: "\n"}
	d.tables = append(d.tables, current)
	pos := 0
	if bytes.HasPrefix(raw, []byte("\xef\xbb\xbf")) {
		pos = 3
	}
	var multiline byte
	depth := 0
	var open *tomlKey
	for pos < len(raw) {
		lineEnd := bytes.IndexByte(raw[pos:], '\n')
		next := len(raw)
		if lineEnd < 0 {
			lineEnd = len(raw)
		} else {
			lineEnd += pos
			next = lineEnd + 1
		}
		line := raw[pos:lineEnd]
		eol := "\n"
		if bytes.HasSuffix(line, []byte("\r")) {
			line, eol = line[:len(line)-1], "\r\n"
		}
		if pos == 0 || pos == 3 && len(d.tables) == 1 {
			current.eol = eol
		}
		start := 0
		if multiline == 0 && depth == 0 {
			start = len(line) - len(bytes.TrimLeft(line, " \t"))
			if start < len(line) && line[start] == '[' {
				key, array, rest, err := tomlHeader(line[start:])
				if err != nil || !tomlBlank(rest) {
					return nil, fmt.Errorf("%w: unrecognised table header", ErrShape)
				}
				current = &tomlTable{key: key, array: array, eol: eol, lastValueEnd: next}
				d.tables = append(d.tables, current)
				pos = next
				continue
			}
			if key, at, rest, ok := tomlKeyAt(line[start:]); ok {
				rest = bytes.TrimLeft(rest, " \t")
				if len(rest) == 0 || rest[0] != '=' {
					return nil, fmt.Errorf("%w: unrecognised key", ErrShape)
				}
				valueAt := pos + start + at + (len(line[start+at:]) - len(rest)) + 1
				text := raw[valueAt:lineEnd]
				at := valueAt + len(text) - len(bytes.TrimLeft(text, " \t"))
				current.keys = append(current.keys, tomlKey{key: key, start: pos, at: at, value: tomlValue(text)})
				open = &current.keys[len(current.keys)-1]
			}
		}
		content, err := tomlScan(line[start:], &multiline, &depth)
		if err != nil {
			return nil, err
		}
		if content && multiline == 0 && depth == 0 {
			current.lastValueEnd = next
			if open != nil {
				open.end = next
				open = nil
			}
		}
		pos = next
	}
	if multiline != 0 || depth != 0 {
		return nil, fmt.Errorf("%w: unterminated value", ErrShape)
	}
	return d, nil
}

// Bytes is the document's text.
func (d *TOMLDocument) Bytes() []byte { return d.raw }

// find returns the table that holds path's key and the key's index in it,
// -1 when the table holds no such key.
func (d *TOMLDocument) find(path []string) (*tomlTable, int, error) {
	if len(path) == 0 {
		return nil, -1, fmt.Errorf("%w: empty member path", ErrShape)
	}
	var table *tomlTable
	for _, t := range d.tables {
		if !t.array && equalKeys(t.key, path[:len(path)-1]) {
			if table != nil {
				return nil, -1, fmt.Errorf("%w: table repeated", ErrShape)
			}
			table = t
		}
	}
	if table == nil {
		return nil, -1, fmt.Errorf("%w: table not found", ErrShape)
	}
	last := path[len(path)-1:]
	found := -1
	for i, k := range table.keys {
		if equalKeys(k.key, last) {
			if found >= 0 {
				return nil, -1, fmt.Errorf("%w: key repeated", ErrShape)
			}
			found = i
		}
	}
	return table, found, nil
}

// Find returns the value at path: a string, an int64, a float64, a bool, or
// the value's text for any other value, and whether it is there. A missing
// table, or a table or key the file repeats, is ErrShape.
func (d *TOMLDocument) Find(path ...string) (any, bool, error) {
	table, i, err := d.find(path)
	if err != nil || i < 0 {
		return nil, false, err
	}
	text := string(table.keys[i].value)
	if n, err := strconv.ParseInt(strings.ReplaceAll(text, "_", ""), 10, 64); err == nil {
		return n, true, nil
	}
	if f, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64); err == nil {
		return f, true, nil
	}
	if b, err := strconv.ParseBool(text); err == nil {
		return b, true, nil
	}
	if len(text) >= 2 && (text[0] == '\'' && text[len(text)-1] == '\'' || text[0] == '"' && text[len(text)-1] == '"' && !strings.Contains(text, `\`)) {
		return text[1 : len(text)-1], true, nil
	}
	return text, true, nil
}

// With returns the bytes with the key at path set to value: a string, an
// integer, a float64 or a bool. The table must exist; a new key goes after
// the table's last value.
func (d *TOMLDocument) With(path []string, value any) ([]byte, error) {
	text, err := tomlText(value)
	if err != nil {
		return nil, err
	}
	table, i, err := d.find(path)
	if err != nil {
		return nil, err
	}
	if i >= 0 {
		k := table.keys[i]
		line := bytes.TrimRight(d.raw[k.start:k.end], "\r\n")
		if k.end <= k.start || bytes.ContainsAny(line, "\n") || len(k.value) == 0 {
			return nil, fmt.Errorf("%w: the value spans lines", ErrShape)
		}
		return splice(d.raw, k.at, k.at+len(k.value), []byte(text)), nil
	}
	name := path[len(path)-1]
	if _, _, _, ok := tomlKeyAt([]byte(name)); !ok || strings.ContainsAny(name, ". \t") {
		name = strconv.Quote(name)
	}
	line := name + " = " + text + table.eol
	at := table.lastValueEnd
	if at == len(d.raw) && len(d.raw) > 0 && d.raw[len(d.raw)-1] != '\n' {
		line = table.eol + name + " = " + text
	}
	return splice(d.raw, at, at, []byte(line)), nil
}

// Without returns the bytes without the key at path and its line.
func (d *TOMLDocument) Without(path []string) ([]byte, error) {
	table, i, err := d.find(path)
	if err != nil || i < 0 {
		return d.raw, err
	}
	k := table.keys[i]
	return splice(d.raw, k.start, k.end, nil), nil
}

// WithEntry is ErrShape: the TOML reader edits no lists.
func (d *TOMLDocument) WithEntry(path []string, value any) ([]byte, error) {
	return nil, fmt.Errorf("%w: lists in TOML", ErrShape)
}

// WithoutEntry is ErrShape: the TOML reader edits no lists.
func (d *TOMLDocument) WithoutEntry(path []string, value any) ([]byte, error) {
	return nil, fmt.Errorf("%w: lists in TOML", ErrShape)
}

func tomlText(value any) (string, error) {
	switch v := value.(type) {
	case string:
		if strings.ContainsAny(v, "\"\\\n\r\t") || !utf8String(v) {
			return "", fmt.Errorf("%w: string value with escapes", ErrShape)
		}
		return `"` + v + `"`, nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(v), nil
	}
	return "", fmt.Errorf("%w: value of type %T", ErrShape, value)
}

func utf8String(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func splice(raw []byte, from, to int, text []byte) []byte {
	out := make([]byte, 0, len(raw)-(to-from)+len(text))
	return append(append(append(out, raw[:from]...), text...), raw[to:]...)
}

func equalKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// tomlScan follows strings, comments and bracket depth across one line. It
// reports whether the line holds anything other than blanks and comments.
func tomlScan(line []byte, multiline *byte, depth *int) (bool, error) {
	content := *multiline != 0 || *depth != 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		if *multiline != 0 {
			if *multiline == '"' && c == '\\' {
				i++
				continue
			}
			if c == *multiline && bytes.HasPrefix(line[i:], bytes.Repeat([]byte{c}, 3)) {
				i += 2
				for extra := 0; extra < 2 && i+1 < len(line) && line[i+1] == c; extra++ {
					i++
				}
				*multiline = 0
			}
			continue
		}
		switch c {
		case ' ', '\t':
			continue
		case '#':
			return content, nil
		}
		content = true
		switch c {
		case '"', '\'':
			if bytes.HasPrefix(line[i:], bytes.Repeat([]byte{c}, 3)) {
				*multiline = c
				i += 2
				continue
			}
			end := tomlStringEnd(line, i)
			if end < 0 {
				return false, fmt.Errorf("%w: unterminated string", ErrShape)
			}
			i = end
		case '[', '{':
			*depth++
		case ']', '}':
			*depth--
			if *depth < 0 {
				return false, fmt.Errorf("%w: unbalanced brackets", ErrShape)
			}
		}
	}
	return content, nil
}

// tomlStringEnd returns the index of the quote closing the one-line string
// that opens at start, or -1.
func tomlStringEnd(line []byte, start int) int {
	quote := line[start]
	for i := start + 1; i < len(line); i++ {
		if quote == '"' && line[i] == '\\' {
			i++
			continue
		}
		if line[i] == quote {
			return i
		}
	}
	return -1
}

// tomlKeyAt reads a dotted key of bare and quoted parts. Quoted parts with
// escapes are refused rather than decoded.
func tomlKeyAt(text []byte) ([]string, int, []byte, bool) {
	var key []string
	i := 0
	for {
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i >= len(text) {
			return nil, 0, nil, false
		}
		switch c := text[i]; {
		case c == '"' || c == '\'':
			end := tomlStringEnd(text, i)
			if end < 0 || (c == '"' && bytes.IndexByte(text[i+1:end], '\\') >= 0) {
				return nil, 0, nil, false
			}
			key = append(key, string(text[i+1:end]))
			i = end + 1
		default:
			start := i
			for i < len(text) && (text[i] == '_' || text[i] == '-' || text[i] >= '0' && text[i] <= '9' || text[i] >= 'a' && text[i] <= 'z' || text[i] >= 'A' && text[i] <= 'Z') {
				i++
			}
			if i == start {
				return nil, 0, nil, false
			}
			key = append(key, string(text[start:i]))
		}
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i < len(text) && text[i] == '.' {
			i++
			continue
		}
		return key, i, text[i:], true
	}
}

func tomlHeader(line []byte) ([]string, bool, []byte, error) {
	array := bytes.HasPrefix(line, []byte("[["))
	open := 1
	if array {
		open = 2
	}
	key, _, rest, ok := tomlKeyAt(line[open:])
	closing := []byte("]")
	if array {
		closing = []byte("]]")
	}
	if !ok || !bytes.HasPrefix(rest, closing) {
		return nil, false, nil, errors.New("header")
	}
	return key, array, rest[len(closing):], nil
}

func tomlBlank(rest []byte) bool {
	rest = bytes.TrimLeft(rest, " \t")
	return len(rest) == 0 || rest[0] == '#'
}

// tomlValue returns a one-line value without its trailing comment.
func tomlValue(rest []byte) []byte {
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '"', '\'':
			end := tomlStringEnd(rest, i)
			if end < 0 {
				return bytes.TrimSpace(rest)
			}
			i = end
		case '#':
			return bytes.TrimSpace(rest[:i])
		}
	}
	return bytes.TrimSpace(rest)
}
