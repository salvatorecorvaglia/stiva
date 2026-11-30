package storage

import "context"

type userMetadataKey struct{}

type userMetadataOptions struct {
	values          map[string]string
	replaceOnCopy   bool
	replacementType string
}

// WithUserMetadata attaches user metadata to a new object or multipart upload.
func WithUserMetadata(ctx context.Context, values map[string]string) context.Context {
	return context.WithValue(ctx, userMetadataKey{}, userMetadataOptions{values: values})
}

// WithCopyMetadataReplacement replaces user metadata and Content-Type on copy.
func WithCopyMetadataReplacement(ctx context.Context, values map[string]string, contentType string) context.Context {
	return context.WithValue(ctx, userMetadataKey{}, userMetadataOptions{
		values: values, replaceOnCopy: true, replacementType: contentType,
	})
}

func userMetadataFromContext(ctx context.Context) userMetadataOptions {
	if ctx != nil {
		options, _ := ctx.Value(userMetadataKey{}).(userMetadataOptions)
		return options
	}
	return userMetadataOptions{}
}
