// Package picker helps write a provider of picker.v1, the capability that
// suggests values for a form field as the user types: the types of its
// answers, the reading of its requests with the contract's limits, and
// the answers that go with them (the error body, JSON). The types and
// limits are tied by tests to the contract, kigumi/spec/capabilities/
// picker.v1/openapi.yml, so a provider written with them answers as the
// contract says. What to suggest, and to whom, stays the provider's: it
// suggests only what the user, who Identity gives, may see.
package picker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

// Capability is the name picker.v1 goes by in a plugin's manifest.
const Capability = "picker.v1"

// IdentityHeader carries the token of the user a picker call is made for.
// A provider that needs to know who it is verifies it with sdk/go/identity;
// one that only needs to know there is a user checks Identity.
const IdentityHeader = "X-Kigumi-Identity"

// The contract's limits.
const (
	DefaultLimit = 10   // suggestions in a page when limit is left out
	MaxLimit     = 50   // the most limit may ask for
	MaxQuery     = 256  // the longest q
	MaxCursor    = 1024 // the longest cursor
	MaxValues    = 50   // the most values one lookup names
	MaxValue     = 512  // the longest value
)

// What a suggestion's Disabled says when a permission check, rather than the
// picker's own rules, keeps it from being picked. The words are the same in
// every picker and never say why: the rules behind a denial are not the
// user's to read.
const (
	NotPermitted           = "You don't have permission to use this here"
	PermissionsUnavailable = "Permissions can't be checked right now"
)

// NotOffered is a lookup item's Disabled for a value the user may see that
// the picker, with the parameters it was asked with, would not offer: a
// kept value keeps its name, and is not picked again.
const NotOffered = "Not offered here"

// Reasons turns the answers of a batch permission check of n suggestions into
// their Disabled text: "" for one that is allowed, NotPermitted for one that
// is denied. When the check could not be answered (err, or an answer that is
// not for n suggestions) every one is PermissionsUnavailable, so the picker
// fails closed and still answers: nothing is offered that was not checked.
func Reasons(n int, allow []bool, err error) []string {
	out := make([]string, n)
	for i := range out {
		switch {
		case err != nil || len(allow) != n:
			out[i] = PermissionsUnavailable
		case !allow[i]:
			out[i] = NotPermitted
		}
	}
	return out
}

// Badge is a short label beside a suggestion's label. Tone is neutral, info,
// ok, warn or danger; it says how the badge looks, and the label is always
// text, so a colour never says it alone.
type Badge struct {
	Label string `json:"label"`
	Tone  string `json:"tone,omitempty"`
}

// Detail is a fact shown in the preview of a suggestion, such as its owner.
type Detail struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Suggestion is a value the user may pick: Value is what the field takes,
// and the rest is how it is shown. Only Value and Label are required.
type Suggestion struct {
	Value       string   `json:"value"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"` // a second line, such as the value when the label is a name
	Group       string   `json:"group,omitempty"`       // a heading to list it under, such as its kind
	Badges      []Badge  `json:"badges,omitempty"`      // at most 5
	Detail      []Detail `json:"detail,omitempty"`      // at most 8
	Href        string   `json:"href,omitempty"`        // where to open it: a path or an http(s) URL
	Disabled    string   `json:"disabled,omitempty"`    // why it cannot be picked; it is still listed
	Search      string   `json:"search,omitempty"`      // for a row that is a group, such as a folder: what to search for to see what is in it; set Disabled too
	Problems    int      `json:"problems,omitempty"`    // how many problems of severity error it has
	Limited     bool     `json:"limited,omitempty"`     // the user may only find it, not read it: only what finding shows is set
	Starred     bool     `json:"starred,omitempty"`     // one the user starred, listed first under Starred
}

