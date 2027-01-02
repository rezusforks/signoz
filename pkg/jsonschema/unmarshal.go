package jsonschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/SigNoz/signoz/pkg/errors"
)

const (
	ErrMessageInvalidJSON  string = "request body contains invalid JSON, please verify the format and try again."
	ErrMessageInvalidField string = "request body contains invalid field value"
)

var (
	ErrCodeInvalidRequestBody  = errors.MustNewCode("invalid_request_body")
	ErrCodeInvalidRequestField = errors.MustNewCode("invalid_request_field")
)

type UnmarshalOption func(*unmarshalOptions)

func WithDisallowUnknownFields(disallowUnknownFields bool) UnmarshalOption {
	return func(options *unmarshalOptions) {
		options.DisallowUnknownFields = disallowUnknownFields
	}
}

func WithUnknownFieldContext(context string) UnmarshalOption {
	return func(options *unmarshalOptions) {
		options.UnknownFieldContext = context
	}
}

// WithUseNumber is not supported by UnmarshalV2 and UnmarshalFrom.
func WithUseNumber(useNumber bool) UnmarshalOption {
	return func(options *unmarshalOptions) {
		options.UseNumber = useNumber
	}
}

func Unmarshal(reader io.Reader, obj any, opts ...UnmarshalOption) error {
	unmarshalOptions := newUnmarshalOptions(opts...)

	decoder := json.NewDecoder(reader)

	if unmarshalOptions.DisallowUnknownFields {
		decoder.DisallowUnknownFields()
	}

	if unmarshalOptions.UseNumber {
		decoder.UseNumber()
	}

	if err := decoder.Decode(obj); err != nil {
		return newUnmarshalError(err, obj, unmarshalOptions)
	}

	return nil
}

// UnmarshalV2 rejects duplicate object keys and matches field names case-sensitively.
//
// The strict conventions are implemented on top of encoding/json (v1) because
// encoding/json/v2 and encoding/json/jsontext are only generally available from
// Go 1.27 while this fork pins Go 1.25.7 (forks/signoz.yaml →
// validation.toolchain.go). The observable behaviour is the v2 one:
//
//   - duplicate object member names are rejected anywhere in the document,
//   - member names bind to Go fields case-sensitively (exact name only),
//   - unknown members are rejected when DisallowUnknownFields is set.
func UnmarshalV2(reader io.Reader, obj any, opts ...UnmarshalOption) error {
	unmarshalOptions := newUnmarshalOptions(opts...)

	data, err := io.ReadAll(reader)
	if err != nil {
		return newUnmarshalError(err, obj, unmarshalOptions)
	}

	// Validate the document with the v1 decoder first so syntax errors keep the
	// familiar encoding/json messages ("unexpected end of JSON input",
	// "invalid character '{' after top-level value", ...).
	var raw json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return newUnmarshalError(err, obj, unmarshalOptions)
	}

	if err := checkNoDuplicateMembers(raw); err != nil {
		return newUnmarshalError(err, obj, unmarshalOptions)
	}

	decoder := &Decoder{raw: raw, flavor: jsonFlavorV2, options: *unmarshalOptions}
	if err := decoder.decode(obj, *unmarshalOptions); err != nil {
		return newUnmarshalError(err, obj, unmarshalOptions)
	}

	return nil
}

// UnmarshalerFrom is the strict-decoding counterpart of json.Unmarshaler. It
// receives a Decoder carrying the caller's conventions (v1 or v2) so that the
// type's own options can be layered on top of them.
type UnmarshalerFrom interface {
	UnmarshalJSONFrom(decoder *Decoder) error
}

// Decoder carries the value being decoded plus the conventions of the caller
// that started the decode. It mirrors the part of encoding/json/jsontext's
// Decoder that this package relies on.
type Decoder struct {
	raw     json.RawMessage
	flavor  jsonFlavor
	options unmarshalOptions
}

type jsonFlavor int

const (
	// jsonFlavorV1 is the encoding/json v1 convention: duplicate member names
	// are allowed (last one wins) and names match case-insensitively.
	jsonFlavorV1 jsonFlavor = iota
	// jsonFlavorV2 is the strict convention: duplicate member names are
	// rejected and names match case-sensitively.
	jsonFlavorV2
)

// RawValue returns the JSON value the decoder currently points at.
func (decoder *Decoder) RawValue() json.RawMessage {
	return cloneRaw(decoder.raw)
}

