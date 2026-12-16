// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sipeed/picoclaw/pkg/fileutil"
)

// Secret editing stores credentials in the sibling .security.yml instead of
// config.json. The file layout follows what loadSecurityConfig actually reads:
//
//	model_list:
//	  "<model_name>:<occurrence>":
//	    api_keys: ["key"]
//	channel_list:            # or the legacy "channels" key
//	  "<channel>":
//	    settings:
//	      "<field>": "value"
//	web:                     # Config.Tools is yaml:",inline", so web/skills are top-level
//	  brave:
//	    api_keys: ["key"]
//	skills:
//	  github:
//	    token: "value"
//	  registries:
//	    "<name>":
//	      auth_token: "value"
//
// The model key is "<model_name>:<occurrence index>", exactly the name list
// built by toNameIndex for SecureModelList. It is NOT the API key index: the
// loader maps each model_list entry to the security entry for that occurrence.
// Editing is done on yaml.Node instead of a decoded map so unrelated keys,
// ordering, and comments survive a write; the tradeoff is that node creation
// must be handled manually below.

// IsSecretConfigPath reports whether a config path belongs to the secret store.
// It is a pure string-shape check and never reads a file. Object keys are
// case-sensitive, matching config.json/.security.yml lookups.
func IsSecretConfigPath(keyPath string) bool {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return false
	}
	return isModelAPIKeysPath(segments) ||
		isChannelSettingsPath(segments) ||
		isToolsWebSecretPath(segments) ||
		isToolsSkillsSecretPath(segments)
}

func isModelAPIKeysPath(segments []configPathSegment) bool {
	if len(segments) < 3 || len(segments) > 4 {
		return false
	}
	if segments[0].isIndex || segments[0].key != "model_list" || !segments[1].isIndex {
		return false
	}
	if segments[2].isIndex || segments[2].key != "api_keys" {
		return false
	}
	return len(segments) == 3 || segments[3].isIndex
}

func isChannelSettingsPath(segments []configPathSegment) bool {
	if len(segments) < 4 {
		return false
	}
	if segments[0].isIndex || (segments[0].key != "channel_list" && segments[0].key != "channels") {
		return false
	}
	if segments[1].isIndex || segments[2].isIndex || segments[2].key != "settings" {
		return false
	}
	// Everything below settings is treated as secret: .security.yml only stores
	// secure fields from channel settings, and a broader match is safer than
	// leaking a typo'd field into config.json.
	return true
}

func isToolsWebSecretPath(segments []configPathSegment) bool {
	if len(segments) < 4 || len(segments) > 5 {
		return false
	}
	if segments[0].isIndex || segments[0].key != "tools" ||
		segments[1].isIndex || segments[1].key != "web" ||
		segments[2].isIndex {
		return false
	}
	if segments[3].isIndex || (segments[3].key != "api_key" && segments[3].key != "api_keys") {
		return false
	}
	if len(segments) == 4 {
		return true
	}
	return segments[3].key == "api_keys" && segments[4].isIndex
}

func isToolsSkillsSecretPath(segments []configPathSegment) bool {
	if len(segments) < 4 {
		return false
	}
	if segments[0].isIndex || segments[0].key != "tools" ||
		segments[1].isIndex || segments[1].key != "skills" ||
		segments[2].isIndex {
		return false
	}
	if segments[2].key == "github" {
		return len(segments) == 4 && !segments[3].isIndex && segments[3].key == "token"
	}
	if segments[2].key != "registries" {
		return false
	}
	// tools.skills.registries[*].auth_token or tools.skills.registries[*].token
	if len(segments) != 5 || segments[4].isIndex {
		return false
	}
	return segments[4].key == "auth_token" || segments[4].key == "token"
}

type yamlPathStep struct {
	key     string
	index   int
	isIndex bool
}

// GetSecretValue reads a secret from .security.yml. A missing file or missing
// key returns found=false. Scalars are returned as-is; lists/maps are returned
// as compact JSON so the chat command can display structured values.
func GetSecretValue(configPath, keyPath string) (value string, found bool, err error) {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return "", false, err
	}
	if !IsSecretConfigPath(keyPath) {
		return "", false, fmt.Errorf("%s 不是密钥类配置路径", keyPath)
	}

	doc, exists, err := loadSecurityDocument(configPath)
	if err != nil {
		return "", false, err
	}
	if !exists {
		return "", false, nil
	}

	steps, err := secretYAMLSteps(configPath, segments)
	if err != nil {
		return "", false, err
	}

	if isModelAPIKeysPath(segments) {
		return getModelSecretValue(doc, steps, segments)
	}

	root := securityDocumentRoot(doc)
	steps = applyChannelRootAlias(root, steps)
	node, ok, err := yamlNavigate(root, steps)
	if err != nil || !ok {
		return "", false, err
	}
	return yamlNodeString(node)
}

