package errors

import "reflect"

// asType mirrors the Go 1.26 standard library's errors.AsType: it finds the
// first error in err's tree that is assignable to E. It is a local polyfill
// because this fork pins Go 1.25.7 (see third_party/baseplate.go/README.md).
func asType[E error](err error) (E, bool) {
	var zero E
	if err == nil {
		return zero, false
	}

	target := reflect.TypeOf(&zero).Elem()
	for current := err; current != nil; {
		if reflect.TypeOf(current).AssignableTo(target) {
			var found E
			reflect.ValueOf(&found).Elem().Set(reflect.ValueOf(current))
			return found, true
		}

		switch unwrapped := current.(type) {
		case interface{ Unwrap() error }:
			current = unwrapped.Unwrap()
		case interface{ Unwrap() []error }:
			for _, inner := range unwrapped.Unwrap() {
				if found, ok := asType[E](inner); ok {
					return found, true
				}
			}
			current = nil
		default:
			current = nil
		}
	}

	return zero, false
}
