// Package oxide is a Go port of the candidate extractor of Tailwind CSS oxide (v4.3.5):
// https://github.com/tailwindlabs/tailwindcss/tree/v4.3.5/crates/oxide/src/extractor
package oxide

import (
	"bytes"
	"slices"
	"unicode/utf8"
)

type cursor struct {
	in  []byte
	pos int
}

func (c *cursor) curr() byte {
	if c.pos < len(c.in) {
		return c.in[c.pos]
	}
	return 0
}

func (c *cursor) next() byte {
	if c.pos+1 < len(c.in) {
		return c.in[c.pos+1]
	}
	return 0
}

func (c *cursor) prev() byte {
	if c.pos > 0 && c.pos <= len(c.in) {
		return c.in[c.pos-1]
	}
	return 0
}

func (c *cursor) moveTo(pos int) {
	c.pos = min(pos, len(c.in))
}

type bracketStack struct {
	stack [32]byte
	n     int
}

func (s *bracketStack) push(b byte) bool {
	if s.n == len(s.stack) {
		return false
	}
	switch b {
	case '(':
		s.stack[s.n] = ')'
	case '[':
		s.stack[s.n] = ']'
	case '{':
		s.stack[s.n] = '}'
	}
	s.n++
	return true
}

func (s *bracketStack) pop(b byte) bool {
	if s.n == 0 {
		return false
	}
	s.n--
	return s.stack[s.n] == b
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func isQuote(c byte) bool {
	return c == '"' || c == '\'' || c == '`'
}

func isLower(c byte) bool {
	return c >= 'a' && c <= 'z'
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isAlnum(c byte) bool {
	return isLower(c) || c >= 'A' && c <= 'Z' || isDigit(c)
}

func isBeforeBoundary(c byte) bool {
	return c == 0 || isSpace(c) || isQuote(c) || c == '.' || c == '}' || c == '>'
}

func isAfterBoundary(c byte) bool {
	return c == 0 || isSpace(c) || isQuote(c) || c == ']' || c == '{' || c == '=' || c == '\\' || c == '<'
}

// All machines below follow the Rust ones: on success the cursor stays on the last byte of the
// match, on failure it stays where parsing stopped.

func cssVariable(c *cursor) bool {
	if c.curr() != '-' || c.next() != '-' {
		return false
	}
	varChar := func(b byte) bool { return b == '-' || b == '_' || isAlnum(b) || b >= 0x80 }
	c.pos += 2
	for c.pos < len(c.in) {
		switch b := c.curr(); {
		case varChar(b):
			if n := c.next(); !varChar(n) && n != '\\' {
				return true
			}
			c.pos++
		case b == '\\':
			if n := c.next(); isSpace(n) || n == 0 {
				return false
			}
			c.pos += 2
		default:
			return false
		}
	}
	return false
}

func stringLiteral(c *cursor) bool {
	q := c.curr()
	if !isQuote(q) {
		return false
	}
	for c.pos++; c.pos < len(c.in); c.pos++ {
		switch b := c.curr(); {
		case b == '\\':
			if isSpace(c.next()) {
				return false
			}
			c.pos++
		case b == q:
			return true
		case isSpace(b):
			return false
		}
	}
	return false
}

// bracketed parses the rest of an arbitrary value until `close` at depth 0.
// `start` is the position of the opening `[` (or -1 if empty values are allowed),
// `value` is the start of a property value (or -1 for non-property values).
func bracketed(c *cursor, close byte, start, value int) bool {
	var s bracketStack
	for c.pos < len(c.in) {
		switch b := c.curr(); b {
		case '\\':
			if isSpace(c.next()) {
				if value < 0 && close == ']' {
					c.pos += 2
				}
				return false
			}
			c.pos += 2
		case '(', '[', '{':
			if !s.push(b) {
				return false
			}
			c.pos++
		case ')', ']', '}':
			if s.n > 0 {
				if !s.pop(b) {
					return false
				}
			} else if b == close && start+1 != c.pos {
				return true
			}
			c.pos++
		case '"', '\'', '`':
			if !stringLiteral(c) {
				return false
			}
			c.pos++
			if value >= 0 {
				value = c.pos
			}
		case ' ', '\t', '\n', '\r', '\f':
			return false
		case '$':
			if c.next() == '{' {
				return false
			}
			c.pos++
		case ':':
			if close == ')' || value >= 0 {
				if s.n == 0 {
					return false
				}
			}
			c.pos++
		case '/':
			if value == c.pos {
				return false
			}
			c.pos++
		case '!':
			if value >= 0 && s.n == 0 {
				return false
			}
			c.pos++
		default:
			c.pos++
		}
	}
	return false
}

func arbitraryValue(c *cursor) bool {
	if c.curr() != '[' {
		return false
	}
	start := c.pos
	c.pos++
	return bracketed(c, ']', start, -1)
}

func arbitraryVariable(c *cursor) bool {
	if c.curr() != '(' {
		return false
	}
	if n := c.next(); isLower(n) {
		for c.pos++; c.pos < len(c.in); c.pos++ {
			if b := c.curr(); b == ':' {
				if c.next() != '-' {
					return false
				}
				break
			} else if !isLower(b) && b != '-' {
				return false
			}
		}
		if c.pos == len(c.in) {
			return false
		}
	} else if n != '-' {
		return false
	}
	c.pos++
	if !cssVariable(c) {
		return false
	}
	if c.next() == ',' {
		c.pos += 2
		return bracketed(c, ')', -2, -1)
	}
	c.pos++
	return c.curr() == ')'
}

func arbitraryProperty(c *cursor) bool {
	if c.curr() != '[' {
		return false
	}
	start := c.pos
	for c.pos++; c.pos < len(c.in); c.pos++ {
		switch b := c.curr(); {
		case b == '-' && c.next() == '-':
			if !cssVariable(c) || c.next() != ':' {
				return false
			}
			c.pos += 2
			return bracketed(c, ']', start, c.pos)
		case b == ':' && c.pos > start+1:
			c.pos++
			return bracketed(c, ']', start, c.pos)
		case b != '-' && !isLower(b):
			return false
		}
	}
	return false
}

func modifier(c *cursor) bool {
	if c.curr() != '/' {
		return false
	}
	c.pos++
	switch b := c.curr(); {
	case b == '[':
		return arbitraryValue(c)
	case b == '(':
		return arbitraryVariable(c)
	case isAlnum(b):
		valid := func(b byte) bool { return isAlnum(b) || b == '-' || b == '_' || b == '.' }
		for ; c.pos < len(c.in); c.pos++ {
			if !valid(c.curr()) {
				return false
			}
			if !valid(c.next()) {
				return true
			}
		}
	}
	return false
}

func namedUtility(c *cursor) bool {
	switch b := c.curr(); {
	case isLower(b):
		if n := c.next(); isSpace(n) || isQuote(n) || n == 0 {
			return true
		}
	case b == '-':
		if !isLower(c.next()) {
			return false
		}
	case b != '@':
		return false
	}
	end := func(n byte) bool { return isAfterBoundary(n) || n == ':' || n == '/' || n == '!' }
	for c.pos++; c.pos < len(c.in); {
		switch b := c.curr(); {
		case isAlnum(b) && !isDigit(b):
			if end(c.next()) {
				return true
			}
		case b == '-':
			switch n := c.next(); {
			case n == '[':
				c.pos++
				return arbitraryValue(c)
			case n == '(':
				c.pos++
				return arbitraryVariable(c)
			case !isAlnum(n) && n != '-':
				return false
			}
		case b == '_':
			if n := c.next(); !isAlnum(n) && n != '_' {
				return end(n)
			}
		case b == '.':
			if !isDigit(c.prev()) || !isDigit(c.next()) {
				return false
			}
		case isDigit(b):
			if p := c.prev(); !isAlnum(p) && p != '-' && p != '_' && p != '.' {
				return false
			}
			if n := c.next(); !isAlnum(n) && n != '.' && n != '%' && n != '_' && n != '-' {
				return true
			}
		case b == '%':
			return isDigit(c.prev())
		default:
			return false
		}
		c.pos++
	}
	return false
}

func namedVariant(c *cursor) bool {
	switch b := c.curr(); {
	case isLower(b) || b == '*':
		if c.next() == ':' {
			c.pos++
			return true
		}
	case !isDigit(b) && b != '@':
		return false
	}
	// parse the end of an arbitrary value/variable: `/modifier:` or `:`
	arbitraryEnd := func() bool {
		switch c.next() {
		case '/':
			c.pos++
			return variantModifier(c)
		case ':':
			c.pos++
			return true
		}
		return false
	}
	for c.pos++; c.pos < len(c.in); {
		switch b := c.curr(); {
		case b == '-':
			switch n := c.next(); {
			case n == '[':
				c.pos++
				return arbitraryValue(c) && arbitraryEnd()
			case n == '(':
				c.pos++
				return arbitraryVariable(c) && arbitraryEnd()
			case !isAlnum(n) && n != '-' && n != '_':
				return false
			}
		case b == '[':
			return arbitraryValue(c) && arbitraryEnd()
		case b == '_':
			if n := c.next(); !isAlnum(n) && n != '-' && n != '_' {
				return false
			}
		case isAlnum(b) || b == '*':
		case b == '/':
			return variantModifier(c)
		case b == ':':
			return true
		case b == '.':
			if !isDigit(c.prev()) || !isDigit(c.next()) {
				return false
			}
		default:
			return false
		}
		c.pos++
	}
	return false
}

// variantModifier parses `/modifier:` at the cursor.
func variantModifier(c *cursor) bool {
	if !modifier(c) || c.next() != ':' {
		return false
	}
	c.pos++
	return true
}

func variant(c *cursor) bool {
	if c.curr() != '[' {
		return namedVariant(c)
	}
	if !arbitraryValue(c) || c.next() != ':' {
		return false
	}
	c.pos++
	return true
}

func utility(c *cursor) bool {
	legacy := c.curr() == '!'
	if legacy {
		c.pos++
	}
	if c.curr() == '[' {
		if !arbitraryProperty(c) {
			return false
		}
	} else if !namedUtility(c) {
		return false
	}
	if c.next() == '/' {
		c.pos++
		if !modifier(c) || c.next() == '/' {
			return false
		}
	}
	if c.next() == '!' {
		c.pos++
		return !legacy
	}
	return true
}

func candidate(c *cursor) (start, end int, ok bool) {
	in := c.in
	last := -1
	for c.pos < len(in) {
		b := c.curr()
		if isSpace(b) || b == ':' || isQuote(b) {
			last = -1
			c.pos++
			continue
		}
		if b == '<' || b >= 'A' && b <= 'Z' {
			i := slices.IndexFunc(in[c.pos:], isBeforeBoundary)
			if i < 0 {
				return
			}
			last = -1
			c.moveTo(c.pos + i + 1)
			continue
		}
		pos := c.pos
		vc, uc := *c, *c
		v, u := variant(&vc), utility(&uc)
		switch {
		case u && !v:
			c.moveTo(uc.pos + 1)
			s := pos
			if last >= 0 {
				if last+1 != pos {
					return
				}
				s = start
			}
			before, after := byte(0), byte(0)
			if s > 0 {
				before = in[s-1]
			}
			if uc.pos < len(in)-1 {
				after = in[uc.pos+1]
			}
			if !isBeforeBoundary(before) || !isAfterBoundary(after) {
				return
			}
			return s, uc.pos, true
		case u && v:
			c.moveTo(vc.pos + 1)
			if last >= 0 {
				if last+1 != pos {
					return
				}
			} else {
				if i := uc.pos + 2; i >= len(in) || in[i] == 0 || isSpace(in[i]) {
					c.moveTo(uc.pos + 2)
					return pos, uc.pos, true
				}
				start = pos
			}
			last = vc.pos
		case v:
			c.moveTo(vc.pos + 1)
			if last >= 0 {
				if last+1 > pos {
					return
				}
			} else {
				start = pos
			}
			last = vc.pos
		default:
			if vc.pos > c.pos || uc.pos > c.pos {
				c.moveTo(max(vc.pos, uc.pos))
			}
			last = -1
			c.pos++
		}
	}
	return
}

type span struct{ start, end int }

// [warning] a failed candidate may scan to the end of the line, and the scan restarts at the next byte,
// so a scan window is required to keep crafted (or minified) long lines from taking quadratic time.
const maxCandidate = 1024

func extractLine(line []byte, spans []span, candidates map[string]struct{}) []span {
	add := func(b []byte) {
		if utf8.Valid(b) {
			candidates[string(b)] = struct{}{}
		}
	}
	c := cursor{in: line}
	for ; c.pos < len(line); c.pos++ {
		if pos := c.pos; !isSpace(line[pos]) && cssVariable(&c) {
			add(line[pos : c.pos+1])
		}
	}
	// candidates inside `[…]` that are not part of a valid candidate, e.g. `[ClassPrefix('gap-y-4')]`
	sub := func(from, to int) {
		for i := from; i < to; i++ {
			if line[i] == '[' {
				c := cursor{in: line, pos: i + 1}
				for ; c.pos < to; c.pos++ {
					c.in = line[:min(len(line), c.pos+maxCandidate)]
					if s, e, ok := candidate(&c); ok {
						spans = append(spans, span{s, e})
					}
				}
			}
		}
	}
	spans = spans[:0]
	for c.pos = 0; c.pos < len(line); c.pos++ {
		if isSpace(line[c.pos]) {
			continue
		}
		before := c.pos
		c.in = line[:min(len(line), c.pos+maxCandidate)]
		if s, e, ok := candidate(&c); ok {
			spans = append(spans, span{s, e})
			sub(before, s)
		} else {
			sub(before, min(c.pos, len(line)))
		}
	}
	// drop spans covered by other spans
	slices.SortFunc(spans, func(a, b span) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	maxEnd := -1
	for _, s := range spans {
		if s.end > maxEnd {
			add(line[s.start : s.end+1])
			maxEnd = s.end
		}
	}
	return spans
}

// ScanCandidates extracts Tailwind CSS candidates and CSS variables from the given file content.
func ScanCandidates(data []byte, ext string, candidates map[string]struct{}) {
	switch ext {
	case ".svelte":
		data = bytes.ReplaceAll(data, []byte(" class:"), []byte(" class "))
		data = bytes.ReplaceAll(data, []byte("\tclass:"), []byte(" class "))
		data = bytes.ReplaceAll(data, []byte("\nclass:"), []byte(" class "))
	case ".md", ".mdx":
		data = bytes.Clone(data)
		directive, depth := false, 0
		for i, b := range data {
			switch {
			case !directive:
				if b == '{' {
					data[i] = ' '
					directive = true
				}
			case b == '(' || b == '[' || b == '{' || b == '<':
				depth++
			case (b == ')' || b == ']' || b == '}' || b == '>') && depth > 0:
				depth--
			case b == '}':
				data[i] = ' '
				directive = false
			case b == '.' && depth == 0:
				data[i] = ' '
			}
		}
	case ".json", ".jsonl", ".ndjson":
		data = bytes.Clone(data)
		for i := 0; i < len(data); i++ {
			switch data[i] {
			case '"':
				for i++; i < len(data) && data[i] != '"'; i++ {
					if data[i] == '\\' {
						i++
					}
				}
			case '[', '{', ']', '}':
				data[i] = ' '
			}
		}
	}
	var spans []span
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if len(line) > 0 {
			spans = extractLine(line, spans, candidates)
		}
	}
}
