package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	listTimeout = time.Minute
	// maxBody bounds what is read of an answer: a list is some 400 bytes
	// an Application.
	maxBody = 256 << 20
	// maxError is how much of an error answer is read.
	maxError = 64 << 10
)

// appFields are the parts of an Application the plugin reads. Argo CD
// leaves out the rest, such as the tree of resources, which is most of it.
var appFields = []string{
	"metadata.name", "metadata.namespace", "metadata.uid", "metadata.resourceVersion",
	"spec.project",
	"status.sync.status", "status.sync.revision", "status.sync.revisions",
	"status.sync.comparedTo.source", "status.sync.comparedTo.sources",
	"status.health", "status.history", "status.summary.images",
	"status.operationState.phase", "status.operationState.message",
	"status.operationState.startedAt", "status.operationState.finishedAt",
	"status.operationState.operation",
	"status.operationState.syncResult.revision", "status.operationState.syncResult.revisions",
	"status.operationState.syncResult.source", "status.operationState.syncResult.sources",
}

// listFields are what a list can be asked for that tells whether an
// Application is as it was. Unlike a stream, a list gives only fields Argo
// CD has made for it: no history, uid or resource version, whatever is
// asked, and in 2.14 no spec.project alone.
var listFields = []string{
	"metadata.name", "metadata.namespace",
	"status.sync.status", "status.health", "status.operationState.phase", "status.operationState.startedAt",
}

