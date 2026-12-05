package oxide

import (
	"bytes"
	"strings"
)

func candidateBoundary(c byte) bool {
	return c == 0 || c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == '"' || c == '\'' || c == '`'
}

func candidateName(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

func variableEnd(data []byte, i int) int {
	if i+2 >= len(data) || data[i] != '-' || data[i+1] != '-' {
		return i
	}
	end := i + 2
	for end < len(data) {
		c := data[end]
		if candidateName(c) || c >= 128 {
			end++
			continue
		}
		if c == '\\' {
			if end+1 == len(data) || data[end+1] <= ' ' {
				return i
			}
			end += 2
			continue
		}
		break
	}
	if end == i+2 {
		return i
	}
	return end
}

func ScanCandidates(data []byte, ext string, candidates map[string]struct{}) {
	if ext == ".svelte" && bytes.Contains(data, []byte("class:")) {
		data = bytes.Clone(data)
		for i := 0; i < len(data); {
			n := bytes.Index(data[i:], []byte("class:"))
			if n < 0 {
				break
			}
			i += n
			if i > 0 && (data[i-1] == ' ' || data[i-1] == '\t' || data[i-1] == '\n') {
				data[i+5] = ' '
			}
			i += 6
		}
	}
	if ext == ".md" || ext == ".mdx" || ext == ".markdown" {
		data = bytes.Clone(data)
		directive := false
		for i, c := range data {
			switch {
			case c == '{' && !directive:
				directive = true
				data[i] = ' '
			case c == '}' && directive:
				directive = false
				data[i] = ' '
			case c == '.' && directive:
				data[i] = ' '
			}
		}
	}
	for i := 0; i < len(data); i++ {
		if data[i] == '-' {
			if end := variableEnd(data, i); end > i {
				candidates[string(data[i:end])] = struct{}{}
				i = end - 1
			}
		}
	}
	for start := 0; start < len(data); start++ {
		before := start == 0 || candidateBoundary(data[start-1]) || strings.IndexByte(".}>", data[start-1]) >= 0
		if !before && data[start-1] != '{' {
			continue
		}
		part := start
		for part < len(data) {
			end := partEnd(data, part, true)
			if end <= part || end >= len(data) || data[end] != ':' {
				break
			}
			if end+1 == len(data) || data[end+1] <= ' ' {
				break
			}
			part = end + 1
		}
		end := partEnd(data, part, false)
		if end <= part {
			continue
		}
		objectKey := part == start && end < len(data) && data[end] == ':' && (end+1 == len(data) || data[end+1] <= ' ')
		if !objectKey && (!before || end < len(data) && !candidateBoundary(data[end]) && strings.IndexByte("]{=\\<", data[end]) < 0) {
			continue
		}
		candidates[string(data[start:end])] = struct{}{}
		start = end - 1
	}
}

func partEnd(data []byte, start int, variant bool) int {
	i := start
	legacy := !variant && i < len(data) && data[i] == '!'
	if legacy {
		i++
	}
	if i == len(data) {
		return start
	}
	c := data[i]
	standalone := c == '['
	if !standalone {
		if !(c >= 'a' && c <= 'z' || c == '@' || variant && (c == '*' || c >= '0' && c <= '9') || !variant && c == '-' && i+1 < len(data) && data[i+1] >= 'a' && data[i+1] <= 'z') {
			return start
		}
		i++
		for i < len(data) {
			c = data[i]
			switch {
			case candidateName(c), variant && c == '*':
				i++
			case c == '.' && data[i-1] >= '0' && data[i-1] <= '9' && i+1 < len(data) && data[i+1] >= '0' && data[i+1] <= '9':
				i++
			default:
				goto suffix
			}
		}
	}
suffix:
	if i < len(data) && (data[i] == '[' || data[i] == '(') && (standalone || data[i-1] == '-' || variant && data[i] == '[') {
		end := balancedValue(data, i)
		if end == 0 {
			return start
		}
		if standalone && !variant {
			prop, value, ok := bytes.Cut(data[i+1:end-1], []byte(":"))
			if !ok || len(prop) == 0 || len(value) == 0 {
				return start
			}
			if variableEnd(prop, 0) != len(prop) {
				for _, c := range prop {
					if !(c >= 'a' && c <= 'z' || c == '-') {
						return start
					}
				}
			}
		}
		i = end
	} else if data[i-1] == '-' || variant && data[i-1] == '_' {
		return start
	}
	if !variant && i < len(data) && data[i] == '%' && data[i-1] >= '0' && data[i-1] <= '9' {
		i++
	}
	if i < len(data) && data[i] == '/' && !(standalone && variant) {
		i++
		if i == len(data) {
			return start
		}
		if data[i] == '[' || data[i] == '(' {
			i = balancedValue(data, i)
			if i == 0 {
				return start
			}
		} else {
			if !candidateName(data[i]) || data[i] == '-' || data[i] == '_' {
				return start
			}
			for i < len(data) && (candidateName(data[i]) || data[i] == '.') {
				i++
			}
		}
	}
	if !variant && !legacy && i < len(data) && data[i] == '!' {
		i++
	}
	return i
}

func balancedValue(data []byte, start int) int {
	if data[start] == '(' {
		i := start + 1
		if i < len(data) && data[i] >= 'a' && data[i] <= 'z' {
			for i < len(data) && (data[i] >= 'a' && data[i] <= 'z' || data[i] == '-') {
				i++
			}
			if i == len(data) || data[i] != ':' {
				return 0
			}
			i++
		}
		end := variableEnd(data, i)
		if end == i || end == len(data) || (data[end] != ',' && data[end] != ')') {
			return 0
		}
	}
	var stack [32]byte
	var quote byte
	depth := 0
	for i := start; i < len(data); i++ {
		c := data[i]
		if c <= ' ' {
			break
		}
		if c == '$' && i+1 < len(data) && data[i+1] == '{' {
			return 0
		}
		if c == '\\' {
			i++
			if i == len(data) || data[i] <= ' ' {
				break
			}
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '[', '(', '{':
			if depth == len(stack) {
				return 0
			}
			switch c {
			case '[':
				stack[depth] = ']'
			case '(':
				stack[depth] = ')'
			case '{':
				stack[depth] = '}'
			}
			depth++
		case ']', ')', '}':
			if depth == 0 || stack[depth-1] != c {
				return 0
			}
			depth--
			if depth == 0 {
				if i == start+1 {
					return 0
				}
				return i + 1
			}
		}
	}
	return 0
}
