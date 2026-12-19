// Package registry reads public container registries: the tags, manifests and
// blobs of a repository, with the anonymous token a registry hands out for
// them. It is plain HTTP, which is all that reading takes.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const (
	// maxBody bounds one answer.
	maxBody = 64 << 20
	// maxPages bounds how many pages of tags are read.
	maxPages = 40
)

// Repo is one repository of a registry.
type Repo struct {
	Host, Path string
	client     *http.Client
	token      string
}

// Open is the repository name of a registry, which needs no scheme. Docker
// Hub is meant where no registry is named, as in nginx and grafana/grafana.
func Open(name string) (*Repo, error) {
	name = strings.Trim(strings.TrimPrefix(strings.TrimSpace(name), "oci://"), "/")
	host, path, ok := strings.Cut(name, "/")
	if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
		host, path = "docker.io", name
	}
	if host == "docker.io" || host == "index.docker.io" {
		host = "registry-1.docker.io"
		if !strings.Contains(path, "/") {
			path = "library/" + path
		}
	}
	if path == "" || strings.ContainsAny(path, " ?#@") {
		return nil, fmt.Errorf("registry: %q names no repository", name)
	}
	return &Repo{Host: host, Path: path, client: http.DefaultClient}, nil
}

// With has the repository use client, such as one for a test server.
func (r *Repo) With(client *http.Client) *Repo {
	r.client = client
	return r
}

// Manifest reads the manifest of a tag or digest, of one of the media types
// in accept, and the digest the registry gives it.
func (r *Repo) Manifest(ctx context.Context, reference string, accept ...string) ([]byte, string, error) {
	manifestBytes, header, err := r.read(ctx, "https://"+r.Host+"/v2/"+r.Path+"/manifests/"+reference, accept...)
	return manifestBytes, header.Get("Docker-Content-Digest"), err
}

// Blob reads a blob.
func (r *Repo) Blob(ctx context.Context, digest string) ([]byte, error) {
	blob, _, err := r.read(ctx, "https://"+r.Host+"/v2/"+r.Path+"/blobs/"+digest)
	return blob, err
}

var nextLink = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)

// Tags lists the tags of the repository. more says there are so many that
// not all were read.
func (r *Repo) Tags(ctx context.Context) (tags []string, more bool, err error) {
	root, err := url.Parse("https://" + r.Host + "/v2/" + r.Path + "/tags/list?n=1000")
	if err != nil {
		return nil, false, err
	}
	at := root
	for range maxPages {
		pageBytes, header, err := r.read(ctx, at.String())
		if err != nil {
			return nil, false, err
		}
		var page struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(pageBytes, &page); err != nil {
			return nil, false, err
		}
		tags = append(tags, page.Tags...)
		next := nextLink.FindStringSubmatch(header.Get("Link"))
		if next == nil {
			return tags, false, nil
		}
		ref, err := url.Parse(next[1])
		if err != nil {
			return nil, false, err
		}
		// The token goes along, so stay with the registry that asked for it.
		if at = at.ResolveReference(ref); at.Host != root.Host || at.Scheme != root.Scheme {
			return nil, false, errors.New("registry: the next page of tags is on another host")
		}
	}
	return tags, true, nil
}

// read gets a URL of the registry, with a token when it asks for one.
func (r *Repo) read(ctx context.Context, address string, accept ...string) ([]byte, http.Header, error) {
	header := http.Header{}
	if len(accept) > 0 {
		header.Set("Accept", strings.Join(accept, ", "))
	}
	for attempt := 0; ; attempt++ {
		if r.token != "" {
			header.Set("Authorization", "Bearer "+r.token)
		}
		resp, err := get(ctx, r.client, address, header)
		if err != nil {
			return nil, http.Header{}, err
		}
		if resp.StatusCode != http.StatusUnauthorized || attempt > 0 {
			data, err := body(resp)
			return data, resp.Header, err
		}
		challenge := resp.Header.Get("WWW-Authenticate")
		if err := resp.Body.Close(); err != nil {
			return nil, http.Header{}, err
		}
		if r.token, err = anonymousToken(ctx, r.client, challenge); err != nil {
			return nil, http.Header{}, err
		}
	}
}

// Fetch gets a public https or http URL whole.
func Fetch(ctx context.Context, address string, header http.Header) ([]byte, error) {
	resp, err := get(ctx, http.DefaultClient, address, header)
	if err != nil {
		return nil, err
	}
	return body(resp)
}

// StatusError is an answer other than 200.
type StatusError struct {
	URL, Status string
	Code        int
}

func (e *StatusError) Error() string { return e.URL + ": " + e.Status }

func get(ctx context.Context, client *http.Client, address string, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	return client.Do(req)
}

func body(resp *http.Response) ([]byte, error) {
	defer func() {
		if err := resp.Body.Close(); err != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{URL: resp.Request.URL.Redacted(), Status: resp.Status, Code: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err == nil && len(data) > maxBody {
		err = fmt.Errorf("%s is larger than %d bytes", resp.Request.URL.Redacted(), maxBody)
	}
	return data, err
}

// anonymousToken asks the realm of a Bearer challenge for a token without
// credentials, which public registries give for pulls.
func anonymousToken(ctx context.Context, client *http.Client, challenge string) (string, error) {
	scheme, params, ok := strings.Cut(challenge, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", errors.New("the registry wants credentials; only public registries are supported")
	}
	fields := map[string]string{}
	for _, part := range strings.Split(params, ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			fields[k] = strings.Trim(v, `"`)
		}
	}
	realm, err := url.Parse(fields["realm"])
	if err != nil || realm.Scheme != "https" {
		return "", errors.New("the registry's token service is not https")
	}
	query := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if fields[k] != "" {
			query.Set(k, fields[k])
		}
	}
	realm.RawQuery = query.Encode()
	resp, err := get(ctx, client, realm.String(), nil)
	if err != nil {
		return "", err
	}
	raw, err := body(resp)
	if err != nil {
		return "", err
	}
	var token struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &token); err != nil {
		return "", err
	}
	if token.Token == "" {
		token.Token = token.AccessToken
	}
	if token.Token == "" {
		return "", errors.New("the registry gave no token")
	}
	return token.Token, nil
}
