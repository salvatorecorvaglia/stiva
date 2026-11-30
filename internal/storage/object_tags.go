package storage

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ObjectTag struct {
	Key   string `json:"key" xml:"Key"`
	Value string `json:"value" xml:"Value"`
}

func validTagText(value string, limit int) bool {
	if !utf8.ValidString(value) {
		return false
	}
	units := 0
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.Is(unicode.Zs, r) && !strings.ContainsRune("+-=._:/@", r) {
			return false
		}
		units++
		if r > 0xffff {
			units++
		}
	}
	return units <= limit
}

func validateObjectTags(tags []ObjectTag) error {
	if len(tags) > 10 {
		return &S3Error{Code: "InvalidTag", Message: "An object cannot have more than 10 tags."}
	}
	seen := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		if tag.Key == "" || strings.HasPrefix(tag.Key, "aws:") || !validTagText(tag.Key, 128) || !validTagText(tag.Value, 256) {
			return &S3Error{Code: "InvalidTag", Message: "The tag key or value is invalid."}
		}
		if _, exists := seen[tag.Key]; exists {
			return &S3Error{Code: "InvalidTag", Message: "Tag keys must be unique."}
		}
		seen[tag.Key] = struct{}{}
	}
	return nil
}

func (fs *FilesystemEngine) taggedObject(bucket, key, versionID string) (*ObjectInfo, error) {
	info, err := fs.metadata.GetObjectMeta(bucket, key, versionID)
	if err != nil && !errors.Is(err, errObjectMetaNotFound) {
		return nil, err
	}
	if info == nil || info.IsDeleteMarker {
		if versionID != "" {
			return nil, &S3Error{Code: "NoSuchVersion", Message: "The specified object version does not exist."}
		}
		return nil, &S3Error{Code: "NoSuchKey", Message: errKeyNotFound}
	}
	return info, nil
}

func (fs *FilesystemEngine) GetObjectTags(bucket, key, versionID string) ([]ObjectTag, string, error) {
	if _, err := fs.objectPathWithVersion(bucket, key, versionID); err != nil {
		return nil, "", &S3Error{Code: "InvalidArgument", Message: err.Error()}
	}
	unlock, err := fs.lockBucketForCommit(bucket)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	info, err := fs.taggedObject(bucket, key, versionID)
	if err != nil {
		return nil, "", err
	}
	return info.Tags, taggingVersionID(info, versionID), nil
}

func (fs *FilesystemEngine) SetObjectTags(bucket, key, versionID string, tags []ObjectTag) (string, error) {
	if _, err := fs.objectPathWithVersion(bucket, key, versionID); err != nil {
		return "", &S3Error{Code: "InvalidArgument", Message: err.Error()}
	}
	if err := validateObjectTags(tags); err != nil {
		return "", err
	}
	// Serialize against publication, version promotion and permanent deletion.
	unlockKey := fs.lockObjectKey(bucket, key)
	defer unlockKey()
	unlockBucket, err := fs.lockBucketForCommit(bucket)
	if err != nil {
		return "", err
	}
	defer unlockBucket()
	info, err := fs.taggedObject(bucket, key, versionID)
	if err != nil {
		return "", err
	}
	info.Tags = tags
	if err := fs.metadata.PutObjectMetaRaw(info); err != nil {
		return "", err
	}
	return taggingVersionID(info, versionID), nil
}

func taggingVersionID(info *ObjectInfo, requested string) string {
	if info.VersionID == "" && requested == "null" {
		return "null"
	}
	return info.VersionID
}
