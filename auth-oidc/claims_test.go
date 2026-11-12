package main

import (
	"testing"
)

// Claim rules keep out accounts the provider vouches for but that may not
// sign in here, such as anyone with a Google account.
func TestClaimRules(t *testing.T) {
	tests := []struct {
		name   string
		config map[string]any
		claims map[string]any
		user   string // "" for refused
	}{
		{"allow matches", map[string]any{"allow": map[string]any{"hd": []string{"corp.example"}}}, map[string]any{"hd": "corp.example"}, "carol"},
		{"allow other value", map[string]any{"allow": map[string]any{"hd": []string{"corp.example"}}}, map[string]any{"hd": "other.example"}, ""},
		{"allow claim missing", map[string]any{"allow": map[string]any{"hd": []string{"corp.example"}}}, nil, ""},
		{"allow in an array claim", map[string]any{"allow": map[string]any{"roles": []string{"kigumi"}}}, map[string]any{"roles": []any{"other", "kigumi"}}, "carol"},
		{"allow every claim", map[string]any{"allow": map[string]any{"hd": []string{"corp.example"}, "tid": []string{"t1"}}}, map[string]any{"hd": "corp.example", "tid": "t2"}, ""},
		{"email domain", map[string]any{"emailDomains": []string{"example.com"}}, map[string]any{"email_verified": true}, "carol"},
		{"email domain unverified", map[string]any{"emailDomains": []string{"example.com"}}, map[string]any{"email_verified": false}, ""},
		{"email domain other", map[string]any{"emailDomains": []string{"corp.example"}}, map[string]any{"email_verified": true}, ""},
		{"email as user name", map[string]any{"usernameClaim": "email", "emailDomains": []string{"Example.com"}}, map[string]any{"email_verified": true}, "carol"},
		{"email as user name, several domains", map[string]any{"usernameClaim": "email", "emailDomains": []string{"corp.example", "example.com"}}, map[string]any{"email_verified": true}, "carol"},
		{"email as user name unverified", map[string]any{"usernameClaim": "email", "emailDomains": []string{"example.com"}}, nil, ""},
		{"email as user name of another domain", map[string]any{"usernameClaim": "email", "emailDomains": []string{"example.com"}}, map[string]any{"email_verified": true, "email": "carol@evil.example"}, ""},
		{"user name with a domain", map[string]any{"usernameClaim": "upn", "usernameDomains": []string{"corp.example"}}, map[string]any{"upn": "Carol.Smith@corp.example"}, "carol.smith"},
		{"user name with @ and no domain set", map[string]any{"usernameClaim": "upn"}, map[string]any{"upn": "carol@corp.example"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newTestEnv(t, tt.config)
			rec := env.signIn(tt.claims, nil)
			if tt.user == "" {
				if rec.Code != 403 {
					t.Fatalf("signed in: %d %s", rec.Code, rec.Body)
				}
				return
			}
			if rec.Code != 303 {
				t.Fatalf("refused: %d %s", rec.Code, rec.Body)
			}
			if id, _ := env.core.lastTicket()["identity"].(map[string]any); id["sub"] != tt.user {
				t.Errorf("signed in as %v, want %s", id["sub"], tt.user)
			}
		})
	}
}

func TestClaimRulesConfig(t *testing.T) {
	s := newBareServer(t, testBase)
	ok := `"issuer":"https://idp.example","clientId":"kigumi"`
	for _, bad := range []string{
		`{` + ok + `,"usernameClaim":"email"}`,
		`{` + ok + `,"usernameDomains":["not a domain"]}`,
		`{` + ok + `,"usernameDomains":["@corp.example"]}`,
		`{` + ok + `,"allow":{"hd":[]}}`,
		`{` + ok + `,"allow":{"hd":[""]}}`,
		`{` + ok + `,"allow":{"":["x"]}}`,
		`{` + ok + `,"emailDomains":["corp"]}`,
	} {
		if err := s.applyConfig([]byte(bad)); err == nil {
			t.Errorf("config %s accepted", bad)
		}
	}
	if err := s.applyConfig([]byte(`{` + ok + `,"usernameClaim":"email","emailDomains":["Corp.Example"],"allow":{"hd":["corp.example"]}}`)); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := s.current(); len(cfg.UsernameDomains) != 1 || cfg.UsernameDomains[0] != "corp.example" {
		t.Errorf("usernameDomains %q", cfg.UsernameDomains)
	}
}
