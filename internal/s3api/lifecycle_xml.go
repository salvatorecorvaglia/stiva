package s3api

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

// Check the shape before unmarshalling. encoding/xml normally drops unknown
// elements, which could otherwise turn a restricted rule into a broader one.
var lifecycleChildren = map[string]string{
	"":                                    "LifecycleConfiguration",
	"/LifecycleConfiguration":             "Rule",
	"/LifecycleConfiguration/Rule":        "ID Status Prefix Filter Expiration NoncurrentVersionExpiration AbortIncompleteMultipartUpload",
	"/LifecycleConfiguration/Rule/Filter": "Prefix And Tag ObjectSizeGreaterThan ObjectSizeLessThan",
	"/LifecycleConfiguration/Rule/Filter/And":                     "Prefix Tag ObjectSizeGreaterThan ObjectSizeLessThan",
	"/LifecycleConfiguration/Rule/Filter/Tag":                     "Key Value",
	"/LifecycleConfiguration/Rule/Filter/And/Tag":                 "Key Value",
	"/LifecycleConfiguration/Rule/Expiration":                     "Days",
	"/LifecycleConfiguration/Rule/NoncurrentVersionExpiration":    "NoncurrentDays",
	"/LifecycleConfiguration/Rule/AbortIncompleteMultipartUpload": "DaysAfterInitiation",
}

func decodeLifecycle(reader io.Reader) (*storage.LifecycleConfiguration, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxXMLRequestBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxXMLRequestBody {
		return nil, &storage.S3Error{Code: "MaxMessageLengthExceeded", Message: "Your request was too big."}
	}
	malformed := &storage.S3Error{Code: "MalformedXML", Message: "The XML you provided was not well-formed"}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	path := ""
	rootSeen := false
	childrenSeen := []map[string]bool{{}}
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, malformed
		}
		switch element := token.(type) {
		case xml.StartElement:
			if path == "" {
				if rootSeen {
					return nil, malformed
				}
				rootSeen = true
			}
			if !strings.Contains(" "+lifecycleChildren[path]+" ", " "+element.Name.Local+" ") {
				return nil, &storage.S3Error{Code: "MalformedXML", Message: fmt.Sprintf("Unsupported lifecycle element %q.", element.Name.Local)}
			}
			seen := childrenSeen[len(childrenSeen)-1]
			name := element.Name.Local
			repeated := path == "/LifecycleConfiguration" && name == "Rule" ||
				path == "/LifecycleConfiguration/Rule/Filter/And" && name == "Tag"
			if (seen[name] && !repeated) || (path == "/LifecycleConfiguration/Rule/Filter" && len(seen) > 0) {
				return nil, malformed
			}
			seen[name] = true
			childrenSeen = append(childrenSeen, map[string]bool{})
			path += "/" + element.Name.Local
		case xml.EndElement:
			path = path[:strings.LastIndexByte(path, '/')]
			childrenSeen = childrenSeen[:len(childrenSeen)-1]
		case xml.CharData:
			if _, container := lifecycleChildren[path]; container && strings.TrimSpace(string(element)) != "" {
				return nil, malformed
			}
		}
	}
	var config storage.LifecycleConfiguration
	if err := xml.Unmarshal(data, &config); err != nil {
		return nil, malformed
	}
	return &config, nil
}
