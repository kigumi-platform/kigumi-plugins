// Package envelope opens what a scanner's file can be in: gzip, an in-toto
// statement, a DSSE envelope or a Sigstore bundle. It bounds the size and
// checks no signature.
package envelope

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
)

// MaxBytes is the largest file opened, unpacked.
const MaxBytes = 32 << 20

// maxWraps is how many envelopes a file can be in.
const maxWraps = 4

var (
	ErrTooLarge = errors.New("the file is too large")
	ErrFormat   = errors.New("the file is not JSON, or in too many envelopes")
)

// File is what was inside.
type File struct {
	JSON []byte
	// Predicate is an attestation's type, "" for a bare file.
	Predicate string
	// Subjects are the digests an attestation is about, as sha256:<hex>.
	Subjects []string
}

type wrap struct {
	Envelope *json.RawMessage `json:"dsseEnvelope"` // a Sigstore bundle
	Payload  []byte           `json:"payload"`      // DSSE

	// An in-toto statement.
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
	Subject       []struct {
		Digest map[string]string `json:"digest"`
	} `json:"subject"`
}

// Open opens b.
func Open(b []byte) (*File, error) {
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, ErrFormat
		}
		if b, err = io.ReadAll(io.LimitReader(z, MaxBytes+1)); err != nil {
			return nil, ErrFormat
		}
	}
	if len(b) > MaxBytes {
		return nil, ErrTooLarge
	}
	f := &File{}
	for range maxWraps {
		var w wrap
		if err := json.Unmarshal(b, &w); err != nil {
			return nil, ErrFormat
		}
		switch {
		case w.Envelope != nil:
			b = *w.Envelope
		case len(w.Payload) > 0:
			b = w.Payload
		case w.PredicateType != "" && len(w.Predicate) > 0:
			f.Predicate = w.PredicateType
			for _, s := range w.Subject {
				if d := s.Digest["sha256"]; d != "" {
					f.Subjects = append(f.Subjects, "sha256:"+d)
				}
			}
			b = w.Predicate
		default:
			f.JSON = b
			return f, nil
		}
	}
	return nil, ErrFormat
}
