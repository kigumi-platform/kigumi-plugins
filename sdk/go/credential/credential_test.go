package credential

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	all := Use{Sources: []string{Token, AWS}, Username: true}
	tokenOnly := Use{Sources: []string{Token}}
	for _, c := range []struct {
		json string
		use  Use
		want string // in the error; "" when it is taken
	}{
		{`{}`, all, ""},
		{`{"source": "none"}`, tokenOnly, ""},
		{`{"source": "token", "token": {"file": "x", "username": "u"}}`, all, ""},
		{`{"source": "aws", "aws": {}}`, all, ""},
		{`{"source": "aws", "aws": {"roleArn": "arn:aws-cn:iam::123456789012:role/r", "externalId": "ab"}}`, all, ""},
		{`{"source": "vault"}`, all, `source "vault", one of none, token, aws`},
		{`{"source": "aws", "aws": {}}`, tokenOnly, "one of none, token"},
		{`{"source": "token"}`, all, "token is required with source token"},
		{`{"token": {"file": "x"}}`, all, "token is for source token, not none"},
		{`{"source": "aws", "aws": {}, "token": {"file": "x"}}`, all, "token is for source token, not aws"},
		{`{"source": "token", "token": {}}`, all, "token.file is required"},
		{`{"source": "token", "token": {"file": "../x"}}`, all, "not a path"},
		{`{"source": "token", "token": {"file": "x", "username": "u"}}`, tokenOnly, "token.username isn't taken here"},
		{`{"source": "aws", "aws": {"roleArn": "arn:aws:iam::1:user/x"}}`, all, "not a role's ARN"},
		{`{"source": "aws", "aws": {"externalId": "ab"}}`, all, "goes with aws.roleArn"},
		{`{"source": "aws", "aws": {"roleArn": "arn:aws:iam::123456789012:role/r", "externalId": "x"}}`, all, "2 to 1224"},
	} {
		var cfg Config
		if err := json.Unmarshal([]byte(c.json), &cfg); err != nil {
			t.Fatal(err)
		}
		err := cfg.Check("hosts.a.read", c.use)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.json, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "hosts.a.read.")):
			t.Errorf("%s: %v, want %q", c.json, err, c.want)
		}
	}
	var none Config
	none.Check("x", tokenOnly)
	if none.Set() || none.Source != None || none.TokenFile() != "" {
		t.Errorf("unset: %+v", none)
	}
}

// TestSchema ties the schema to the types: every block and field the
// schema has is one Config reads, and only the sources a use takes are in it.
func TestSchema(t *testing.T) {
	s := Schema("what for", Use{Sources: []string{Token, AWS}, Username: true}, map[string]string{None: "off", Token: "a file", AWS: "AWS"})
	props := s["properties"].(map[string]any)
	if got := props["source"].(map[string]any)["enum"]; !slices.Equal(got.([]string), []string{None, Token, AWS}) {
		t.Errorf("enum: %v", got)
	}
	if d := props["source"].(map[string]any)["description"]; d != "none: off; token: a file; aws: AWS" {
		t.Errorf("source description: %v", d)
	}
	full := Config{Source: AWS, Token: &TokenSource{File: "f", Username: "u"}, AWS: &AWSSource{RoleARN: "r", ExternalID: "e"}}
	b, _ := json.Marshal(full)
	var m map[string]any
	json.Unmarshal(b, &m)
	for name, p := range props {
		if _, ok := m[name]; !ok {
			t.Errorf("schema has %s, which Config doesn't read", name)
		}
		if sub, ok := p.(map[string]any)["properties"].(map[string]any); ok {
			for f := range sub {
				if _, ok := m[name].(map[string]any)[f]; !ok {
					t.Errorf("schema has %s.%s, which Config doesn't read", name, f)
				}
			}
		}
	}
	small := Schema("x", Use{Sources: []string{Token}}, nil)["properties"].(map[string]any)
	if _, ok := small[AWS]; ok {
		t.Error("aws in a token-only schema")
	}
	if _, ok := small[Token].(map[string]any)["properties"].(map[string]any)["username"]; ok {
		t.Error("username in a schema whose use doesn't take it")
	}
}
