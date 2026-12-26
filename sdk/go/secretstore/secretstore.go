// Package secretstore provides secret-store.v1 for a plugin that connects
// kigumi to a secret backend, such as Vault. The plugin brings a Backend,
// which asks the backend; the package does what must be the same for every
// one of them:
//
//   - it takes calls from plugins only, never one made for a person;
//   - it reads the SecretStore from the catalog itself, by the ref it is
//     given, and takes its owner, path and parameters from nowhere else;
//   - it holds the store to the limits its connection has in kigumi.yml
//     (Rule) before the backend is asked;
//   - it asks the backend for nothing until Backend.Ready has said that the
//     plugin's sign-in cannot read values;
//   - it tells a backend that is down (unavailable) from a secret that is
//     not there (missing).
//
// No type here has a field for a secret's value.
//
//	p := secretstore.NewProvider(core, token, client)
//	p.Routes(mux)
//	p.Set(connections) // at each config
package secretstore

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// Capability is what the package provides.
const Capability = "secret-store.v1"

// The states of a secret, as secret-store.v1 names them.
const (
	Found           = "found"
	Missing         = "missing"
	Deleted         = "deleted"
	PropertyMissing = "propertyMissing"
	NotAllowed      = "notAllowed"
	Unavailable     = "unavailable"
)

// Why a store is not ready, as secret-store.v1 names it.
const (
	BadPath       = "badPath"
	BadParameter  = "badParameter"
	OutsideLimits = "notAllowed"
	SignInRefused = "signInRefused"
	NoAccess      = "noAccess"
	CanReadValues = "canReadValues"
	Unsupported   = "unsupported"
	Unreachable   = "unreachable"
)

// Store is a SecretStore of the catalog that its connection's limits allow.
type Store struct {
	Ref   string // secretstore:default/payments-prod
	Owner string // group:default/payments
	// Path is where it starts, "" for the whole of what Parameters name.
	Path string
	// Parameters are the store's own, with the connection's defaults for
	// those it does not have.
	Parameters map[string]string
}

// Join is the whole path of key, a secret or folder under the store's path;
// the store's own for "".
func (s Store) Join(key string) string {
	switch {
	case key == "":
		return s.Path
	case s.Path == "":
		return key
	}
	return s.Path + "/" + key
}

// Name is a secret asked for: Key is under the store's path, checked to
// stay there.
type Name struct {
	Key      string `json:"key"`
	Property string `json:"property,omitempty"`
}

// Secret is secret-store.v1's Secret: what is known of one, never its value.
type Secret struct {
	Key         string     `json:"key"`
	Property    string     `json:"property,omitempty"`
	State       string     `json:"state"`
	Properties  []string   `json:"properties,omitempty"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
	ChangedAt   *time.Time `json:"changedAt,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	RotateBy    *time.Time `json:"rotateBy,omitempty"`
	Version     string     `json:"version,omitempty"`
	URL         string     `json:"url,omitempty"`
	ReadCommand string     `json:"readCommand,omitempty"`
}

// Listing is what is directly in a folder: names, without a / at the end.
type Listing struct {
	Folders, Secrets []string
	Truncated        bool // the backend holds more than was read
}

// Backend asks one connection's backend. Its errors are *NotReadyError,
// *LimitedError, or any other for a backend that failed; what they say to
// people is never the backend's raw answer.
type Backend interface {
	// Ready checks that the store can be used: the backend takes the
	// plugin's sign-in for it, which gets names and dates, and neither reads
	// nor changes values.
	Ready(ctx context.Context, st Store) error
	// Lookup answers how each secret is, in the order of names. detail asks
	// for the names of its properties too, which a list does without. It
	// answers *NotReadyError with CanReadValues when the sign-in could read
	// the value of any of them. A failure for some of them is their state,
	// Unavailable; an error is for all.
	Lookup(ctx context.Context, st Store, names []Name, detail bool) ([]Secret, error)
	// List answers what is directly in a folder under the store's path, ""
	// for the store's own; nothing for one that is not there. It answers
	// CanReadValues as Lookup does.
	List(ctx context.Context, st Store, folder string) (Listing, error)
	// Location is where a tool finds a secret (secret-store.v1's Location).
	// It asks no backend.
	Location(st Store, n Name) map[string]string
	// Place is where the store starts, part by part, as people read it, and
	// FolderURL a folder's page in the backend's own UI, "" without one.
	Place(st Store) []string
	FolderURL(st Store, folder string) string
}

// Parameter is one a SecretStore can have in spec.parameters.
type Parameter struct {
	Name        string
	Description string
	Pattern     *regexp.Regexp // of its whole value
	Required    bool           // by the store or the connection's defaults
}

// Connection is one an administrator configures.
type Connection struct {
	Name, Type, Title string
	URL               string // where people sign in
	SignInCommand     string
	ChecksProperties  bool
	Parameters        []Parameter
	Defaults          map[string]string // of Parameters
	Allow             []Rule
	Backend           Backend
}

// NotReadyError is a store that cannot be used until the store, the limits
// or the backend's policy changes. Message is for people, and says who can
// fix it.
type NotReadyError struct {
	Reason  string
	Field   string // the SecretStore's field it is about, such as spec.path
	Message string
}

func (e *NotReadyError) Error() string { return e.Reason + ": " + e.Message }

// NotReady makes a NotReadyError.
func NotReady(reason, format string, a ...any) error {
	return &NotReadyError{Reason: reason, Message: fmt.Sprintf(format, a...)}
}

// LimitedError is a backend that limits calls; After is when to ask again.
type LimitedError struct{ After time.Duration }

func (e *LimitedError) Error() string { return "the backend limits calls" }
