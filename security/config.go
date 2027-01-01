package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/download"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

const (
	defScanWithin = 10
	maxScanWithin = 365
	defMaxAgeDays = 30
	maxMaxAgeDays = 365
	defLikely     = 0.1
	defFixNow     = 7
	defFixSoon    = 30
	defPlan       = 90
	maxFixWithin  = 730
	maxAcceptFor  = 3650
	maxGlobal     = 50
)

var (
	namespaceRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// defAcceptFor is for how many days a risk is accepted at most, by level.
	defAcceptFor = [4]int{later: 365, plan: 365, fixSoon: 90, fixNow: 14}
)

type config struct {
	GlobalNamespaces []string `json:"globalNamespaces"`
	Acceptance       struct {
		MaxDays struct {
			FixNow  *int `json:"fixNow"`
			FixSoon *int `json:"fixSoon"`
			Plan    *int `json:"plan"`
			Later   *int `json:"later"`
		} `json:"maxDays"`
		PlatformOnly    []string `json:"platformOnly"`
		FromTools       *bool    `json:"fromTools"`
		FromToolsFixNow bool     `json:"fromToolsFixNow"`
	} `json:"acceptance"`
	KEV        listConfig `json:"kev"`
	EPSS       listConfig `json:"epss"`
	ScanWithin *int       `json:"scanWithin"`
	MaxAgeDays *int       `json:"maxAgeDays"`
	Levels     struct {
		FixSoon struct {
			Likely     *float64            `json:"likely"`
			Severities []findings.Severity `json:"severities"`
		} `json:"fixSoon"`
	} `json:"levels"`
	FixWithin struct {
		FixNow  *int `json:"fixNow"`
		FixSoon *int `json:"fixSoon"`
		Plan    *int `json:"plan"`
	} `json:"fixWithin"`
	Notify struct {
		Topics []string `json:"topics"`
	} `json:"notify"`
}

// listConfig says where one of the public lists comes from.
type listConfig struct {
	Source string `json:"source"` // url, file or off
	URL    struct {
		Address string `json:"address"`
		CAFile  string `json:"caFile"`
	} `json:"url"`
	File struct {
		Path string `json:"path"`
	} `json:"file"`
}

const (
	sourceURL  = "url"
	sourceFile = "file"
	sourceOff  = "off"
)

func (c *listConfig) check(name, public string) error {
	switch c.Source {
	case "":
		c.Source = sourceURL
	case sourceURL, sourceFile, sourceOff:
	default:
		return fmt.Errorf("%s.source: %q is not one of url, file, off", name, c.Source)
	}
	if c.Source != sourceURL && (c.URL.Address != "" || c.URL.CAFile != "") {
		return fmt.Errorf("%s.url is only for source url, not %s", name, c.Source)
	}
	if c.Source != sourceFile && c.File.Path != "" {
		return fmt.Errorf("%s.file is only for source file, not %s", name, c.Source)
	}
	switch c.Source {
	case sourceURL:
		if c.URL.Address == "" {
			c.URL.Address = public
		}
		if err := download.CheckAddress(c.URL.Address); err != nil {
			return fmt.Errorf("%s.url.address: %w", name, err)
		}
	case sourceFile:
		if c.File.Path == "" {
			return fmt.Errorf("%s.file.path: name the file", name)
		}
	}
	return nil
}

func (c *listConfig) origin() string {
	switch c.Source {
	case sourceFile:
		return "file:" + c.File.Path
	case sourceOff:
		return ""
	}
	return c.URL.Address
}

func (c *config) list(name string) *listConfig {
	if name == listKEV {
		return &c.KEV
	}
	return &c.EPSS
}

// within are the days to fix a problem, by level.
func (c *config) within() [4]int {
	return [4]int{plan: *c.FixWithin.Plan, fixSoon: *c.FixWithin.FixSoon, fixNow: *c.FixWithin.FixNow}
}

// acceptFor are the days a risk can be accepted for, by level.
func (c *config) acceptFor() []int {
	m := &c.Acceptance.MaxDays
	return []int{later: *m.Later, plan: *m.Plan, fixSoon: *m.FixSoon, fixNow: *m.FixNow}
}