// UnmarshalFrom decodes a type inside its UnmarshalJSONFrom method.
// The caller's Unmarshal or UnmarshalV2 decides duplicate keys and name case.
// The type's opts decide unknown fields because they currently disagree.
func UnmarshalFrom(decoder *Decoder, obj any, opts ...UnmarshalOption) error {
	typeOptions := newUnmarshalOptions(opts...)
	unmarshalOptions := typeOptions
	// Inherit the caller's conventions; the type's own opts add to them.
	unmarshalOptions.DisallowUnknownFields = typeOptions.DisallowUnknownFields || decoder.options.DisallowUnknownFields
	unmarshalOptions.UseNumber = typeOptions.UseNumber || decoder.options.UseNumber
	if unmarshalOptions.UnknownFieldContext == "" {
		unmarshalOptions.UnknownFieldContext = decoder.options.UnknownFieldContext
	}

	if err := decoder.withOptions(*unmarshalOptions).decode(obj, *unmarshalOptions); err != nil {
		return newUnmarshalError(err, obj, unmarshalOptions)
	}

	return nil
}

// UnmarshalJSONFromV1 bridges the v1 encoding/json path (json.Unmarshal,
// jsonschema.Unmarshal) to a type's UnmarshalJSONFrom. Go 1.27's encoding/json
// dispatches to UnmarshalJSONFrom on its own; Go 1.25.7 (this fork's pinned
// toolchain) only knows json.Unmarshaler, so the bridge is spelled as a
// one-line UnmarshalJSON method on the type:
//
//	func (t *T) UnmarshalJSON(data []byte) error {
//		return jsonschema.UnmarshalJSONFromV1(data, t)
//	}
func UnmarshalJSONFromV1(data []byte, obj UnmarshalerFrom) error {
	return obj.UnmarshalJSONFrom(&Decoder{raw: cloneRaw(data), flavor: jsonFlavorV1})
}

func (decoder *Decoder) withOptions(options unmarshalOptions) *Decoder {
	clone := *decoder
	clone.options = options
	return &clone
}

func (decoder *Decoder) decode(obj any, opts unmarshalOptions) error {
	value := reflect.ValueOf(obj)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return &json.InvalidUnmarshalError{Type: reflect.TypeOf(obj)}
	}

	if decoder.flavor == jsonFlavorV1 {
		return unmarshalV1Bytes(decoder.raw, obj, opts)
	}

	return decoder.decodeStrict(decoder.raw, value.Elem(), opts, "")
}

// unmarshalV1Bytes decodes with the v1 conventions: duplicate names are
// allowed (last one wins) and member names match case-insensitively.
func unmarshalV1Bytes(data []byte, obj any, opts unmarshalOptions) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if opts.DisallowUnknownFields {
		decoder.DisallowUnknownFields()
	}
	if opts.UseNumber {
		decoder.UseNumber()
	}

	return decoder.Decode(obj)
}

var rawMessageType = reflect.TypeOf(json.RawMessage(nil))

// decodeStrict binds raw to target with the v2 conventions: exact member names,
// unknown members rejected when asked for, and custom decoders dispatched in
// UnmarshalJSONFrom → json.Unmarshaler order.
func (decoder *Decoder) decodeStrict(raw json.RawMessage, target reflect.Value, opts unmarshalOptions, path string) error {
	// Custom decoders first, they own their bytes.
	if target.Kind() == reflect.Pointer {
		if isJSONNull(raw) {
			return nil
		}

		if target.IsNil() {
			target.Set(reflect.New(target.Type().Elem()))
		}

		return decoder.decodeCustom(raw, target, opts, path)
	}

	if target.CanAddr() {
		if handled, err := decoder.tryDecodeCustom(raw, target, opts, path); handled {
			return err
		}
	}

	if target.Type() == rawMessageType {
		target.SetBytes(cloneRaw(raw))
		return nil
	}

	if isJSONNull(raw) {
		return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
	}

	switch target.Kind() {
	case reflect.Struct:
		members, ok, err := parseObjectMembers(raw)
		if err != nil {
			return err
		}
		if !ok {
			return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
		}

		fields := structJSONFields(target.Type())
		for _, member := range members {
			index, found := fields[member.name]
			if !found {
				if opts.DisallowUnknownFields {
					return fmt.Errorf("json: unknown field %q", member.name)
				}
				continue
			}

			field, err := fieldByIndex(target, index)
			if err != nil {
				return err
			}

			if err := decoder.decodeStrict(member.raw, field, opts, joinPath(path, member.name)); err != nil {
				return err
			}
		}

		return nil

	case reflect.Map:
		members, ok, err := parseObjectMembers(raw)
		if err != nil {
			return err
		}
		if !ok {
			return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
		}

		if target.IsNil() {
			target.Set(reflect.MakeMapWithSize(target.Type(), len(members)))
		}

		for _, member := range members {
			key := reflect.New(target.Type().Key()).Elem()
			encodedKey, err := json.Marshal(member.name)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(encodedKey, key.Addr().Interface()); err != nil {
				return patchFieldError(err, joinPath(path, member.name))
			}

			elem := reflect.New(target.Type().Elem()).Elem()
			if err := decoder.decodeStrict(member.raw, elem, opts, joinPath(path, member.name)); err != nil {
				return err
			}

			target.SetMapIndex(key, elem)
		}

		return nil

	case reflect.Slice:
		elements, ok, err := parseArrayElements(raw)
		if err != nil {
			return err
		}
		if !ok {
			return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
		}

		slice := reflect.MakeSlice(target.Type(), len(elements), len(elements))
		for index, element := range elements {
			if err := decoder.decodeStrict(element, slice.Index(index), opts, joinPath(path, fmt.Sprintf("%d", index))); err != nil {
				return err
			}
		}
		target.Set(slice)

		return nil

	case reflect.Array:
		elements, ok, err := parseArrayElements(raw)
		if err != nil {
			return err
		}
		if !ok {
			return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
		}

		for index := 0; index < target.Len(); index++ {
			if index >= len(elements) {
				target.Index(index).SetZero()
				continue
			}
			if err := decoder.decodeStrict(elements[index], target.Index(index), opts, joinPath(path, fmt.Sprintf("%d", index))); err != nil {
				return err
			}
		}

		return nil

	case reflect.Interface:
		if target.NumMethod() != 0 {
			return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
		}

		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return patchFieldError(err, path)
		}
		if value != nil {
			target.Set(reflect.ValueOf(value))
		}

		return nil
	}

	return patchFieldError(json.Unmarshal(raw, target.Addr().Interface()), path)
}

