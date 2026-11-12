package main

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
)

// usernameRE is what a kigumi user name must look like after lowercasing:
// an entity name, as core takes it. It never contains ":", "/" or "@", so
// a name from the provider cannot pose as a full entity ref such as
// user:other/alice.
var usernameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?$`)

// domainRE is a DNS domain name, lowercase.
var domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// admit answers whether claims may sign in, and when not, the rule that
// refused them. A provider that lets anyone on the internet sign in, such as
// Google or a multi-tenant Entra app, needs allow or emailDomains: anyone
// it vouches for would otherwise be a kigumi user.
func (c *config) admit(claims *idClaims) (ok bool, rule string) {
	for _, claim := range sortedKeys(c.Allow) {
		if !claimMatches(claims.all[claim], c.Allow[claim]) {
			return false, "allow." + claim
		}
	}
	if len(c.EmailDomains) > 0 || c.UsernameClaim == "email" {
		if v, _ := claims.all["email_verified"].(bool); !v {
			return false, "email_verified"
		}
	}
	if len(c.EmailDomains) > 0 {
		_, domain, _ := strings.Cut(strings.ToLower(claims.str("email")), "@")
		if !slices.Contains(c.EmailDomains, domain) {
			return false, "emailDomains"
		}
	}
	return true, ""
}

// username answers the kigumi user name in claims, "" when it has none
// kigumi can use. With usernameDomains the claim must be in one of them,
// which is taken off: carol@corp.example is carol. Two accounts that come
// to the same name are kept apart by the subject bindings.
func (c *config) username(claims *idClaims) string {
	user := strings.ToLower(claims.str(c.UsernameClaim))
	if len(c.UsernameDomains) > 0 {
		local, domain, ok := strings.Cut(user, "@")
		if !ok || !slices.Contains(c.UsernameDomains, domain) {
			return ""
		}
		user = local
	}
	if !usernameRE.MatchString(user) {
		return ""
	}
	return user
}

// claimMatches reports whether a claim, a string or an array of strings, has
// any of want.
func claimMatches(v any, want []string) bool {
	switch v := v.(type) {
	case string:
		return slices.Contains(want, v)
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok && slices.Contains(want, s) {
				return true
			}
		}
	}
	return false
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

const (
	maxGroups   = 500 // groups handed over, as core takes them
	maxGroupLen = 256
)

// groupsOf answers the groups in claims to hand over: as kigumi group names
// (groups) or as the provider's group ids (idpGroups), as GroupsAs says.
// Entries kigumi cannot take are left out; a provider that sends too many,
// or none but says they did not fit (Entra's group overage), gets none, and
// the plugin logs why.
func (c *config) groupsOf(ctx context.Context, claims *idClaims) (groups, idpGroups []string) {
	if c.GroupsClaim == "" {
		return nil, nil
	}
	if names, _ := claims.all["_claim_names"].(map[string]any); names[c.GroupsClaim] != nil {
		slog.WarnContext(ctx, "the provider left the user's groups out of the token, as there are too many; have it send fewer, such as only groups assigned to the app", "claim", c.GroupsClaim)
		return nil, nil
	}
	var raw []string
	switch v := claims.all[c.GroupsClaim].(type) {
	case string:
		raw = []string{v}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	if len(raw) > maxGroups {
		slog.WarnContext(ctx, "the provider sent more groups than kigumi takes; handing over none", "claim", c.GroupsClaim, "count", len(raw), "max", maxGroups)
		return nil, nil
	}
	dropped := 0
	for _, g := range raw {
		if c.GroupsAs == "names" {
			if g = strings.ToLower(g); usernameRE.MatchString(g) {
				groups = append(groups, g)
				continue
			}
		} else if g != "" && len(g) <= maxGroupLen && !strings.ContainsAny(g, ",\x00") {
			idpGroups = append(idpGroups, g)
			continue
		}
		dropped++
	}
	if dropped > 0 {
		slog.DebugContext(ctx, "left out groups kigumi cannot take", "claim", c.GroupsClaim, "count", dropped)
	}
	slices.Sort(groups)
	slices.Sort(idpGroups)
	return slices.Compact(groups), slices.Compact(idpGroups)
}
