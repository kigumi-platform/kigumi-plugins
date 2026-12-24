package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// ECR's read side. ECR takes no token of its own: the plugin asks ECR's
// API for an authorization token (GetAuthorizationToken) with AWS
// credentials, from the SDK's default chain (a pod's IRSA or EKS Pod
// Identity, an ECS task role, an instance profile, the environment or a
// profile), as the role registries[].read.aws.roleArn names when it is set. The
// token is a Basic credential for the registry's API for 12 hours; it is
// kept until shortly before it expires.

// ecrSession is the session name the role is assumed with, which
// CloudTrail shows: kigumi-registry-<id>, at most 64 characters.
func ecrSession(id string) string {
	s := "kigumi-registry-" + id
	return s[:min(len(s), 64)]
}

// ecrEarly is how long before its expiry a token is asked for again.
const ecrEarly = 5 * time.Minute

// ecrAuth gives the registry's Basic credential, made from AWS's token
// (read.source aws).
type ecrAuth struct {
	region, session, roleARN, externalID string

	mu      sync.Mutex
	client  *ecr.Client // made on first use
	pass    string
	expires time.Time
}

// errAWS is AWS refusing or failing the token: no credentials, a role
// that can't be assumed, or ecr:GetAuthorizationToken not allowed.
type errAWS struct{ err error }

func (e *errAWS) Error() string { return "ECR authorization token: " + e.err.Error() }
func (e *errAWS) Unwrap() error { return e.err }

// credential is the user and password the registry's API takes now.
func (a *ecrAuth) credential(ctx context.Context) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pass != "" && time.Now().Before(a.expires.Add(-ecrEarly)) {
		return "AWS", a.pass, nil
	}
	if a.client == nil {
		cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(a.region))
		if err != nil {
			return "", "", &errAWS{err}
		}
		if a.roleARN != "" {
			p := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), a.roleARN, func(o *stscreds.AssumeRoleOptions) {
				o.RoleSessionName = a.session
				if a.externalID != "" {
					o.ExternalID = aws.String(a.externalID)
				}
			})
			cfg.Credentials = aws.NewCredentialsCache(p)
		}
		a.client = ecr.NewFromConfig(cfg)
	}
	out, err := a.client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return "", "", &errAWS{err}
	}
	if len(out.AuthorizationData) == 0 || out.AuthorizationData[0].AuthorizationToken == nil {
		return "", "", &errAWS{errors.New("no token in the answer")}
	}
	d := out.AuthorizationData[0]
	b, err := base64.StdEncoding.DecodeString(*d.AuthorizationToken)
	user, pass, ok := strings.Cut(string(b), ":")
	if err != nil || !ok || user == "" || pass == "" {
		return "", "", &errAWS{fmt.Errorf("the token isn't user:password")}
	}
	a.pass = pass
	a.expires = time.Now().Add(12 * time.Hour)
	if d.ExpiresAt != nil {
		a.expires = *d.ExpiresAt
	}
	return user, pass, nil
}

// drop forgets the token, which the registry refused: the next read asks
// for another.
func (a *ecrAuth) drop() {
	a.mu.Lock()
	a.pass = ""
	a.mu.Unlock()
}
