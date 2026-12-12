package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

// DetectVision reports whether the server's model takes images: llama.cpp
// says so in /props, several servers list "vision" or "multimodal" among a
// model's capabilities. nil when the server says neither.
func DetectVision(ctx context.Context, endpoint, model, key string) *bool {
	base := strings.TrimSuffix(strings.TrimRight(endpoint, "/"), "/v1")
	var props struct {
		Modalities struct {
			Vision *bool `json:"vision"`
		} `json:"modalities"`
	}
	if getJSON(ctx, base+"/props", key, &props) && props.Modalities.Vision != nil {
		return props.Modalities.Vision
	}
	type entry struct {
		ID, Name, Model string
		Capabilities    []string `json:"capabilities"`
	}
	var listing struct {
		Data   []entry `json:"data"`
		Models []entry `json:"models"`
	}
	if !getJSON(ctx, base+"/v1/models", key, &listing) {
		return nil
	}
	entries := append(listing.Data, listing.Models...)
	if len(entries) == 0 {
		return nil
	}
	chosen := entries[0]
	for _, e := range entries {
		if model == "" || e.ID == model || e.Name == model || e.Model == model {
			chosen = e
			break
		}
	}
	if chosen.Capabilities == nil {
		return nil
	}
	v := slices.Contains(chosen.Capabilities, "vision") || slices.Contains(chosen.Capabilities, "multimodal")
	return &v
}

func getJSON(ctx context.Context, url, key string, v any) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return false
	}
	if k := strings.TrimSpace(key); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(v) == nil
}
