package secretstore

import (
	"regexp"
	"strings"
	"testing"
)

func testConn(allow ...Rule) Connection {
	re := regexp.MustCompile(`[A-Za-z0-9_.-]+`)
	return Connection{Name: "vault", Title: "Vault", Allow: allow,
		Parameters: []Parameter{{Name: "mount", Pattern: re, Required: true}, {Name: "role", Pattern: re, Required: true}},
		Defaults:   map[string]string{"mount": "secret", "role": "kigumi"}}
}

// TestLimits is who can use what: each case is one store against rules, and
// why it is refused, "" when it is allowed.
func TestLimits(t *testing.T) {
	team := Rule{Owners: []string{"default/*"}, Paths: []string{"teams/{owner.name}"}, Parameters: map[string][]string{"role": {"kigumi-{owner.name}"}}}
	pay := map[string]string{"role": "kigumi-payments"}
	every := Rule{Owners: []string{"*/*"}, Paths: []string{"ns/{owner.namespace}/{owner.name}"}}
	joined := Rule{Owners: []string{"*/*"}, Paths: []string{"{owner.namespace}--{owner.name}"}}
	for name, c := range map[string]struct {
		rules  []Rule
		owner  string
		path   string
		params map[string]string
		reason string
		field  string
	}{
		"its folder":              {[]Rule{team}, "payments", "teams/payments", pay, "", ""},
		"under it":                {[]Rule{team}, "group:default/payments", "teams/payments/prod/eu", pay, "", ""},
		"owner in capitals":       {[]Rule{team}, "Payments", "teams/payments", pay, "", ""},
		"another's folder":        {[]Rule{team}, "payments", "teams/checkout", pay, OutsideLimits, "spec.path"},
		"a folder that starts so": {[]Rule{team}, "pay", "teams/payments", pay, OutsideLimits, "spec.path"},
		"above it":                {[]Rule{team}, "payments", "teams", pay, OutsideLimits, "spec.path"},
		"no path":                 {[]Rule{team}, "payments", "", pay, OutsideLimits, "spec.path"},
		"up and out":              {[]Rule{team}, "payments", "teams/payments/../checkout", pay, BadPath, "spec.path"},
		"other capitals":          {[]Rule{team}, "payments", "Teams/payments", pay, OutsideLimits, "spec.path"},
		"another's role":          {[]Rule{team}, "payments", "teams/payments", map[string]string{"role": "kigumi-checkout"}, OutsideLimits, "spec.parameters.role"},
		// The default is outside this rule's roles: it is no way around them.
		"default role not listed":   {[]Rule{team}, "payments", "teams/payments", nil, OutsideLimits, "spec.parameters.role"},
		"mount not the default":     {[]Rule{team}, "payments", "teams/payments", map[string]string{"role": "kigumi-payments", "mount": "other"}, OutsideLimits, "spec.parameters.mount"},
		"another namespace":         {[]Rule{team}, "team-a/payments", "teams/payments", pay, OutsideLimits, "spec.connection"},
		"a person":                  {[]Rule{every}, "user:default/payments", "ns/default/payments", nil, OutsideLimits, "spec.owner"},
		"no owner":                  {[]Rule{every}, "", "ns/default/payments", nil, OutsideLimits, "spec.owner"},
		"no rules":                  {nil, "payments", "teams/payments", nil, OutsideLimits, "spec.connection"},
		"unknown parameter":         {[]Rule{every}, "payments", "ns/default/payments", map[string]string{"address": "https://evil.example.com"}, BadParameter, "spec.parameters.address"},
		"a parameter with a slash":  {[]Rule{every}, "payments", "ns/default/payments", map[string]string{"mount": "secret/../x"}, BadParameter, "spec.parameters.mount"},
		"an empty parameter":        {[]Rule{every}, "payments", "ns/default/payments", map[string]string{"role": ""}, BadParameter, "spec.parameters.role"},
		"a line after a parameter":  {[]Rule{every}, "payments", "ns/default/payments", map[string]string{"mount": "secret\n"}, BadParameter, "spec.parameters.mount"},
		"namespaces apart":          {[]Rule{every}, "a/pay", "ns/a/pay", nil, "", ""},
		"namespaces apart, other's": {[]Rule{every}, "a/pay", "ns/b/pay", nil, OutsideLimits, "spec.path"},
		"joined":                    {[]Rule{joined}, "a/b", "a--b", nil, "", ""},
		"joined, not by a dash":     {[]Rule{joined}, "a-b/c", "a-b--c", nil, "", ""},
		// a--b/c and a/b--c would both be a--b--c.
		"joined, in doubt 1": {[]Rule{joined}, "a--b/c", "a--b--c", nil, OutsideLimits, "spec.path"},
		"joined, in doubt 2": {[]Rule{joined}, "a/b--c", "a--b--c", nil, OutsideLimits, "spec.path"},
		"the whole mount":    {[]Rule{{Owners: []string{"platform"}, Paths: []string{WholeBackend}}}, "platform", "", nil, "", ""},
		// One rule has the path and another the role: neither has both.
		"two rules, half each": {[]Rule{
			{Owners: []string{"payments"}, Paths: []string{"prod"}, Parameters: map[string][]string{"role": {"strong"}}},
			{Owners: []string{"payments"}, Paths: []string{"dev"}, Parameters: map[string][]string{"role": {"weak"}}},
		}, "payments", "prod", map[string]string{"role": "weak"}, OutsideLimits, "spec.parameters.role"},
	} {
		t.Run(name, func(t *testing.T) {
			conn := testConn(c.rules...)
			if err := conn.Check(); err != nil {
				t.Fatal(err)
			}
			st, bad := conn.resolve("secretstore:default/x", storeSpec{Owner: c.owner, Connection: "vault", Path: c.path, Parameters: c.params})
			switch {
			case c.reason == "" && bad != nil:
				t.Fatalf("refused: %+v", bad)
			case c.reason == "" && (st.Path != c.path || st.Parameters["mount"] != "secret"):
				t.Fatalf("store %+v", st)
			case c.reason != "" && (bad == nil || bad.Reason != c.reason || bad.Field != c.field):
				t.Fatalf("got %+v, %+v", st, bad)
			case c.reason != "" && (st.Path != "" || st.Parameters != nil):
				t.Fatalf("a refused store came along: %+v", st)
			}
		})
	}
}

