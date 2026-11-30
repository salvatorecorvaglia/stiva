package s3api

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

const userMetadataPrefix = "x-amz-meta-"
const maxUserMetadataBytes = 2 * 1024

func readUserMetadata(headers http.Header) (map[string]string, error) {
	var metadata map[string]string
	for header, values := range headers {
		key, ok := strings.CutPrefix(strings.ToLower(header), userMetadataPrefix)
		if !ok {
			continue
		}
		if key == "" {
			return nil, &storage.S3Error{Code: "InvalidArgument", Message: "User metadata keys must not be empty."}
		}
		value := strings.Join(values, ",")
		if !utf8.ValidString(value) {
			return nil, &storage.S3Error{Code: "InvalidArgument", Message: "User metadata must contain valid UTF-8."}
		}
		if metadata == nil {
			metadata = make(map[string]string)
		}
		if previous, exists := metadata[key]; exists {
			value = previous + "," + value
		}
		metadata[key] = value
	}
	var size int
	for key, value := range metadata {
		size += len(userMetadataPrefix) + len(key) + len(value)
	}
	if size > maxUserMetadataBytes {
		return nil, &storage.S3Error{Code: "MetadataTooLarge", Message: "User metadata exceeds the 2 KiB limit."}
	}
	return metadata, nil
}

func writeUserMetadata(w http.ResponseWriter, info *storage.ObjectInfo) {
	for key, value := range info.UserMetadata {
		w.Header().Set(userMetadataPrefix+key, value)
	}
}
