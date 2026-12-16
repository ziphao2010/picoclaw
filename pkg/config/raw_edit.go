// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sipeed/picoclaw/pkg/fileutil"
)

// This file is the single-key editing base for the chat /config command. It
// deliberately does not call SaveConfig: SaveConfig serializes a whole in-memory
// snapshot over config.json and rewrites .security.yml, so edits made by other
// writers since the snapshot was loaded would be rolled back. Like
// SetDefaultModelNameInFile, the functions here locate one JSON value by token
// scan, replace only that byte range, and leave every other byte untouched.
//
// The one exception is path creation: when a path does not exist yet, the whole
// document is decoded (with UseNumber to keep 64-bit integers exact), the missing
// objects/array elements are created, and the document is re-encoded. Only that
// fallback can change formatting.

// configPathSegment is one step of a config path: an object key or an array
// index. Object keys are case-sensitive and are not trimmed.
type configPathSegment struct {
	key     string
	index   int
	isIndex bool
}

// parseConfigPath parses "a.b[1].c" style paths. Array indices must be
// non-negative decimal integers; empty segments and unclosed brackets are
// rejected.
func parseConfigPath(keyPath string) ([]configPathSegment, error) {
	if strings.TrimSpace(keyPath) == "" {
		return nil, fmt.Errorf("配置路径不能为空")
	}

	segments := make([]configPathSegment, 0, 4)
	i := 0

	// The first segment must be an object key: config.json always has an
	// object at the top level, so a leading index can never resolve.
	start := i
	for i < len(keyPath) && keyPath[i] != '.' && keyPath[i] != '[' && keyPath[i] != ']' {
		i++
	}
	if i == start {
		return nil, fmt.Errorf("配置路径格式错误：%q 必须以对象键开头", keyPath)
	}
	segments = append(segments, configPathSegment{key: keyPath[start:i]})

	for i < len(keyPath) {
		switch keyPath[i] {
		case '.':
			i++
			start = i
			for i < len(keyPath) && keyPath[i] != '.' && keyPath[i] != '[' && keyPath[i] != ']' {
				i++
			}
			if i == start {
				return nil, fmt.Errorf("配置路径格式错误：%q 包含空的对象键", keyPath)
			}
			segments = append(segments, configPathSegment{key: keyPath[start:i]})
		case '[':
			i++
			start = i
			for i < len(keyPath) && keyPath[i] != ']' {
				i++
			}
			if i >= len(keyPath) {
				return nil, fmt.Errorf("配置路径格式错误：%q 的数组下标未闭合", keyPath)
			}
			digits := keyPath[start:i]
			if digits == "" {
				return nil, fmt.Errorf("配置路径格式错误：%q 的数组下标为空", keyPath)
			}
			for _, c := range digits {
				if c < '0' || c > '9' {
					return nil, fmt.Errorf("配置路径格式错误：%q 的数组下标必须是非负整数", keyPath)
				}
			}
			index, err := strconv.Atoi(digits)
			if err != nil {
				return nil, fmt.Errorf("配置路径格式错误：%q 的数组下标超出范围", keyPath)
			}
			segments = append(segments, configPathSegment{index: index, isIndex: true})
			i++ // consume ']'
		default:
			return nil, fmt.Errorf("配置路径格式错误：%q 在 %q 处无法解析", keyPath, keyPath[i:])
		}
	}

	return segments, nil
}

// jsonNode is a JSON value with its exact byte span. Spans let the editor
// replace or delete only the target bytes. Parsing validates the whole document
// first, so malformed input never produces a usable tree.
type jsonNode struct {
	kind byte // 'o' object, 'a' array, 's' string, 'n' number, 'b' bool, 'z' null
	// start and end are the value byte span, excluding leading whitespace.
	start int64
	end   int64

	members []jsonMember // kind == 'o'
	elems   []*jsonNode  // kind == 'a'
}

type jsonMember struct {
	key      string
	keyStart int64 // start of the key token, excluding the preceding comma
	value    *jsonNode
}

// jsonPathHit describes a resolved path. parent and the matching index are
// needed to compute a clean deletion range; they are nil/-1 for the root.
type jsonPathHit struct {
	node        *jsonNode
	parent      *jsonNode
	memberIndex int
	elemIndex   int
}