// TestRules is what an administrator cannot write.
func TestRules(t *testing.T) {
	for want, r := range map[string]Rule{
		"owners is required":          {Paths: []string{"a"}},
		"paths is required":           {Owners: []string{"a"}},
		"write the namespace too":     {Owners: []string{"*"}, Paths: []string{"a"}},
		"is not a group":              {Owners: []string{"user:default/bob"}, Paths: []string{"a"}},
		"no . or ..":                  {Owners: []string{"a"}, Paths: []string{"a/../b"}},
		"no / at its start or end":    {Owners: []string{"a"}, Paths: []string{"/a"}},
		"no *":                        {Owners: []string{"a"}, Paths: []string{"teams/*"}},
		"the placeholders are":        {Owners: []string{"a"}, Paths: []string{"teams/{team}"}},
		"several namespaces, so":      {Owners: []string{"*/*"}, Paths: []string{"teams/{owner.name}"}},
		"needs {owner.namespace} too": {Owners: []string{"x/a", "y/a"}, Paths: []string{"teams/{owner.name}"}},
		"two groups with one name":    {Owners: []string{"team-*/a"}, Paths: []string{"{owner.namespace}"}, Parameters: map[string][]string{"role": {"kigumi-{owner.name}"}}},
		"only -, _ or . between the":  {Owners: []string{"*/*"}, Paths: []string{"{owner.namespace}{owner.name}"}},
		"only -, _ or . between":      {Owners: []string{"*/*"}, Paths: []string{"{owner.namespace}-team-{owner.name}"}},
		"name at least one":           {Owners: []string{"a"}, Paths: []string{"a"}, Parameters: map[string][]string{"role": {}}},
		"no store could have it":      {Owners: []string{"a"}, Paths: []string{"a"}, Parameters: map[string][]string{"mount": {"secret/"}}},
		"each placeholder once":       {Owners: []string{"a"}, Paths: []string{"{owner.name}-{owner.name}"}},
		"is not a parameter":          {Owners: []string{"a"}, Paths: []string{"a"}, Parameters: map[string][]string{"region": {"eu"}}},
	} {
		if err := testConn(r).Check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	two := testConn(Rule{Owners: []string{"default/*"}, Paths: []string{"t/{owner.name}"}}, Rule{Owners: []string{"team-a/*"}, Paths: []string{"t/{owner.name}/x"}})
	if err := two.Check(); err == nil || !strings.Contains(err.Error(), "allow[1]") {
		t.Errorf("two rules that share a folder: %v", err)
	}
	c := testConn()
	c.Defaults["mount"] = "a/../b"
	if c.Check() == nil {
		t.Error("a default that isn't valid was taken")
	}
}
