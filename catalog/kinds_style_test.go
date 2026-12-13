package main

import (
	"maps"
	"strings"
	"testing"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// TestKindStyles checks that every built-in kind has its own colour and
// graph icon, so a kind added to the contract is not drawn as another
// group's.
func TestKindStyles(t *testing.T) {
	layout, _ := templateFS.ReadFile("templates/layout.html")
	relations, _ := templateFS.ReadFile("templates/relations.html")
	for _, k := range catalogspec.Kinds {
		k := strings.ToLower(k)
		if st := (*kindStyles)(nil).style(k); st.Class != "kind-"+k || st.Icon != "#kind-"+k {
			t.Errorf("%s is drawn as %+v", k, st)
		}
		if !strings.Contains(string(layout), ".kind-"+k+" { --c: ") {
			t.Errorf("no colour for %s in layout.html", k)
		}
		if !strings.Contains(string(relations), `<symbol id="kind-`+k+`"`) {
			t.Errorf("no icon for %s in relations.html", k)
		}
	}
	if (*kindStyles)(nil).style("policy.rbac.kigumi") != otherStyle {
		t.Error("a kind not loaded is not grey")
	}
	for _, tone := range groupTones {
		if !strings.Contains(string(layout), ".kind-tone-"+tone+" { --c: light-dark(") {
			t.Errorf("no colour for the tone %s in layout.html", tone)
		}
	}
}

func styleKinds(t *testing.T, srcs ...string) *catalogspec.KindSet {
	t.Helper()
	var kinds []catalogspec.Kind
	for _, src := range srcs {
		k, err := catalogspec.ParseKind([]byte(src + "\ntype: object"))
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, k)
	}
	set, err := catalogspec.NewKindSet(kinds...)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// TestKindStylesGroups: a group's kinds share a tone and show their own
// icons; up to as many groups as tones differ; the operator's settings win;
// clashes are told.
func TestKindStylesGroups(t *testing.T) {
	kinds := styleKinds(t,
		"x-kigumi-kind: Role\nx-kigumi-api-version: rbac.kigumi/v1\nx-kigumi-icon: key",
		"x-kigumi-kind: Policy\nx-kigumi-api-version: rbac.kigumi/v1\nx-kigumi-icon: shield",
		"x-kigumi-kind: Rule\nx-kigumi-api-version: validation.kigumi/v1\nx-kigumi-icon: check",
		"x-kigumi-kind: Hook\nx-kigumi-api-version: notify.kigumi/v1",
		"x-kigumi-kind: Pipe\nx-kigumi-api-version: notify.kigumi/v1")
	ks, err := newKindStyles(kinds, nil)
	if err != nil {
		t.Fatal(err)
	}
	role, policy, rule := ks.style("role.rbac.kigumi"), ks.style("policy.rbac.kigumi"), ks.style("Rule.validation.kigumi")
	if role.Class != policy.Class || role.Class == rule.Class || !strings.HasPrefix(role.Class, "kind-tone-") {
		t.Errorf("role %+v, policy %+v, rule %+v", role, policy, rule)
	}
	if role.Icon != "/_kigumi/ui/icons.svg#i-key" || ks.style("hook.notify.kigumi").Icon != "#kind-other" {
		t.Errorf("icons: %+v %+v", role, ks.style("hook.notify.kigumi"))
	}
	if again, _ := newKindStyles(kinds, nil); !maps.Equal(again.by, ks.by) {
		t.Error("the same kinds got other tones")
	}
	if len(ks.clashes) != 1 || !strings.Contains(ks.clashes[0], "notify.kigumi kinds Hook and Pipe have no icon") {
		t.Errorf("clashes %q", ks.clashes)
	}

	// The operator's settings: a group's tone, a kind's icon.
	ks, err = newKindStyles(kinds, map[string]styleOverride{
		"rbac.kigumi":        {Tone: "clay"},
		"validation.kigumi":  {Tone: "clay"},
		"hook.notify.kigumi": {Icon: "webhook"},
		"notify.kigumi":      {Icon: "bell"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ks.style("role.rbac.kigumi").Class != "kind-tone-clay" || ks.style("hook.notify.kigumi").Icon != "/_kigumi/ui/icons.svg#i-webhook" ||
		ks.style("pipe.notify.kigumi").Icon != "/_kigumi/ui/icons.svg#i-bell" || ks.style("role.rbac.kigumi").Icon != "/_kigumi/ui/icons.svg#i-key" {
		t.Errorf("overrides: %+v", ks.by)
	}
	if len(ks.clashes) != 1 || !strings.Contains(ks.clashes[0], "rbac.kigumi and validation.kigumi share the tone clay") {
		t.Errorf("clashes %q", ks.clashes)
	}

	for over, want := range map[string]styleOverride{
		"component":           {Tone: "clay"},
		"ticket.acme.com":     {Tone: "clay"},
		"rbac.kigumi":         {},
		"role.rbac.kigumi":    {Icon: "rocket-ship"},
		"policy.rbac.kigumi ": {Tone: "clay"},
		"validation.kigumi":   {Tone: "teal"},
	} {
		if _, err := newKindStyles(kinds, map[string]styleOverride{over: want}); err == nil || !strings.HasPrefix(err.Error(), "kindStyles.") {
			t.Errorf("%s %+v: %v", over, want, err)
		}
	}
}