func (decoder *Decoder) decodeCustom(raw json.RawMessage, target reflect.Value, opts unmarshalOptions, path string) error {
	if handled, err := decoder.tryDecodeCustom(raw, target, opts, path); handled {
		return err
	}

	return decoder.decodeStrict(raw, target.Elem(), opts, path)
}

func (decoder *Decoder) tryDecodeCustom(raw json.RawMessage, target reflect.Value, opts unmarshalOptions, path string) (bool, error) {
	pointer := target.Addr().Interface()

	if unmarshaler, ok := pointer.(UnmarshalerFrom); ok {
		return true, unmarshaler.UnmarshalJSONFrom(&Decoder{raw: cloneRaw(raw), flavor: jsonFlavorV2, options: opts})
	}

	if _, ok := pointer.(json.Unmarshaler); ok {
		return true, patchFieldError(json.Unmarshal(raw, pointer), path)
	}

	return false, nil
}

// structJSONFields maps the exact JSON member name of every bindable field of a
// struct to its index path. Anonymous struct fields without a name are
// flattened, like encoding/json does.
func structJSONFields(t reflect.Type) map[string][]int {
	fields := make(map[string][]int)
	collectStructJSONFields(t, nil, fields)
	return fields
}

func collectStructJSONFields(t reflect.Type, prefix []int, fields map[string][]int) {
	for index := 0; index < t.NumField(); index++ {
		field := t.Field(index)
		if !field.IsExported() {
			continue
		}

		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}

		name := strings.Split(tag, ",")[0]
		path := append(append([]int{}, prefix...), index)

		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				collectStructJSONFields(embedded, path, fields)
				continue
			}
		}

		if name == "" {
			name = field.Name
		}

		if _, exists := fields[name]; !exists {
			fields[name] = path
		}
	}
}

func fieldByIndex(value reflect.Value, index []int) (reflect.Value, error) {
	for _, step := range index {
		if value.Kind() == reflect.Pointer {
			if value.IsNil() {
				if !value.CanSet() {
					return reflect.Value{}, &json.InvalidUnmarshalError{Type: value.Type()}
				}
				value.Set(reflect.New(value.Type().Elem()))
			}
			value = value.Elem()
		}

		value = value.Field(step)
	}

	return value, nil
}

type objectMember struct {
	name string
	raw  json.RawMessage
}

func parseObjectMembers(raw json.RawMessage) ([]objectMember, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return nil, false, err
	}

	delim, ok := token.(json.Delim)
	if !ok || delim != '{' {
		return nil, false, nil
	}

	members := []objectMember{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, false, err
		}

		name, ok := token.(string)
		if !ok {
			return nil, false, fmt.Errorf("json: expected member name")
		}

		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false, err
		}

		members = append(members, objectMember{name: name, raw: value})
	}

	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}

	return members, true, nil
}

