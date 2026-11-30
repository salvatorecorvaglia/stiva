package storage

import (
	"context"
	"io"
	"strconv"
	"strings"

	"github.com/salvatorecorvaglia/stiva/internal/checksum"
)

type multipartChecksumKey struct{}

type MultipartChecksumOptions struct {
	Type     string
	Header   string
	Expected string
}

func WithMultipartChecksum(ctx context.Context, options MultipartChecksumOptions) context.Context {
	if options == (MultipartChecksumOptions{}) {
		return ctx
	}
	return context.WithValue(ctx, multipartChecksumKey{}, options)
}

func multipartChecksumOptions(ctx context.Context) MultipartChecksumOptions {
	if ctx != nil {
		if options, ok := ctx.Value(multipartChecksumKey{}).(MultipartChecksumOptions); ok {
			return options
		}
	}
	return MultipartChecksumOptions{}
}

func validFullObjectCRC(header string) bool {
	switch header {
	case "x-amz-checksum-crc64nvme", "x-amz-checksum-crc32", "x-amz-checksum-crc32c":
		return true
	}
	return false
}

// multipartChecksumWriter leaves legacy uploads on their original copy path.
func multipartChecksumWriter(out io.Writer, header string) (io.Writer, func() *ObjectChecksum) {
	if header == "" {
		return out, func() *ObjectChecksum { return nil }
	}
	h, _ := checksum.New(header)
	return io.MultiWriter(out, h), func() *ObjectChecksum { return fullObjectChecksum(header, h) }
}

func validateMultipartChecksum(header, kind string, options MultipartChecksumOptions) error {
	if header == "" && kind == "" {
		if options.Type == "FULL_OBJECT" || options.Header == "x-amz-checksum-crc64nvme" {
			return &S3Error{Code: "InvalidRequest", Message: "The upload did not negotiate a full-object checksum."}
		}
		return nil // Uploads initiated without persisted negotiation retain their previous behavior.
	}
	algorithm, supported := checksum.New(header)
	if !supported || (kind == "FULL_OBJECT" && !validFullObjectCRC(header)) ||
		(kind == "COMPOSITE" && header == "x-amz-checksum-crc64nvme") ||
		(kind != "FULL_OBJECT" && kind != "COMPOSITE") {
		return &S3Error{Code: "InvalidRequest", Message: "Unsupported multipart checksum algorithm or type."}
	}
	if options.Type != "" && options.Type != kind {
		return &S3Error{Code: "InvalidRequest", Message: "The checksum type must match the initiated multipart upload."}
	}
	if options.Header != "" && options.Header != header {
		return &S3Error{Code: "InvalidRequest", Message: "The checksum algorithm must match the initiated multipart upload."}
	}
	if options.Expected != "" {
		expected := options.Expected
		if kind == "COMPOSITE" {
			expected, _, _ = strings.Cut(expected, "-")
		}
		if _, err := checksum.DecodeExpected(expected, algorithm); err != nil {
			return &S3Error{Code: "InvalidRequest", Message: "The multipart checksum is invalid."}
		}
	}
	return nil
}

func (m *MultipartMeta) checksumType() string {
	if m.ChecksumType == "" && m.ChecksumHeader != "" {
		return "FULL_OBJECT" // Before the checksum type was persisted, only full-object uploads were supported.
	}
	return m.ChecksumType
}

func assembleCompositeChecksum(header string, parts []CompletePart, uploaded map[int]PartInfo) (*ObjectChecksum, error) {
	h, _ := checksum.New(header)
	for _, part := range parts {
		stored := uploaded[part.PartNumber].Checksum
		raw, err := checksum.DecodeExpected(stored.Value, h)
		if err != nil {
			return nil, &S3Error{Code: "InvalidPart", Message: "A persisted part checksum is invalid."}
		}
		_, _ = h.Write(raw)
	}
	value := fullObjectChecksum(header, h)
	value.Type = "COMPOSITE"
	value.Value += "-" + strconv.Itoa(len(parts))
	return value, nil
}

func checkCompletedChecksum(digest *ObjectChecksum, expected string) error {
	if digest == nil || expected == "" || expected == digest.Value {
		return nil
	}
	if digest.Type == "COMPOSITE" {
		raw, _, _ := strings.Cut(digest.Value, "-")
		if expected == raw {
			return nil
		}
	}
	return &S3Error{Code: "BadDigest", Message: "The checksum did not match the assembled object."}
}
