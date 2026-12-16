package manifests

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

// RemoteChart is a chart a controller pulls from a Helm or OCI repository
// rather than from the Git repository.
type RemoteChart struct {
	Repo, Name, Version string
}

func (c RemoteChart) String() string {
	return fmt.Sprintf("%s %s from %s", c.Name, c.Version, c.Repo)
}

// maxChartBytes bounds a downloaded chart or repository index.
const maxChartBytes = 64 << 20

// Pull fetches the chart into cache, as helm pull does, and returns the path
// of its archive. A version pulled before is not fetched again. Helm
// repositories and public OCI registries are supported; it is done here, with
// plain HTTP, rather than with Helm's downloader, which would bring all of
// kubectl into the binary.
func Pull(ctx context.Context, cache string, c RemoteChart) (string, error) {
	if c.Name == "" || c.Version == "" || strings.ContainsAny(c.Version, "*^~><=| ") {
		return "", fmt.Errorf("manifests: %s: only an exact chart version can be evaluated", c)
	}
	file := filepath.Join(cache, nameClean(c.Repo), c.Name+"-"+c.Version+".tgz")
	if _, err := os.Stat(file); err == nil {
		return file, nil
	}
	var data []byte
	var err error
	// Argo CD names OCI repositories without a scheme.
	if rest, ok := strings.CutPrefix(c.Repo, "oci://"); ok || !strings.Contains(c.Repo, "://") {
		if !ok {
			rest = c.Repo
		}
		data, err = pullOCI(ctx, rest, c)
	} else {
		data, err = pullHTTP(ctx, c)
	}
	if err != nil {
		return "", fmt.Errorf("manifests: pull %s: %w", c, err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return "", err
	}
	return file, nil
}

func get(ctx context.Context, url string, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	return http.DefaultClient.Do(req)
}

func body(resp *http.Response) ([]byte, error) {
	defer func() {
		if err := resp.Body.Close(); err != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", resp.Request.URL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxChartBytes+1))
	if err == nil && len(data) > maxChartBytes {
		err = fmt.Errorf("%s is larger than %d bytes", resp.Request.URL, maxChartBytes)
	}
	return data, err
}

// pullHTTP reads the repository's index and downloads the version's archive.
func pullHTTP(ctx context.Context, c RemoteChart) ([]byte, error) {
	base := strings.TrimRight(c.Repo, "/") + "/"
	resp, err := get(ctx, base+"index.yaml", nil)
	if err != nil {
		return nil, err
	}
	raw, err := body(resp)
	if err != nil {
		return nil, err
	}
	var index struct {
		Entries map[string][]struct {
			Version string   `json:"version"`
			URLs    []string `json:"urls"`
		} `json:"entries"`
	}
	if err := yaml.Unmarshal(raw, &index); err != nil {
		return nil, fmt.Errorf("read the repository index: %w", err)
	}
	for _, entry := range index.Entries[c.Name] {
		if strings.TrimPrefix(entry.Version, "v") != strings.TrimPrefix(c.Version, "v") || len(entry.URLs) == 0 {
			continue
		}
		ref, err := url.Parse(entry.URLs[0])
		if err != nil {
			return nil, err
		}
		root, err := url.Parse(base)
		if err != nil {
			return nil, err
		}
		resp, err := get(ctx, root.ResolveReference(ref).String(), nil)
		if err != nil {
			return nil, err
		}
		return body(resp)
	}
	return nil, fmt.Errorf("the repository has no version %s of %s", c.Version, c.Name)
}

const helmLayer = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"

// pullOCI downloads the chart layer from a registry, with the anonymous
// token a public registry hands out.
func pullOCI(ctx context.Context, repo string, c RemoteChart) ([]byte, error) {
	host, path, _ := strings.Cut(strings.TrimRight(repo, "/")+"/"+c.Name, "/")
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	header := http.Header{"Accept": {"application/vnd.oci.image.manifest.v1+json"}}
	fetch := func(url string) ([]byte, error) {
		resp, err := get(ctx, url, header)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && header.Get("Authorization") == "" {
			challenge := resp.Header.Get("WWW-Authenticate")
			if err := resp.Body.Close(); err != nil {
				return nil, err
			}
			token, err := anonymousToken(ctx, challenge)
			if err != nil {
				return nil, err
			}
			header.Set("Authorization", "Bearer "+token)
			if resp, err = get(ctx, url, header); err != nil {
				return nil, err
			}
		}
		return body(resp)
	}
	raw, err := fetch("https://" + host + "/v2/" + path + "/manifests/" + c.Version)
	if err != nil {
		return nil, err
	}
	var manifest struct {
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, err
	}
	for _, layer := range manifest.Layers {
		if layer.MediaType != helmLayer {
			continue
		}
		data, err := fetch("https://" + host + "/v2/" + path + "/blobs/" + layer.Digest)
		if err != nil {
			return nil, err
		}
		if sum := sha256.Sum256(data); "sha256:"+hex.EncodeToString(sum[:]) != layer.Digest {
			return nil, fmt.Errorf("the chart does not match its digest %s", layer.Digest)
		}
		return data, nil
	}
	return nil, errors.New("the artifact holds no Helm chart")
}

// anonymousToken asks the realm of a Bearer challenge for a token without
// credentials, which public registries give for pulls.
func anonymousToken(ctx context.Context, challenge string) (string, error) {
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
	resp, err := get(ctx, realm.String(), nil)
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

func nameClean(text string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, text), "_")
}

// missingDependencies are the chart's dependencies that are not in its
// charts directory, which helm template would fail on.
func missingDependencies(c *chart.Chart) []string {
	present := map[string]bool{}
	for _, dep := range c.Dependencies() {
		present[dep.Name()] = true
	}
	var missing []string
	for _, dep := range c.Metadata.Dependencies {
		if !present[dep.Name] {
			missing = append(missing, dep.Name)
		}
	}
	return missing
}
