package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	typeVault   = "vault"
	typeOpenBao = "openbao"

	authKubernetes = "kubernetes"
	authJWT        = "jwt"
	authToken      = "token"

	// podToken is where Kubernetes gives a pod its service account's token.
	podToken = "/var/run/secrets/kubernetes.io/serviceaccount/token"

	maxConnections = 20
)

var (
	nameRE  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	mountRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)
	roleRE  = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9._-]{0,126}[A-Za-z0-9_])?$`)
)

// config is the plugin's configuration.
type config struct {
	Connections []*connectionConfig `json:"connections"`
}

type connectionConfig struct {
	Name      string      `json:"name"`
	Title     string      `json:"title"`
	Type      string      `json:"type"`
	Address   string      `json:"address"`
	URL       string      `json:"url"`
	Namespace string      `json:"namespace"`
	CAFile    string      `json:"caFile"`
	Auth      authConfig  `json:"auth"`
	Defaults  defaults    `json:"defaults"`
	UserLogin *userLogin  `json:"userLogin"`
	Allow     []allowRule `json:"allow"`
}

type authConfig struct {
	Method    string `json:"method"`
	Path      string `json:"path"`
	TokenFile string `json:"tokenFile"`
}

type defaults struct {
	Mount string `json:"mount"`
	Role  string `json:"role"`
}

type userLogin struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Role   string `json:"role"`
}

type allowRule struct {
	Owners []string `json:"owners"`
	Mounts []string `json:"mounts"`
	Paths  []string `json:"paths"`
	Roles  []string `json:"roles"`
}

// url is where people reach Vault.
func (c *connectionConfig) url() string {
	if c.URL != "" {
		return c.URL
	}
	return c.Address
}

func parseConfig(raw []byte) (*config, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return nil, errors.New("invalid config: a JSON object is required")
	}
	var c config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(c.Connections) == 0 || len(c.Connections) > maxConnections {
		return nil, fmt.Errorf("invalid config: connections: 1 to %d are required", maxConnections)
	}
	seen, conditions := map[string]bool{}, map[string]string{}
	for i, x := range c.Connections {
		if x == nil || !nameRE.MatchString(x.Name) {
			return nil, fmt.Errorf("invalid config: connections[%d].name: lowercase letters, digits and -, such as vault", i)
		}
		if seen[x.Name] {
			return nil, fmt.Errorf("invalid config: connections.%s: the name is used twice", x.Name)
		}
		seen[x.Name] = true
		if other := conditions[condition(x.Name)]; other != "" {
			return nil, fmt.Errorf("invalid config: connections.%s: too like %s: both would be %s in the plugin's health", x.Name, other, condition(x.Name))
		}
		conditions[condition(x.Name)] = x.Name
		if err := x.check(); err != nil {
			return nil, fmt.Errorf("invalid config: connections.%s: %w", x.Name, err)
		}
	}
	return &c, nil
}

// address checks a base URL: https, or http to this machine, as the plugin
// sends its token there.
func address(field, s string, plain bool) (string, error) {
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http":
		return "", fmt.Errorf("%s: an address such as https://vault.example.com", field)
	case u.User != nil || strings.ContainsAny(s, "?#") || u.RawPath != "" || strings.Contains(u.Path, ".."):
		return "", fmt.Errorf("%s: only a scheme, host, port and path", field)
	case u.Scheme == "http" && !plain && !loopback(u.Hostname()):
		return "", fmt.Errorf("%s: https is required, as kigumi's token is sent there", field)
	}
	return strings.TrimRight(s, "/"), nil
}

// check checks the connection and fills in what it leaves out.
func (c *connectionConfig) check() (err error) {
	switch c.Type {
	case "":
		c.Type = typeVault
	case typeVault, typeOpenBao:
	default:
		return fmt.Errorf("type %q, one of vault, openbao", c.Type)
	}
	if c.Title == "" {
		c.Title = map[string]string{typeVault: "Vault", typeOpenBao: "OpenBao"}[c.Type]
	}
	if len([]rune(c.Title)) > 64 {
		return errors.New("title is at most 64 characters")
	}
	if c.Address, err = address("address", c.Address, false); err != nil {
		return err
	}
	if c.URL != "" {
		if c.URL, err = address("url", c.URL, true); err != nil {
			return err
		}
	}
	if c.Namespace = strings.Trim(c.Namespace, "/"); c.Namespace != "" {
		if msg := speccatalog.CheckSecretPath(c.Namespace); msg != "" {
			return fmt.Errorf("namespace: %s", msg)
		}
	}
	if c.CAFile != "" && !strings.HasPrefix(c.Address, "https://") {
		return errors.New("caFile goes with an https address")
	}

	a := &c.Auth
	switch a.Method {
	case authKubernetes:
		if a.TokenFile == "" {
			a.TokenFile = podToken
		}
	case authJWT, authToken:
		if a.TokenFile == "" {
			return fmt.Errorf("auth.tokenFile is required with method %s", a.Method)
		}
	default:
		return fmt.Errorf("auth.method %q, one of kubernetes, jwt, token", a.Method)
	}
	if a.TokenFile, err = filepath.Abs(a.TokenFile); err != nil {
		return errors.New("auth.tokenFile isn't a path")
	}
	switch {
	case a.Method == authToken && a.Path != "":
		return errors.New("auth.path goes with method kubernetes or jwt")
	case a.Method != authToken && a.Path == "":
		a.Path = a.Method
	case a.Path != "" && !mountRE.MatchString(a.Path):
		return errors.New("auth.path: where the method is mounted, such as kubernetes")
	}
	if a.Method == authToken {
		// One token for every store: there is no role to choose.
		if c.Defaults.Role != "" {
			return errors.New("defaults.role goes with auth.method kubernetes or jwt")
		}
		for i, r := range c.Allow {
			if len(r.Roles) > 0 {
				return fmt.Errorf("allow[%d].roles goes with auth.method kubernetes or jwt", i)
			}
		}
	}
	if u := c.UserLogin; u != nil {
		if !nameRE.MatchString(u.Method) || u.Path != "" && !mountRE.MatchString(u.Path) || u.Role != "" && !roleRE.MatchString(u.Role) {
			return errors.New("userLogin: a method such as oidc, with its path and role if people need them")
		}
	}
	return c.connection(nil).Check()
}

// connection is the connection as the SDK serves it.
func (c *connectionConfig) connection(b secretstore.Backend) secretstore.Connection {
	x := secretstore.Connection{
		Name: c.Name, Type: c.Type, Title: c.Title, URL: c.url() + "/ui/", SignInCommand: c.signInCommand(), ChecksProperties: true,
		Parameters: []secretstore.Parameter{
			{Name: "mount", Description: "Where the key-value engine is mounted, such as secret.", Pattern: mountRE, Required: true},
		},
		Defaults: map[string]string{},
		Backend:  b,
	}
	if c.Defaults.Mount != "" {
		x.Defaults["mount"] = c.Defaults.Mount
	}
	if c.Auth.Method != authToken {
		x.Parameters = append(x.Parameters, secretstore.Parameter{Name: "role", Description: "The role kigumi signs in with to see names and dates. Never one that reads values.", Pattern: roleRE, Required: true})
		if c.Defaults.Role != "" {
			x.Defaults["role"] = c.Defaults.Role
		}
	}
	for _, r := range c.Allow {
		p := map[string][]string{}
		if r.Mounts != nil {
			p["mount"] = r.Mounts
		}
		if r.Roles != nil {
			p["role"] = r.Roles
		}
		x.Allow = append(x.Allow, secretstore.Rule{Owners: r.Owners, Paths: r.Paths, Parameters: p})
	}
	return x
}

// configSchema is config's JSON Schema, for core and kigumi validate.
func configSchema() map[string]any {
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": d}
	}
	list := func(d string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "description": d}
	}
	object := func(d string, required []string, props map[string]any) map[string]any {
		o := map[string]any{"type": "object", "additionalProperties": false, "description": d, "properties": props}
		if len(required) > 0 {
			o["required"] = required
		}
		return o
	}
	typ := str("Which it is: vault (the default) or openbao")
	typ["enum"] = []string{typeVault, typeOpenBao}
	method := str("How the plugin signs in: kubernetes, jwt or token")
	method["enum"] = []string{authKubernetes, authJWT, authToken}
	name := str("What SecretStores call it in spec.connection, such as vault")
	name["pattern"] = nameRE.String()
	title := str("Its name for people. Default Vault, or OpenBao")
	title["maxLength"] = 64
	conn := object("A Vault or OpenBao server", []string{"name", "address", "auth"}, map[string]any{
		"name":      name,
		"title":     title,
		"type":      typ,
		"address":   str("Where the plugin reaches it, such as https://vault.example.com. https, except on this machine"),
		"url":       str("Where people reach it, when that is another address"),
		"namespace": str("The namespace the plugin and its stores are in, in Vault Enterprise or OpenBao"),
		"caFile":    str("A PEM file of the certificate authorities it is trusted by, besides the system's"),
		"auth": object("How the plugin signs in", []string{"method"}, map[string]any{
			"method":    method,
			"path":      str("Where the method is mounted. Default the method's name"),
			"tokenFile": str("The file to sign in with, read each time. kubernetes: the pod's service account token, by default the one Kubernetes mounts. jwt: a JWT. token: a Vault token that something else renews, such as Vault Agent"),
		}),
		"defaults": object("What a SecretStore has that names no mount or role", nil, map[string]any{
			"mount": str("The key-value engine's mount, such as secret"),
			"role":  str("The role to sign in with"),
		}),
		"userLogin": object("How people sign in to it, for the command kigumi shows them", []string{"method"}, map[string]any{
			"method": str("The method, such as oidc"),
			"path":   str("Where it is mounted, when not at its own name"),
			"role":   str("The role people sign in with, when they need one"),
		}),
		"allow": map[string]any{"type": "array", "maxItems": 500, "description": "What each group's SecretStores can use. Without a rule that allows it, a store isn't used",
			"items": object("One rule. A store is allowed when all of one rule allows it", []string{"owners", "paths"}, map[string]any{
				"owners": list("The groups, such as payments, team-a/payments or team-a/*; */* is every group"),
				"paths":  list("The folders their stores can start at or under. {owner.name} and {owner.namespace} are the group's; / is the whole mount"),
				"mounts": list("The mounts they can use, exactly. Default only defaults.mount"),
				"roles":  list("The roles they can use, exactly. Default only defaults.role"),
			})},
	})
	return object("The Vault and OpenBao servers", []string{"connections"}, map[string]any{
		"connections": map[string]any{"type": "array", "minItems": 1, "maxItems": maxConnections, "items": conn, "description": "The servers that SecretStores can name"},
	})
}
