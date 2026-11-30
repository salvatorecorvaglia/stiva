package storage

import "context"

type restoreVersionKey struct{}

// WithRestoreVersion requires versioning at publication and preserves source tags.
func WithRestoreVersion(ctx context.Context) context.Context {
	return context.WithValue(ctx, restoreVersionKey{}, []ObjectTag(nil))
}

func restoreVersionTags(ctx context.Context) ([]ObjectTag, bool) {
	if ctx == nil {
		return nil, false
	}
	tags, ok := ctx.Value(restoreVersionKey{}).([]ObjectTag)
	return tags, ok
}
