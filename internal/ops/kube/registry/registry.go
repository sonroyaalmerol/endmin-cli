// Package registry reads public container registries: the tags, manifests and
// blobs of a repository, without credentials.
package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
)

const (
	// maxBody bounds one answer.
	maxBody = 64 << 20
	// maxPages bounds how many pages of tags are read.
	maxPages = 40
	pageSize = 1000
)

// Repo is one repository of a registry.
type Repo struct{ remote *remote.Repository }

// Open is the repository name of a registry, which needs no scheme. Docker
// Hub is meant where no registry is named, as in nginx and grafana/grafana.
func Open(name string) (*Repo, error) {
	name = strings.Trim(strings.TrimPrefix(strings.TrimSpace(name), "oci://"), "/")
	host, path, ok := strings.Cut(name, "/")
	if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
		host, path = "docker.io", name
	}
	if (host == "docker.io" || host == "index.docker.io") && !strings.Contains(path, "/") {
		path = "library/" + path
	}
	if host == "index.docker.io" {
		host = "docker.io"
	}
	repo := &remote.Repository{
		Reference:        registry.Reference{Registry: host, Repository: path},
		TagListPageSize:  pageSize,
		TagListMaxPages:  maxPages,
		MaxMetadataBytes: maxBody,
	}
	if err := errors.Join(repo.Reference.ValidateRegistry(), repo.Reference.ValidateRepository()); err != nil {
		return nil, fmt.Errorf("registry: %q names no repository: %w", name, err)
	}
	repo.Client = &auth.Client{Client: http.DefaultClient, Cache: auth.NewCache()}
	return &Repo{repo}, nil
}

// With has the repository use client, for a test server: tokens may then come
// from this machine too.
func (r *Repo) With(client *http.Client) *Repo {
	r.remote.Client = &auth.Client{Client: client, Cache: auth.NewCache(), BlockedRealmPrefixes: []netip.Prefix{}}
	return r
}

// Manifest reads the manifest of a tag or digest, of one of the media types
// in accept, and its digest.
func (r *Repo) Manifest(ctx context.Context, reference string, accept ...string) ([]byte, string, error) {
	r.remote.ManifestMediaTypes = accept
	return whole(r.remote.Manifests().FetchReference(ctx, reference))
}

// Blob reads a blob.
func (r *Repo) Blob(ctx context.Context, digest string) ([]byte, error) {
	fetcher, ok := r.remote.Blobs().(registry.ReferenceFetcher)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	data, _, err := whole(fetcher.FetchReference(ctx, digest))
	return data, err
}

// whole reads what was fetched, which must match its digest.
func whole(found ocispec.Descriptor, from io.ReadCloser, err error) (data []byte, digest string, _ error) {
	if err != nil {
		return nil, "", err
	}
	if found.Size > maxBody {
		err = fmt.Errorf("registry: %s is larger than %d bytes", found.Digest, maxBody)
	} else {
		data, err = content.ReadAll(from, found)
	}
	return data, found.Digest.String(), errors.Join(err, from.Close())
}

// Tags lists the tags of the repository. more says there are so many that
// not all were read.
func (r *Repo) Tags(ctx context.Context) (tags []string, more bool, err error) {
	err = r.remote.Tags(ctx, "", func(page []string) error {
		tags = append(tags, page...)
		return nil
	})
	if errors.Is(err, errdef.ErrTooManyPages) {
		return tags, true, nil
	}
	return tags, false, err
}

// Fetch gets a public https or http URL whole.
func Fetch(ctx context.Context, address string, header http.Header) (data []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", resp.Request.URL.Redacted(), resp.Status)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err == nil && len(data) > maxBody {
		err = fmt.Errorf("%s is larger than %d bytes", resp.Request.URL.Redacted(), maxBody)
	}
	return data, err
}