// SuggestPage is the answer to suggest. NextCursor is left out when there
// are no more; a provider that does not page never sets it. Notice is a
// sentence, at most 256 characters, for the caller to show in place of the
// rows, such as why there are none yet. Waiting names the caller's form
// fields that must hold a value first, as the values=NAME=value parameters
// name them, so a form can say so with its own labels.
type SuggestPage struct {
	Items      []Suggestion `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
	Notice     string       `json:"notice,omitempty"`
	Waiting    []string     `json:"waiting,omitempty"`
}

// MarshalJSON answers an empty list as [], never null.
func (p SuggestPage) MarshalJSON() ([]byte, error) {
	type page SuggestPage
	if p.Items == nil {
		p.Items = []Suggestion{}
	}
	return json.Marshal(page(p))
}

// LookupItem is the answer to lookup for one value: its Suggestion, or, when
// Missing, only that the value is missing. A value that does not exist and
// one the user may not see are missing alike, so that an answer never tells
// a user that something they cannot see exists.
type LookupItem struct {
	Suggestion
	Missing bool `json:"-"`
}

// Found is the item for a value that is there.
func Found(s Suggestion) LookupItem { return LookupItem{Suggestion: s} }

// Missing is the item for a value that is not there or may not be seen.
func Missing(value string) LookupItem {
	return LookupItem{Suggestion: Suggestion{Value: value}, Missing: true}
}

// MarshalJSON writes {value, missing: true} for a missing value, and the
// Suggestion otherwise.
func (i LookupItem) MarshalJSON() ([]byte, error) {
	if i.Missing {
		return json.Marshal(struct {
			Value   string `json:"value"`
			Missing bool   `json:"missing"`
		}{i.Value, true})
	}
	return json.Marshal(i.Suggestion)
}

// LookupPage is the answer to lookup: one item for each value, in the order
// given.
type LookupPage struct {
	Items []LookupItem `json:"items"`
}

// paramName is what a parameter's name may be: lowercase, as HTML attribute
// names are, so that a page can give each one as an attribute of its picker
// element.
var paramName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidParamName reports whether name may name a picker's parameter.
func ValidParamName(name string) bool { return paramName.MatchString(name) }

// Param is a query parameter that narrows a picker's suggestions. Name is
// up to 32 lowercase letters, digits and hyphens, starting with a letter
// (ValidParamName). Multiple says it takes comma-separated values, any of
// which may match.
type Param struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Multiple    bool   `json:"multiple,omitempty"`
}

// Picker is an entry of the provider's listing. ID is lowercase letters,
// digits and hyphens, up to 63; callers name the picker <plugin>/<id>.
type Picker struct {
	ID          string  `json:"id"`
	Label       string  `json:"label"`
	Description string  `json:"description,omitempty"`
	Multiple    bool    `json:"multiple,omitempty"`   // a hint that it suits choosing several values
	CreateHref  string  `json:"createHref,omitempty"` // where to create a new one, shown as a link after the suggestions
	Params      []Param `json:"params"`
}

// MarshalJSON answers no parameters as [], never null.
func (p Picker) MarshalJSON() ([]byte, error) {
	type picker Picker
	if p.Params == nil {
		p.Params = []Param{}
	}
	return json.Marshal(picker(p))
}

// Listing is the answer to listPickers.
type Listing struct {
	Items []Picker `json:"items"`
}

// Error is an error the contract has a provider answer: the HTTP status and
// the error body's code and message. The codes the contract names are
// picker_not_found (the picker, or what it is for, is not there) and
// bad_param (a parameter or value is not acceptable); a provider may use
// others, such as unauthenticated and unavailable.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Reject answers with err, as ParseSuggest and ParseLookup give it: an
// *Error is answered as it says, anything else as a 500 internal.
func Reject(w http.ResponseWriter, err error) {
	if e, ok := err.(*Error); ok {
		WriteError(w, e.Status, e.Code, e.Message)
		return
	}
	WriteError(w, http.StatusInternalServerError, "internal", "the request could not be read")
}

func badParam(format string, args ...any) *Error {
	return &Error{http.StatusBadRequest, "bad_param", fmt.Sprintf(format, args...)}
}

// SuggestRequest is a suggest call. Params holds the query parameters that are
// not q, cursor or limit: the picker's own, which the provider checks
// against what its listing declares, answering bad_param for one it does not.
type SuggestRequest struct {
	Q      string // what the user typed; empty for the first suggestions
	Limit  int    // how many suggestions at most, DefaultLimit when asked for none
	Cursor string // the NextCursor of the previous page, which the provider alone reads
	Params url.Values
}

// ParseSuggest reads a suggest call, or says what is wrong with it as an
// *Error.
func ParseSuggest(r *http.Request) (SuggestRequest, error) {
	q := r.URL.Query()
	req := SuggestRequest{Q: q.Get("q"), Cursor: q.Get("cursor"), Limit: DefaultLimit, Params: url.Values{}}
	if len(req.Q) > MaxQuery {
		return req, badParam("q is longer than %d characters", MaxQuery)
	}
	if len(req.Cursor) > MaxCursor {
		return req, badParam("cursor is longer than %d characters", MaxCursor)
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxLimit {
			return req, badParam("limit must be an integer from 1 to %d", MaxLimit)
		}
		req.Limit = n
	}
	for name, vs := range q {
		switch name {
		case "q", "cursor", "limit":
		default:
			req.Params[name] = vs
		}
	}
	return req, nil
}

// LookupRequest is a lookup call. Params holds the query parameters that are
// not value, as SuggestRequest's do.
type LookupRequest struct {
	Values []string // 1 to MaxValues, each 1 to MaxValue characters
	Params url.Values
}

// ParseLookup reads a lookup call, or says what is wrong with it as an
// *Error.
func ParseLookup(r *http.Request) (LookupRequest, error) {
	q := r.URL.Query()
	req := LookupRequest{Values: q["value"], Params: url.Values{}}
	if len(req.Values) == 0 || len(req.Values) > MaxValues {
		return req, badParam("give from 1 to %d values", MaxValues)
	}
	for _, v := range req.Values {
		if v == "" || len(v) > MaxValue {
			return req, badParam("a value is empty or longer than %d characters", MaxValue)
		}
	}
	for name, vs := range q {
		if name != "value" {
			req.Params[name] = vs
		}
	}
	return req, nil
}

// Identity is the token of the user the call is made for, empty when it is
// made for none.
func Identity(r *http.Request) string { return r.Header.Get(IdentityHeader) }

// RequireIdentity gives the user's token, or answers 401 unauthenticated:
// a picker's answer is for a user, since it is what they may see.
func RequireIdentity(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := Identity(r)
	if id == "" {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "picker calls are made for a user")
		return "", false
	}
	return id, true
}

// WriteAnswer answers 200 with v, a SuggestPage or LookupPage. It is
// not to be cached: what a picker answers is what this user may see.
func WriteAnswer(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, v)
}

// WriteJSON answers with v as JSON.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// WriteError answers with the contract's error body.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
