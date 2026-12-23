//go:build !(amd64 || arm64)

package utils

import (
	"fmt"

	jsoniter "github.com/json-iterator/go"
)

// JsonValue wraps a jsoniter.Any with the same accessor surface as the sonic backend.
type JsonValue struct {
	any jsoniter.Any
	err error
}

// ToString returns the node value as a string, or "" if missing or invalid.
func (v JsonValue) ToString() string {
	if v.err != nil || v.any == nil || v.any.LastError() != nil || v.any.ValueType() == jsoniter.InvalidValue || v.any.ValueType() == jsoniter.NilValue {
		return ""
	}
	return v.any.ToString()
}

// ToInt returns the node value as an int, or 0 if missing or invalid.
func (v JsonValue) ToInt() int {
	return int(v.ToInt64())
}

// ToInt64 returns the node value as an int64, or 0 if missing or invalid.
func (v JsonValue) ToInt64() int64 {
	if v.err != nil || v.any == nil || v.any.LastError() != nil || v.any.ValueType() == jsoniter.InvalidValue || v.any.ValueType() == jsoniter.NilValue {
		return 0
	}
	return v.any.ToInt64()
}

// ToBool returns the node value as a bool, or false if missing or invalid.
func (v JsonValue) ToBool() bool {
	if v.err != nil || v.any == nil || v.any.LastError() != nil || v.any.ValueType() == jsoniter.InvalidValue || v.any.ValueType() == jsoniter.NilValue {
		return false
	}
	return v.any.ToBool()
}

// LastError returns any error encountered while traversing the JSON document.
func (v JsonValue) LastError() error {
	if v.err != nil {
		return v.err
	}
	if v.any == nil {
		return fmt.Errorf("json value not found")
	}
	return v.any.LastError()
}

// JsonAPI embeds jsoniter.API and wraps Get to return JsonValue.
type JsonAPI struct {
	jsoniter.API
}

// Get extracts a nested JSON value by string keys and/or int array indices.
func (a JsonAPI) Get(data []byte, path ...any) JsonValue {
	v := a.API.Get(data, path...)
	return JsonValue{any: v, err: v.LastError()}
}

// Json is the fallback JSON codec for architectures not supported by ByteDance sonic (e.g. 32-bit ARM, 386).
var Json = JsonAPI{API: jsoniter.ConfigCompatibleWithStandardLibrary}
