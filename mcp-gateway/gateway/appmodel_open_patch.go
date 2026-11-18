package gateway

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
)

// applyJSONPatch applies an RFC 6902 JSON Patch to doc, a decoded JSON
// value, and returns the patched value. doc is copied first: a patch that
// fails leaves it as it was. The open follow applies an app_changes batch
// to the startup projection with it (FAC-M6).
func applyJSONPatch(doc any, raw []byte) (any, error) {
	var ops []struct {
		Op    string           `json:"op"`
		Path  *string          `json:"path"`
		From  *string          `json:"from"`
		Value *json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(raw, &ops); err != nil {
		return nil, err
	}
	doc = jsonCopy(doc)
	for _, op := range ops {
		if op.Path == nil {
			return nil, errors.New("patch: no path")
		}
		path, err := jsonPointer(*op.Path)
		if err != nil {
			return nil, err
		}
		var value any
		if op.Value != nil {
			if err := json.Unmarshal(*op.Value, &value); err != nil {
				return nil, err
			}
		}
		switch op.Op {
		case "add", "replace":
			if op.Value == nil {
				return nil, errors.New("patch: no value")
			}
			if op.Op == "replace" {
				if doc, _, err = jsonRemove(doc, path); err != nil {
					return nil, err
				}
			}
			doc, err = jsonAdd(doc, path, value)
		case "remove":
			doc, _, err = jsonRemove(doc, path)
		case "move", "copy":
			if op.From == nil {
				return nil, errors.New("patch: no from")
			}
			from, ferr := jsonPointer(*op.From)
			if ferr != nil {
				return nil, ferr
			}
			var moved any
			if op.Op == "move" {
				doc, moved, err = jsonRemove(doc, from)
			} else {
				moved, err = jsonGet(doc, from)
				moved = jsonCopy(moved)
			}
			if err == nil {
				doc, err = jsonAdd(doc, path, moved)
			}
		case "test":
			var found any
			if found, err = jsonGet(doc, path); err == nil && !reflect.DeepEqual(found, value) {
				err = errors.New("patch: test failed")
			}
		default:
			err = errors.New("patch: unknown op " + op.Op)
		}
		if err != nil {
			return nil, err
		}
	}
	return doc, nil
}

// jsonPointer splits an RFC 6901 pointer into its unescaped tokens.
func jsonPointer(pointer string) ([]string, error) {
	if pointer == "" {
		return nil, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, errors.New("patch: pointer " + pointer)
	}
	tokens := strings.Split(pointer[1:], "/")
	for i, token := range tokens {
		tokens[i] = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
	}
	return tokens, nil
}

func jsonCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = jsonCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = jsonCopy(e)
		}
		return out
	}
	return v
}

func jsonIndex(token string, length int, appending bool) (int, error) {
	if appending && token == "-" {
		return length, nil
	}
	i, err := strconv.Atoi(token)
	limit := length - 1
	if appending {
		limit = length
	}
	if err != nil || i < 0 || i > limit || (len(token) > 1 && token[0] == '0') {
		return 0, errors.New("patch: index " + token)
	}
	return i, nil
}

func jsonGet(doc any, path []string) (any, error) {
	for _, token := range path {
		switch t := doc.(type) {
		case map[string]any:
			v, ok := t[token]
			if !ok {
				return nil, errors.New("patch: no member " + token)
			}
			doc = v
		case []any:
			i, err := jsonIndex(token, len(t), false)
			if err != nil {
				return nil, err
			}
			doc = t[i]
		default:
			return nil, errors.New("patch: path through a scalar")
		}
	}
	return doc, nil
}

// jsonAdd adds value at path and returns the new document.
func jsonAdd(doc any, path []string, value any) (any, error) {
	if len(path) == 0 {
		return value, nil
	}
	parent, err := jsonGet(doc, path[:len(path)-1])
	if err != nil {
		return nil, err
	}
	last := path[len(path)-1]
	switch t := parent.(type) {
	case map[string]any:
		t[last] = value
		return doc, nil
	case []any:
		i, err := jsonIndex(last, len(t), true)
		if err != nil {
			return nil, err
		}
		grown := append(t[:i:i], append([]any{value}, t[i:]...)...)
		return jsonSet(doc, path[:len(path)-1], grown)
	}
	return nil, errors.New("patch: add into a scalar")
}

// jsonRemove removes the value at path and returns the new document and the
// removed value.
func jsonRemove(doc any, path []string) (any, any, error) {
	if len(path) == 0 {
		return nil, doc, nil
	}
	parent, err := jsonGet(doc, path[:len(path)-1])
	if err != nil {
		return nil, nil, err
	}
	last := path[len(path)-1]
	switch t := parent.(type) {
	case map[string]any:
		v, ok := t[last]
		if !ok {
			return nil, nil, errors.New("patch: no member " + last)
		}
		delete(t, last)
		return doc, v, nil
	case []any:
		i, err := jsonIndex(last, len(t), false)
		if err != nil {
			return nil, nil, err
		}
		v := t[i]
		shrunk := append(t[:i:i], t[i+1:]...)
		doc, err = jsonSet(doc, path[:len(path)-1], shrunk)
		return doc, v, err
	}
	return nil, nil, errors.New("patch: remove from a scalar")
}

// jsonSet puts value in place of the value at path and returns the new
// document.
func jsonSet(doc any, path []string, value any) (any, error) {
	if len(path) == 0 {
		return value, nil
	}
	parent, err := jsonGet(doc, path[:len(path)-1])
	if err != nil {
		return nil, err
	}
	last := path[len(path)-1]
	switch t := parent.(type) {
	case map[string]any:
		t[last] = value
		return doc, nil
	case []any:
		i, err := jsonIndex(last, len(t), false)
		if err != nil {
			return nil, err
		}
		t[i] = value
		return doc, nil
	}
	return nil, errors.New("patch: set into a scalar")
}
