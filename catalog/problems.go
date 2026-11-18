package main

import "strconv"

// problemRow is a problem as a page shows it: EntityHref and RuleHref link
// the entity and the rule when the user may read them, and RuleName names
// the rule as people read it, its kind and namespace/name.
type problemRow struct {
	Problem
	EntityHref, RuleHref, RuleName string
}

// rowsOf is ps for a page, links only to what rs lets the user read.
func rowsOf(prefix string, x *index, rs *readSet, ps []Problem) problemRows {
	out := make(problemRows, 0, len(ps))
	for _, p := range ps {
		row := problemRow{Problem: p, RuleName: p.Rule}
		if e := x.get(p.Entity); e != nil && rs.can(e) {
			row.EntityHref = entityHref(prefix, e)
		}
		if e := x.get(p.Rule); e != nil {
			row.RuleName = e.Kind + " " + e.Metadata.Namespace + "/" + e.Metadata.Name
			if rs.can(e) {
				row.RuleHref = entityHref(prefix, e)
			}
		}
		out = append(out, row)
	}
	return out
}

// problemRows are the problems of one entity, as its page shows them.
type problemRows []problemRow

// Summary counts them by severity, errors first: "1 error, 2 warnings".
func (ps problemRows) Summary() string {
	var errs, warns int
	for _, p := range ps {
		if p.Severity == "warning" {
			warns++
		} else {
			errs++
		}
	}
	var out string
	if errs > 0 {
		out = plural(errs, "error")
	}
	if warns > 0 {
		if out != "" {
			out += ", "
		}
		out += plural(warns, "warning")
	}
	return out
}

// Tone is the banner's: danger with an error, else warning.
func (ps problemRows) Tone() string {
	for _, p := range ps {
		if p.Severity != "warning" {
			return "danger"
		}
	}
	return "warning"
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + one + "s"
}
