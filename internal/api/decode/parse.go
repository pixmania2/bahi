package decode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/pixmania2/bahi/internal/api/problem"
)

// parse turns body into a generic tree: map[string]any for objects, []any
// for arrays, string, json.Number, bool and nil. It rejects malformed JSON,
// a member name used twice in one object, and anything after the first
// document.
func parse(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	// UseNumber keeps numbers as their text, so the walker can tell 1 from
	// 1.0 and see values outside float64's exact range.
	dec.UseNumber()

	v, err := readValue(dec, "")
	if err != nil {
		return nil, err
	}
	// Exactly one document: the next token must be the end of input.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, bodyError("unexpected data after the JSON document")
	}
	return v, nil
}

// readValue reads one complete value starting at the next token. ptr is
// its JSON Pointer, used for the duplicate-member error.
func readValue(dec *json.Decoder, ptr string) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, syntaxError(dec, err)
	}
	switch tok := tok.(type) {
	case json.Delim:
		switch tok {
		case '{':
			obj := map[string]any{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, syntaxError(dec, err)
				}
				key, _ := keyTok.(string) // the Decoder only returns strings as keys
				childPtr := ptr + "/" + escapePointer(key)
				if _, dup := obj[key]; dup {
					return nil, &Error{Errors: []problem.FieldError{{Pointer: childPtr, Reason: "duplicate member"}}}
				}
				child, err := readValue(dec, childPtr)
				if err != nil {
					return nil, err
				}
				obj[key] = child
			}
			if _, err := dec.Token(); err != nil { // the closing '}'
				return nil, syntaxError(dec, err)
			}
			return obj, nil
		case '[':
			arr := []any{}
			for i := 0; dec.More(); i++ {
				child, err := readValue(dec, fmt.Sprintf("%s/%d", ptr, i))
				if err != nil {
					return nil, err
				}
				arr = append(arr, child)
			}
			if _, err := dec.Token(); err != nil { // the closing ']'
				return nil, syntaxError(dec, err)
			}
			return arr, nil
		default:
			// A closing delimiter where a value should start.
			return nil, bodyError(fmt.Sprintf("malformed JSON near byte %d", dec.InputOffset()))
		}
	default:
		return tok, nil // string, json.Number, bool or nil
	}
}

// syntaxError turns a tokeniser error into a validation error for the
// whole body. The byte offset helps the client find the problem; the body
// itself is never echoed.
func syntaxError(dec *json.Decoder, err error) error {
	var se *json.SyntaxError
	switch {
	case errors.As(err, &se):
		return bodyError(fmt.Sprintf("malformed JSON at byte %d", se.Offset))
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return bodyError("malformed JSON: unexpected end of input")
	default:
		return bodyError(fmt.Sprintf("malformed JSON near byte %d", dec.InputOffset()))
	}
}
