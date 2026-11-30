package s3api

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/http"

	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

type objectTagSetXML struct {
	Tags []storage.ObjectTag `xml:"Tag"`
}

type objectTaggingXML struct {
	XMLName xml.Name        `xml:"Tagging"`
	Xmlns   string          `xml:"xmlns,attr"`
	TagSet  objectTagSetXML `xml:"TagSet"`
}

func decodeObjectTags(r *http.Request) ([]storage.ObjectTag, error) {
	reader, err := verifiedBody(r)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxXMLRequestBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxXMLRequestBody {
		return nil, &storage.S3Error{Code: "MaxMessageLengthExceeded", Message: "Your request was too big."}
	}
	// Require exactly one TagSet and one Key and Value per Tag. The XML
	// decoder otherwise silently discards unknown elements.
	type tag struct {
		Key   []string   `xml:"Key"`
		Value []string   `xml:"Value"`
		Extra []struct{} `xml:",any"`
	}
	var request struct {
		XMLName xml.Name `xml:"Tagging"`
		TagSets []struct {
			Tags  []tag      `xml:"Tag"`
			Extra []struct{} `xml:",any"`
		} `xml:"TagSet"`
		Extra []struct{} `xml:",any"`
	}
	malformed := &storage.S3Error{Code: "MalformedXML", Message: "The XML did not contain a valid Tagging document."}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&request); err != nil || len(request.TagSets) != 1 || len(request.Extra) != 0 {
		return nil, malformed
	}
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, malformed
		}
		switch item := token.(type) {
		case xml.Comment:
		case xml.CharData:
			if len(bytes.TrimSpace(item)) != 0 {
				return nil, malformed
			}
		default:
			return nil, malformed
		}
	}
	tagSet := request.TagSets[0]
	if len(tagSet.Extra) != 0 {
		return nil, malformed
	}
	tags := make([]storage.ObjectTag, 0, len(tagSet.Tags))
	for _, item := range tagSet.Tags {
		if len(item.Key) != 1 || len(item.Value) != 1 || len(item.Extra) != 0 {
			return nil, malformed
		}
		tags = append(tags, storage.ObjectTag{Key: item.Key[0], Value: item.Value[0]})
	}
	return tags, nil
}

func (rt *Router) handleObjectTagging(w http.ResponseWriter, r *http.Request, bucket, key string) {
	resource := "/" + bucket + "/" + key
	version := r.URL.Query().Get("versionId")
	var selected string
	var err error
	switch r.Method {
	case http.MethodGet:
		var tags []storage.ObjectTag
		tags, selected, err = rt.engine.GetObjectTags(bucket, key, version)
		if handleStorageError(w, err, resource) {
			return
		}
		if selected != "" {
			w.Header().Set(amzVersionIDHeader, selected)
		}
		writeXML(w, http.StatusOK, objectTaggingXML{Xmlns: s3XmlNamespace, TagSet: objectTagSetXML{Tags: tags}})
		return
	case http.MethodPut:
		var tags []storage.ObjectTag
		tags, err = decodeObjectTags(r)
		if handleStorageError(w, err, resource) {
			return
		}
		selected, err = rt.engine.SetObjectTags(bucket, key, version, tags)
	case http.MethodDelete:
		selected, err = rt.engine.SetObjectTags(bucket, key, version, nil)
	default:
		writeS3Error(w, "MethodNotAllowed", "Method not allowed", resource)
		return
	}
	if handleStorageError(w, err, resource) {
		return
	}
	if selected != "" {
		w.Header().Set(amzVersionIDHeader, selected)
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusOK)
}