func parseJSONTree(data []byte) (*jsonNode, error) {
	if !json.Valid(data) {
		return nil, fmt.Errorf("配置文件不是合法的 JSON")
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	node, err := parseJSONNode(data, dec, skipJSONWhitespace(data, 0))
	if err != nil {
		return nil, fmt.Errorf("解析配置文件失败：%w", err)
	}
	return node, nil
}

func parseJSONNode(data []byte, dec *json.Decoder, start int64) (*jsonNode, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}

	switch value := tok.(type) {
	case json.Delim:
		switch value {
		case '{':
			node := &jsonNode{kind: 'o', start: start}
			for {
				memberStart := nextJSONMemberStart(data, dec.InputOffset())
				if memberStart >= int64(len(data)) {
					return nil, io.ErrUnexpectedEOF
				}
				if data[memberStart] == '}' {
					if _, err := dec.Token(); err != nil {
						return nil, err
					}
					node.end = dec.InputOffset()
					return node, nil
				}

				keyToken, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, fmt.Errorf("expected an object key")
				}
				colon := skipJSONWhitespace(data, dec.InputOffset())
				if colon >= int64(len(data)) || data[colon] != ':' {
					return nil, fmt.Errorf("expected ':' after %q", key)
				}
				valueStart := skipJSONWhitespace(data, colon+1)
				child, err := parseJSONNode(data, dec, valueStart)
				if err != nil {
					return nil, err
				}
				node.members = append(node.members, jsonMember{
					key:      key,
					keyStart: memberStart,
					value:    child,
				})
			}
		case '[':
			node := &jsonNode{kind: 'a', start: start}
			for {
				elemStart := nextJSONArrayElementStart(data, dec.InputOffset())
				if elemStart >= int64(len(data)) {
					return nil, io.ErrUnexpectedEOF
				}
				if data[elemStart] == ']' {
					if _, err := dec.Token(); err != nil {
						return nil, err
					}
					node.end = dec.InputOffset()
					return node, nil
				}

				child, err := parseJSONNode(data, dec, elemStart)
				if err != nil {
					return nil, err
				}
				node.elems = append(node.elems, child)
			}
		}
	case string:
		return &jsonNode{kind: 's', start: start, end: dec.InputOffset()}, nil
	case json.Number:
		return &jsonNode{kind: 'n', start: start, end: dec.InputOffset()}, nil
	case bool:
		return &jsonNode{kind: 'b', start: start, end: dec.InputOffset()}, nil
	case nil:
		return &jsonNode{kind: 'z', start: start, end: dec.InputOffset()}, nil
	}

	return nil, fmt.Errorf("unsupported JSON token %v", tok)
}

// nextJSONMemberStart skips whitespace and the comma that may separate the
// previous member from the next one. The decoder consumes the comma itself;
// this scan is only used to find the start byte of the next member.
func nextJSONMemberStart(data []byte, offset int64) int64 {
	pos := skipJSONWhitespace(data, offset)
	if pos < int64(len(data)) && data[pos] == ',' {
		pos = skipJSONWhitespace(data, pos+1)
	}
	return pos
}

func nextJSONArrayElementStart(data []byte, offset int64) int64 {
	pos := skipJSONWhitespace(data, offset)
	if pos < int64(len(data)) && data[pos] == ',' {
		pos = skipJSONWhitespace(data, pos+1)
	}
	return pos
}

func findJSONPath(root *jsonNode, segments []configPathSegment) (*jsonPathHit, bool) {
	current := root
	var parent *jsonNode
	memberIndex, elemIndex := -1, -1

	for _, segment := range segments {
		parent = current
		memberIndex, elemIndex = -1, -1

		if segment.isIndex {
			if current.kind != 'a' || segment.index >= len(current.elems) {
				return nil, false
			}
			elemIndex = segment.index
			current = current.elems[segment.index]
			continue
		}

		if current.kind != 'o' {
			return nil, false
		}
		found := -1
		for i := range current.members {
			if current.members[i].key == segment.key {
				found = i
				break
			}
		}
		if found < 0 {
			return nil, false
		}
		memberIndex = found
		current = current.members[found].value
	}

	return &jsonPathHit{
		node:        current,
		parent:      parent,
		memberIndex: memberIndex,
		elemIndex:   elemIndex,
	}, true
}

