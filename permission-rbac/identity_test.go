package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

func TestVerify(t *testing.T) {
	core := newFakeCore(t)
	key := core.addKey(testKid)
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	v := &verifier{identity.NewVerifier(core.srv.URL, testPlugin, nil)}

	cases := []struct {
		name    string
		spec    tokenSpec
		want    *Identity // nil = invalid identity
		rawFrom string    // replaces the minted token when set
	}{
		{name: "valid with groups", spec: tokenSpec{sub: "user:default/alice", groups: []string{"group:default/dev"}, name: "Alice", key: key},
			want: &Identity{Sub: "user:default/alice", Groups: []string{"group:default/dev"}, Name: "Alice"}},
		{name: "kind lowercased, rest kept", spec: tokenSpec{sub: "User:default/Alice", groups: []string{"Group:Team/Dev"}, key: key},
			want: &Identity{Sub: "user:default/Alice", Groups: []string{"group:Team/Dev"}}},
		{name: "guest", spec: tokenSpec{sub: "user:default/guest", guest: true, key: key},
			want: &Identity{Sub: "user:default/guest", Guest: true}},
		{name: "expired beyond leeway", spec: tokenSpec{sub: "user:default/a", exp: -2 * time.Minute, key: key}},
		{name: "expired within leeway", spec: tokenSpec{sub: "user:default/a", exp: -10 * time.Second, key: key},
			want: &Identity{Sub: "user:default/a"}},
		{name: "exp too far ahead", spec: tokenSpec{sub: "user:default/a", exp: 6 * time.Minute, key: key}},
		{name: "exp at the limit", spec: tokenSpec{sub: "user:default/a", exp: 5*time.Minute + 20*time.Second, key: key},
			want: &Identity{Sub: "user:default/a"}},
		{name: "no exp", spec: tokenSpec{sub: "user:default/a", noExp: true, key: key}},
		{name: "wrong audience", spec: tokenSpec{sub: "user:default/a", aud: "catalog-fs", key: key}},
		{name: "wrong issuer", spec: tokenSpec{sub: "user:default/a", iss: "evil", key: key}},
		{name: "missing sub", spec: tokenSpec{key: key}},
		{name: "wrong signing key", spec: tokenSpec{sub: "user:default/a", key: otherKey}},
		{name: "wrong alg HS256", spec: tokenSpec{sub: "user:default/a", method: jwt.SigningMethodHS256, key: []byte("secret")}},
		{name: "alg none", spec: tokenSpec{sub: "user:default/a", method: jwt.SigningMethodNone, key: jwt.UnsafeAllowNoneSignatureType}},
		{name: "unknown kid", spec: tokenSpec{sub: "user:default/a", kid: "nope", key: key}},
		{name: "garbage", rawFrom: "not.a.jwt"},
		{name: "empty", rawFrom: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok := tc.rawFrom
			if tc.rawFrom == "" && tc.name != "empty" {
				tok = mint(t, tc.spec)
			}
			got, err := v.Verify(context.Background(), tok)
			if tc.want == nil {
				if !errors.Is(err, identity.ErrInvalid) {
					t.Fatalf("err = %v, want invalid identity", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, *tc.want) {
				t.Errorf("identity = %+v, want %+v", got, *tc.want)
			}
		})
	}
}

func TestLowerKind(t *testing.T) {
	for in, want := range map[string]string{
		"User:default/alice": "user:default/alice",
		"group:Default/Dev":  "group:Default/Dev",
		"GROUP:x/Y":          "group:x/Y",
		"plain":              "plain",
		"":                   "",
	} {
		if got := lowerKind(in); got != want {
			t.Errorf("lowerKind(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVerifyJWKSDownBackoff(t *testing.T) {
	core := newFakeCore(t)
	key := core.addKey(testKid)
	core.setDown(true)
	r := newRig(t)
	r.s.verifier = &verifier{identity.NewVerifier(core.srv.URL, testPlugin, nil)}
	tok := mint(t, tokenSpec{sub: "user:default/a", key: key})

	for i := 0; i < 2; i++ {
		rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", `{"checks":[{"permission":"x.y"}]}`, testToken, identity.Header, tok)
		if rec.Code != 503 || errCode(t, rec) != errIdentityDown {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if core.hits.Load() != 1 {
		t.Errorf("hits = %d, want 1 (second request inside the 2 s backoff)", core.hits.Load())
	}
}
