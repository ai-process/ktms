package logger

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// A key in any log line is gone before a writer sees it.
func TestRedactingWriter(t *testing.T) {
	var buf bytes.Buffer
	l := zerolog.New(redactingWriter{zerolog.MultiLevelWriter(&buf)})
	key := "ktms_" + strings.Repeat("0f", 32)
	l.Warn().Str("id", key).Msg("no client key " + key)
	if strings.Contains(buf.String(), key[5:21]) || strings.Count(buf.String(), "<key redacted>") != 2 {
		t.Fatalf("log line: %s", buf.String())
	}
}
