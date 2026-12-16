package domain

import (
	"strings"
	"unicode"
)

// MaxTerminalTurnTextBytes bounds the prompt text retained from terminal hooks.
const MaxTerminalTurnTextBytes = 16 << 10

// CapMultiline sanitizes text and preserves both ends when it exceeds the byte limit.
func CapMultiline(value string, limit int) string {
	value = SanitizeControlChars(strings.TrimSpace(value))
	if limit <= 0 || len(value) <= limit {
		return value
	}
	const marker = "\n[... truncated by AO ...]\n"
	budget := limit - len(marker)
	if budget <= 0 {
		return ""
	}
	head := budget / 2
	tail := budget - head
	return strings.ToValidUTF8(value[:head]+marker+value[len(value)-tail:], "?")
}

// SanitizeControlChars removes control characters that are unsafe to deliver
// into a live terminal pane, while preserving the whitespace that legitimate
// multi-line text relies on (newline, carriage return, tab).
//
// Any text that reaches an agent's PTY must pass through here. The session
// runtime pastes messages straight into the live pane, so an unfiltered escape
// sequence (cursor control, screen clear, OSC) embedded in attacker-influenced
// content — a GitHub reviewer comment, a CI job log tail — would be interpreted
// by the terminal instead of read as plain text. Both the HTTP send endpoint
// and the lifecycle nudge path share this one definition so neither can drift
// into delivering raw control bytes.
func SanitizeControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// CapSingleLine folds s to a single line and caps it at maxRunes runes.
// Newlines and carriage returns are replaced with a space; the result is
// trimmed. If the rune count exceeds maxRunes, the excess is replaced with an
// ellipsis. An empty input returns an empty string.
func CapSingleLine(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s))
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "…"
	}
	return s
}
