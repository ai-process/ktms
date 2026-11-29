package declarative

import (
	"strings"
	"testing"
)

// A key used where a name goes is refused, and the error does not quote it.
func TestValidateRefusesAKeyAsAName(t *testing.T) {
	key := "ktms_" + strings.Repeat("0f", 32)
	c, err := Parse([]byte(`api_version: ktms.ai-process.dev/v1alpha1
api_keys:
  - name: ` + key + `
    scopes: [generate]
vendor_keys:
  - api_key_name: ` + key + `
    vendor: openai
    plain_key_env: OPENAI_KEY
spend_limits:
  - subject_type: key
    subject_id: ` + key + `
    period: month
    limit_usd: 5
`))
	if err == nil {
		err = c.Validate()
	}
	if err == nil {
		t.Fatal("a key as a name was accepted")
	}
	for _, want := range []string{"api_keys[0]: name is a key itself", "vendor_keys[0]: api_key_name is a key itself", "spend_limits[0]: subject_id is a key itself"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	if strings.Contains(err.Error(), key[5:21]) {
		t.Errorf("the key is quoted: %v", err)
	}
}
