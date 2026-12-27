package artifact

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	scheme    = "artifact://"
	extension = ".md"
	uriParts  = 4
)

var ErrBadURI = errors.New("artifact: not a canonical artifact URI")

var segmentName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

type URI struct {
	Scope string
	RunID string
	Stage string
	Name  string
}

func ParseURI(raw string) (URI, error) {
	rest, hasScheme := strings.CutPrefix(raw, scheme)
	parts := strings.Split(rest, "/")
	if !hasScheme || len(parts) != uriParts {
		return URI{}, fmt.Errorf("%w: %q", ErrBadURI, raw)
	}
	name, markdown := strings.CutSuffix(parts[3], extension)
	uri := URI{Scope: parts[0], RunID: parts[1], Stage: parts[2], Name: name}
	if !markdown || !uri.valid() {
		return URI{}, fmt.Errorf("%w: %q", ErrBadURI, raw)
	}
	return uri, nil
}

func (u URI) String() string { return scheme + u.path() }

func (u URI) path() string {
	return u.Scope + "/" + u.RunID + "/" + u.Stage + "/" + u.Name + extension
}

func (u URI) valid() bool {
	for _, part := range []string{u.Scope, u.RunID, u.Stage, u.Name} {
		if !segmentName.MatchString(part) {
			return false
		}
	}
	return true
}