func parseArrayElements(raw json.RawMessage) ([]json.RawMessage, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return nil, false, err
	}

	delim, ok := token.(json.Delim)
	if !ok || delim != '[' {
		return nil, false, nil
	}

	elements := []json.RawMessage{}
	for decoder.More() {
		var element json.RawMessage
		if err := decoder.Decode(&element); err != nil {
			return nil, false, err
		}
		elements = append(elements, element)
	}

	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}

	return elements, true, nil
}

// duplicateMemberError is reported when a JSON object repeats a member name.
type duplicateMemberError struct{}

func (*duplicateMemberError) Error() string {
	return "duplicate object member name"
}

// checkNoDuplicateMembers walks the document and reports the first repeated
// member name of any object, including objects inside json.RawMessage, any, or
// types with their own json.Unmarshaler.
func checkNoDuplicateMembers(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	return checkValueForDuplicateMembers(decoder)
}

func checkValueForDuplicateMembers(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}

	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}

	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}

			name, ok := token.(string)
			if !ok {
				return fmt.Errorf("json: expected member name")
			}

			if _, duplicate := seen[name]; duplicate {
				return &duplicateMemberError{}
			}
			seen[name] = struct{}{}

			if err := checkValueForDuplicateMembers(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkValueForDuplicateMembers(decoder); err != nil {
				return err
			}
		}
	}

	// consume the closing delimiter
	_, err = decoder.Token()
	return err
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), raw...)
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}

	return path + "." + name
}

func patchFieldError(err error, path string) error {
	if err == nil || path == "" {
		return err
	}

	var typeError *json.UnmarshalTypeError
	if errors.As(err, &typeError) && typeError.Field == "" {
		typeError.Field = path
	}

	return err
}

type unmarshalOptions struct {
	DisallowUnknownFields bool
	UseNumber             bool
	UnknownFieldContext   string
}

func newUnmarshalOptions(opts ...UnmarshalOption) *unmarshalOptions {
	unmarshalOptions := &unmarshalOptions{
		DisallowUnknownFields: false,
		UseNumber:             false,
	}

	for _, opt := range opts {
		opt(unmarshalOptions)
	}

	return unmarshalOptions
}

func newUnmarshalError(err error, obj any, unmarshalOptions *unmarshalOptions) error {
	var syntaxError *json.SyntaxError
	var unmarshalError *json.InvalidUnmarshalError
	var unmarshalTypeError *json.UnmarshalTypeError
	var duplicateMember *duplicateMemberError

	if errors.As(err, &syntaxError) || errors.As(err, &unmarshalError) || errors.As(err, &duplicateMember) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.
			New(errors.TypeInvalidInput, ErrCodeInvalidRequestBody, ErrMessageInvalidJSON).
			WithAdditional(err.Error())
	}

	if errors.As(err, &unmarshalTypeError) {
		if unmarshalTypeError.Field != "" {
			return errors.
				New(errors.TypeInvalidInput, ErrCodeInvalidRequestField, ErrMessageInvalidField).
				WithAdditional("value of type '" + unmarshalTypeError.Value + "' was received for field '" + unmarshalTypeError.Field + "', try sending '" + unmarshalTypeError.Type.String() + "' instead?")
		}

		return errors.
			New(errors.TypeInvalidInput, ErrCodeInvalidRequestField, ErrMessageInvalidField).
			WithAdditional("value of type '" + unmarshalTypeError.Value + "' was received, try sending '" + unmarshalTypeError.Type.String() + "' instead?")
	}

	// DisallowUnknownFields surfaces a bare `json: unknown field "x"`; turn it
	// into a structured invalid-input error with did-you-mean/valid-reference
	// suggestions drawn from obj's own JSON field names. Gated on the strict
	// flag so an already-structured "unknown field" error bubbling up from a
	// nested UnmarshalJSON is passed through unchanged, not re-wrapped here with
	// the wrong (outer) field set.
	if unmarshalOptions.DisallowUnknownFields && strings.Contains(err.Error(), "unknown field") {
		if field := extractUnknownField(err.Error()); field != "" {
			message := "unknown field %q"
			if unmarshalOptions.UnknownFieldContext != "" {
				message = "unknown field %q in " + unmarshalOptions.UnknownFieldContext
			}

			return errors.
				NewInvalidInputf(errors.CodeInvalidInput, message, field).
				WithSuggestions(errors.NewSuggestionsOnLevenshteinDistance(field, errors.NounFields, JSONFieldNames(obj))...)
		}
	}

	return err
}

// extractUnknownField pulls fieldname out of a `json: unknown field "fieldname"`
// decoder message, or returns "" when the message has no quoted field.
func extractUnknownField(errMsg string) string {
	parts := strings.Split(errMsg, `"`)

	if len(parts) >= 2 {
		return parts[1]
	}

	return ""
}