// SetSecretValue writes one secret into .security.yml, creating parent sections
// as needed. For a whole api_keys field a single string value sets the first
// key (api_keys: [value]); an indexed path updates that element.
func SetSecretValue(configPath, keyPath, value string) error {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return err
	}
	if !IsSecretConfigPath(keyPath) {
		return fmt.Errorf("%s 不是密钥类配置路径", keyPath)
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("密钥值不能为空")
	}
	// The config path names the directory that owns .security.yml; refusing to
	// create a secret store for a path that does not exist avoids writing a
	// credential file into the wrong place.
	if _, statErr := os.Stat(configPath); statErr != nil {
		return fmt.Errorf("读取配置文件失败：%w", statErr)
	}

	steps, err := secretYAMLSteps(configPath, segments)
	if err != nil {
		return err
	}

	doc, existed, err := loadSecurityDocument(configPath)
	if err != nil {
		return err
	}
	root := securityDocumentRoot(doc)
	steps = applyChannelRootAlias(root, steps)

	slot, err := ensureYAMLSlot(root, steps)
	if err != nil {
		return err
	}

	valueNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
	last := segments[len(segments)-1]
	if !last.isIndex && last.key == "api_keys" {
		valueNode = &yaml.Node{
			Kind: yaml.SequenceNode,
			Tag:  "!!seq",
			Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
			},
		}
	}
	slot.set(valueNode)

	data, err := encodeSecurityDocument(doc)
	if err != nil {
		return fmt.Errorf("编码密钥文件失败：%w", err)
	}
	securityFile := securityPath(configPath)
	if existed {
		if err := backupSecretEditFile(securityFile); err != nil {
			return err
		}
	}
	if err := fileutil.WriteFileAtomic(securityFile, data, 0o600); err != nil {
		return fmt.Errorf("写入密钥文件失败：%w", err)
	}
	return nil
}

// UnsetSecretValue removes a secret. Removing a model's whole api_keys field
// also removes its now-empty <name>:<occurrence> entry. A missing path is an
// error so the chat command can report it.
func UnsetSecretValue(configPath, keyPath string) error {
	segments, err := parseConfigPath(keyPath)
	if err != nil {
		return err
	}
	if !IsSecretConfigPath(keyPath) {
		return fmt.Errorf("%s 不是密钥类配置路径", keyPath)
	}
	if _, statErr := os.Stat(configPath); statErr != nil {
		return fmt.Errorf("读取配置文件失败：%w", statErr)
	}

	doc, existed, err := loadSecurityDocument(configPath)
	if err != nil {
		return err
	}
	if !existed {
		return fmt.Errorf("路径不存在：%s", keyPath)
	}

	steps, err := secretYAMLSteps(configPath, segments)
	if err != nil {
		return err
	}
	root := securityDocumentRoot(doc)
	steps = applyChannelRootAlias(root, steps)

	var changed bool
	if isModelAPIKeysPath(segments) {
		changed, err = unsetModelSecret(root, steps, segments)
		if err != nil {
			return err
		}
	} else {
		changed = unsetYAMLPath(root, steps)
	}
	if !changed {
		return fmt.Errorf("路径不存在：%s", keyPath)
	}

	data, err := encodeSecurityDocument(doc)
	if err != nil {
		return fmt.Errorf("编码密钥文件失败：%w", err)
	}
	securityFile := securityPath(configPath)
	if err := backupSecretEditFile(securityFile); err != nil {
		return err
	}
	if err := fileutil.WriteFileAtomic(securityFile, data, 0o600); err != nil {
		return fmt.Errorf("写入密钥文件失败：%w", err)
	}
	return nil
}

// secretYAMLSteps maps a config.json path to the corresponding .security.yml
// path. Model entries need config.json to resolve the model name and occurrence.
func secretYAMLSteps(configPath string, segments []configPathSegment) ([]yamlPathStep, error) {
	switch {
	case isModelAPIKeysPath(segments):
		securityKey, err := resolveModelSecurityKey(configPath, segments[1].index)
		if err != nil {
			return nil, err
		}
		steps := []yamlPathStep{
			{key: "model_list"},
			{key: securityKey},
			{key: "api_keys"},
		}
		if len(segments) == 4 {
			steps = append(steps, yamlPathStep{index: segments[3].index, isIndex: true})
		}
		return steps, nil
	case isChannelSettingsPath(segments):
		return yamlStepsFromConfigSegments(segments), nil
	case isToolsWebSecretPath(segments):
		return append(
			[]yamlPathStep{{key: "web"}},
			yamlStepsFromConfigSegments(segments[2:])...,
		), nil
	case isToolsSkillsSecretPath(segments):
		return append(
			[]yamlPathStep{{key: "skills"}},
			yamlStepsFromConfigSegments(segments[2:])...,
		), nil
	default:
		return nil, fmt.Errorf("不是密钥类配置路径")
	}
}

