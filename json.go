package pi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"unicode/utf8"
)

// EqualJSON compares persisted JSON representations. RawMessage whitespace and
// HTML escaping may change during a JSON store round-trip without changing the
// actual checkpoint. The fast path preserves the normal allocation-free case.
func EqualJSON(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	left, e := json.Marshal(a)
	if e != nil {
		return false
	}
	right, e := json.Marshal(b)
	return e == nil && bytes.Equal(left, right)
}
func argumentsHash(raw json.RawMessage) string {
	canonical, e := json.Marshal(raw)
	if e != nil {
		return ""
	}
	return ContentHash(canonical)
}

// ValidateJSON rejects duplicate object keys as well as invalid syntax, so the
// validator, Policy and downstream decoder cannot disagree on first/last wins.
func ValidateJSON(raw json.RawMessage) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("%w: JSON must be UTF-8", ErrInvalidInput)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var read func(int) error
	read = func(depth int) error {
		if depth > 256 {
			return fmt.Errorf("%w: JSON nesting exceeds limit", ErrInvalidInput)
		}
		token, e := decoder.Token()
		if e != nil {
			return e
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				seen := map[string]bool{}
				for decoder.More() {
					key, e := decoder.Token()
					if e != nil {
						return e
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return fmt.Errorf("%w: duplicate JSON property", ErrInvalidInput)
					}
					seen[name] = true
					if e = read(depth + 1); e != nil {
						return e
					}
				}
				end, e := decoder.Token()
				if e != nil {
					return e
				}
				if end != json.Delim('}') {
					return ErrInvalidInput
				}
			case '[':
				for decoder.More() {
					if e := read(depth + 1); e != nil {
						return e
					}
				}
				end, e := decoder.Token()
				if e != nil {
					return e
				}
				if end != json.Delim(']') {
					return ErrInvalidInput
				}
			default:
				return ErrInvalidInput
			}
		}
		return nil
	}
	if e := read(0); e != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, e)
	}
	if _, e := decoder.Token(); e != io.EOF {
		return ErrInvalidInput
	}
	return nil
}
