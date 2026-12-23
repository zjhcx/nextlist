package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJsonSonicRoundTrip(t *testing.T) {
	input := map[string]any{
		"name":    "nextlist",
		"count":   42,
		"enabled": true,
		"html":    "<script>alert(1)</script>",
	}

	raw, err := Json.MarshalToString(input)
	require.NoError(t, err)
	assert.NotContains(t, raw, "<script>", "ConfigStd should HTML-escape '<' and '>'")

	var decoded map[string]any
	require.NoError(t, Json.UnmarshalFromString(raw, &decoded))
	assert.Equal(t, "nextlist", decoded["name"])
	assert.Equal(t, float64(42), decoded["count"])
	assert.Equal(t, true, decoded["enabled"])
	assert.Equal(t, "<script>alert(1)</script>", decoded["html"])
}

func TestJsonGetCompatibility(t *testing.T) {
	payload := []byte(`{
		"code": 200,
		"message": "ok",
		"flag_bool": true,
		"flag_str": "true",
		"num_str": "1234567890123",
		"data": {
			"allow_indexed": true,
			"list": [{"id": "abc-1", "size": 99}]
		}
	}`)

	assert.Equal(t, 200, Json.Get(payload, "code").ToInt())
	assert.Equal(t, int64(200), Json.Get(payload, "code").ToInt64())
	assert.Equal(t, "ok", Json.Get(payload, "message").ToString())
	assert.True(t, Json.Get(payload, "flag_bool").ToBool())
	assert.True(t, Json.Get(payload, "flag_str").ToBool())
	assert.Equal(t, int64(1234567890123), Json.Get(payload, "num_str").ToInt64())
	assert.Equal(t, "true", Json.Get(payload, "data", "allow_indexed").ToString())
	assert.Equal(t, "abc-1", Json.Get(payload, "data", "list", 0, "id").ToString())
	assert.Equal(t, int64(99), Json.Get(payload, "data", "list", 0, "size").ToInt64())

	// Missing keys and invalid JSON return zero values without panicking.
	assert.Equal(t, "", Json.Get(payload, "missing", "nested").ToString())
	assert.Equal(t, 0, Json.Get(payload, "missing").ToInt())
	assert.Equal(t, int64(0), Json.Get(payload, "missing").ToInt64())
	assert.False(t, Json.Get(payload, "missing").ToBool())
	assert.Error(t, Json.Get(payload, "missing").LastError())

	assert.Equal(t, "", Json.Get([]byte(`{invalid`), "code").ToString())
	assert.Equal(t, 0, Json.Get([]byte(`{invalid`), "code").ToInt())
	assert.Error(t, Json.Get([]byte(`{invalid`), "code").LastError())
}
