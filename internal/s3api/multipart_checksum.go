package s3api

import (
	"net/http"
	"strings"

	"github.com/salvatorecorvaglia/stiva/internal/checksum"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func initiateMultipartChecksum(r *http.Request) storage.MultipartChecksumOptions {
	algo := strings.ToLower(r.Header.Get("X-Amz-Checksum-Algorithm"))
	kind := r.Header.Get("X-Amz-Checksum-Type")
	if kind == "FULL_OBJECT" || (kind == "" && algo == "crc64nvme") {
		return storage.MultipartChecksumOptions{Header: "x-amz-checksum-" + algo, Type: "FULL_OBJECT"}
	}
	header := "x-amz-checksum-" + algo
	if kind != "" {
		return storage.MultipartChecksumOptions{Header: header, Type: kind}
	}
	if _, supported := checksum.New(header); supported {
		return storage.MultipartChecksumOptions{Header: header, Type: "COMPOSITE"}
	}
	return storage.MultipartChecksumOptions{}
}

func completeMultipartChecksum(r *http.Request) (storage.MultipartChecksumOptions, error) {
	options := storage.MultipartChecksumOptions{Type: r.Header.Get("X-Amz-Checksum-Type")}
	for _, header := range checksum.Names {
		value := r.Header.Get(header)
		if value == "" {
			continue
		}
		if options.Expected != "" {
			return storage.MultipartChecksumOptions{}, &storage.S3Error{
				Code: "InvalidRequest", Message: "Specify only one multipart checksum.",
			}
		}
		options.Header, options.Expected = header, value
	}
	if algo := r.Header.Get("X-Amz-Checksum-Algorithm"); algo != "" {
		header := "x-amz-checksum-" + strings.ToLower(algo)
		if options.Header != "" && options.Header != header {
			return storage.MultipartChecksumOptions{}, &storage.S3Error{
				Code: "InvalidRequest", Message: "The multipart checksum header and algorithm differ.",
			}
		}
		options.Header = header
	}
	return options, nil
}

type multipartChecksumXML struct {
	CRC32     string `xml:"ChecksumCRC32,omitempty"`
	CRC32C    string `xml:"ChecksumCRC32C,omitempty"`
	CRC64NVME string `xml:"ChecksumCRC64NVME,omitempty"`
	SHA1      string `xml:"ChecksumSHA1,omitempty"`
	SHA256    string `xml:"ChecksumSHA256,omitempty"`
}

func checksumXML(digest *storage.ObjectChecksum) multipartChecksumXML {
	if digest == nil {
		return multipartChecksumXML{}
	}
	switch digest.Header {
	case "x-amz-checksum-crc32":
		return multipartChecksumXML{CRC32: digest.Value}
	case "x-amz-checksum-crc32c":
		return multipartChecksumXML{CRC32C: digest.Value}
	case "x-amz-checksum-crc64nvme":
		return multipartChecksumXML{CRC64NVME: digest.Value}
	case "x-amz-checksum-sha1":
		return multipartChecksumXML{SHA1: digest.Value}
	case "x-amz-checksum-sha256":
		return multipartChecksumXML{SHA256: digest.Value}
	}
	return multipartChecksumXML{}
}

func (c multipartChecksumXML) values() map[string]string {
	if c == (multipartChecksumXML{}) {
		return nil
	}
	values := make(map[string]string, 5)
	if c.CRC32 != "" {
		values["x-amz-checksum-crc32"] = c.CRC32
	}
	if c.CRC32C != "" {
		values["x-amz-checksum-crc32c"] = c.CRC32C
	}
	if c.CRC64NVME != "" {
		values["x-amz-checksum-crc64nvme"] = c.CRC64NVME
	}
	if c.SHA1 != "" {
		values["x-amz-checksum-sha1"] = c.SHA1
	}
	if c.SHA256 != "" {
		values["x-amz-checksum-sha256"] = c.SHA256
	}
	return values
}