func yamlStepsFromConfigSegments(segments []configPathSegment) []yamlPathStep {
	steps := make([]yamlPathStep, len(segments))
	for i, segment := range segments {
		steps[i] = yamlPathStep{key: segment.key, index: segment.index, isIndex: segment.isIndex}
	}
	return steps
}

// resolveModelSecurityKey returns "<model_name>:<occurrence>" for
// model_list[index]. This matches SecureModelList.UnmarshalYAML's toNameIndex
// mapping, so the loader actually picks the value up.
func resolveModelSecurityKey(configPath string, index int) (string, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return "", fmt.Errorf("读取配置文件失败：%w", err)
	}
	if !json.Valid(data) {
		return "", fmt.Errorf("配置文件不是合法的 JSON")
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return "", fmt.Errorf("解析配置文件失败：%w", err)
	}

	list, ok := root["model_list"].([]any)
	if !ok || index < 0 || index >= len(list) {
		return "", fmt.Errorf("配置中不存在 model_list[%d]", index)
	}
	entry, ok := list[index].(map[string]any)
	if !ok {
		return "", fmt.Errorf("配置中 model_list[%d] 不是对象", index)
	}
	name, _ := entry["model_name"].(string)
	if name == "" {
		return "", fmt.Errorf("配置中 model_list[%d] 缺少 model_name", index)
	}

	occurrence := 0
	for i := 0; i < index; i++ {
		other, ok := list[i].(map[string]any)
		if !ok {
			continue
		}
		otherName, _ := other["model_name"].(string)
		if otherName == name {
			occurrence++
		}
	}
	return name + ":" + strconv.Itoa(occurrence), nil
}

func baseModelSecurityKey(key string) string {
	idx := strings.LastIndex(key, ":")
	if idx < 0 {
		return ""
	}
	if _, err := strconv.Atoi(key[idx+1:]); err != nil {
		return ""
	}
	return key[:idx]
}

func loadSecurityDocument(configPath string) (*yaml.Node, bool, error) {
	securityFile := securityPath(configPath)
	data, err := os.ReadFile(securityFile)
	if err != nil {
		if os.IsNotExist(err) {
			return newSecurityDocument(), false, nil
		}
		return nil, false, fmt.Errorf("读取密钥文件失败：%w", err)
	}

	doc := newSecurityDocument()
	if len(bytes.TrimSpace(data)) > 0 {
		doc = &yaml.Node{}
		if err := yaml.Unmarshal(data, doc); err != nil {
			return nil, true, fmt.Errorf("解析密钥文件失败：%w", err)
		}
		root := securityDocumentRoot(doc)
		if root.Kind != yaml.MappingNode {
			return nil, true, fmt.Errorf("密钥文件顶层必须是 YAML 映射")
		}
	}
	return doc, true, nil
}

func newSecurityDocument() *yaml.Node {
	return &yaml.Node{
		Kind: yaml.DocumentNode,
		Content: []*yaml.Node{
			{Kind: yaml.MappingNode, Tag: "!!map"},
		},
	}
}

func securityDocumentRoot(doc *yaml.Node) *yaml.Node {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
		return doc.Content[0]
	}
	root := doc.Content[0]
	if root.Kind == 0 || (root.Kind == yaml.ScalarNode && root.Tag == "!!null") {
		*root = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	return root
}

func encodeSecurityDocument(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func yamlDeref(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

// yamlMapEntry returns the value node and the key node's index in Content.
func yamlMapEntry(mapping *yaml.Node, key string) (*yaml.Node, int) {
	mapping = yamlDeref(mapping)
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil, -1
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1], i
		}
	}
	return nil, -1
}

func yamlNavigate(root *yaml.Node, steps []yamlPathStep) (*yaml.Node, bool, error) {
	current := yamlDeref(root)
	for _, step := range steps {
		current = yamlDeref(current)
		if current == nil {
			return nil, false, nil
		}
		if step.isIndex {
			if current.Kind != yaml.SequenceNode || step.index >= len(current.Content) {
				return nil, false, nil
			}
			current = current.Content[step.index]
			continue
		}
		if current.Kind != yaml.MappingNode {
			return nil, false, nil
		}
		value, _ := yamlMapEntry(current, step.key)
		if value == nil {
			return nil, false, nil
		}
		current = value
	}
	return current, true, nil
}