// platformOnly are the levels at which only administrators can decide.
func (c *config) platformOnly() (out []level) {
	for _, name := range c.Acceptance.PlatformOnly {
		out = append(out, level(slices.Index(levelNames[:], name)))
	}
	return out
}

// byTool says whether what somebody decided in a tool counts at level l.
func (c *config) byTool(l level) bool {
	return *c.Acceptance.FromTools && (l != fixNow || c.Acceptance.FromToolsFixNow)
}

func parseConfig(raw []byte) (*config, error) {
	c := &config{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	number := func(name string, v **int, def, most int) error {
		if *v == nil {
			*v = &def
		} else if **v < 1 || **v > most {
			return fmt.Errorf("%s: 1 to %d", name, most)
		}
		return nil
	}
	accept := &c.Acceptance
	err := errors.Join(number("acceptance.maxDays.fixNow", &accept.MaxDays.FixNow, defAcceptFor[fixNow], maxAcceptFor),
		number("acceptance.maxDays.fixSoon", &accept.MaxDays.FixSoon, defAcceptFor[fixSoon], maxAcceptFor),
		number("acceptance.maxDays.plan", &accept.MaxDays.Plan, defAcceptFor[plan], maxAcceptFor),
		number("acceptance.maxDays.later", &accept.MaxDays.Later, defAcceptFor[later], maxAcceptFor),
		c.KEV.check(listKEV, publicKEV), c.EPSS.check(listEPSS, publicEPSS),
		number("scanWithin", &c.ScanWithin, defScanWithin, maxScanWithin), number("maxAgeDays", &c.MaxAgeDays, defMaxAgeDays, maxMaxAgeDays),
		number("fixWithin.fixNow", &c.FixWithin.FixNow, defFixNow, maxFixWithin), number("fixWithin.fixSoon", &c.FixWithin.FixSoon, defFixSoon, maxFixWithin),
		number("fixWithin.plan", &c.FixWithin.Plan, defPlan, maxFixWithin))
	if err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if w := c.within(); w[fixNow] > w[fixSoon] || w[fixSoon] > w[plan] {
		return nil, errors.New("invalid config: fixWithin: fixNow can't be longer than fixSoon, nor fixSoon than plan")
	}
	if accept.FromTools == nil {
		yes := true
		accept.FromTools = &yes
	}
	if accept.PlatformOnly == nil {
		accept.PlatformOnly = []string{fixNow.String()}
	}
	for i, l := range accept.PlatformOnly {
		if !slices.Contains(levelNames[:], l) || slices.Contains(accept.PlatformOnly[:i], l) {
			return nil, fmt.Errorf("invalid config: acceptance.platformOnly[%d]: %q is no level, or there twice", i, l)
		}
	}
	if len(c.GlobalNamespaces) > maxGlobal {
		return nil, fmt.Errorf("invalid config: globalNamespaces: at most %d", maxGlobal)
	}
	for i, ns := range c.GlobalNamespaces {
		if !namespaceRE.MatchString(ns) {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: %q is not a namespace", i, ns)
		}
		if ns == "default" {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: default cannot be global: anyone who may add an entity there could accept any risk of the company; use a namespace only those who run kigumi may write to, such as kigumi-system", i)
		}
	}
	soon := &c.Levels.FixSoon
	if soon.Likely == nil {
		likely := defLikely
		soon.Likely = &likely
	} else if !(*soon.Likely > 0 && *soon.Likely <= 1) {
		return nil, errors.New("invalid config: levels.fixSoon.likely: over 0, up to 1")
	}
	if soon.Severities == nil {
		soon.Severities = []findings.Severity{findings.Critical}
	}
	for i, s := range soon.Severities {
		if !slices.Contains(findings.Severities, s) || slices.Contains(soon.Severities[:i], s) {
			return nil, fmt.Errorf("invalid config: levels.fixSoon.severities[%d]: %q is no severity, or there twice", i, s)
		}
	}
	if c.Notify.Topics == nil {
		c.Notify.Topics = topicIDs()
	}
	for i, t := range c.Notify.Topics {
		if !slices.Contains(topicIDs(), t) || slices.Contains(c.Notify.Topics[:i], t) {
			return nil, fmt.Errorf("invalid config: notify.topics[%d]: %q is no topic, or there twice", i, t)
		}
	}
	return c, nil
}
