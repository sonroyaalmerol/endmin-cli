package webui

import "context"

type identityKey struct{}

type requestIdentity struct {
	username string
	admin    bool
}

func WithIdentity(ctx context.Context, username string, admin bool) context.Context {
	return context.WithValue(ctx, identityKey{}, requestIdentity{username: username, admin: admin})
}

func identityFrom(ctx context.Context) (requestIdentity, bool) {
	if ctx == nil {
		return requestIdentity{}, false
	}
	value, ok := ctx.Value(identityKey{}).(requestIdentity)
	return value, ok
}
