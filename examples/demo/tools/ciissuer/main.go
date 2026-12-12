// Command ciissuer is the demo's stand-in for a CI platform's OpenID Connect
// issuer, such as GitHub Actions': it publishes its discovery document and
// signing keys, which auth-token checks exchanged tokens against
// (federation.issuers in kigumi.yml), and signs a job's ID token on
// request, as GitHub's ACTIONS_ID_TOKEN_REQUEST_URL does:
//
//	GET /token?audience=<aud>[&<claim>=<value>]...   Authorization: Bearer <request token>
//
// answers {"value": "<jwt>"}, with the claims of a push to acme/payments'
// main branch, each query parameter but audience replacing one (exp and
// iat as seconds from now; iss too, to sign as an issuer kigumi does not
// accept). Point kigumi auth exchange --github-actions at it with
// ACTIONS_ID_TOKEN_REQUEST_URL=http://127.0.0.1:8093/token and
// ACTIONS_ID_TOKEN_REQUEST_TOKEN=$(cat data/ci-request-token). Demo only: plain
// HTTP, loopback only, a new key each start.
package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"log"
	"math/big"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:8093", "address to serve on")
	issuer := flag.String("issuer", "http://127.0.0.1:8093", "the issuer it signs as, its own URL")
	tokenFile := flag.String("request-token-file", "", "file with the bearer token GET /token wants, as a job's ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	flag.Parse()
	b, err := os.ReadFile(*tokenFile)
	requestToken := strings.TrimSpace(string(b))
	if err != nil || requestToken == "" {
		log.Fatal("give --request-token-file, a file with the request token")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	kid := strconv.FormatInt(time.Now().Unix(), 36)
	b64 := base64.RawURLEncoding

	http.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"issuer": *issuer, "jwks_uri": *issuer + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"}, "response_types_supported": []string{"id_token"},
			"subject_types_supported": []string{"public"}})
	})
	http.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []map[string]string{{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid,
			"n": b64.EncodeToString(key.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	http.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+requestToken {
			http.Error(w, "not a job that may ask for an ID token", http.StatusForbidden)
			return
		}
		q := r.URL.Query()
		if q.Get("audience") == "" {
			http.Error(w, "give audience", http.StatusBadRequest)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": *issuer, "aud": q.Get("audience"), "jti": rand.Text(),
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
			"sub":        "repo:acme/payments:ref:refs/heads/main",
			"repository": "acme/payments", "repository_owner": "acme", "ref": "refs/heads/main",
			"repository_id": "987654", "repository_owner_id": "1234567", // as GitHub's: ids outlive renames
			"workflow": "deploy", "event_name": "push", "actor": "carol", "run_id": strconv.FormatInt(now.UnixNano()%1e9, 10),
		}
		for k, vs := range q {
			switch k {
			case "audience":
			case "exp", "iat", "nbf":
				s, err := strconv.Atoi(vs[0])
				if err != nil {
					http.Error(w, k+" is seconds from now", http.StatusBadRequest)
					return
				}
				claims[k] = now.Add(time.Duration(s) * time.Second).Unix()
			default:
				claims[k] = vs[0]
			}
		}
		header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
		payload, _ := json.Marshal(claims)
		input := b64.EncodeToString(header) + "." + b64.EncodeToString(payload)
		sum := sha256.Sum256([]byte(input))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		log.Printf("signed an ID token for %s, audience %s", claims["sub"], claims["aud"])
		writeJSON(w, map[string]string{"value": input + "." + b64.EncodeToString(sig)})
	})
	log.Fatal(http.ListenAndServe(*addr, nil))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
