package storage

import "context"

type multipartResumeKey struct{}

// WithMultipartResume enables console-only completion reconciliation.
func WithMultipartResume(ctx context.Context) context.Context {
	return context.WithValue(ctx, multipartResumeKey{}, true)
}

func multipartResumeEnabled(ctx context.Context) bool {
	return ctx != nil && ctx.Value(multipartResumeKey{}) == true
}
