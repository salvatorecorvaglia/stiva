package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"
)

// maxLifecycleRules matches the S3 limit on rules per configuration.
const maxLifecycleRules = 1000

// EffectivePrefix returns the key prefix a rule applies to, whichever of the
// three places S3 allows it to be written in: the legacy rule-level <Prefix>,
// <Filter><Prefix>, or <Filter><And><Prefix>. Validate guarantees at most one
// of them is set.
func (r LifecycleRule) EffectivePrefix() string {
	switch {
	case r.Prefix != "":
		return r.Prefix
	case r.Filter.And != nil:
		return r.Filter.And.Prefix
	default:
		return r.Filter.Prefix
	}
}

// Validate checks that each rule can be evaluated without widening its scope.
func (lc *LifecycleConfiguration) Validate() error {
	if lc == nil || len(lc.Rules) == 0 {
		return &S3Error{Code: "MalformedXML", Message: "The lifecycle configuration must contain at least one rule."}
	}
	if len(lc.Rules) > maxLifecycleRules {
		return &S3Error{Code: "MalformedXML", Message: fmt.Sprintf("The lifecycle configuration cannot contain more than %d rules.", maxLifecycleRules)}
	}
	for i := range lc.Rules {
		if err := lc.Rules[i].validate(); err != nil {
			return err
		}
	}
	return nil
}

func (r LifecycleRule) validate() error {
	if !strings.EqualFold(r.Status, "Enabled") && !strings.EqualFold(r.Status, "Disabled") {
		return &S3Error{Code: "MalformedXML", Message: fmt.Sprintf("Rule %q: Status must be Enabled or Disabled.", r.ID)}
	}

	f := r.Filter
	topLevel := 0
	for _, present := range []bool{f.Prefix != "", f.Tag != nil, f.And != nil, f.ObjectSizeGreaterThan != nil, f.ObjectSizeLessThan != nil} {
		if present {
			topLevel++
		}
	}
	if topLevel > 1 || (r.Prefix != "" && topLevel > 0) {
		return &S3Error{Code: "MalformedXML", Message: fmt.Sprintf("Rule %q: combine multiple filters with And; a legacy Prefix cannot be combined with Filter.", r.ID)}
	}
	tags, greater, less := f.objectConditions()
	if f.And != nil && f.And.Prefix == "" && len(tags) == 0 && greater == nil && less == nil {
		return &S3Error{Code: "MalformedXML", Message: fmt.Sprintf("Rule %q: And must contain a filter.", r.ID)}
	}
	if err := validateObjectTags(tags); err != nil {
		return err
	}
	if greater != nil && (*greater < 0 || *greater > maxLifecycleFilterSize) ||
		less != nil && (*less < 0 || *less > maxLifecycleFilterSize) ||
		greater != nil && less != nil && *greater >= *less {
		return &S3Error{Code: "InvalidArgument", Message: fmt.Sprintf("Rule %q: invalid object size bounds.", r.ID)}
	}
	if r.AbortIncompleteMultipartUpload != nil && (len(tags) > 0 || greater != nil || less != nil) {
		return &S3Error{Code: "InvalidRequest", Message: fmt.Sprintf("Rule %q: incomplete uploads can only be filtered by prefix.", r.ID)}
	}

	if r.Expiration != nil && !validLifecycleDays(r.Expiration.Days) {
		return &S3Error{Code: "InvalidArgument", Message: fmt.Sprintf("Rule %q: Expiration Days must be a positive integer.", r.ID)}
	}
	if r.NoncurrentVersionExpiration != nil && !validLifecycleDays(r.NoncurrentVersionExpiration.NoncurrentDays) {
		return &S3Error{Code: "InvalidArgument", Message: fmt.Sprintf("Rule %q: NoncurrentDays must be a positive integer.", r.ID)}
	}
	if r.AbortIncompleteMultipartUpload != nil && !validLifecycleDays(r.AbortIncompleteMultipartUpload.DaysAfterInitiation) {
		return &S3Error{Code: "InvalidArgument", Message: fmt.Sprintf("Rule %q: DaysAfterInitiation must be a positive integer.", r.ID)}
	}
	return nil
}

const lifecycleDay = 24 * time.Hour

func validLifecycleDays(days int) bool {
	return days > 0 && int64(days) <= (1<<63-1)/int64(lifecycleDay)
}

const maxLifecycleFilterSize int64 = 50 * 1024 * 1024 * 1024 * 1024

