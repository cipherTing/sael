package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strings"
)

// ErrConflictingModel indicates duplicate or case-conflicting top-level model keys.
var ErrConflictingModel = errors.New("conflicting model field")

// ErrConflictingField indicates duplicate or case-conflicting top-level JSON keys.
var ErrConflictingField = errors.New("conflicting JSON field")

type conflictingFieldError struct {
	field string
}

func (e conflictingFieldError) Error() string {
	return "conflicting " + e.field + " field"
}

func (e conflictingFieldError) Is(target error) bool {
	if target == ErrConflictingField {
		return true
	}
	return target == ErrConflictingModel && strings.EqualFold(e.field, "model")
}

// ConflictingTopLevelKeys reports whether a JSON object contains more than one
// top-level key matching any name in names (case-insensitively), returning
// the canonical name from names of the first conflict found.
func ConflictingTopLevelKeys(body []byte, names ...string) (string, error) {
	if len(names) == 0 {
		return "", nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err == io.EOF {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return "", nil
	}
	var stackSeen [16]bool
	var seen []bool
	if len(names) <= len(stackSeen) {
		seen = stackSeen[:len(names)]
	} else {
		seen = make([]bool, len(names))
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		if d, ok := tok.(json.Delim); ok && d == '}' {
			return "", nil
		}
		key, ok := tok.(string)
		if !ok {
			return "", nil
		}
		for i, name := range names {
			if strings.EqualFold(key, name) {
				if seen[i] {
					return name, nil
				}
				seen[i] = true
				break
			}
		}
		if err := skipJSONValue(dec); err != nil {
			return "", err
		}
	}
}

// ConflictingTopLevelKey reports whether a JSON object contains more than one
// top-level key matching name (case-insensitively).
func ConflictingTopLevelKey(body []byte, name string) (bool, error) {
	conflict, err := ConflictingTopLevelKeys(body, name)
	return conflict != "", err
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if _, ok := tok.(json.Delim); !ok {
		return nil
	}
	depth := 1
	for depth > 0 {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := t.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

// ExtractModel reads the routing field without extracting prompts or request metadata.
func ExtractModel(path, contentType string, body []byte) (string, error) {
	if (path == "/v1/images/edits" || path == "/v1/images/variations") && strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		_, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			return "", err
		}
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var model string
		seenModel := false
		for {
			part, err := reader.NextPart()
			if err != nil {
				if errors.Is(err, io.EOF) {
					return model, nil
				}
				return "", err
			}
			if part.FormName() == "model" && part.FileName() == "" {
				if seenModel {
					_ = part.Close()
					return "", ErrConflictingModel
				}
				value, err := io.ReadAll(part)
				_ = part.Close()
				if err != nil {
					return "", err
				}
				model = strings.TrimSpace(string(value))
				seenModel = true
				continue
			}
			_ = part.Close()
		}
	}
	conflict, err := ConflictingTopLevelKey(body, "model")
	if err != nil {
		return "", err
	}
	if conflict {
		return "", ErrConflictingModel
	}
	var value struct {
		Model string `json:"model"`
	}
	err = json.Unmarshal(body, &value)
	return value.Model, err
}