// yamlSlot identifies the parent container and content index of a leaf value.
type yamlSlot struct {
	parent   *yaml.Node
	index    int
	existing *yaml.Node
}

func (s *yamlSlot) set(value *yaml.Node) {
	s.parent.Content[s.index] = value
}

func ensureYAMLSlot(root *yaml.Node, steps []yamlPathStep) (*yamlSlot, error) {
	if len(steps) == 0 {
		return nil, fmt.Errorf("密钥路径不能为空")
	}

	current := yamlDeref(root)
	if current == nil || current.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("密钥文件顶层必须是 YAML 映射")
	}

	for i, step := range steps {
		current = yamlDeref(current)
		last := i == len(steps)-1

		if step.isIndex {
			if current.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("密钥文件中的 %s 不是 YAML 列表", yamlStepsDisplay(steps[:i]))
			}
			if step.index > len(current.Content) {
				return nil, fmt.Errorf("密钥索引越界：%s", yamlStepsDisplay(steps[:i+1]))
			}
			if last {
				if step.index == len(current.Content) {
					current.Content = append(
						current.Content,
						&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str"},
					)
				}
				return &yamlSlot{
					parent:   current,
					index:    step.index,
					existing: current.Content[step.index],
				}, nil
			}
			if step.index == len(current.Content) {
				current.Content = append(current.Content, newYAMLContainer(steps[i+1]))
			}
			current = current.Content[step.index]
			continue
		}

		if current.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("密钥文件中的 %s 不是 YAML 映射", yamlStepsDisplay(steps[:i]))
		}
		value, keyIndex := yamlMapEntry(current, step.key)
		if last {
			if value == nil {
				value = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str"}
				current.Content = append(current.Content, newYAMLKeyNode(step.key), value)
				keyIndex = len(current.Content) - 2
			}
			return &yamlSlot{
				parent:   current,
				index:    keyIndex + 1,
				existing: value,
			}, nil
		}
		if value == nil {
			value = newYAMLContainer(steps[i+1])
			current.Content = append(current.Content, newYAMLKeyNode(step.key), value)
		}
		current = value
	}

	return nil, fmt.Errorf("密钥路径不能为空")
}

func newYAMLContainer(next yamlPathStep) *yaml.Node {
	if next.isIndex {
		return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	}
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
}

func newYAMLKeyNode(key string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
}

func yamlStepsDisplay(steps []yamlPathStep) string {
	var b strings.Builder
	for _, step := range steps {
		if step.isIndex {
			b.WriteString("[")
			b.WriteString(strconv.Itoa(step.index))
			b.WriteString("]")
			continue
		}
		if b.Len() > 0 {
			b.WriteString(".")
		}
		b.WriteString(step.key)
	}
	if b.Len() == 0 {
		return "配置根"
	}
	return b.String()
}

func applyChannelRootAlias(root *yaml.Node, steps []yamlPathStep) []yamlPathStep {
	if len(steps) == 0 || steps[0].isIndex {
		return steps
	}
	var alias string
	switch steps[0].key {
	case "channel_list":
		alias = "channels"
	case "channels":
		alias = "channel_list"
	default:
		return steps
	}
	current, _ := yamlMapEntry(root, steps[0].key)
	alternative, _ := yamlMapEntry(root, alias)
	if current != nil || alternative == nil {
		return steps
	}
	copied := append([]yamlPathStep(nil), steps...)
	copied[0].key = alias
	return copied
}

func unsetYAMLPath(root *yaml.Node, steps []yamlPathStep) bool {
	if len(steps) == 0 {
		return false
	}
	current := yamlDeref(root)
	for i, step := range steps {
		current = yamlDeref(current)
		if current == nil {
			return false
		}
		last := i == len(steps)-1
		if step.isIndex {
			if current.Kind != yaml.SequenceNode || step.index >= len(current.Content) {
				return false
			}
			if last {
				current.Content = append(current.Content[:step.index], current.Content[step.index+1:]...)
				return true
			}
			current = current.Content[step.index]
			continue
		}
		if current.Kind != yaml.MappingNode {
			return false
		}
		value, keyIndex := yamlMapEntry(current, step.key)
		if value == nil {
			return false
		}
		if last {
			current.Content = append(current.Content[:keyIndex], current.Content[keyIndex+2:]...)
			return true
		}
		current = value
	}
	return false
}