// GetValueFromFile reads one value from config.json. A missing path (or a path
// that runs through a scalar/out-of-range index) returns found=false, not an
// error. Numbers are returned as json.Number so large integers stay exact.
func GetValueFromFile(configPath, keyPath string) (value any, found bool, err error) {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return nil, false, err
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, false, fmt.Errorf("读取配置文件失败：%w", err)
	}
	root, err := parseJSONTree(data)
	if err != nil {
		return nil, false, err
	}
	if root.kind != 'o' {
		return nil, false, fmt.Errorf("配置文件顶层必须是 JSON 对象")
	}

	hit, ok := findJSONPath(root, segments)
	if !ok {
		return nil, false, nil
	}

	dec := json.NewDecoder(bytes.NewReader(data[hit.node.start:hit.node.end]))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, false, fmt.Errorf("读取 %s 失败：%w", keyPath, err)
	}
	return value, true, nil
}

// SetValueInFile rewrites only the byte span of keyPath in config.json. Missing
// objects/array elements are created through a full re-encode fallback. The
// edited document is validated with the real loader before anything is written;
// on failure the original file (and its mtime) is untouched.
func SetValueInFile(configPath, keyPath string, value any) error {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return err
	}

	encoded, err := marshalConfigValue(value)
	if err != nil {
		return fmt.Errorf("值无法编码为 JSON：%w", err)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%w", err)
	}
	root, err := parseJSONTree(data)
	if err != nil {
		return err
	}
	if root.kind != 'o' {
		return fmt.Errorf("配置文件顶层必须是 JSON 对象")
	}

	var updated []byte
	if hit, found := findJSONPath(root, segments); found {
		if kindErr := checkConfigValueKind(keyPath, hit.node, encoded); kindErr != nil {
			return kindErr
		}
		updated = make([]byte, 0, len(data)-int(hit.node.end-hit.node.start)+len(encoded))
		updated = append(updated, data[:hit.node.start]...)
		updated = append(updated, encoded...)
		updated = append(updated, data[hit.node.end:]...)
	} else {
		updated, err = setJSONPathFallback(data, segments, value)
		if err != nil {
			return err
		}
	}

	if !json.Valid(updated) {
		return fmt.Errorf("拒绝写入非法 JSON 到配置文件")
	}
	if bytes.Equal(data, updated) {
		return nil
	}
	if err := validateConfigContent(configPath, updated); err != nil {
		return err
	}
	if err := backupConfigEditFile(configPath); err != nil {
		return err
	}
	if err := fileutil.WriteFileAtomic(configPath, updated, 0o600); err != nil {
		return fmt.Errorf("写入配置文件失败：%w", err)
	}
	return nil
}

// UnsetValueInFile removes an optional object key or array element. Removing an
// array element closes the gap (later elements shift left). A missing path is an
// error so the chat command can tell the user instead of silently succeeding.
func UnsetValueInFile(configPath, keyPath string) error {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return err
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%w", err)
	}
	root, err := parseJSONTree(data)
	if err != nil {
		return err
	}
	if root.kind != 'o' {
		return fmt.Errorf("配置文件顶层必须是 JSON 对象")
	}

	hit, found := findJSONPath(root, segments)
	if !found {
		return fmt.Errorf("路径不存在：%s", keyPath)
	}
	start, end, err := deletionRange(hit, keyPath)
	if err != nil {
		return err
	}

	updated := make([]byte, 0, len(data)-int(end-start))
	updated = append(updated, data[:start]...)
	updated = append(updated, data[end:]...)
	if !json.Valid(updated) {
		return fmt.Errorf("拒绝写入非法 JSON 到配置文件")
	}
	if err := validateConfigContent(configPath, updated); err != nil {
		return err
	}
	if err := backupConfigEditFile(configPath); err != nil {
		return err
	}
	if err := fileutil.WriteFileAtomic(configPath, updated, 0o600); err != nil {
		return fmt.Errorf("写入配置文件失败：%w", err)
	}
	return nil
}

