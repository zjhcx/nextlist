package utils

import (
	stdjson "encoding/json"
	"os"

	"github.com/bytedance/sonic"
	"github.com/bytedance/sonic/ast"
	log "github.com/sirupsen/logrus"
)

// JsonValue wraps a sonic AST node with the subset of jsoniter.Any accessors
// used across the repository (including drivers/).
type JsonValue struct {
	node ast.Node
	err  error
}

// ToString returns the node value as a string, or "" if missing or invalid.
func (v JsonValue) ToString() string {
	if v.err != nil || !v.node.Valid() || !v.node.Exists() {
		return ""
	}
	s, err := v.node.String()
	if err != nil {
		return ""
	}
	return s
}

// ToInt returns the node value as an int, or 0 if missing or invalid.
func (v JsonValue) ToInt() int {
	return int(v.ToInt64())
}

// ToInt64 returns the node value as an int64, or 0 if missing or invalid.
func (v JsonValue) ToInt64() int64 {
	if v.err != nil || !v.node.Valid() || !v.node.Exists() {
		return 0
	}
	n, err := v.node.Int64()
	if err != nil {
		return 0
	}
	return n
}

// ToBool returns the node value as a bool, or false if missing or invalid.
func (v JsonValue) ToBool() bool {
	if v.err != nil || !v.node.Valid() || !v.node.Exists() {
		return false
	}
	b, err := v.node.Bool()
	if err != nil {
		return false
	}
	return b
}

// LastError returns any error encountered while traversing the JSON document.
func (v JsonValue) LastError() error {
	return v.err
}

// JsonAPI embeds sonic.API and adds jsoniter-compatible Get lookup backed by sonic.Get.
type JsonAPI struct {
	sonic.API
}

// Get extracts a nested JSON value by string keys and/or int array indices.
func (JsonAPI) Get(data []byte, path ...any) JsonValue {
	node, err := sonic.Get(data, path...)
	return JsonValue{node: node, err: err}
}

// Json is the shared high-performance JSON codec backed by ByteDance sonic.
// It uses sonic.ConfigStd for full encoding/json compatibility (HTML escaping,
// sorted map keys, and string copying).
var Json = JsonAPI{API: sonic.ConfigStd}

// WriteJsonToFile write struct to json file
func WriteJsonToFile(dst string, data interface{}, std ...bool) bool {
	str, err := Json.MarshalIndent(data, "", "  ")
	if len(std) > 0 && std[0] {
		str, err = stdjson.MarshalIndent(data, "", "  ")
	}
	if err != nil {
		log.Errorf("failed convert Conf to []byte:%s", err.Error())
		return false
	}
	err = os.WriteFile(dst, str, 0777)
	if err != nil {
		log.Errorf("failed to write json file:%s", err.Error())
		return false
	}
	return true
}
