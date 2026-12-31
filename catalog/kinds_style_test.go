package main

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// TestKindIconsServed: a browser draws kinds.svg only when it is served as an
// image.
func TestKindIconsServed(t *testing.T) {
	s, _ := extServer(t)
	rec := get(s, "/catalog/assets/kinds.svg")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(rec.Body.String(), `id="kind-component"`) {
		t.Errorf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// TestKindStyles checks that every built-in kind has its own colour and
// graph icon, so a kind added to the contract is not drawn as another
// group's.
func TestKindStyles(t *testing.T) {
	layout, _ := templateFS.ReadFile("templates/layout.html")
	icons, _ := webFS.ReadFile("web/kinds.svg")
	for _, k := range catalogspec.Kinds {
		k := strings.ToLower(k)
		if st := (*kindStyles)(nil).style(k); st.Class != "kind-"+k || st.Icon != "#kind-"+k {
			t.Errorf("%s is drawn as %+v", k, st)
		}
		if !strings.Contains(string(layout), ".kind-"+k+" { --c: ") {
			t.Errorf("no colour for %s in layout.html", k)
		}
		if !strings.Contains(string(icons), `<symbol id="kind-`+k+`"`) {
			t.Errorf("no icon for %s in web/kinds.svg", k)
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
	if len(ks.clashes) != 0 {
		t.Errorf("groups sharing a tone clash: %q", ks.clashes)
	}

	// More groups than tones have to share, which nobody has to fix.
	var many []string
	for i := range len(groupTones) + 1 {
		many = append(many, fmt.Sprintf("x-kigumi-kind: Thing\nx-kigumi-api-version: g%d.kigumi/v1\nx-kigumi-icon: key", i))
	}
	if ks, err := newKindStyles(styleKinds(t, many...), nil); err != nil || len(ks.clashes) != 0 {
		t.Errorf("%d groups: %v, %v", len(many), ks, err)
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

// TestKindColours holds what layout.html says of the kinds' colours: each,
// light and dark, passes WCAG AA as badge text (its colour mixed into the
// text on its tint, as .k-badge.kind draws it) and as an icon (3:1) on
// its theme's surface and page, and no two built-in kinds' are too alike
// to tell apart.
func TestKindColours(t *testing.T) {
	layout, _ := templateFS.ReadFile("templates/layout.html")
	re := regexp.MustCompile(`\.kind-([a-z-]+) \{ --c: light-dark\((#[0-9a-f]{6}), (#[0-9a-f]{6})\); \}`)
	themes := []struct {
		name         string
		fg, surf, bg string
		pick         int
	}{{"light", "#18181b", "#ffffff", "#fafafa", 2}, {"dark", "#ececf0", "#131316", "#0c0c0e", 3}}
	matches := re.FindAllStringSubmatch(string(layout), -1)
	if len(matches) < len(catalogspec.Kinds)+1+len(groupTones) {
		t.Fatalf("%d colours in layout.html", len(matches))
	}
	for _, m := range matches {
		for _, th := range themes {
			c := m[th.pick]
			for _, ground := range []string{th.surf, th.bg} {
				if r := contrast(c, ground); r < 3 {
					t.Errorf("%s %s: icon %s on %s is %.2f:1, want 3", m[1], th.name, c, ground, r)
				}
				text, tint := mixOklab(c, th.fg, 0.72), mixOklab(c, ground, 0.12)
				if r := contrast(text, tint); r < 4.5 {
					t.Errorf("%s %s: badge text is %.2f:1, want 4.5", m[1], th.name, r)
				}
			}
		}
	}
	// Built-in kinds: far enough apart in OKLab to tell apart.
	for _, th := range themes {
		for i, a := range matches {
			for _, b := range matches[i+1:] {
				if !slices.Contains(catalogspec.Kinds, titleKind(a[1])) || !slices.Contains(catalogspec.Kinds, titleKind(b[1])) {
					continue
				}
				if d := deltaOklab(a[th.pick], b[th.pick]); d < 0.05 {
					t.Errorf("%s: %s and %s are %.3f apart, want 0.05", th.name, a[1], b[1], d)
				}
			}
		}
	}
}

func titleKind(k string) string {
	for _, kind := range catalogspec.Kinds {
		if strings.ToLower(kind) == k {
			return kind
		}
	}
	return ""
}

func srgb(h string) [3]float64 {
	var out [3]float64
	for i := range 3 {
		v, _ := strconv.ParseUint(h[1+2*i:3+2*i], 16, 8)
		out[i] = float64(v) / 255
	}
	return out
}

func toLinear(c float64) float64 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func fromLinear(c float64) float64 {
	c = max(0, min(1, c))
	if c <= 0.0031308 {
		return 12.92 * c
	}
	return 1.055*math.Pow(c, 1/2.4) - 0.055
}

func luminance(c [3]float64) float64 {
	return 0.2126*toLinear(c[0]) + 0.7152*toLinear(c[1]) + 0.0722*toLinear(c[2])
}

func contrastOf(a, b [3]float64) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

func contrast(a, b any) float64 { return contrastOf(rgbOf(a), rgbOf(b)) }

func rgbOf(v any) [3]float64 {
	if s, ok := v.(string); ok {
		return srgb(s)
	}
	return v.([3]float64)
}

func oklab(c [3]float64) [3]float64 {
	r, g, b := toLinear(c[0]), toLinear(c[1]), toLinear(c[2])
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	return [3]float64{0.2104542553*l + 0.7936177850*m - 0.0040720468*s, 1.9779984951*l - 2.4285922050*m + 0.4505937099*s, 0.0259040371*l + 0.7827717662*m - 0.8086757660*s}
}

func fromOklab(c [3]float64) [3]float64 {
	l := math.Pow(c[0]+0.3963377774*c[1]+0.2158037573*c[2], 3)
	m := math.Pow(c[0]-0.1055613458*c[1]-0.0638541728*c[2], 3)
	s := math.Pow(c[0]-0.0894841775*c[1]-1.2914855480*c[2], 3)
	return [3]float64{fromLinear(4.0767416621*l - 3.3077115913*m + 0.2309699292*s), fromLinear(-1.2684380046*l + 2.6097574011*m - 0.3413193965*s), fromLinear(-0.0041960863*l - 0.7034186147*m + 1.7076147010*s)}
}

// mixOklab is CSS color-mix(in oklab, a p, b).
func mixOklab(a, b string, p float64) [3]float64 {
	x, y := oklab(srgb(a)), oklab(srgb(b))
	return fromOklab([3]float64{x[0]*p + y[0]*(1-p), x[1]*p + y[1]*(1-p), x[2]*p + y[2]*(1-p)})
}

func deltaOklab(a, b string) float64 {
	x, y := oklab(srgb(a)), oklab(srgb(b))
	return math.Sqrt((x[0]-y[0])*(x[0]-y[0]) + (x[1]-y[1])*(x[1]-y[1]) + (x[2]-y[2])*(x[2]-y[2]))
}

// TestShippedKindIcons: the kinds that kigumi's plugins ship name icons there
// are, or the catalog would refuse them, and no two of one group look the
// same, which it would report as a problem.
func TestShippedKindIcons(t *testing.T) {
	files, err := filepath.Glob("../*/schemas/*.yml")
	if err != nil || len(files) < 5 {
		t.Fatal(files, err)
	}
	field := func(b []byte, name string) string {
		_, v, _ := strings.Cut("\n"+string(b), "\n"+name+": ")
		v, _, _ = strings.Cut(v, "\n")
		return strings.TrimSpace(v)
	}
	has := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		group, _, _ := strings.Cut(field(b, "x-kigumi-api-version"), "/")
		icon := field(b, "x-kigumi-icon")
		if group == "" || icon == "" {
			continue
		}
		if !slices.Contains(spec.Icons, icon) {
			t.Errorf("%s: no icon %s", f, icon)
		}
		if other := has[group+" "+icon]; other != "" {
			t.Errorf("%s and %s of %s both have the icon %s", other, f, group, icon)
		}
		has[group+" "+icon] = f
	}
}
