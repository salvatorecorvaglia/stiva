package s3api

import (
	"context"
	"net/http"
	"net/url"

	"github.com/salvatorecorvaglia/stiva/internal/auth"
)

type servicePrincipal struct {
	grant    auth.ServiceKey
	verifier *auth.SigV4Verifier
}

type serviceGrantKey struct{}

func (p servicePrincipal) permits(r *http.Request, bucket, key string) bool {
	if bucket == "" || bucket != p.grant.Bucket {
		return false
	}
	q := r.URL.Query()
	if key == "" {
		return p.permitsBucket(r.Method, bucket, q)
	}
	if q.Has("tagging") {
		action := ""
		switch r.Method {
		case http.MethodGet:
			action = "GetObject"
		case http.MethodPut:
			action = "PutObject"
		case http.MethodDelete:
			action = "DeleteObject"
		}
		return action != "" && unhandledSubresource(q, "tagging") == "" &&
			p.grant.Allows(objectAction(action, q.Get("versionId"))+"Tagging", bucket, key)
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if r.Method == http.MethodGet && q.Has("uploadId") {
			return unhandledSubresource(q, "uploadId") == "" && p.grant.Allows("ListMultipartUploadParts", bucket, key)
		}
		return unhandledSubresource(q) == "" && p.grant.Allows(objectAction("GetObject", q.Get("versionId")), bucket, key)
	case http.MethodPut:
		if sub := unhandledSubresource(q, "uploadId"); sub != "" || (q.Has("uploadId") && (q.Get("uploadId") == "" || q.Get("partNumber") == "")) {
			return false
		}
		if raw := r.Header.Get("x-amz-copy-source"); raw != "" {
			src, err := parseCopySource(raw)
			if err != nil || !p.grant.Allows(objectAction("GetObject", src.VersionID), src.Bucket, src.Key) {
				return false
			}
		}
		return p.grant.Allows("PutObject", bucket, key)
	case http.MethodPost:
		switch {
		case q.Has("uploads"):
			return unhandledSubresource(q, "uploads") == "" && p.grant.Allows("PutObject", bucket, key)
		case q.Get("uploadId") != "":
			return unhandledSubresource(q, "uploadId") == "" && p.grant.Allows("PutObject", bucket, key)
		}
	case http.MethodDelete:
		if q.Get("uploadId") != "" {
			return unhandledSubresource(q, "uploadId") == "" && p.grant.Allows("AbortMultipartUpload", bucket, key)
		}
		return unhandledSubresource(q) == "" && p.grant.Allows(objectAction("DeleteObject", q.Get("versionId")), bucket, key)
	}
	return false
}

func (p servicePrincipal) permitsBucket(method, bucket string, q url.Values) bool {
	switch {
	case method == http.MethodGet && q.Has("location"):
		return unhandledSubresource(q, "location") == "" && p.grant.Allows("GetBucketLocation", bucket, p.grant.Prefix)
	case method == http.MethodGet && q.Has("versions"):
		return unhandledSubresource(q, "versions") == "" && p.grant.Allows("ListBucketVersions", bucket, q.Get("prefix"))
	case method == http.MethodGet && q.Has("uploads"):
		return unhandledSubresource(q, "uploads") == "" && p.grant.Allows("ListBucketMultipartUploads", bucket, q.Get("prefix"))
	case method == http.MethodGet:
		return unhandledSubresource(q) == "" && p.grant.Allows("ListBucket", bucket, q.Get("prefix"))
	case method == http.MethodHead:
		return unhandledSubresource(q) == "" && p.grant.Allows("ListBucket", bucket, "")
	case method == http.MethodPost && q.Has("delete"):
		// The batch handler authorizes each object and version independently.
		return unhandledSubresource(q, "delete") == ""
	}
	return false
}

func objectAction(base, versionID string) string {
	if versionID != "" {
		return base + "Version"
	}
	return base
}

func withServiceGrant(r *http.Request, grant auth.ServiceKey) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), serviceGrantKey{}, grant))
}
