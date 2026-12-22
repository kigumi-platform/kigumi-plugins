package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// push is a registry.v1 push event's data.
type push struct {
	Registry     string   `json:"registry"`
	URL          string   `json:"url"`
	Repositories []string `json:"repositories"`
	Tag          string   `json:"tag"`
	Digest       string   `json:"digest,omitempty"`
	MediaType    string   `json:"mediaType,omitempty"`
	Actor        *actor   `json:"actor,omitempty"`
	DeliveryID   string   `json:"deliveryId"`
}

type actor struct {
	Login string `json:"login"`
}

// pushed is one push a webhook tells of, before the catalog places it.
type pushed struct {
	path string // the repository's path in the registry
	push
	// stamp tells pushes of one tag apart when the registry sends no
	// digest, such as Docker Hub's pushed_at.
	stamp string
}

// errIgnored is a webhook of nothing a trigger uses, such as a delete, a
// scan finished or a ping.
var errIgnored = errors.New("ignored")

// parse reads the pushes a registry's webhook tells of. A push by digest
// alone, without a tag, is left out: such as each platform's manifest of a
// multi-platform image, pushed before its index.
func parse(r *registry, header http.Header, body []byte) ([]pushed, error) {
	var out []pushed
	add := func(path, tag, digest, mediaType, login, stamp string) {
		path = strings.ToLower(strings.Trim(path, "/"))
		if tag == "" || !tagRE.MatchString(tag) || !pathRE.MatchString(path) || len(path) > 255 {
			return
		}
		if !digestRE.MatchString(digest) {
			digest = ""
		}
		if len(mediaType) > 256 {
			mediaType = ""
		}
		p := pushed{path: path, stamp: stamp, push: push{Registry: r.ID, Tag: tag, Digest: digest, MediaType: mediaType}}
		if login != "" && len(login) <= 256 {
			p.Actor = &actor{Login: login}
		}
		out = append(out, p)
	}
	bad := func(err error) error { return fmt.Errorf("payload: %v", err) }
	switch r.Type {
	case typeHarbor:
		var b struct {
			Type      string `json:"type"`
			Operator  string `json:"operator"`
			EventData struct {
				Resources []struct {
					Digest string `json:"digest"`
					Tag    string `json:"tag"`
				} `json:"resources"`
				Repository struct {
					RepoFullName string `json:"repo_full_name"`
				} `json:"repository"`
			} `json:"event_data"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, bad(err)
		}
		if b.Type != "PUSH_ARTIFACT" {
			return nil, errIgnored
		}
		for _, res := range b.EventData.Resources {
			add(b.EventData.Repository.RepoFullName, res.Tag, res.Digest, "", b.Operator, "")
		}
	case typeGHCR:
		ev := header.Get("X-GitHub-Event")
		if ev != "package" && ev != "registry_package" {
			return nil, errIgnored
		}
		type pkg struct {
			Name        string `json:"name"`
			PackageType string `json:"package_type"`
			Owner       struct {
				Login string `json:"login"`
			} `json:"owner"`
			PackageVersion struct {
				Version           string `json:"version"`
				ContainerMetadata struct {
					Tag struct {
						Name   string `json:"name"`
						Digest string `json:"digest"`
					} `json:"tag"`
					Manifest struct {
						MediaType string `json:"media_type"`
					} `json:"manifest"`
				} `json:"container_metadata"`
			} `json:"package_version"`
		}
		var b struct {
			Action          string `json:"action"`
			Package         *pkg   `json:"package"`
			RegistryPackage *pkg   `json:"registry_package"`
			Sender          struct {
				Login string `json:"login"`
			} `json:"sender"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, bad(err)
		}
		p := b.Package
		if p == nil {
			p = b.RegistryPackage
		}
		if b.Action != "published" || p == nil || !strings.EqualFold(p.PackageType, "container") {
			return nil, errIgnored
		}
		m := p.PackageVersion.ContainerMetadata
		digest := m.Tag.Digest
		if digest == "" {
			digest = p.PackageVersion.Version
		}
		add(p.Owner.Login+"/"+p.Name, m.Tag.Name, digest, m.Manifest.MediaType, b.Sender.Login, "")
	case typeDockerHub:
		var b struct {
			PushData struct {
				PushedAt json.Number `json:"pushed_at"`
				Pusher   string      `json:"pusher"`
				Tag      string      `json:"tag"`
			} `json:"push_data"`
			Repository struct {
				RepoName string `json:"repo_name"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, bad(err)
		}
		add(b.Repository.RepoName, b.PushData.Tag, "", "", b.PushData.Pusher, b.PushData.PushedAt.String())
	case typeQuay:
		var b struct {
			Repository  string   `json:"repository"`
			UpdatedTags []string `json:"updated_tags"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, bad(err)
		}
		for _, t := range b.UpdatedTags {
			add(b.Repository, t, "", "", "", "")
		}
	case typeACR, typeDistribution:
		// ACR sends one event; a distribution registry an envelope of
		// them. Each also tells of blobs pushed, which are no image.
		type distEvent struct {
			ID     string `json:"id"`
			Action string `json:"action"`
			Target struct {
				MediaType  string `json:"mediaType"`
				Digest     string `json:"digest"`
				Repository string `json:"repository"`
				Tag        string `json:"tag"`
			} `json:"target"`
			Actor struct {
				Name string `json:"name"`
			} `json:"actor"`
		}
		var evs []distEvent
		if r.Type == typeACR {
			var e distEvent
			if err := json.Unmarshal(body, &e); err != nil {
				return nil, bad(err)
			}
			evs = []distEvent{e}
		} else {
			var b struct {
				Events []distEvent `json:"events"`
			}
			if err := json.Unmarshal(body, &b); err != nil {
				return nil, bad(err)
			}
			evs = b.Events
		}
		for _, e := range evs {
			if e.Action != "push" || !isManifest(e.Target.MediaType) {
				continue
			}
			add(e.Target.Repository, e.Target.Tag, e.Target.Digest, e.Target.MediaType, e.Actor.Name, "")
		}
	case typeECR:
		var b struct {
			Source  string `json:"source"`
			Account string `json:"account"`
			Region  string `json:"region"`
			Detail  struct {
				Result     string `json:"result"`
				Repository string `json:"repository-name"`
				Digest     string `json:"image-digest"`
				ActionType string `json:"action-type"`
				Tag        string `json:"image-tag"`
			} `json:"detail"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, bad(err)
		}
		if b.Source != "aws.ecr" || b.Detail.ActionType != "PUSH" || b.Detail.Result != "SUCCESS" {
			return nil, errIgnored
		}
		// An event of another account's or region's registry is not this
		// registry's, whoever sent it.
		if account, region, _ := ecrHost(r.Host); b.Account != account || b.Region != region {
			return nil, errIgnored
		}
		add(b.Detail.Repository, b.Detail.Tag, b.Detail.Digest, "", "", "")
	case typeArtifactory:
		var b struct {
			Domain    string `json:"domain"`
			EventType string `json:"event_type"`
			Source    string `json:"source"`
			Data      struct {
				RepoKey   string `json:"repo_key"`
				ImageName string `json:"image_name"`
				Tag       string `json:"tag"`
				SHA256    string `json:"sha256"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &b); err != nil {
			return nil, bad(err)
		}
		if b.Domain != "docker" || b.EventType != "pushed" {
			return nil, errIgnored
		}
		digest := ""
		if b.Data.SHA256 != "" {
			digest = "sha256:" + b.Data.SHA256
		}
		add(b.Data.RepoKey+"/"+b.Data.ImageName, b.Data.Tag, digest, "", strings.TrimPrefix(b.Source, "jfrog/"), "")
	}
	if len(out) == 0 {
		return nil, errIgnored
	}
	if len(out) > 100 {
		out = out[:100]
	}
	id := deliveryID(header, body)
	for i := range out {
		out[i].URL = "oci://" + r.Host + "/" + out[i].path
		out[i].DeliveryID = id
		if len(out) > 1 {
			out[i].DeliveryID = id + "-" + strconv.Itoa(i)
		}
	}
	return out, nil
}

// isManifest says whether a media type is an image's manifest or index,
// not a layer's or a config's.
func isManifest(mt string) bool {
	return strings.Contains(mt, "manifest") || strings.Contains(mt, "image.index")
}
