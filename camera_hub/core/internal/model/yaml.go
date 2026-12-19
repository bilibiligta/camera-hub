package model

import (
	"fmt"
	"strconv"
	"strings"
)

// 本文件实现一个仅供本项目配置文件使用的 YAML 子集解析器。
// 支持：注释、缩进映射、缩进序列、序列内联映射首键、引号字符串、布尔/整数/浮点/null。
// 目的：不引入任何第三方模块，保证 go build ./... 在离线环境可直接通过。
// 不支持：锚点、别名、流式 {} 映射、多行块标量 |/>；config.example.yaml 已避免使用这些语法。

type yamlLine struct {
	indent  int
	content string
	lineNo  int
}

func parseYAML(data []byte) (map[string]interface{}, error) {
	lines := make([]yamlLine, 0)
	for i, raw := range strings.Split(string(data), "\n") {
		raw = strings.TrimSuffix(raw, "\r")
		noComment := stripYAMLComment(raw)
		if strings.TrimSpace(noComment) == "" {
			continue
		}
		indent := 0
		for indent < len(noComment) && noComment[indent] == ' ' {
			indent++
		}
		if indent < len(noComment) && noComment[indent] == '\t' {
			return nil, fmt.Errorf("第 %d 行：YAML 不允许使用 Tab 缩进", i+1)
		}
		lines = append(lines, yamlLine{
			indent:  indent,
			content: strings.TrimSpace(noComment[indent:]),
			lineNo:  i + 1,
		})
	}
	if len(lines) == 0 {
		return map[string]interface{}{}, nil
	}
	idx := 0
	value, err := parseYAMLBlock(lines, &idx, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if idx != len(lines) {
		return nil, fmt.Errorf("第 %d 行：无法解析的缩进", lines[idx].lineNo)
	}
	root, ok := value.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("配置文件根节点必须是映射")
	}
	return root, nil
}

func stripYAMLComment(s string) string {
	var singleQuote, doubleQuote bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !doubleQuote:
			singleQuote = !singleQuote
		case c == '"' && !singleQuote:
			doubleQuote = !doubleQuote
		case c == '#' && !singleQuote && !doubleQuote && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i]
		}
	}
	return s
}

func isYAMLListEntry(l yamlLine, indent int) bool {
	return l.indent == indent && (l.content == "-" || strings.HasPrefix(l.content, "- "))
}

func parseYAMLBlock(lines []yamlLine, idx *int, indent int) (interface{}, error) {
	if *idx >= len(lines) {
		return nil, nil
	}
	if isYAMLListEntry(lines[*idx], indent) {
		return parseYAMLList(lines, idx, indent)
	}
	return parseYAMLMap(lines, idx, indent)
}

func splitYAMLKey(s string) (string, string, bool) {
	var singleQuote, doubleQuote bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !doubleQuote:
			singleQuote = !singleQuote
		case c == '"' && !singleQuote:
			doubleQuote = !doubleQuote
		case c == ':' && !singleQuote && !doubleQuote:
			if i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t' {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
			}
		}
	}
	return "", "", false
}

func parseYAMLMap(lines []yamlLine, idx *int, indent int) (map[string]interface{}, error) {
	out := make(map[string]interface{})
	for *idx < len(lines) {
		line := lines[*idx]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, fmt.Errorf("第 %d 行：缩进异常", line.lineNo)
		}
		if isYAMLListEntry(line, indent) {
			break
		}
		key, rest, ok := splitYAMLKey(line.content)
		if !ok {
			return nil, fmt.Errorf("第 %d 行：映射项缺少冒号", line.lineNo)
		}
		key = strings.Trim(strings.TrimSpace(key), "\"'")
		*idx++
		if rest == "" {
			if *idx < len(lines) && lines[*idx].indent > indent {
				child, err := parseYAMLBlock(lines, idx, lines[*idx].indent)
				if err != nil {
					return nil, err
				}
				out[key] = child
			} else {
				out[key] = nil
			}
			continue
		}
		out[key] = parseYAMLScalar(rest)
	}
	return out, nil
}

func parseYAMLList(lines []yamlLine, idx *int, indent int) ([]interface{}, error) {
	out := make([]interface{}, 0)
	for *idx < len(lines) {
		line := lines[*idx]
		if !isYAMLListEntry(line, indent) {
			break
		}
		item := strings.TrimSpace(strings.TrimPrefix(line.content, "-"))
		*idx++
		if item == "" {
			if *idx < len(lines) && lines[*idx].indent > indent {
				child, err := parseYAMLBlock(lines, idx, lines[*idx].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, child)
			} else {
				out = append(out, nil)
			}
			continue
		}
		if _, _, isKV := splitYAMLKey(item); isKV {
			// 序列项首键与后续键同处内联映射：插入一条合成行，复用映射解析。
			synthetic := yamlLine{indent: indent + 2, content: item, lineNo: line.lineNo}
			sub := make([]yamlLine, 0, len(lines)-*idx+1)
			sub = append(sub, synthetic)
			sub = append(sub, lines[*idx:]...)
			j := 0
			child, err := parseYAMLMap(sub, &j, indent+2)
			if err != nil {
				return nil, err
			}
			consumed := j - 1
			if consumed < 0 {
				consumed = 0
			}
			*idx += consumed
			out = append(out, child)
			continue
		}
		out = append(out, parseYAMLScalar(item))
	}
	return out, nil
}

func parseYAMLScalar(s string) interface{} {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if value, err := strconv.Unquote(s); err == nil {
			return value
		}
		return strings.Trim(s, "\"")
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	switch strings.ToLower(s) {
	case "true", "yes", "on":
		return true
	case "false", "no", "off":
		return false
	case "null", "~":
		return nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return s
}