// application is what the plugin reads of an Argo CD Application. Sources
// also hold a chart's values, which can be secret: what is not here is
// never kept.
type application struct {
	Metadata struct {
		Name            string `json:"name"`
		Namespace       string `json:"namespace"`
		UID             string `json:"uid"`
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Spec struct {
		Project string `json:"project"`
	} `json:"spec"`
	Status struct {
		Sync struct {
			Status     string   `json:"status"`
			Revision   string   `json:"revision"` // what is declared now, deployed or not
			Revisions  []string `json:"revisions"`
			ComparedTo struct {
				Source  source   `json:"source"`
				Sources []source `json:"sources"`
			} `json:"comparedTo"`
		} `json:"sync"`
		Health struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"health"`
		History []revisionHistory `json:"history"`
		Summary struct {
			Images []string `json:"images"`
		} `json:"summary"`
		OperationState *operationState `json:"operationState"`
	} `json:"status"`
}

// synced is what Argo CD synced: one source, or several with a revision
// each.
type synced struct {
	Revision  string   `json:"revision"`
	Revisions []string `json:"revisions"`
	Source    source   `json:"source"`
	Sources   []source `json:"sources"`
}

type source struct {
	Path      string `json:"path"`
	Chart     string `json:"chart"`
	Kustomize *struct {
		Images []string `json:"images"`
	} `json:"kustomize"`
	Helm *struct {
		Parameters []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"parameters"`
	} `json:"helm"`
}

type revisionHistory struct {
	synced
	ID              int64      `json:"id"`
	DeployStartedAt *time.Time `json:"deployStartedAt"`
	DeployedAt      time.Time  `json:"deployedAt"`
	InitiatedBy     initiator  `json:"initiatedBy"`
}

type initiator struct {
	Username  string `json:"username"`
	Automated bool   `json:"automated"`
}

// operationState is the Application's last operation, going or finished.
type operationState struct {
	Phase      string     `json:"phase"`
	Message    string     `json:"message"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	Operation  struct {
		InitiatedBy initiator `json:"initiatedBy"`
		Sync        *struct {
			DryRun    bool              `json:"dryRun"`
			Resources []json.RawMessage `json:"resources"`
			synced
		} `json:"sync"`
	} `json:"operation"`
	SyncResult *synced `json:"syncResult"`
}

// watchEvent is one change of the stream.
type watchEvent struct {
	Type        string      `json:"type"` // ADDED, MODIFIED or DELETED
	Application application `json:"application"`
}

// argoError is Argo CD refusing or failing a call; status is 0 when it
// could not be reached.
type argoError struct {
	status int
	err    error
}

func (e *argoError) Error() string {
	switch e.status {
	case 0:
		return "it can't be reached: " + e.err.Error()
	case http.StatusUnauthorized:
		return "it refused the token: the token is wrong, expired or revoked"
	case http.StatusForbidden:
		return "the token has no permission to read applications"
	}
	return fmt.Sprintf("it answered %d", e.status)
}

func (e *argoError) Unwrap() error { return e.err }

// client calls one Argo CD's API, only to read.
type client struct {
	base     string // the API's address, without a trailing slash
	token    string // the file with the token, read on every call
	projects []string
	lists    *http.Client
	streams  *http.Client // without a timeout: a stream lasts
}

// newClient makes a client that trusts the authorities in caFile besides
// the system's.
func newClient(base, tokenFile, caFile string, projects []string) (*client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// A server that is gone without a word ends the stream in a minute.
	tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 20 * time.Second, Interval: 10 * time.Second, Count: 4}}).DialContext
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("caFile: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("caFile has no certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	// The token goes to the address configured, never where it points.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{base: strings.TrimRight(base, "/"), token: tokenFile, projects: projects,
		lists:   &http.Client{Timeout: listTimeout, Transport: logs.Transport(tr), CheckRedirect: stay},
		streams: &http.Client{Transport: tr, CheckRedirect: stay}}, nil
}

// get calls path with q, limited to the projects. The body is the caller's
// to close.
func (c *client) get(ctx context.Context, hc *http.Client, path string, q url.Values) (*http.Response, error) {
	raw, err := os.ReadFile(c.token)
	if err != nil {
		return nil, fmt.Errorf("the token file %s can't be read", filepath.Base(c.token))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, fmt.Errorf("the token file %s is empty", filepath.Base(c.token))
	}
	if len(c.projects) > 0 {
		q["projects"] = c.projects
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address and its long query
		}
		return nil, &argoError{err: err}
	}
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, maxError))
		res.Body.Close()
		return nil, &argoError{status: res.StatusCode, err: errors.New(clip(strings.TrimSpace(string(b)), 300))}
	}
	return res, nil
}

// fields is the query that asks for these fields under prefix, and more.
func fields(prefix string, names []string, more ...string) url.Values {
	out := slices.Clone(more)
	for _, n := range names {
		out = append(out, prefix+n)
	}
	return url.Values{"fields": {strings.Join(out, ",")}}
}

// list reads the listFields of every Application the token can read.
func (c *client) list(ctx context.Context) ([]*application, error) {
	res, err := c.get(ctx, c.lists, "/api/v1/applications", fields("items.", listFields, "metadata.resourceVersion"))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Items []*application `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxBody)).Decode(&out); err != nil {
		return nil, fmt.Errorf("its list of applications can't be read: %w", err)
	}
	return out.Items, nil
}

// one reads one Application, nil when it is not there, which Argo CD
// answers as if it may not be read.
func (c *client) one(ctx context.Context, k key) (*application, error) {
	res, err := c.get(ctx, c.lists, "/api/v1/applications/"+url.PathEscape(k.name), url.Values{"appNamespace": {k.namespace}})
	if ae := (*argoError)(nil); errors.As(err, &ae) && (ae.status == http.StatusNotFound || ae.status == http.StatusForbidden) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	a := &application{}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxBody)).Decode(a); err != nil {
		return nil, fmt.Errorf("the application %s can't be read: %w", k, err)
	}
	return a, nil
}

// stream calls each with every Application there is, as ADDED, and then
// with every change, until ctx ends or the stream does.
func (c *client) stream(ctx context.Context, each func(watchEvent)) error {
	res, err := c.get(ctx, c.streams, "/api/v1/stream/applications", fields("result.application.", appFields, "result.type"))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	for {
		var m struct {
			Result *watchEvent `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		switch err := dec.Decode(&m); {
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return errors.New("its stream of applications ended")
		case err != nil:
			return fmt.Errorf("its stream of applications broke off: %w", err)
		}
		if m.Error != nil {
			return errors.New("its stream of applications failed: " + clip(m.Error.Message, 300))
		}
		if m.Result != nil && m.Result.Application.Metadata.Name != "" {
			each(*m.Result)
		}
	}
}
