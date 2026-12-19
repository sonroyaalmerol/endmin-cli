package upgrades

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/manifests"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/registry"
)

// Client looks upgrades up.
type Client struct {
	// Cache is where charts are kept between calls.
	Cache string
	// HTTP reads registries and Fetch everything else; nil uses the default
	// of each.
	HTTP  *http.Client
	Fetch func(ctx context.Context, address string, header http.Header) ([]byte, error)
}

// shownVersions is how many of the versions in between are named.
const shownVersions = 12

const (
	ociIndex       = "application/vnd.oci.image.index.v1+json"
	ociManifest    = "application/vnd.oci.image.manifest.v1+json"
	dockerIndex    = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// splitImage takes an image reference apart, such as
// ghcr.io/me/app:1.2.3@sha256:….
func splitImage(image string) (name, tag, digest string) {
	name, digest, _ = strings.Cut(strings.TrimSpace(image), "@")
	if at := strings.LastIndexByte(name, ':'); at > strings.LastIndexByte(name, '/') {
		name, tag = name[:at], name[at+1:]
	}
	return name, tag, digest
}

// Image reports what an image could be upgraded to. link is its source
// repository, when the image does not say; to is the tag to read the changes
// up to, the latest by default.
func (c *Client) Image(ctx context.Context, image, to, link string, notes bool) (string, error) {
	name, tag, digest := splitImage(image)
	repo, err := registry.Open(name)
	if err != nil {
		return "", err
	}
	if c.HTTP != nil {
		repo = repo.With(c.HTTP)
	}
	tags, more, err := repo.Tags(ctx)
	if err != nil {
		return "", fmt.Errorf("%s: read its tags: %w", name, err)
	}
	var out base.TextBuffer
	out.Add(image + "\n")
	if more {
		out.Add("The repository has more tags than were read, so there may be a newer one.\n")
	}
	current, ok := parse(tag)
	target := to
	if !ok {
		target = newest(tags)
		out.Add("The tag " + quoted(tag, "latest") + " names no version, so what runs depends on when it was pulled.")
		if target == "" {
			out.Add(" No tag of this image names a plain version.")
			return out.String(), nil
		}
		out.Add(" The newest version is " + target + "; pin to it or to its digest.\n")
	} else {
		found := newer(current, tags)
		writeNewer(&out, found)
		if target == "" {
			target = found.Latest
		}
		if !slices.Contains(tags, tag) {
			out.Add("The registry no longer has the tag " + tag + ".\n")
		}
	}
	if target == "" {
		target = tag
	} else if !slices.Contains(tags, target) {
		return out.String(), fmt.Errorf("%s has no tag %s", name, target)
	}
	info, err := c.inspect(ctx, repo, target)
	if err != nil {
		out.Addf("%s could not be inspected: %v\n", target, err)
	} else {
		out.Add(target + " has digest " + info.digest)
		if info.created != "" {
			out.Add(", built " + info.created)
		}
		out.Add("\n")
		if target == tag && digest != "" && info.digest != "" && digest != info.digest {
			out.Add("The tag was pushed again since: the digest in use is an older build of it.\n")
		}
		if link == "" {
			link = info.source
		}
	}
	if !notes || !ok || target == tag {
		return out.String(), nil
	}
	if end, parsed := parse(target); parsed {
		out.Add(c.describe(ctx, []string{link}, releaseSpans(name, current, end)...) + "\n")
	}
	return out.String(), nil
}

// releaseSpans are the ways a repository may tag the releases of an image.
func releaseSpans(image string, from, to version) []span {
	return []span{{from: from, to: to}, {name: image[strings.LastIndexByte(image, '/')+1:], from: from, to: to}}
}

func quoted(text, fallback string) string {
	if text == "" {
		text = fallback
	}
	return `"` + text + `"`
}

func writeNewer(out *base.TextBuffer, found Newer) {
	if found.Count == 0 {
		out.Add("It is the newest of its kind.\n")
		return
	}
	out.Add("Newest: " + found.Latest)
	if found.Minor != "" && found.Minor != found.Latest {
		out.Add("; within the same major version: " + found.Minor)
	}
	if found.Patch != "" && found.Patch != found.Minor && found.Patch != found.Latest {
		out.Add("; within the same minor version: " + found.Patch)
	}
	out.Addf(". %d newer", found.Count)
	if found.Count > 1 {
		shown := found.Between[max(0, len(found.Between)-shownVersions):]
		out.Add(": ")
		if len(shown) < found.Count {
			out.Add("… ")
		}
		out.Add(strings.Join(shown, ", "))
	}
	out.Add(".\n")
}

// describe is the changelog from the links that name a repository: every one
// that has something to say, or why none has.
func (c *Client) describe(ctx context.Context, links []string, spans ...span) string {
	var said []string
	var silent string
	seen := map[source]bool{}
	for _, link := range links {
		s, ok := sourceOf(link)
		if !ok || seen[s] || len(seen) == maxSources {
			continue
		}
		seen[s] = true
		if text, found := c.changelog(ctx, s, spans...); found {
			said = append(said, text)
		} else if silent == "" {
			silent = text
		}
	}
	switch {
	case len(said) > 0:
		return strings.Join(said, "\n\n")
	case silent != "":
		return silent
	}
	return "It does not say where its source is, so there are no release notes to read; give source when you know it."
}

// maxSources bounds how many repositories are asked about one upgrade.
const maxSources = 3

type imageInfo struct{ digest, source, created string }

// inspect reads what an image says about itself: its labels, or the
// annotations of its manifest.
func (c *Client) inspect(ctx context.Context, repo *registry.Repo, tag string) (imageInfo, error) {
	manifestBytes, digest, err := repo.Manifest(ctx, tag, ociIndex, dockerIndex, ociManifest, dockerManifest)
	if err != nil {
		return imageInfo{}, err
	}
	image := imageInfo{digest: digest}
	type build struct {
		Digest   string `json:"digest"`
		Platform struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	}
	type manifest struct {
		Annotations map[string]string `json:"annotations"`
		Manifests   []build           `json:"manifests"`
		Config      struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	var m manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return image, err
	}
	image.take(m.Annotations)
	if len(m.Manifests) > 0 {
		at := slices.IndexFunc(m.Manifests, func(b build) bool { return b.Platform.OS == "linux" && b.Platform.Architecture == "amd64" })
		if manifestBytes, _, err = repo.Manifest(ctx, m.Manifests[max(at, 0)].Digest, ociManifest, dockerManifest); err != nil {
			return image, nil
		}
		m = manifest{}
		if json.Unmarshal(manifestBytes, &m) != nil {
			return image, nil
		}
		image.take(m.Annotations)
	}
	if m.Config.Digest == "" {
		return image, nil
	}
	configBytes, err := repo.Blob(ctx, m.Config.Digest)
	if err != nil {
		return image, nil
	}
	var config struct {
		Created string `json:"created"`
		Config  struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if json.Unmarshal(configBytes, &config) == nil {
		image.take(config.Config.Labels)
		if image.created == "" {
			image.created = config.Created
		}
	}
	// Reproducible builds carry a date that means nothing.
	if strings.HasPrefix(image.created, "19") || strings.HasPrefix(image.created, "0001") {
		image.created = ""
	}
	return image, nil
}

func (i *imageInfo) take(labels map[string]string) {
	for _, key := range []string{"org.opencontainers.image.source", "org.opencontainers.image.url", "org.label-schema.vcs-url"} {
		if _, ok := sourceOf(labels[key]); ok && i.source == "" {
			i.source = labels[key]
		}
	}
	if i.created == "" {
		i.created = labels["org.opencontainers.image.created"]
	}
}

// Chart reports what a chart could be upgraded to, what its default values
// change on the way, and what its release notes say.
func (c *Client) Chart(ctx context.Context, repo, name, at, to, link string, notes bool) (string, error) {
	list, err := manifests.Versions(ctx, repo, name)
	if err != nil {
		return "", fmt.Errorf("%s from %s: %w", name, repo, err)
	}
	find := func(text string) (manifests.ChartVersion, bool) {
		for _, v := range list {
			if strings.TrimPrefix(v.Version, "v") == strings.TrimPrefix(text, "v") {
				return v, true
			}
		}
		return manifests.ChartVersion{}, false
	}
	tags := make([]string, len(list))
	for i, v := range list {
		tags[i] = v.Version
	}
	var out base.TextBuffer
	out.Add("chart " + name + " " + at + " from " + repo + "\n")
	current, ok := parse(at)
	if !ok {
		latest := newest(tags)
		v, _ := find(latest)
		out.Add("The newest version is " + latest + appVersion(v) + ". Give the version in use to see what changes.\n")
		return out.String(), nil
	}
	found := newer(current, tags)
	writeNewer(&out, found)
	if to == "" {
		to = found.Latest
	}
	if to == "" {
		return out.String(), nil
	}
	next, ok := find(to)
	if !ok {
		return out.String(), fmt.Errorf("%s has no version %s", name, to)
	}
	from, known := find(at)
	if !known {
		from.Version = at
	}
	change, err := manifests.CompareCharts(ctx, c.Cache, repo, name, from.Version, next.Version)
	if err != nil {
		out.Addf("The two versions could not be compared: %v\n", err)
	} else {
		out.Add(change.String())
		next.Sources = append(next.Sources, change.Links...)
	}
	if next.Deprecated {
		out.Add("The chart is marked deprecated.\n")
	}
	if !notes {
		return out.String(), nil
	}
	end, parsed := parse(next.Version)
	if !parsed {
		return out.String(), nil
	}
	// The chart's own releases carry its name where a repository has several
	// charts; everything else is released as the app it deploys.
	spans := []span{{name: name, from: current, to: end}}
	appFrom, ok1 := parse(change.App[0])
	appTo, ok2 := parse(change.App[1])
	if ok1 && ok2 {
		spans = append(spans, span{from: appFrom, to: appTo})
	}
	links := append([]string{link}, next.Sources...)
	out.Add(c.describe(ctx, append(links, next.Home, repo), spans...) + "\n")
	return out.String(), nil
}

func appVersion(v manifests.ChartVersion) string {
	if v.AppVersion == "" {
		return ""
	}
	return " (app " + v.AppVersion + ")"
}
