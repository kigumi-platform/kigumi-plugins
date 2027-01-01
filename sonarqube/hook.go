package main

import (
	"encoding/json"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// hook is SonarQube's webhook, which tells that an analysis is done. Only the
// project's key is taken from it.
var hook = toolprojects.Hook{Signature: "X-Sonar-Webhook-HMAC-SHA256", Project: func(body []byte) (string, error) {
	var in struct {
		Project struct {
			Key string `json:"key"`
		} `json:"project"`
		Branch *struct {
			IsMain bool `json:"isMain"`
		} `json:"branch"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return "", err
	}
	if in.Project.Key != "" && in.Branch != nil && !in.Branch.IsMain {
		return "", toolprojects.ErrIgnore
	}
	return in.Project.Key, nil
}}