// ValidateConfigFiles validates configPath together with its sibling
// .security.yml by copying both into a temporary directory and running the real
// LoadConfig there. LoadConfig applies the strict unknown-field diagnostics and
// ValidateModelList, which is exactly the check an edit must pass. The temporary
// directory is always removed; the originals are never touched.
func ValidateConfigFiles(configPath string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%w", err)
	}
	return validateConfigContent(configPath, data)
}

// validateConfigContent is ValidateConfigFiles for content that has not been
// written yet (SetValueInFile/UnsetValueInFile validate the edited bytes).
func validateConfigContent(configPath string, data []byte) (err error) {
	tmpDir, err := os.MkdirTemp("", "picoclaw-config-validate-")
	if err != nil {
		return fmt.Errorf("校验失败：%w", err)
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
	}()
	// LoadConfig rebinds the package-wide credential resolver to the directory it
	// reads. Point it back at the real config directory so validation does not
	// change how relative file:// secrets resolve afterwards.
	defer updateResolver(filepath.Dir(configPath))

	tmpConfig := filepath.Join(tmpDir, "config.json")
	if writeErr := os.WriteFile(tmpConfig, data, 0o600); writeErr != nil {
		return fmt.Errorf("校验失败：%w", writeErr)
	}

	secData, readErr := os.ReadFile(securityPath(configPath))
	switch {
	case readErr == nil:
		if writeErr := os.WriteFile(
			filepath.Join(tmpDir, SecurityConfigFile),
			secData,
			0o600,
		); writeErr != nil {
			return fmt.Errorf("校验失败：%w", writeErr)
		}
	case os.IsNotExist(readErr):
		// No secrets configured; LoadConfig handles an absent .security.yml.
	default:
		return fmt.Errorf("校验失败：读取密钥文件失败：%w", readErr)
	}

	// A hand-edited file can contain a null model_list entry; the loader's
	// ValidateModelList would dereference it. Convert that panic into a normal
	// validation error instead of taking the whole chat command down.
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("校验失败：配置加载时发生内部错误：%v", recovered)
		}
	}()

	if _, loadErr := LoadConfig(tmpConfig); loadErr != nil {
		return fmt.Errorf("校验失败：%w", loadErr)
	}
	return nil
}

// backupConfigEditFile keeps only the most recent pre-edit content at
// <configPath>.bak, overwriting the previous backup.
func backupConfigEditFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("备份配置文件失败：%w", err)
	}
	if err := fileutil.WriteFileAtomic(path+".bak", data, 0o600); err != nil {
		return fmt.Errorf("备份配置文件失败：%w", err)
	}
	return nil
}

func marshalConfigValue(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

type configValueKind byte

const (
	configValueNull configValueKind = iota
	configValueBool
	configValueString
	configValueNumber
	configValueObject
	configValueArray
	configValueOther
)

// jsonValueKindFromEncoded classifies a marshaled value, which guarantees the
// check matches the bytes that will actually be written (rather than the Go
// type, e.g. []byte marshals as a string, not an array).
func jsonValueKindFromEncoded(encoded []byte) configValueKind {
	trimmed := bytes.TrimSpace(encoded)
	if len(trimmed) == 0 {
		return configValueOther
	}
	switch trimmed[0] {
	case '{':
		return configValueObject
	case '[':
		return configValueArray
	case '"':
		return configValueString
	case 't', 'f':
		return configValueBool
	case 'n':
		return configValueNull
	}
	if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
		return configValueNumber
	}
	return configValueOther
}

func jsonNodeKind(node *jsonNode) configValueKind {
	switch node.kind {
	case 'o':
		return configValueObject
	case 'a':
		return configValueArray
	case 's':
		return configValueString
	case 'n':
		return configValueNumber
	case 'b':
		return configValueBool
	case 'z':
		return configValueNull
	default:
		return configValueOther
	}
}

func configValueKindLabel(kind configValueKind) string {
	switch kind {
	case configValueBool:
		return "布尔值"
	case configValueString:
		return "字符串"
	case configValueNumber:
		return "数字"
	case configValueObject:
		return "对象"
	case configValueArray:
		return "数组"
	default:
		return "可 JSON 编码的值"
	}
}

