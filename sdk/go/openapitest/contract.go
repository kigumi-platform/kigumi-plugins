package openapitest

import "sort"

// Untested lists the documented operations no Check has seen.
func (d *Doc) Untested() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, op := range d.ops {
		if !d.hit[op.Method+" "+op.Path] {
			out = append(out, op.Method+" "+op.Path)
		}
	}
	sort.Strings(out)
	return out
}
