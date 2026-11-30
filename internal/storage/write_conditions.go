package storage

import (
	"context"
	"errors"
	"strings"
)

type writeConditionsKey struct{}

// WriteConditions apply to the current destination object at publication time.
type WriteConditions struct {
	IfMatch     string
	IfNoneMatch string
}

func WithWriteConditions(ctx context.Context, conditions WriteConditions) context.Context {
	if conditions == (WriteConditions{}) {
		return ctx
	}
	return context.WithValue(ctx, writeConditionsKey{}, conditions)
}

func (fs *FilesystemEngine) checkWriteConditions(ctx context.Context, bucket, key string) error {
	if ctx == nil {
		return nil
	}
	conditions, ok := ctx.Value(writeConditionsKey{}).(WriteConditions)
	if !ok {
		return nil
	}
	current, err := fs.metadata.GetObjectMeta(bucket, key, "")
	if err != nil && !errors.Is(err, errObjectMetaNotFound) {
		return err
	}
	return conditions.Check(current)
}

// Check evaluates a condition against an object snapshot. A current delete
// marker represents an absent object.
func (conditions WriteConditions) Check(object *ObjectInfo) error {
	exists := object != nil && !object.IsDeleteMarker
	if conditions.IfMatch != "" && !exists {
		return &S3Error{Code: "NoSuchKey", Message: "The specified key does not exist."}
	}
	if exists && ((conditions.IfMatch != "" && !matchesWriteETag(conditions.IfMatch, object.ETag)) ||
		(conditions.IfNoneMatch != "" && matchesWriteETag(conditions.IfNoneMatch, object.ETag))) {
		return &S3Error{Code: "PreconditionFailed", Message: "At least one of the preconditions you specified did not hold."}
	}
	return nil
}

func matchesWriteETag(header, etag string) bool {
	for tag := range strings.SplitSeq(header, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || tag == etag || tag == `"`+etag+`"` {
			return true
		}
	}
	return false
}
