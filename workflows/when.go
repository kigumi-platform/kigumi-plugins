package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"cel.dev/cel-go/cel"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

// A trigger's when is a CEL expression on the change (trigger) and the
// entity the run is for, or a delivery event is about (entity, null for a
// repository change's run for the Workflow), which must be true for the
// run to start.

var (
	whenEnvOnce sync.Once
	whenEnv     *cel.Env
	whenEnvErr  error
	whenMu      sync.Mutex
	whenProgs   = map[string]cel.Program{}
)

func whenEnvironment() (*cel.Env, error) {
	whenEnvOnce.Do(func() {
		opts := append(celx.Options(), cel.Variable("trigger", cel.DynType), cel.Variable("entity", cel.DynType))
		whenEnv, whenEnvErr = cel.NewEnv(opts...)
	})
	return whenEnv, whenEnvErr
}

// compileWhen checks expr, answering its program.
func compileWhen(expr string) (cel.Program, error) {
	whenMu.Lock()
	defer whenMu.Unlock()
	if p, ok := whenProgs[expr]; ok {
		return p, nil
	}
	env, err := whenEnvironment()
	if err != nil {
		return nil, err
	}
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		return nil, iss.Err()
	}
	if ast.OutputType() != cel.BoolType && ast.OutputType() != cel.DynType {
		return nil, fmt.Errorf("it is a %s, not true or false", ast.OutputType())
	}
	p, err := env.Program(ast, cel.CostLimit(celx.CostLimit))
	if err != nil {
		return nil, err
	}
	if len(whenProgs) > 1000 {
		clear(whenProgs)
	}
	whenProgs[expr] = p
	return p, nil
}

// evalWhen answers whether expr holds for the change's data and the
// entity, nil for a run for the Workflow.
func evalWhen(expr string, data map[string]any, entity *target) (bool, error) {
	p, err := compileWhen(expr)
	if err != nil {
		return false, err
	}
	var ent any
	if entity != nil {
		b, _ := json.Marshal(entity)
		var m map[string]any
		json.Unmarshal(b, &m)
		ent = m
	}
	// Through JSON, so numbers and lists are CEL's.
	b, _ := json.Marshal(data)
	var trig map[string]any
	json.Unmarshal(b, &trig)
	out, _, err := p.Eval(map[string]any{"trigger": trig, "entity": ent})
	if err != nil {
		return false, err
	}
	v, ok := out.Value().(bool)
	if !ok {
		return false, errors.New("it isn't true or false")
	}
	return v, nil
}

// whenData is what when sees of the change: the run's trigger data and
// the rest of the change, each key there even when empty, so an
// expression never meets a missing one.
func whenData(data map[string]any, c *change) map[string]any {
	out := map[string]any{"actor": "", "files": []string{}, "labels": []string{}, "title": "", "number": 0, "draft": false, "source": "", "tag": "", "digest": "", "image": "",
		"entity": "", "outcome": "", "name": "", "environment": "", "artifactId": "", "url": "", "repositoryUrl": "", "description": "", "data": map[string]any{}}
	for k, v := range data {
		out[k] = v
	}
	if c == nil {
		return out
	}
	files := make([]string, 0, len(c.Files))
	for _, f := range c.Files {
		files = append(files, f.Path)
	}
	out["files"] = files
	if pr := c.PullRequest; pr != nil {
		out["title"], out["draft"], out["source"] = pr.Title, pr.Draft, pr.Source
		if pr.Labels != nil {
			out["labels"] = pr.Labels
		}
	}
	return out
}
