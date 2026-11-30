package storage

import (
	"context"
	"encoding/base64"
	"hash"

	"github.com/salvatorecorvaglia/stiva/internal/checksum"
)

// ObjectChecksum describes the checksum of the logical bytes of a version.
type ObjectChecksum struct {
	Header string `json:"header"`
	Value  string `json:"value"`
	Type   string `json:"type"`
}

type checksumAlgorithmKey struct{}

// WithChecksumAlgorithm selects a supported S3 checksum header for a PUT.
func WithChecksumAlgorithm(ctx context.Context, header string) context.Context {
	if header == "" {
		return ctx
	}
	return context.WithValue(ctx, checksumAlgorithmKey{}, header)
}

func objectChecksumHash(ctx context.Context) (string, hash.Hash) {
	header := "x-amz-checksum-crc64nvme"
	if ctx != nil {
		if requested, ok := ctx.Value(checksumAlgorithmKey{}).(string); ok {
			if h, supported := checksum.New(requested); supported {
				return requested, h
			}
		}
	}
	h, _ := checksum.New(header)
	return header, h
}

func fullObjectChecksum(header string, h hash.Hash) *ObjectChecksum {
	return &ObjectChecksum{Header: header, Value: base64.StdEncoding.EncodeToString(h.Sum(nil)), Type: "FULL_OBJECT"}
}