// checkConfigValueKind catches obvious mistyped edits before the loader sees
// them, producing a chat-friendly message. null always passes because it is how
// optional values are cleared.
func checkConfigValueKind(keyPath string, node *jsonNode, encoded []byte) error {
	existing := jsonNodeKind(node)
	incoming := jsonValueKindFromEncoded(encoded)
	if existing == configValueNull || incoming == configValueNull || incoming == configValueOther {
		return nil
	}
	if existing != incoming {
		return fmt.Errorf("值类型不匹配：%s 需要%s", keyPath, configValueKindLabel(existing))
	}
	return nil
}

func deletionRange(hit *jsonPathHit, keyPath string) (start, end int64, err error) {
	if hit.parent == nil {
		return 0, 0, fmt.Errorf("不能删除配置根对象：%s", keyPath)
	}

	switch hit.parent.kind {
	case 'o':
		members := hit.parent.members
		index := hit.memberIndex
		if index < 0 || index >= len(members) {
			return 0, 0, fmt.Errorf("路径不存在：%s", keyPath)
		}
		switch {
		case len(members) == 1:
			// Sole member: leave the surrounding braces/whitespace alone.
			return members[0].keyStart, members[0].value.end, nil
		case index == 0:
			// First of several: remove through the comma before the next key.
			return members[0].keyStart, members[1].keyStart, nil
		default:
			// Otherwise remove the comma after the previous value through this
			// member's value, keeping the comma that precedes the next member.
			return members[index-1].value.end, members[index].value.end, nil
		}
	case 'a':
		elems := hit.parent.elems
		index := hit.elemIndex
		if index < 0 || index >= len(elems) {
			return 0, 0, fmt.Errorf("路径不存在：%s", keyPath)
		}
		switch {
		case len(elems) == 1:
			return elems[0].start, elems[0].end, nil
		case index == 0:
			return elems[0].start, elems[1].start, nil
		default:
			return elems[index-1].end, elems[index].end, nil
		}
	}

	return 0, 0, fmt.Errorf("无法从该位置删除：%s", keyPath)
}

// setJSONPathFallback creates a missing path. It decodes the whole document
// with UseNumber so large integers survive, then re-encodes it with two-space
// indentation. Array gaps are filled with empty objects rather than nulls so a
// later validation failure is a normal error, not a nil dereference.
func setJSONPathFallback(data []byte, segments []configPathSegment, value any) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("解析配置文件失败：%w", err)
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("配置文件顶层必须是 JSON 对象")
	}

	updatedRoot, err := setJSONPathValue(obj, segments, value, "")
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(updatedRoot); err != nil {
		return nil, fmt.Errorf("编码配置文件失败：%w", err)
	}
	return buf.Bytes(), nil
}

func setJSONPathValue(container any, segments []configPathSegment, value any, path string) (any, error) {
	segment := segments[0]

	if segment.isIndex {
		array, ok := container.([]any)
		if !ok {
			return nil, fmt.Errorf("%s 不是 JSON 数组", displayConfigPath(path))
		}
		for len(array) <= segment.index {
			array = append(array, map[string]any{})
		}
		if len(segments) == 1 {
			array[segment.index] = value
			return array, nil
		}
		child, err := setJSONPathValue(
			array[segment.index],
			segments[1:],
			value,
			fmt.Sprintf("%s[%d]", path, segment.index),
		)
		if err != nil {
			return nil, err
		}
		array[segment.index] = child
		return array, nil
	}

	object, ok := container.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s 不是 JSON 对象", displayConfigPath(path))
	}
	if len(segments) == 1 {
		object[segment.key] = value
		return object, nil
	}

	childPath := joinConfigPath(path, segment.key)
	child, exists := object[segment.key]
	if !exists || child == nil {
		if segments[1].isIndex {
			child = []any{}
		} else {
			child = map[string]any{}
		}
	}
	updated, err := setJSONPathValue(child, segments[1:], value, childPath)
	if err != nil {
		return nil, err
	}
	object[segment.key] = updated
	return object, nil
}

func displayConfigPath(path string) string {
	if path == "" {
		return "配置根"
	}
	return path
}

func joinConfigPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}
