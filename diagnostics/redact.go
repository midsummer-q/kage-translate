package diagnostics

import (
	"regexp"
	"strings"
)

var redactionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/\s@]+)@`),
	regexp.MustCompile(`(?i)([?&](?:api[-_]?key|access[-_]?token|auth[-_]?token|client[-_]?secret|proxy[-_]?(?:password|token)|password|secret|token|key)=)([^&#\s]+)`),
	regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*(?:(?:bearer|basic|token)\s+)?)([^\s,;]+)`),
	regexp.MustCompile(`(?i)(\b(?:set-)?cookie\s*[:=]\s*)([^\r\n]+)`),
	regexp.MustCompile(`(?i)(\b(?:api[-_]?key|access[-_]?token|auth[-_]?token|client[-_]?secret|proxy[-_]?(?:user(?:name)?|password|token)|password|secret|token|sid|session(?:[-_]?id)?)\s*[:=]\s*)([^\s&;,]+)`),
	regexp.MustCompile(`(?i)\b(?:sk|rk|pk|ghp|github_pat)[-_][a-z0-9_-]+\b`),
}

var (
	structuredSecretPattern = regexp.MustCompile(`(?i)(["'](?:api[-_]?key|access[-_]?token|auth[-_]?token|client[-_]?secret|proxy[-_]?(?:user(?:name)?|password|token)|password|secret|token|sid|session(?:[-_]?id)?)["']\s*:\s*["'])([^"']*)(["'])`)
	sensitiveFieldPattern   = regexp.MustCompile(`(?i)(authorization|cookie|api[-_]?key|access[-_]?token|auth[-_]?token|client[-_]?secret|proxy[-_]?(?:user(?:name)?|password|token)|password|secret|token|sid|session(?:[-_]?id)?)`)
)

// Redact removes common credentials before data is persisted or reported.
func Redact(value string) string {
	if value == "" {
		return ""
	}
	value = normalizeControls(value)
	value = redactionPatterns[0].ReplaceAllString(value, "${1}[REDACTED]@")
	for _, pattern := range redactionPatterns[1:5] {
		value = pattern.ReplaceAllString(value, "${1}[REDACTED]")
	}
	value = structuredSecretPattern.ReplaceAllString(value, "${1}[REDACTED]${3}")
	return redactionPatterns[5].ReplaceAllString(value, "[REDACTED]")
}

// Preview redacts control-safe text and limits it to maxRunes plus an ellipsis.
func Preview(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	value = Redact(value)
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes]) + "…"
}

func normalizeControls(value string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 0x20 {
			return r
		}
		return ' '
	}, value)
}
