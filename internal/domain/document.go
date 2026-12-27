package domain

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
)

const (
	// DocumentsMost is how many documents an installation may name, DocumentSize how large one may be.
	DocumentsMost = 4
	DocumentSize  = 256 << 10
	// DocumentVersions is how many versions of one stay.
	DocumentVersions = 10
	// DocumentVersionMost bounds a version that a caller names, so that nobody can use the numbers up.
	DocumentVersionMost = 1_000_000_000_000
)

// Document is a document that the deployment names. Its content is bytes that Odin does not read.
type Document struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

var (
	documentName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){1,3}$`)
	mediaType    = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,63}/[a-z0-9][a-z0-9.+-]{0,63}(; ?charset=[A-Za-z0-9-]{1,20})?$`)
)

// ParseDocuments reads the list of the deployment.
func ParseDocuments(b []byte) ([]Document, error) {
	var out []Document
	if json.Unmarshal(b, &out) != nil {
		return nil, errors.New("documents: the file is not a list of objects with name and label")
	}
	if len(out) > DocumentsMost {
		return nil, errors.New("documents: an installation names at most 4")
	}
	for i, d := range out {
		switch {
		case !documentName.MatchString(d.Name):
			return nil, errors.New("documents: a name has two to four parts of small letters, digits and _, with dots between them")
		case d.Label == "" || len(d.Label) > 100:
			return nil, errors.New("documents: a label has 1 to 100 bytes")
		case slices.ContainsFunc(out[:i], func(o Document) bool { return o.Name == d.Name }):
			return nil, errors.New("documents: a name stands twice")
		}
	}
	return out, nil
}

// MediaType tells whether a document may be kept with this type.
func MediaType(s string) bool { return mediaType.MatchString(s) }
