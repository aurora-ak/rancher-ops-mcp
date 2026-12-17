package ops

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type configEntry struct {
	key   string
	value string
}

type configObject struct {
	kind    string
	name    string
	entries []configEntry
}

func (o *configObject) get(key string) (string, bool) {
	for _, entry := range o.entries {
		if entry.key == key {
			return entry.value, true
		}
	}
	return "", false
}

func configObjectFromUnstructured(kind string, object unstructured.Unstructured) *configObject {
	result := &configObject{
		kind:    kind,
		name:    object.GetName(),
		entries: make([]configEntry, 0),
	}
	for _, field := range []string{"data", "stringData"} {
		raw, found, _ := unstructured.NestedMap(object.Object, field)
		if !found {
			continue
		}
		keys := make([]string, 0, len(raw))
		for key := range raw {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value, ok := raw[key].(string)
			if !ok {
				continue
			}
			if kind == configSourceSecret && field == "data" {
				value = decodeSecretValue(value)
			}
			result.entries = append(result.entries, configEntry{key: key, value: value})
		}
	}
	return result
}

func decodeSecretValue(value string) string {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return value
	}
	return string(decoded)
}

func configContainers(podSpec map[string]any) []map[string]any {
	result := make([]map[string]any, 0)
	for _, field := range []string{"containers", "initContainers", "ephemeralContainers"} {
		raw, _ := podSpec[field].([]any)
		for _, item := range raw {
			if container, ok := item.(map[string]any); ok {
				result = append(result, container)
			}
		}
	}
	return result
}

func configVolumeMountPaths(podSpec map[string]any) map[string]string {
	paths := make(map[string]string)
	for _, container := range configContainers(podSpec) {
		mounts, _ := container["volumeMounts"].([]any)
		for _, raw := range mounts {
			mount, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name, _ := mount["name"].(string)
			path, _ := mount["mountPath"].(string)
			if name == "" || path == "" {
				continue
			}
			if _, exists := paths[name]; !exists {
				paths[name] = path
			}
		}
	}
	return paths
}

func envNamesMatch(envName, key string) bool {
	envName = strings.TrimSpace(envName)
	key = strings.TrimSpace(key)
	if envName == "" || key == "" {
		return false
	}
	if strings.EqualFold(envName, key) {
		return true
	}
	token := normalizeConfigToken(envName)
	return token != "" && token == normalizeConfigToken(key)
}

func configKeysMatch(candidate, target string) bool {
	candidate = strings.TrimSpace(candidate)
	target = strings.TrimSpace(target)
	if candidate == "" || target == "" {
		return false
	}
	if strings.EqualFold(candidate, target) {
		return true
	}
	token := normalizeConfigToken(candidate)
	return token != "" && token == normalizeConfigToken(target)
}

func normalizeConfigToken(value string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(value) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func configKeySegments(key string) []string {
	parts := strings.Split(key, ".")
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			segments = append(segments, part)
		}
	}
	return segments
}

func extractConfigValueFromContent(content, key string) (string, bool) {
	key = strings.TrimSpace(key)
	if content == "" || key == "" {
		return "", false
	}
	segments := configKeySegments(key)
	if len(segments) == 0 {
		return "", false
	}
	lastSegment := segments[len(segments)-1]
	lowerContent := strings.ToLower(content)
	if !strings.Contains(lowerContent, strings.ToLower(lastSegment)) {
		return "", false
	}

	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			if value, ok := lookupConfigPath(parsed, key, segments); ok {
				return stringifyConfigValue(value), true
			}
		}
	}
	var parsed any
	if err := yaml.Unmarshal([]byte(content), &parsed); err == nil {
		switch parsed.(type) {
		case map[string]any, map[any]any:
			if value, ok := lookupConfigPath(parsed, key, segments); ok {
				return stringifyConfigValue(value), true
			}
		}
	}
	return scanConfigLines(content, key)
}

func lookupConfigPath(root any, key string, segments []string) (any, bool) {
	switch node := root.(type) {
	case map[string]any:
		if value, ok := lookupStringMap(node, key); ok {
			return value, true
		}
	case map[any]any:
		if value, ok := lookupAnyMap(node, key); ok {
			return value, true
		}
	}
	return lookupPathSegments(root, segments)
}

func lookupPathSegments(root any, segments []string) (any, bool) {
	current := root
	for _, segment := range segments {
		switch node := current.(type) {
		case map[string]any:
			next, ok := lookupStringMap(node, segment)
			if !ok {
				return nil, false
			}
			current = next
		case map[any]any:
			next, ok := lookupAnyMap(node, segment)
			if !ok {
				return nil, false
			}
			current = next
		default:
			return nil, false
		}
	}
	return current, true
}

func lookupStringMap(node map[string]any, key string) (any, bool) {
	if value, ok := node[key]; ok {
		return value, true
	}
	for candidate, value := range node {
		if strings.EqualFold(candidate, key) {
			return value, true
		}
	}
	return nil, false
}

func lookupAnyMap(node map[any]any, key string) (any, bool) {
	for candidate, value := range node {
		if text, ok := candidate.(string); ok && strings.EqualFold(text, key) {
			return value, true
		}
	}
	return nil, false
}

func stringifyConfigValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		return strconv.FormatBool(typed)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		encoded, err := json.Marshal(typed)
		if err == nil {
			return string(encoded)
		}
		return fmt.Sprint(typed)
	}
}

func scanConfigLines(content, key string) (string, bool) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") ||
			strings.HasPrefix(line, "//") || strings.HasPrefix(line, ";") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		separator := configLineSeparator(line)
		if separator <= 0 {
			continue
		}
		candidateKey := strings.Trim(strings.TrimSpace(line[:separator]), `"'`)
		if !configKeysMatch(candidateKey, key) {
			continue
		}
		value := strings.TrimSpace(line[separator+1:])
		value = strings.Trim(value, `"'`)
		return value, true
	}
	return "", false
}

func configLineSeparator(line string) int {
	equal := strings.Index(line, "=")
	colon := strings.Index(line, ":")
	switch {
	case equal < 0:
		return colon
	case colon < 0:
		return equal
	case equal < colon:
		return equal
	default:
		return colon
	}
}

func configNameRelated(objectName, workloadName string) bool {
	objectLower := strings.ToLower(objectName)
	workloadLower := strings.ToLower(workloadName)
	if objectLower == "" || workloadLower == "" {
		return false
	}
	if objectLower == workloadLower {
		return true
	}
	for start := 0; start < len(objectLower); {
		index := strings.Index(objectLower[start:], workloadLower)
		if index < 0 {
			return false
		}
		index += start
		beforeOK := index == 0 || isConfigNameBoundary(objectLower[index-1])
		afterIndex := index + len(workloadLower)
		afterOK := afterIndex == len(objectLower) || isConfigNameBoundary(objectLower[afterIndex])
		if beforeOK && afterOK {
			return true
		}
		start = index + 1
	}
	return false
}

func isConfigNameBoundary(value byte) bool {
	return value == '-' || value == '_' || value == '.'
}
