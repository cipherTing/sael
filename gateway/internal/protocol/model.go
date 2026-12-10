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

// ConflictingTopLevelKey reports whether a JSON object contains more than one
// top-level key matching name (case-insensitively).
func ConflictingTopLevelKey(body []byte, name string) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err == io.EOF {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return false, nil
	}
	count := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return false, err
		}
		if d, ok := tok.(json.Delim); ok && d == '}' {
			return false, nil
		}
		key, ok := tok.(string)
		if !ok {
			return false, nil
		}
		if strings.EqualFold(key, name) {
			count++
			if count > 1 {
				return true, nil
			}
		}
		if err := skipJSONValue(dec); err != nil {
			return false, err
		}
	}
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
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				return "", nil
			}
			if err != nil {
				return "", err
			}
			if part.FormName() == "model" && part.FileName() == "" {
				value, err := io.ReadAll(part)
				_ = part.Close()
				return strings.TrimSpace(string(value)), err
			}
			_ = part.Close()
		}
	}
	if conflict, err := ConflictingTopLevelKey(body, "model"); err != nil {
		return "", err
	} else if conflict {
		return "", ErrConflictingModel
	}
	var value struct {
		Model string `json:"model"`
	}
	err := json.Unmarshal(body, &value)
	return value.Model, err
}
