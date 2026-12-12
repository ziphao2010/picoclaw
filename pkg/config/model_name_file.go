// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sipeed/picoclaw/pkg/fileutil"
)

// SetDefaultModelNameInFile rewrites only agents.defaults.model_name in the
// config file at path, leaving the rest of the file byte-for-byte untouched.
//
// This is for callers that change a single value, such as /switch model.
// SaveConfig cannot be used for that: it serializes the caller's in-memory
// snapshot over config.json and rewrites .security.yml as a whole, so edits
// made by other writers since the snapshot was loaded (web console, CLI, a
// text editor) would be silently rolled back. This function never reads or
// writes .security.yml.
//
// The target value is located with a token scan, so keys written with JSON
// escapes (e.g. "model\u005fname") are matched and unrelated model_name keys
// elsewhere in the document are ignored. If agents, agents.defaults, or
// agents.defaults.model_name is missing, the missing objects are created and
// the whole file is re-encoded; only that fallback changes formatting.
func SetDefaultModelNameInFile(path, modelName string) error {
	if strings.TrimSpace(modelName) == "" {
		return fmt.Errorf("default model name is empty")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read config file: %w", err)
	}

	updated, err := setDefaultModelNameInJSON(data, modelName)
	if err != nil {
		return err
	}
	// Guard against a malformed document that slipped through the scan, e.g.
	// trailing garbage after the replaced value.
	if !json.Valid(updated) {
		return fmt.Errorf("refusing to write invalid JSON to config file")
	}
	if bytes.Equal(data, updated) {
		return nil
	}
	if err := fileutil.WriteFileAtomic(path, updated, 0o600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

func setDefaultModelNameInJSON(data []byte, modelName string) ([]byte, error) {
	updated, found, err := replaceDefaultModelNameValue(data, modelName)
	if err != nil {
		return nil, err
	}
	if found {
		return updated, nil
	}
	return addDefaultModelName(data, modelName)
}

// jsonScanFrame tracks one open object or array during the token scan. Only
// objects on the exact agents.defaults.model_name path carry a tag, so the same
// key names nested anywhere else are never treated as the target.
type jsonScanFrame struct {
	kind       byte // '{' or '['
	tag        string
	pendingKey string
	expectKey  bool
}

const (
	jsonTagRoot     = "root"
	jsonTagAgents   = "agents"
	jsonTagDefaults = "defaults"
)

// replaceDefaultModelNameValue scans data token by token and replaces only the
// bytes of the agents.defaults.model_name value. found is false when the key
// path does not exist; a path segment that exists with a non-object type is an
// error.
func replaceDefaultModelNameValue(data []byte, modelName string) (updated []byte, found bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var stack []jsonScanFrame

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("failed to parse config file: %w", err)
		}

		if n := len(stack); n > 0 {
			top := &stack[n-1]
			if top.kind == '{' && top.expectKey {
				key, ok := tok.(string)
				if !ok {
					if delim, isDelim := tok.(json.Delim); isDelim && delim == '}' {
						stack = stack[:n-1]
						if n > 1 && stack[n-2].kind == '{' {
							stack[n-2].expectKey = true
						}
						continue
					}
					return nil, false, fmt.Errorf("malformed config file: expected an object key")
				}
				top.pendingKey = key
				top.expectKey = false
				if top.tag == jsonTagDefaults && key == "model_name" {
					updated, err := replaceCurrentValue(data, dec, modelName)
					if err != nil {
						return nil, false, err
					}
					return updated, true, nil
				}
				continue
			}
		}

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				frame := jsonScanFrame{kind: byte(delim)}
				if len(stack) == 0 {
					if delim != '{' {
						return nil, false, fmt.Errorf("config file must contain a JSON object at the top level")
					}
					frame.tag = jsonTagRoot
					frame.expectKey = true
				} else {
					parent := &stack[len(stack)-1]
					if parent.kind == '{' {
						if parent.tag == jsonTagRoot && parent.pendingKey == "agents" && delim != '{' {
							return nil, false, fmt.Errorf("agents in config file is not a JSON object")
						}
						if parent.tag == jsonTagAgents && parent.pendingKey == "defaults" && delim != '{' {
							return nil, false, fmt.Errorf("agents.defaults in config file is not a JSON object")
						}
						frame.tag = childJSONTag(parent.tag, parent.pendingKey)
						frame.expectKey = delim == '{'
					}
				}
				stack = append(stack, frame)
				continue
			case '}', ']':
				if len(stack) == 0 {
					return nil, false, fmt.Errorf("malformed config file: unexpected %q", delim)
				}
				top := stack[len(stack)-1]
				if (delim == '}') != (top.kind == '{') {
					return nil, false, fmt.Errorf("malformed config file: unexpected %q", delim)
				}
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
					stack[len(stack)-1].expectKey = true
				}
				continue
			}
		}

		if len(stack) == 0 {
			return nil, false, fmt.Errorf("config file must contain a JSON object at the top level")
		}
		top := &stack[len(stack)-1]
		if top.kind == '{' {
			if top.tag == jsonTagRoot && top.pendingKey == "agents" {
				return nil, false, fmt.Errorf("agents in config file is not a JSON object")
			}
			if top.tag == jsonTagAgents && top.pendingKey == "defaults" {
				return nil, false, fmt.Errorf("agents.defaults in config file is not a JSON object")
			}
			top.expectKey = true
		}
	}
}

