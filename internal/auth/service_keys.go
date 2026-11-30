package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

const ServiceKeysRecord = "service_keys_v1"

// ServiceKey grants named S3 operations within one bucket and literal prefix.
type ServiceKey struct {
	Credentials
	Bucket  string
	Prefix  string
	Actions []string
}

func (k ServiceKey) Allows(action, bucket, key string) bool {
	return bucket == k.Bucket && strings.HasPrefix(key, k.Prefix) && slices.Contains(k.Actions, action)
}

func ValidServiceAction(action string) bool {
	switch action {
	case "GetObject", "GetObjectVersion", "PutObject", "DeleteObject", "DeleteObjectVersion",
		"ListBucket", "ListBucketVersions", "ListBucketMultipartUploads",
		"AbortMultipartUpload", "ListMultipartUploadParts", "GetBucketLocation",
		"GetObjectTagging", "PutObjectTagging", "DeleteObjectTagging",
		"GetObjectVersionTagging", "PutObjectVersionTagging", "DeleteObjectVersionTagging":
		return true
	}
	return false
}

// RequestedAccessKey selects a verifier. The verifier still authenticates the
// complete credential and request before any permissions can be used.
func RequestedAccessKey(r *http.Request) string {
	if q := r.URL.Query(); q.Get("X-Amz-Algorithm") != "" {
		key, _, _ := strings.Cut(q.Get("X-Amz-Credential"), "/")
		return key
	}
	parsed, err := parseAuthHeader(r.Header.Get("Authorization"))
	if err != nil {
		return ""
	}
	return parsed.AccessKey
}

func serviceKeyCipher(secret string) cipher.AEAD {
	key := sha256.Sum256([]byte("stiva/service-keys/v1\x00" + secret))
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	return aead
}

func EncodeServiceKeys(keys []ServiceKey, secret string) (string, error) {
	if len(secret) < 32 {
		return "", errors.New("service keys require STIVA_SERVICE_KEY_SECRET of at least 32 characters")
	}
	data, err := json.Marshal(keys)
	if err != nil {
		return "", err
	}
	aead := serviceKeyCipher(secret)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, data, nil)), nil
}

func DecodeServiceKeys(record, secret string) ([]ServiceKey, error) {
	if record == "" {
		return nil, nil
	}
	if len(secret) < 32 {
		return nil, errors.New("service keys require STIVA_SERVICE_KEY_SECRET of at least 32 characters")
	}
	aead := serviceKeyCipher(secret)
	data, err := base64.StdEncoding.DecodeString(record)
	if err != nil || len(data) < aead.NonceSize() {
		return nil, errors.New("invalid service key registry")
	}
	plaintext, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], nil)
	if err != nil {
		return nil, errors.New("cannot decrypt service key registry")
	}
	var keys []ServiceKey
	if err := json.Unmarshal(plaintext, &keys); err != nil {
		return nil, errors.New("invalid service key registry")
	}
	return keys, nil
}
