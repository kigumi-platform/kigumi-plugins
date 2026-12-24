// Package credential is a credential in a plugin's config: a union of
// where it comes from (source) and that source's block, as Kubernetes has
// unions (type: RollingUpdate, rollingUpdate: ...):
//
//	read:
//	  source: token        # none (the default), token or aws
//	  token:
//	    file: harbor-read  # in the plugin's secretsDir
//	    username: robot$kigumi
//
// Each credential of a plugin says which sources it takes (Use), and the
// plugin's config schema has its part from Schema, so code, schema and
// checks agree. A source added here later is a block of its own: config
// that worked keeps working.
package credential

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Sources.
const (
	None  = "none"  // no credential: anonymously, or the feature is off
	Token = "token" // a token or password in a file in the plugin's secretsDir
	AWS   = "aws"   // AWS credentials from the SDK's default chain
)

// Config is one credential.
type Config struct {
	Source string       `json:"source"`
	Token  *TokenSource `json:"token,omitempty"`
	AWS    *AWSSource   `json:"aws,omitempty"`
}

// TokenSource is source token.
type TokenSource struct {
	File     string `json:"file"`
	Username string `json:"username,omitempty"`
}

// AWSSource is source aws: the default chain's credentials (IRSA, EKS Pod
// Identity, an ECS task role, an instance profile or the environment), as
// the role RoleARN names when it is set.
type AWSSource struct {
	RoleARN    string `json:"roleArn,omitempty"`
	ExternalID string `json:"externalId,omitempty"`
}

// Use is what one credential takes: its sources besides none, and whether
// token.username means anything to it.
type Use struct {
	Sources  []string
	Username bool
}

var (
	// RoleARNRE is an IAM role's ARN, in any partition.
	RoleARNRE = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]{1,512}$`)
	// ExternalIDRE is what STS takes as an external ID, 2 to 1224 of them.
	ExternalIDRE = regexp.MustCompile(`^[A-Za-z0-9+=,.@:/_-]+$`)
)

// Check checks c as field (such as "registries.lab.read") takes it, and
// sets its source to none when it is unset.
func (c *Config) Check(field string, u Use) error {
	if c.Source == "" {
		c.Source = None
	}
	bad := func(format string, a ...any) error { return fmt.Errorf("%s.%s", field, fmt.Sprintf(format, a...)) }
	takes := append([]string{None}, u.Sources...)
	if !slices.Contains(takes, c.Source) {
		return bad("source %q, one of %s", c.Source, strings.Join(takes, ", "))
	}
	// Only the source's own block, and it.
	for _, b := range []struct {
		name string
		set  bool
	}{{Token, c.Token != nil}, {AWS, c.AWS != nil}} {
		switch {
		case b.set && b.name != c.Source:
			return bad("%s is for source %s, not %s", b.name, b.name, c.Source)
		case !b.set && b.name == c.Source:
			return bad("%s is required with source %s", b.name, b.name)
		}
	}
	if t := c.Token; t != nil {
		switch {
		case t.File == "":
			return bad("token.file is required")
		case filepath.Base(t.File) != t.File || strings.HasPrefix(t.File, "."):
			return bad("token.file %q: a file name in secretsDir, not a path", t.File)
		case t.Username != "" && !u.Username:
			return bad("token.username isn't taken here: the token goes alone")
		case len(t.Username) > 256:
			return bad("token.username is at most 256 characters")
		}
	}
	if a := c.AWS; a != nil {
		switch {
		case a.RoleARN != "" && !RoleARNRE.MatchString(a.RoleARN):
			return bad("aws.roleArn %q is not a role's ARN, arn:aws:iam::<account>:role/<name>", a.RoleARN)
		case a.ExternalID != "" && a.RoleARN == "":
			return bad("aws.externalId goes with aws.roleArn")
		case a.ExternalID != "" && (len(a.ExternalID) < 2 || len(a.ExternalID) > 1224 || !ExternalIDRE.MatchString(a.ExternalID)):
			return bad("aws.externalId is 2 to 1224 letters, digits and +=,.@:/_-")
		}
	}
	return nil
}

// Set says whether c has a credential: a source other than none.
func (c Config) Set() bool { return c.Source != "" && c.Source != None }

// TokenFile is the file source token reads, "" for another source.
func (c Config) TokenFile() string {
	if c.Token == nil {
		return ""
	}
	return c.Token.File
}

// Schema is the config schema of a credential u describes: description
// says what it is for, and sources what each of its sources means to it
// (none's too).
func Schema(description string, u Use, sources map[string]string) map[string]any {
	takes := append([]string{None}, u.Sources...)
	var said []string
	for _, s := range takes {
		if d := sources[s]; d != "" {
			said = append(said, s+": "+d)
		}
	}
	props := map[string]any{
		"source": map[string]any{"type": "string", "enum": takes, "default": None, "description": strings.Join(said, "; ")},
	}
	if slices.Contains(u.Sources, Token) {
		tp := map[string]any{
			"file": map[string]any{"type": "string", "description": "The file in secretsDir with the token or password, read on every use, so one rotated in place takes at once"},
		}
		if u.Username {
			tp["username"] = map[string]any{"type": "string", "maxLength": 256, "description": "The user the token belongs to, for a service that wants one; unset, token"}
		}
		props[Token] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"file"},
			"description": "Source token: a token or password in a file", "properties": tp}
	}
	if slices.Contains(u.Sources, AWS) {
		props[AWS] = map[string]any{"type": "object", "additionalProperties": false,
			"description": "Source aws: AWS credentials from the default chain (IRSA, EKS Pod Identity, an ECS task role, an instance profile or the environment)",
			"properties": map[string]any{
				"roleArn":    map[string]any{"type": "string", "pattern": RoleARNRE.String(), "description": "A role to assume first, such as one in another account"},
				"externalId": map[string]any{"type": "string", "minLength": 2, "maxLength": 1224, "pattern": ExternalIDRE.String(), "description": "The external ID the role's trust policy asks for"},
			}}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "description": description, "properties": props}
}
