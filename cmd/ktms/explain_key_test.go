package main

import (
	"bytes"
	"strings"
	"testing"
)

// A client key pasted where its name goes never leaves the CLI.
func TestExplainRequestRefusesAKey(t *testing.T) {
	key := "llm_" + strings.Repeat("0f", 32)
	_, err := explainRequest(key, "", "", false, nil, "", "", nil, "")
	if err == nil || strings.Contains(err.Error(), key[4:20]) {
		t.Fatalf("err = %v", err)
	}
	if _, err := explainRequest("pipeline-1790774610", "", "", false, nil, "", "", nil, ""); err != nil {
		t.Fatalf("a name: %v", err)
	}
}

// Every command refuses a key as an argument before dialing, and says so
// without quoting it.
func TestCommandsRefuseAKeyArgument(t *testing.T) {
	t.Setenv("KTMS_ADDR", "127.0.0.1:1")
	t.Setenv("KTMS_ADMIN_KEY", "x")
	key := "ktms_" + strings.Repeat("0f", 32)
	for _, args := range [][]string{
		{"route", "explain", key},
		{"keys", "revoke", key, "--yes"},
		{"node-keys", "revoke", " " + key},
		{"vendor-keys", "delete", key, "openai"},
	} {
		var out, errOut bytes.Buffer
		code := run(args, strings.NewReader(""), &out, &errOut)
		if code != exitUsage || strings.Contains(out.String()+errOut.String(), key[5:21]) || !strings.Contains(errOut.String(), "is a key itself") {
			t.Errorf("%v: code %d, stderr %q", args[:2], code, errOut.String())
		}
	}
}
