// Package keytext recognises Keystone's plain keys in text, so errors and logs
// that quote what a caller sent never carry one. It imports nothing of ours:
// the logger uses it.
package keytext

import (
	"bytes"
	"regexp"
	"strings"
)

// Our keys: a prefix, an optional kind (node_, local_, admin_ from install.sh),
// then 32 or more hex digits.
var (
	whole    = regexp.MustCompile(`^(?:ktms|llm)_(?:[a-z]+_)?[0-9a-fA-F]{32,}$`)
	anywhere = regexp.MustCompile(`(?:ktms|llm)_(?:[a-z]+_)?[0-9a-fA-F]{32,}`)
)

// Redacted is what Redact puts in a key's place.
const Redacted = "<key redacted>"

// LooksLikeKey tells whether s, surrounding whitespace aside, is a plain key
// rather than a key's name.
func LooksLikeKey(s string) bool {
	return whole.MatchString(strings.TrimSpace(s))
}

// Redact replaces every plain key in s.
func Redact(s string) string {
	if !strings.Contains(s, "ktms_") && !strings.Contains(s, "llm_") {
		return s
	}
	return anywhere.ReplaceAllString(s, Redacted)
}

// RedactBytes is Redact for a log line; it returns p itself when p has no key.
func RedactBytes(p []byte) []byte {
	if !bytes.Contains(p, []byte("ktms_")) && !bytes.Contains(p, []byte("llm_")) {
		return p
	}
	return anywhere.ReplaceAll(p, []byte(Redacted))
}