func getModelSecretValue(
	doc *yaml.Node,
	steps []yamlPathStep,
	segments []configPathSegment,
) (string, bool, error) {
	root := securityDocumentRoot(doc)
	modelList, _ := yamlMapEntry(root, "model_list")
	modelList = yamlDeref(modelList)
	if modelList == nil || modelList.Kind != yaml.MappingNode {
		return "", false, nil
	}

	keys := []string{steps[1].key}
	if base := baseModelSecurityKey(steps[1].key); base != "" && base != steps[1].key {
		keys = append(keys, base)
	}

	for _, key := range keys {
		entry, _ := yamlMapEntry(modelList, key)
		if entry == nil {
			continue
		}
		apiKeys, _ := yamlMapEntry(entry, "api_keys")
		// The loader uses the first matching entry by name list and falls back to
		// the base name only when that entry is absent. An existing entry without
		// api_keys therefore means "no keys", not "look at the base name".
		if apiKeys == nil {
			return "", false, nil
		}
		if len(segments) == 3 {
			return yamlNodeString(apiKeys)
		}
		sequence := yamlDeref(apiKeys)
		if sequence.Kind != yaml.SequenceNode || segments[3].index >= len(sequence.Content) {
			return "", false, nil
		}
		return yamlNodeString(sequence.Content[segments[3].index])
	}
	return "", false, nil
}

func unsetModelSecret(
	root *yaml.Node,
	steps []yamlPathStep,
	segments []configPathSegment,
) (bool, error) {
	modelList, _ := yamlMapEntry(root, "model_list")
	modelList = yamlDeref(modelList)
	if modelList == nil || modelList.Kind != yaml.MappingNode {
		return false, nil
	}

	entryKey := steps[1].key
	entry, _ := yamlMapEntry(modelList, entryKey)
	if entry == nil {
		if base := baseModelSecurityKey(entryKey); base != "" {
			entry, _ = yamlMapEntry(modelList, base)
			if entry != nil {
				entryKey = base
			}
		}
	}
	if entry == nil {
		return false, nil
	}

	apiKeys, _ := yamlMapEntry(entry, "api_keys")
	apiKeys = yamlDeref(apiKeys)
	if apiKeys == nil {
		return false, nil
	}

	// Removing the whole api_keys field removes the entry: api_keys is the only
	// secure content the loader reads for a model.
	if len(segments) == 3 {
		_, keyIndex := yamlMapEntry(modelList, entryKey)
		if keyIndex < 0 {
			return false, nil
		}
		modelList.Content = append(modelList.Content[:keyIndex], modelList.Content[keyIndex+2:]...)
		return true, nil
	}

	index := segments[3].index
	if apiKeys.Kind != yaml.SequenceNode || index >= len(apiKeys.Content) {
		return false, nil
	}
	apiKeys.Content = append(apiKeys.Content[:index], apiKeys.Content[index+1:]...)
	if len(apiKeys.Content) == 0 {
		_, keyIndex := yamlMapEntry(modelList, entryKey)
		if keyIndex >= 0 {
			modelList.Content = append(modelList.Content[:keyIndex], modelList.Content[keyIndex+2:]...)
		}
	}
	return true, nil
}

func yamlNodeString(node *yaml.Node) (string, bool, error) {
	node = yamlDeref(node)
	if node == nil {
		return "", false, nil
	}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return "", false, nil
		}
		return node.Value, true, nil
	case yaml.SequenceNode, yaml.MappingNode:
		var value any
		if err := node.Decode(&value); err != nil {
			return "", false, fmt.Errorf("读取密钥失败：%w", err)
		}
		normalized := normalizeYAMLValue(value)
		data, err := json.Marshal(normalized)
		if err != nil {
			return "", false, fmt.Errorf("读取密钥失败：%w", err)
		}
		return string(data), true, nil
	default:
		return "", false, nil
	}
}

// normalizeYAMLValue converts yaml.v3's map[any]any (possible for non-string
// keys) into JSON-marshalable map[string]any.
func normalizeYAMLValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = normalizeYAMLValue(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[fmt.Sprint(key)] = normalizeYAMLValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = normalizeYAMLValue(item)
		}
		return out
	default:
		return value
	}
}

func backupSecretEditFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("备份密钥文件失败：%w", err)
	}
	if err := fileutil.WriteFileAtomic(path+".bak", data, 0o600); err != nil {
		return fmt.Errorf("备份密钥文件失败：%w", err)
	}
	return nil
}