func (f LifecycleFilter) objectConditions() (tags []LifecycleTag, greater, less *int64) {
	if f.And != nil {
		return f.And.Tags, f.And.ObjectSizeGreaterThan, f.And.ObjectSizeLessThan
	}
	if f.Tag != nil {
		tags = []LifecycleTag{*f.Tag}
	}
	return tags, f.ObjectSizeGreaterThan, f.ObjectSizeLessThan
}

func (r LifecycleRule) matchesObject(info *ObjectInfo) bool {
	if !strings.HasPrefix(info.Key, r.EffectivePrefix()) {
		return false
	}
	tags, greater, less := r.Filter.objectConditions()
	if info.IsDeleteMarker {
		return len(tags) == 0 && greater == nil && less == nil
	}
	if greater != nil && info.Size <= *greater || less != nil && info.Size >= *less {
		return false
	}
	for _, wanted := range tags {
		if !slices.Contains(info.Tags, wanted) {
			return false
		}
	}
	return true
}

func (fs *FilesystemEngine) PutBucketLifecycle(bucket string, lc *LifecycleConfiguration) error {
	unlock := fs.lockKey("lifecycle\x00" + bucket)
	defer unlock()
	if err := fs.validateBucketName(bucket); err != nil {
		return err
	}
	if err := lc.Validate(); err != nil {
		return err
	}
	if err := fs.bucketMustExist(bucket); err != nil {
		return err
	}
	return fs.metadata.PutBucketLifecycle(bucket, lc)
}

func (fs *FilesystemEngine) GetBucketLifecycle(bucket string) (*LifecycleConfiguration, error) {
	if err := fs.requireBucket(bucket); err != nil {
		return nil, err
	}
	lc, err := fs.metadata.GetBucketLifecycle(bucket)
	if err != nil {
		return nil, err
	}
	if lc == nil {
		return nil, &S3Error{Code: "NoSuchLifecycleConfiguration", Message: "The lifecycle configuration does not exist"}
	}
	return lc, nil
}

func (fs *FilesystemEngine) DeleteBucketLifecycle(bucket string) error {
	unlock := fs.lockKey("lifecycle\x00" + bucket)
	defer unlock()
	if err := fs.requireBucket(bucket); err != nil {
		return err
	}
	return fs.metadata.DeleteBucketLifecycle(bucket)
}

func (fs *FilesystemEngine) PutBucketLogging(bucket string, logging *BucketLoggingStatus) error {
	if err := fs.requireBucket(bucket); err != nil {
		return err
	}
	return fs.metadata.PutBucketLogging(bucket, logging)
}

func (fs *FilesystemEngine) GetBucketLogging(bucket string) (*BucketLoggingStatus, error) {
	if err := fs.requireBucket(bucket); err != nil {
		return nil, err
	}
	return fs.metadata.GetBucketLogging(bucket)
}

// Apply the action only if its rule is still present, serializing the check
// and action with lifecycle configuration edits.
func (fs *FilesystemEngine) applyLifecycleRule(bucket string, rule LifecycleRule, apply func() error) error {
	unlock := fs.lockKey("lifecycle\x00" + bucket)
	defer unlock()
	config, err := fs.metadata.GetBucketLifecycle(bucket)
	if err != nil || config == nil {
		return err
	}
	for _, current := range config.Rules {
		if reflect.DeepEqual(current, rule) {
			return apply()
		}
	}
	return nil
}

// maxExpiryBatch bounds how many expiring records are held in memory per sweep
// pass. The cleanup workers used to accumulate every match across every bucket
// before acting, which is unbounded on a large installation. Remaining items are
// simply picked up by the next hourly pass.
const maxExpiryBatch = 10000

// errExpiryBatchFull stops an iteration early once the batch cap is reached.
var errExpiryBatchFull = errors.New("expiry batch full")

