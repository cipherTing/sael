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

// ErrConflictingField indicates duplicate or case-conflicting JSON keys.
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
	body = stripUTF8BOM(body)
	i := skipWS(body, 0)
	if i >= len(body) {
		return "", nil
	}
	if body[i] != '{' {
		if body[i] == '[' {
			return "", nil
		}
		_, err := skipJSONValueBytes(body, i)
		return "", err
	}
	var stackSeen [16]bool
	var seen []bool
	if len(names) <= len(stackSeen) {
		seen = stackSeen[:len(names)]
	} else {
		seen = make([]bool, len(names))
	}
	allASCII := true
	for _, name := range names {
		if !isASCIIString(name) {
			allASCII = false
			break
		}
	}
	i = skipWS(body, i+1)
	if i >= len(body) {
		return "", errInvalidJSON
	}
	if body[i] == '}' {
		return "", nil
	}
	for {
		if i >= len(body) || body[i] != '"' {
			return "", errInvalidJSON
		}
		keyStart := i
		keyEnd, complexKey, err := scanJSONString(body, i)
		if err != nil {
			return "", err
		}
		rawQuotedKey := body[keyStart:keyEnd]
		if !complexKey && allASCII {
			inner := rawQuotedKey[1 : len(rawQuotedKey)-1]
			for idx, name := range names {
				if asciiEqualFoldAnyCase(inner, name) {
					if seen[idx] {
						return name, nil
					}
					seen[idx] = true
					break
				}
			}
		} else {
			var decoded string
			if err := json.Unmarshal(rawQuotedKey, &decoded); err != nil {
				return "", err
			}
			for idx, name := range names {
				if strings.EqualFold(decoded, name) {
					if seen[idx] {
						return name, nil
					}
					seen[idx] = true
					break
				}
			}
		}
		i = skipWS(body, keyEnd)
		if i >= len(body) || body[i] != ':' {
			return "", errInvalidJSON
		}
		valStart := skipWS(body, i+1)
		if valStart >= len(body) {
			return "", errInvalidJSON
		}
		valEnd, err := skipJSONValueBytes(body, valStart)
		if err != nil {
			return "", err
		}
		i = skipWS(body, valEnd)
		if i >= len(body) {
			return "", errInvalidJSON
		}
		if body[i] == ',' {
			i = skipWS(body, i+1)
			continue
		}
		if body[i] == '}' {
			return "", nil
		}
		return "", errInvalidJSON
	}
}

// ConflictingTopLevelKey reports whether a JSON object contains more than one
// top-level key matching name (case-insensitively).
func ConflictingTopLevelKey(body []byte, name string) (bool, error) {
	conflict, err := ConflictingTopLevelKeys(body, name)
	return conflict != "", err
}

// ExtractModelParsed reads the top-level model field from a pre-scanned JSON payload.
func ExtractModelParsed(parsed *ParsedJSON) (string, error) {
	if parsed == nil || (!parsed.isObject && !parsed.isNull) {
		return "", errInvalidJSONType
	}
	if parsed.HasConflict(FieldModel) {
		return "", ErrConflictingModel
	}
	raw, ok := parsed.Raw(FieldModel)
	if !ok {
		return "", nil
	}
	return DecodeJSONString(raw)
}

// ExtractModelForPathParsed resolves the routing model for a specific request path
// using a pre-scanned JSON payload. For Gemini endpoints, the model resides in the URL path.
func ExtractModelForPathParsed(path string, parsed *ParsedJSON) (string, error) {
	if Name(path) == "gemini" {
		if parsed == nil || (!parsed.isObject && !parsed.isNull) {
			return "", errInvalidJSONType
		}
		return geminiModel(path), nil
	}
	return ExtractModelParsed(parsed)
}

// ExtractModel reads the routing field without extracting prompts or request metadata.
func ExtractModel(path, contentType string, body []byte) (string, error) {
	proto := Name(path)
	if (proto == "openai_images_edits" || proto == "openai_images_variations") && strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		mediaType, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			return "", err
		}
		if mediaType != "multipart/form-data" || params["boundary"] == "" {
			return "", errors.New("invalid multipart form data")
		}
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var model string
		seenModel := false
		seenParts := 0
		for {
			part, err := reader.NextPart()
			if err != nil {
				if errors.Is(err, io.EOF) {
					if seenParts == 0 && len(bytes.TrimSpace(body)) > 0 && !bytes.Contains(body, []byte("--"+params["boundary"])) {
						return "", errors.New("invalid multipart form data")
					}
					return model, nil
				}
				return "", err
			}
			seenParts++
			if part.FormName() == "model" && part.FileName() == "" {
				if seenModel {
					_ = part.Close()
					return "", conflictingFieldError{field: "model"}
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
	var parsed ParsedJSON
	if err := ParseJSONInto(body, &parsed); err != nil {
		return "", err
	}
	return ExtractModelForPathParsed(path, &parsed)
}
