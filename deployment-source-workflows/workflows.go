package main

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// paramRE is a form field's name, as spec.deployment names them.
var paramRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// engineRE is a plugin name.
var engineRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// deployWorkflow is a Workflow whose runs are deployments
// (spec.deployment).
type deployWorkflow struct {
	Ref      string // workflow:namespace/name
	Engine   string // the workflow.v1 provider that runs it
	Version  string // the field holding the version
	Revision string // the field holding the revision, "" for none
	Image    string // the field holding the image, "" for none
	EnvField string // the entity field holding the Environment, "" for none
	// Targets are the entities it may be started for; only their runs
	// count (README, "Whose deployment").
	Targets []entitymatch.Match
}

// params are the fields of its runs the plugin reads.
func (w *deployWorkflow) params() []string {
	out := []string{w.Version}
	for _, p := range []string{w.Revision, w.Image, w.EnvField} {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// fetchWorkflows reads the catalog's deploy Workflows, as the plugin. A
// Workflow whose spec.deployment cannot be read is left out, and logged:
// the catalog's own check says why to whoever owns it.
func (s *server) fetchWorkflows(ctx context.Context) ([]deployWorkflow, bool, error) {
	var out []deployWorkflow
	complete, err := s.catalog().List(ctx, catalog.Query{Kind: "workflow"}, "", func(b json.RawMessage) {
		var e struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec struct {
				Engine     string              `json:"engine"`
				Targets    []entitymatch.Match `json:"targets"`
				Deployment *struct {
					Version     string `json:"version"`
					Revision    string `json:"revision"`
					Image       string `json:"image"`
					Environment string `json:"environment"`
				} `json:"deployment"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(b, &e); err != nil || e.Spec.Deployment == nil {
			return
		}
		d := e.Spec.Deployment
		ref := "workflow:" + cmp.Or(e.Metadata.Namespace, "default") + "/" + e.Metadata.Name
		switch {
		case !engineRE.MatchString(e.Spec.Engine), !paramRE.MatchString(d.Version),
			d.Revision != "" && !paramRE.MatchString(d.Revision), d.Image != "" && !paramRE.MatchString(d.Image), d.Environment != "" && !paramRE.MatchString(d.Environment):
			slog.Warn("ignoring a deploy workflow whose spec.engine or spec.deployment cannot be read", "workflow", ref)
			return
		}
		var targets []entitymatch.Match
		for i := range e.Spec.Targets {
			if e.Spec.Targets[i].Check() == nil {
				targets = append(targets, e.Spec.Targets[i])
			}
		}
		out = append(out, deployWorkflow{Ref: ref, Engine: e.Spec.Engine, Version: d.Version, Revision: d.Revision, Image: d.Image, EnvField: d.Environment, Targets: targets})
	})
	return out, complete, err
}
