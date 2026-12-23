package main

import (
	"context"
	"fmt"
	"time"
)

// The topic of a workflow paused or resumed in Dagu, declared with the
// others.
const topicTrigger = "trigger-changed"

// tellTrigger tells e's team that its DAG was paused or resumed in Dagu,
// where pausing is done: kigumi only reads it.
func (s *server) tellTrigger(ctx context.Context, e *entity, dag string, suspended bool) error {
	to := teams(e)
	if len(to) == 0 {
		return nil
	}
	what := e.Metadata.Name
	if e.Metadata.Title != "" {
		what = e.Metadata.Title
	}
	title, body := what+" resumed", "It was resumed in Dagu: its schedule and triggers start runs again."
	if suspended {
		title, body = what+" paused", "It was paused in Dagu: nothing starts it on its own until it's resumed there."
	}
	return s.notify(ctx, map[string]any{"to": to, "topic": topicTrigger, "title": title, "body": body, "severity": "info",
		"dedupeKey": fmt.Sprintf("%s/%s/%t/%d", dag, scheduleTrigger, suspended, time.Now().UnixNano()),
		"labels":    map[string]string{"dag": dag, "workflow": workflowRef(e)}})
}
