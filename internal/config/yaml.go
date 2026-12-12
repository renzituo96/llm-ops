package config

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var envVarPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// ExpandEnv replaces ${VAR} and ${VAR:-default} placeholders using process environment variables.
func ExpandEnv(input string) string {
	return envVarPattern.ReplaceAllStringFunc(input, func(match string) string {
		sub := envVarPattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := sub[1]
		if val, ok := os.LookupEnv(name); ok && val != "" {
			return val
		}
		if len(sub) >= 4 && strings.Contains(match, ":-") {
			return sub[3]
		}
		return ""
	})
}

type yamlLine struct {
	lineNum int
	indent  int
	text    string
}

// ParseYAMLToMap parses a clean YAML (or JSON) document into generic Go maps/slices/scalars.
// It supports nested maps, sequences of scalars and maps, inline arrays, quoted strings, and comments.
func ParseYAMLToMap(data []byte) (map[string]any, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return map[string]any{}, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var out map[string]any
		if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
			return nil, fmt.Errorf("invalid JSON config: %w", err)
		}
		return out, nil
	}

	rawLines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var lines []yamlLine
	for i, raw := range rawLines {
		cleaned := stripYAMLComment(raw)
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		if strings.TrimSpace(cleaned) == "---" || strings.TrimSpace(cleaned) == "..." {
			continue
		}
		indent := countLeadingSpaces(cleaned)
		if strings.Contains(cleaned[:indent], "\t") {
			return nil, fmt.Errorf("line %d: tabs are not allowed for YAML indentation", i+1)
		}
		lines = append(lines, yamlLine{
			lineNum: i + 1,
			indent:  indent,
			text:    strings.TrimSpace(cleaned),
		})
	}
	if len(lines) == 0 {
		return map[string]any{}, nil
	}

	val, nextIdx, err := parseYAMLNode(lines, 0, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if nextIdx < len(lines) {
		return nil, fmt.Errorf("line %d: unexpected trailing content %q", lines[nextIdx].lineNum, lines[nextIdx].text)
	}
	m, ok := val.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("top-level YAML document must be a mapping")
	}
	return m, nil
}

func parseYAMLNode(lines []yamlLine, idx int, expectedIndent int) (any, int, error) {
	if idx >= len(lines) {
		return nil, idx, nil
	}
	if isSequenceItem(lines[idx].text) {
		return parseYAMLSeq(lines, idx, expectedIndent)
	}
	return parseYAMLMap(lines, idx, expectedIndent)
}

func parseYAMLMap(lines []yamlLine, idx int, expectedIndent int) (map[string]any, int, error) {
	result := make(map[string]any)
	for idx < len(lines) {
		ln := lines[idx]
		if ln.indent < expectedIndent {
			break
		}
		if ln.indent > expectedIndent {
			return nil, idx, fmt.Errorf("line %d: unexpected indentation %d (expected %d)", ln.lineNum, ln.indent, expectedIndent)
		}
		if isSequenceItem(ln.text) {
			break
		}
		key, rest, ok := splitYAMLKeyValue(ln.text)
		if !ok {
			return nil, idx, fmt.Errorf("line %d: expected key: value, got %q", ln.lineNum, ln.text)
		}
		idx++
		if rest != "" {
			val, err := parseYAMLScalarOrInline(rest)
			if err != nil {
				return nil, idx, fmt.Errorf("line %d: %w", ln.lineNum, err)
			}
			result[key] = val
			continue
		}
		// Nested block or empty value
		if idx < len(lines) && (lines[idx].indent > expectedIndent || (lines[idx].indent == expectedIndent && isSequenceItem(lines[idx].text))) {
			child, nextIdx, err := parseYAMLNode(lines, idx, lines[idx].indent)
			if err != nil {
				return nil, nextIdx, err
			}
			result[key] = child
			idx = nextIdx
		} else {
			result[key] = nil
		}
	}
	return result, idx, nil
}

