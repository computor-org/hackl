package cli

import (
	"context"
	"encoding/json"
	"testing"
)

func TestEditorsGetTheNormalizedEndpointAndWhetherItIsLocal(t *testing.T) {
	for in, want := range map[string]map[string]any{
		" https://gateway.example/ ": {"endpoint": "https://gateway.example/v1", "nonLocal": true},
		"http://127.0.0.1:8080/v1/":  {"endpoint": "http://127.0.0.1:8080/v1", "nonLocal": false},
		"http://[::1]:8080#fragment": {"endpoint": "http://[::1]:8080/v1", "nonLocal": false},
		"":                           {"endpoint": "", "nonLocal": false},
		"gateway.example:443":        {"endpoint": "gateway.example:443", "nonLocal": true},
	} {
		params, _ := json.Marshal(map[string]string{"endpoint": in})
		res, ok, err := editorMethods(context.Background(), "_hackl/endpoint", params, nil)
		got, _ := res.(map[string]any)
		if !ok || err != nil || got["endpoint"] != want["endpoint"] || got["nonLocal"] != want["nonLocal"] {
			t.Errorf("%q: %v %v %v", in, res, ok, err)
		}
	}
}
