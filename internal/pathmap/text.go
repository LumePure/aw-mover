package pathmap

import "bytes"

// TextMatcher finds serialized representations of an absolute path without
// treating a sibling path such as "old-copy" as a descendant of "old".
// Windows paths are compared case-insensitively because the filesystem is.
type TextMatcher struct {
	patterns    []TextReplacement
	insensitive bool
}

type textMatch struct {
	start   int
	end     int
	pattern int
}

// NewTextMatcher builds a matcher for all path spellings accepted by
// RewriteText (plain/escaped, slash/backslash, and extended Windows paths).
func NewTextMatcher(source, target string) TextMatcher {
	return TextMatcher{
		patterns:    TextReplacements(source, target),
		insensitive: windowsPath.MatchString(source),
	}
}

// Occurrences returns the number of non-overlapping path occurrences and the
// byte offset of the first one. A first offset of -1 means no match.
func (m TextMatcher) Occurrences(data []byte) (count, firstOffset int) {
	matches := m.matches(data)
	if len(matches) == 0 {
		return 0, -1
	}
	return len(matches), matches[0].start
}

// Rewrite replaces each matched path once, from the original input. Using a
// single match pass prevents a target such as "old-new" from being rewritten
// again when it still contains the source prefix.
func (m TextMatcher) Rewrite(data []byte) ([]byte, int) {
	matches := m.matches(data)
	if len(matches) == 0 {
		return append([]byte(nil), data...), 0
	}
	result := make([]byte, 0, len(data))
	last := 0
	for _, match := range matches {
		result = append(result, data[last:match.start]...)
		result = append(result, m.patterns[match.pattern].New...)
		last = match.end
	}
	result = append(result, data[last:]...)
	return result, len(matches)
}

func (m TextMatcher) matches(data []byte) []textMatch {
	if len(data) == 0 || len(m.patterns) == 0 {
		return nil
	}
	result := make([]textMatch, 0)
	for position := 0; position < len(data); {
		best := -1
		for index, pattern := range m.patterns {
			old := []byte(pattern.Old)
			end := position + len(old)
			if end > len(data) || !equalPathBytes(data[position:end], old, m.insensitive) {
				continue
			}
			if !textBoundary(data, position, end) {
				continue
			}
			if best < 0 || len(pattern.Old) > len(m.patterns[best].Old) {
				best = index
			}
		}
		if best < 0 {
			position++
			continue
		}
		end := position + len(m.patterns[best].Old)
		result = append(result, textMatch{start: position, end: end, pattern: best})
		position = end
	}
	return result
}

func equalPathBytes(value, pattern []byte, insensitive bool) bool {
	if insensitive {
		return bytes.EqualFold(value, pattern)
	}
	return bytes.Equal(value, pattern)
}

func textBoundary(data []byte, start, end int) bool {
	// A source path may be embedded in JSON, shell, or TOML text, so common
	// delimiters are valid. Word-like suffixes indicate a sibling path instead.
	if start > 0 && isPathWord(data[start-1]) {
		return false
	}
	if end >= len(data) {
		return true
	}
	next := data[end]
	if next == '/' || next == '\\' {
		return true
	}
	return !isPathWord(next)
}

func isPathWord(value byte) bool {
	if value >= 0x80 {
		return true
	}
	return value >= 'a' && value <= 'z' ||
		value >= 'A' && value <= 'Z' ||
		value >= '0' && value <= '9' ||
		value == '_' || value == '-' || value == '.' || value == ':'
}