// childJSONTag returns the scan tag for a value nested under parentTag/key.
// Everything outside the exact root.agents.defaults path stays untagged.
func childJSONTag(parentTag, key string) string {
	switch parentTag {
	case jsonTagRoot:
		if key == "agents" {
			return jsonTagAgents
		}
	case jsonTagAgents:
		if key == "defaults" {
			return jsonTagDefaults
		}
	}
	return ""
}

// replaceCurrentValue replaces the value token that follows the just-read key
// token. The decoder has already consumed the key, so its InputOffset marks the
// end of the key; the value span is derived from the decoded token stream.
func replaceCurrentValue(data []byte, dec *json.Decoder, modelName string) ([]byte, error) {
	pos := skipJSONWhitespace(data, dec.InputOffset())
	if pos >= int64(len(data)) || data[pos] != ':' {
		return nil, fmt.Errorf("malformed config file: expected ':' after agents.defaults.model_name")
	}
	valueStart := skipJSONWhitespace(data, pos+1)

	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("failed to parse agents.defaults.model_name: %w", err)
	}
	switch tok.(type) {
	case string, nil:
	default:
		return nil, fmt.Errorf("agents.defaults.model_name must be a string or null in config file")
	}
	valueEnd := dec.InputOffset()

	replacement, err := json.Marshal(modelName)
	if err != nil {
		return nil, fmt.Errorf("failed to encode default model name: %w", err)
	}

	updated := make([]byte, 0, len(data)-int(valueEnd-valueStart)+len(replacement))
	updated = append(updated, data[:valueStart]...)
	updated = append(updated, replacement...)
	updated = append(updated, data[valueEnd:]...)
	return updated, nil
}

func skipJSONWhitespace(data []byte, offset int64) int64 {
	for offset < int64(len(data)) {
		switch data[offset] {
		case ' ', '\t', '\n', '\r':
			offset++
		default:
			return offset
		}
	}
	return offset
}

// addDefaultModelName is the fallback for documents without the full key path:
// decode into a generic map (UseNumber keeps integers beyond 2^53 exact), create
// the missing objects, and re-encode the whole document.
func addDefaultModelName(data []byte, modelName string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("config file must contain a JSON object at the top level")
	}

	agents, err := requireJSONObject(obj, "agents")
	if err != nil {
		return nil, err
	}
	defaults, err := requireJSONObject(agents, "defaults")
	if err != nil {
		return nil, err
	}
	defaults["model_name"] = modelName

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(obj); err != nil {
		return nil, fmt.Errorf("failed to encode config file: %w", err)
	}
	return buf.Bytes(), nil
}

// requireJSONObject returns parent[key], creating an empty object when the key
// is absent. A present value of another type is an error.
func requireJSONObject(parent map[string]any, key string) (map[string]any, error) {
	value, ok := parent[key]
	if !ok {
		child := map[string]any{}
		parent[key] = child
		return child, nil
	}
	child, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s in config file is not a JSON object", key)
	}
	return child, nil
}
