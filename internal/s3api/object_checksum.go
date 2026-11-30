package s3api

import (
	"net/http"
	"strings"

	"github.com/salvatorecorvaglia/stiva/internal/checksum"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func requestedChecksumHeader(r *http.Request) string {
	for _, name := range checksum.Names {
		if r.Header.Get(name) != "" {
			return name
		}
	}
	for name := range strings.SplitSeq(r.Header.Get("X-Amz-Trailer"), ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		if _, supported := checksum.New(name); supported {
			return name
		}
	}
	name := "x-amz-checksum-" + strings.ToLower(r.Header.Get("X-Amz-Sdk-Checksum-Algorithm"))
	if _, supported := checksum.New(name); supported {
		return name
	}
	return ""
}

func writeChecksumHeaders(w http.ResponseWriter, info *storage.ObjectInfo) {
	if info.Checksum == nil {
		return
	}
	w.Header().Set(info.Checksum.Header, info.Checksum.Value)
	w.Header().Set("x-amz-checksum-type", info.Checksum.Type)
}

func writeRequestedChecksum(w http.ResponseWriter, r *http.Request, info *storage.ObjectInfo) {
	// A stored full-object digest cannot verify a partial response.
	if r.Header.Get("X-Amz-Checksum-Mode") == "ENABLED" && r.Header.Get("Range") == "" {
		writeChecksumHeaders(w, info)
	}
}
