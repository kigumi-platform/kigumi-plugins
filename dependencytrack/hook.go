package main

import (
	"encoding/json"
	"errors"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// hook is Dependency-Track's webhook, which tells of a project that changed.
// Version 5 signs it, and version 4 can only send the secret. Only the
// project's name is taken from it.
var hook = toolprojects.Hook{Signature: "X-Webhook-Signature", Token: "X-Webhook-Token", Project: func(body []byte) (string, error) {
	type named struct {
		Name string `json:"name"`
	}
	var in struct {
		Notification struct {
			Group   string `json:"group"`
			Subject struct {
				Project  named   `json:"project"`
				Affected []named `json:"affectedProjects"` // of an analysis, in version 4
			} `json:"subject"`
		} `json:"notification"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return "", err
	}
	n := &in.Notification
	switch {
	case n.Group == "":
		return "", errors.New("no notification")
	case n.Subject.Project.Name != "":
		return n.Subject.Project.Name, nil
	case len(n.Subject.Affected) > 0:
		return n.Subject.Affected[0].Name, nil
	}
	return "", toolprojects.ErrIgnore
}}
