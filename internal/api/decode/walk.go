package decode

import (
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pixmania2/bahi/internal/api/problem"
)

var (
	amountType      = reflect.TypeFor[Amount]()
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// typeOfTarget returns the struct type dst points to. Passing anything else
// is a programming error, so it panics (the recovery middleware turns that
// into a 500 and a log line).
func typeOfTarget(dst any) reflect.Type {
	t := reflect.TypeOf(dst)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct || reflect.ValueOf(dst).IsNil() {
		panic(errTargetNotValid)
	}
	return t.Elem()
}

// walker collects the problems found in one body.
type walker struct {
	errs []problem.FieldError
}

func (w *walker) fail(ptr, reason string) {
	if len(w.errs) < maxErrors {
		w.errs = append(w.errs, problem.FieldError{Pointer: ptr, Reason: reason})
	}
}

// check compares the parsed value v with the Go type t it will be decoded
// into, and records every mismatch below ptr.
func (w *walker) check(v any, t reflect.Type, ptr string) {
	if t == amountType {
		w.checkAmount(v, ptr)
		return
	}

	if v == nil {
		// null leaves a Go value at its zero value, which would make a
		// missing amount or id look like 0 or "". It is allowed only where
		// the Go type can represent "absent".
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		default:
			w.fail(ptr, "must not be null")
		}
		return
	}

	if t.Kind() == reflect.Pointer {
		w.check(v, t.Elem(), ptr)
		return
	}

	// A type with its own decoding (a date, a UUID) checks its own value
	// in the final unmarshal step. TextUnmarshalers always take a JSON
	// string, so that much is checked here.
	if reflect.PointerTo(t).Implements(jsonUnmarshaler) {
		return
	}
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		if _, ok := v.(string); !ok {
			w.fail(ptr, "must be a string")
		}
		return
	}

	switch t.Kind() {
	case reflect.Struct:
		w.checkObject(v, t, ptr)
	case reflect.Map:
		obj, ok := v.(map[string]any)
		if !ok {
			w.fail(ptr, "must be an object")
			return
		}
		if t.Key().Kind() != reflect.String {
			return // left to encoding/json
		}
		for _, k := range sortedKeys(obj) {
			w.check(obj[k], t.Elem(), ptr+"/"+escapePointer(k))
		}
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			if _, ok := v.(string); !ok { // []byte is base64 text in JSON
				w.fail(ptr, "must be a string")
			}
			return
		}
		arr, ok := v.([]any)
		if !ok {
			w.fail(ptr, "must be an array")
			return
		}
		if t.Kind() == reflect.Array && len(arr) != t.Len() {
			w.fail(ptr, "must have exactly "+strconv.Itoa(t.Len())+" items")
			return
		}
		for i, item := range arr {
			w.check(item, t.Elem(), ptr+"/"+strconv.Itoa(i))
		}
	case reflect.String:
		if _, ok := v.(string); !ok {
			w.fail(ptr, "must be a string")
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			w.fail(ptr, "must be true or false")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		w.checkInt(v, ptr, func(s string) error { _, err := strconv.ParseInt(s, 10, t.Bits()); return err })
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		w.checkInt(v, ptr, func(s string) error { _, err := strconv.ParseUint(s, 10, t.Bits()); return err })
	case reflect.Float32, reflect.Float64:
		if _, ok := v.(json.Number); !ok {
			w.fail(ptr, "must be a number")
		}
	case reflect.Interface:
		// any: every JSON value fits.
	default:
		// Channels, functions and the like cannot be decoded at all;
		// encoding/json reports them in the final step.
	}
}

// checkAmount applies design Q15: a JSON string in ParseMinor's form.
func (w *walker) checkAmount(v any, ptr string) {
	s, ok := v.(string)
	if !ok {
		w.fail(ptr, "amount must be a base-10 integer string, not a JSON number or other type")
		return
	}
	if reason := amountReason(s); reason != "" {
		w.fail(ptr, reason)
	}
}

// checkInt accepts a JSON number written as an integer that parse accepts
// (which also enforces the range).
func (w *walker) checkInt(v any, ptr string, parse func(string) error) {
	n, ok := v.(json.Number)
	if !ok {
		w.fail(ptr, "must be an integer")
		return
	}
	if err := parse(n.String()); err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			w.fail(ptr, "integer is out of range")
		} else {
			w.fail(ptr, "must be an integer")
		}
	}
}

// checkObject checks a JSON object against struct type t: every member
// must name a field exactly (case included), and every value must fit its
// field. Missing members are not an error here; required fields are the
// handler's business.
func (w *walker) checkObject(v any, t reflect.Type, ptr string) {
	obj, ok := v.(map[string]any)
	if !ok {
		w.fail(ptr, "must be an object")
		return
	}
	fields := jsonFields(t)
	for _, k := range sortedKeys(obj) {
		childPtr := ptr + "/" + escapePointer(k)
		ft, ok := fields[k]
		if !ok {
			w.fail(childPtr, "unknown field")
			continue
		}
		w.check(obj[k], ft, childPtr)
	}
}

// jsonFields maps each JSON member name of struct type t to its field type,
// following encoding/json's rules for tags and embedded structs closely
// enough for request types: a tag name wins, "-" hides the field, untagged
// exported fields use the Go name, and an untagged embedded struct's fields
// are promoted. Unexported fields are skipped.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for f := range t.Fields() {
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			et := f.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				for k, v := range jsonFields(et) {
					if _, taken := out[k]; !taken { // the outer field wins
						out[k] = v
					}
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = f.Type
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// escapePointer escapes one JSON Pointer reference token (RFC 6901 §3):
// "~" becomes "~0" and "/" becomes "~1", in that order.
func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// dottedToPointer converts encoding/json's UnmarshalTypeError.Field, such
// as "lines.0.amount_minor", to a JSON Pointer. Member names in Bahi's
// request types never contain a dot.
func dottedToPointer(field string) string {
	if field == "" {
		return ""
	}
	parts := strings.Split(field, ".")
	for i, p := range parts {
		parts[i] = escapePointer(p)
	}
	return "/" + strings.Join(parts, "/")
}

const errTargetNotValid = "decode: target must be a non-nil pointer to a struct"