// CleanExpiredObjects applies every bucket's lifecycle rules. It returns
// ctx's error, leaving the rest for the next sweep, once ctx is cancelled.
func (fs *FilesystemEngine) CleanExpiredObjects(ctx context.Context) error {
	buckets, err := fs.ListBuckets()
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	for _, bInfo := range buckets {
		if err := ctx.Err(); err != nil {
			return err
		}
		if bInfo.Lifecycle == nil || len(bInfo.Lifecycle.Rules) == 0 {
			continue
		}

		for _, rule := range bInfo.Lifecycle.Rules {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !strings.EqualFold(rule.Status, "Enabled") {
				continue
			}
			// A configuration stored before validation existed may still
			// carry a condition the sweep cannot evaluate. Skipping the rule
			// is the only safe reading: ignoring the condition would widen it.
			if err := rule.validate(); err != nil {
				slog.Warn("[Storage] Skipping invalid lifecycle rule", "bucket", bInfo.Name, "rule", rule.ID, "error", err)
				continue
			}
			prefix := rule.EffectivePrefix()

			// 1. Current Version Expiration
			if rule.Expiration != nil && rule.Expiration.Days > 0 {
				cutoff := time.Duration(rule.Expiration.Days) * lifecycleDay
				var after string
				for {
					var expiredList []struct {
						key          string
						versionID    string
						lastModified time.Time
					}
					scanErr := fs.metadata.iterateObjectRecords(bInfo.Name, after, false, func(recordKey string, m *ObjectInfo) error {
						if err := ctx.Err(); err != nil {
							return err
						}
						if len(expiredList) >= maxExpiryBatch {
							return errExpiryBatchFull
						}
						if !rule.matchesObject(m) {
							return nil
						}
						// Check if expired
						if now.Sub(m.LastModified) > cutoff {
							after = recordKey
							expiredList = append(expiredList, struct {
								key          string
								versionID    string
								lastModified time.Time
							}{key: m.Key, versionID: m.VersionID, lastModified: m.LastModified})
						}
						return nil
					})
					if scanErr != nil && !errors.Is(scanErr, errExpiryBatchFull) {
						return scanErr
					}

					for _, exp := range expiredList {
						if err := ctx.Err(); err != nil {
							return err
						}
						if err := fs.applyLifecycleRule(bInfo.Name, rule, func() error {
							return fs.expireCurrentVersion(bInfo.Name, exp.key, exp.versionID, exp.lastModified, rule)
						}); err != nil {
							return err
						}

					}
					if !errors.Is(scanErr, errExpiryBatchFull) {
						break
					}
				}
			}

			// 2. Noncurrent Version Expiration
			if rule.NoncurrentVersionExpiration != nil && rule.NoncurrentVersionExpiration.NoncurrentDays > 0 {
				cutoff := time.Duration(rule.NoncurrentVersionExpiration.NoncurrentDays) * lifecycleDay
				var after string
				for {
					var expiredNoncurrentList []struct {
						key       string
						versionID string
					}
					scanErr := fs.metadata.iterateObjectRecords(bInfo.Name, after, true, func(recordKey string, v *ObjectInfo) error {
						if err := ctx.Err(); err != nil {
							return err
						}
						if len(expiredNoncurrentList) >= maxExpiryBatch {
							return errExpiryBatchFull
						}
						if v.IsLatest {
							return nil // Only noncurrent versions
						}
						if !rule.matchesObject(v) {
							return nil
						}
						if v.NoncurrentSince.IsZero() || now.Sub(v.NoncurrentSince) > cutoff {
							after = recordKey
							expiredNoncurrentList = append(expiredNoncurrentList, struct {
								key       string
								versionID string
							}{key: v.Key, versionID: v.VersionID})
						}
						return nil
					})
					if scanErr != nil && !errors.Is(scanErr, errExpiryBatchFull) {
						return scanErr
					}

					for _, exp := range expiredNoncurrentList {
						if err := ctx.Err(); err != nil {
							return err
						}
						if err := fs.applyLifecycleRule(bInfo.Name, rule, func() error { return fs.expireNoncurrentVersion(bInfo.Name, exp.key, exp.versionID, now, cutoff, rule) }); err != nil {
							return err
						}

					}
					if !errors.Is(scanErr, errExpiryBatchFull) {
						break
					}
				}
			}

			// 3. Abort Incomplete Multipart Upload
			if rule.AbortIncompleteMultipartUpload != nil && rule.AbortIncompleteMultipartUpload.DaysAfterInitiation > 0 {
				cutoff := time.Duration(rule.AbortIncompleteMultipartUpload.DaysAfterInitiation) * lifecycleDay
				var after string
				for {
					uploads, next, err := fs.expiredMultipartUploads(ctx, bInfo.Name, prefix, now, cutoff, maxExpiryBatch, after)
					if err != nil {
						return err
					}
					if err := fs.applyLifecycleRule(bInfo.Name, rule, func() error { return fs.abortExpiredUploads(ctx, uploads) }); err != nil {
						return err
					}
					if next == "" {
						break
					}
					after = next
				}
			}
		}
	}
	return nil
}
