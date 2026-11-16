package main

import (
	"context"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const (
	errNoIdentity   = "identity_required"
	errBadIdentity  = "invalid_identity"
	errIdentityDown = "identity_unavailable"
)

// verifier checks identity tokens with the SDK, answering entity kinds
// lowercased to match how policy subjects are stored.
type verifier struct{ sdk *identity.Verifier }

// Verify returns the identity in token. The error wraps identity.ErrInvalid
// or identity.ErrUnavailable.
func (v *verifier) Verify(ctx context.Context, token string) (Identity, error) {
	got, err := v.sdk.Verify(ctx, token)
	if err != nil {
		return Identity{}, err
	}
	id := Identity{Sub: lowerKind(got.Sub), Guest: got.Guest, Name: got.Name, Email: got.Email}
	for _, g := range got.Groups {
		id.Groups = append(id.Groups, lowerKind(g))
	}
	return id, nil
}

// lowerKind lowercases the kind of an entity ref, kind:namespace/name.
func lowerKind(ref string) string {
	if i := strings.IndexByte(ref, ':'); i >= 0 {
		return strings.ToLower(ref[:i]) + ref[i:]
	}
	return ref
}
