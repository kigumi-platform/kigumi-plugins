package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
)

type config struct {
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
	err := errors.Join(c.KEV.check(listKEV, publicKEV), c.EPSS.check(listEPSS, publicEPSS),
		number("scanWithin", &c.ScanWithin, defScanWithin, maxScanWithin), number("maxAgeDays", &c.MaxAgeDays, defMaxAgeDays, maxMaxAgeDays),
		number("fixWithin.fixNow", &c.FixWithin.FixNow, defFixNow, maxFixWithin), number("fixWithin.fixSoon", &c.FixWithin.FixSoon, defFixSoon, maxFixWithin),
		number("fixWithin.plan", &c.FixWithin.Plan, defPlan, maxFixWithin))
	if err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if w := c.within(); w[fixNow] > w[fixSoon] || w[fixSoon] > w[plan] {
		return nil, errors.New("invalid config: fixWithin: fixNow can't be longer than fixSoon, nor fixSoon than plan")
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
	return c, nil
}
