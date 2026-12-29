package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The kinds the plugin reads. Their schemas are in schemas/.
const (
	cardKind      = "scorecard.scorecard.kigumi"
	scaleKind     = "ratingscale.scorecard.kigumi"
	exemptionKind = "scorecardexemption.scorecard.kigumi"
)

// ownKinds are the plugin's kinds, in the order they build on each other.
var ownKinds = []string{scaleKind, cardKind, exemptionKind}

// entity is an entity as catalog.v1 answers it: what the plugin reads of it,
// and the whole of it as an expression reads it.
type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string `json:"name"`
		Namespace   string `json:"namespace"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"metadata"`
	Spec json.RawMessage `json:"spec"`
	raw  map[string]any
}

func readEntity(b json.RawMessage) (*entity, error) {
	e := &entity{}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &e.raw); err != nil {
		return nil, err
	}
	if e.Metadata.Name == "" || e.Metadata.Namespace == "" {
		return nil, errors.New("an entity without a name or namespace")
	}
	return e, nil
}

func (e *entity) kindRef() string { return catalogspec.KindRefOf(e.APIVersion, e.Kind) }

func (e *entity) ref() string {
	return e.kindRef() + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

func (e *entity) title() string {
	if e.Metadata.Title != "" {
		return e.Metadata.Title
	}
	return e.Metadata.Name
}

// decodeSpec reads e's spec into v strictly, as the schema does: a misspelt
// key would leave out what its author meant.
func (e *entity) decodeSpec(v any) error {
	dec := json.NewDecoder(bytes.NewReader(e.Spec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// checkMatch says what a match may not have beyond what the selector
// allows: a result is the same for everyone, so none can ask who looks.
func checkMatch(m *entitymatch.Match, needsKinds bool) error {
	if needsKinds && (len(m.Kinds) == 0 || len(m.Kinds) > maxKinds) {
		return fmt.Errorf("kinds: 1 to %d kind refs", maxKinds)
	}
	for _, k := range m.Kinds {
		switch {
		case !kindRefRE.MatchString(k):
			return fmt.Errorf("kinds: %q is not a kind ref, such as component or outgoingwebhook.notify.kigumi", k)
		case k == "user" || k == "serviceaccount":
			return fmt.Errorf("kinds: %s: scorecards measure services and what else the catalog has, never people or their accounts", k)
		}
	}
	if err := m.Check(); err != nil {
		return err
	}
	if err := m.CheckKindRefs(); err != nil {
		return err
	}
	if m.UsesIdentity() {
		return errors.New("me and my-groups are the person looking, and the result is the same for everyone")
	}
	return nil
}