func parseYAMLSeq(lines []yamlLine, idx int, expectedIndent int) ([]any, int, error) {
	var result []any
	for idx < len(lines) {
		ln := lines[idx]
		if ln.indent < expectedIndent {
			break
		}
		if ln.indent > expectedIndent {
			return nil, idx, fmt.Errorf("line %d: unexpected sequence indentation", ln.lineNum)
		}
		if !isSequenceItem(ln.text) {
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(ln.text, "-"))
		idx++

		if rest == "" {
			if idx < len(lines) && lines[idx].indent > expectedIndent {
				child, nextIdx, err := parseYAMLNode(lines, idx, lines[idx].indent)
				if err != nil {
					return nil, nextIdx, err
				}
				result = append(result, child)
				idx = nextIdx
			} else {
				result = append(result, nil)
			}
			continue
		}

		// Inline mapping item starting on same line as "-": e.g., "- name: foo"
		if key, valStr, ok := splitYAMLKeyValue(rest); ok {
			itemMap := make(map[string]any)
			itemIndent := expectedIndent + 2
			if valStr != "" {
				v, err := parseYAMLScalarOrInline(valStr)
				if err != nil {
					return nil, idx, fmt.Errorf("line %d: %w", ln.lineNum, err)
				}
				itemMap[key] = v
			} else if idx < len(lines) && lines[idx].indent > itemIndent {
				child, nextIdx, err := parseYAMLNode(lines, idx, lines[idx].indent)
				if err != nil {
					return nil, nextIdx, err
				}
				itemMap[key] = child
				idx = nextIdx
			} else if idx < len(lines) && lines[idx].indent == itemIndent && isSequenceItem(lines[idx].text) {
				child, nextIdx, err := parseYAMLSeq(lines, idx, itemIndent)
				if err != nil {
					return nil, nextIdx, err
				}
				itemMap[key] = child
				idx = nextIdx
			} else {
				itemMap[key] = nil
			}

			// Parse remaining keys belonging to this map item
			if idx < len(lines) && lines[idx].indent > expectedIndent {
				subIndent := lines[idx].indent
				extraMap, nextIdx, err := parseYAMLMap(lines, idx, subIndent)
				if err != nil {
					return nil, nextIdx, err
				}
				for k, v := range extraMap {
					itemMap[k] = v
				}
				idx = nextIdx
			}
			result = append(result, itemMap)
			continue
		}

		// Scalar or inline list sequence element
		v, err := parseYAMLScalarOrInline(rest)
		if err != nil {
			return nil, idx, fmt.Errorf("line %d: %w", ln.lineNum, err)
		}
		result = append(result, v)
	}
	return result, idx, nil
}

func isSequenceItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ")
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && (s[n] == ' ' || s[n] == '\t') {
		n++
	}
	return n
}

func stripYAMLComment(s string) string {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == '#' && !inSingle && !inDouble {
			if i == 0 || s[i-1] == ' ' || s[i-1] == '\t' {
				return s[:i]
			}
		}
	}
	return s
}

func splitYAMLKeyValue(text string) (string, string, bool) {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == ':' && !inSingle && !inDouble {
			if i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t' {
				rawKey := strings.TrimSpace(text[:i])
				key := unquoteScalar(rawKey)
				rest := strings.TrimSpace(text[i+1:])
				if key == "" {
					return "", "", false
				}
				return key, rest, true
			}
		}
	}
	return "", "", false
}

func parseYAMLScalarOrInline(raw string) (any, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "null" || s == "~" {
		return nil, nil
	}
	// Inline JSON-like array: [a, b, "c"]
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []any{}, nil
		}
		parts := splitInlineCSV(inner)
		arr := make([]any, 0, len(parts))
		for _, p := range parts {
			v, err := parseYAMLScalarOrInline(p)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	}
	// Inline empty map
	if s == "{}" {
		return map[string]any{}, nil
	}
	// Quoted strings
	if (strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") && len(s) >= 2) ||
		(strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") && len(s) >= 2) {
		return ExpandEnv(unquoteScalar(s)), nil
	}
	// Booleans
	switch strings.ToLower(s) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	// Integers
	if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
		return iv, nil
	}
	// Floats
	if fv, err := strconv.ParseFloat(s, 64); err == nil {
		return fv, nil
	}
	// Plain unquoted string
	return ExpandEnv(s), nil
}

func unquoteScalar(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		return s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}

func splitInlineCSV(s string) []string {
	var parts []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if ch == ',' && !inSingle && !inDouble {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		parts = append(parts, strings.TrimSpace(cur.String()))
	}
	return parts
}
