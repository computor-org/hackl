package fim

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Splash serves only /v1/completions and, as the OpenAI API says, refuses
// more than four stop strings.
func TestOpenAIRouteSendsAtMostFourStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/completions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Prompt string   `json:"prompt"`
			Stop   []string `json:"stop"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if len(body.Stop) > 4 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"stop must be up to four strings"}}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"text":"return fib(n-1) + fib(n-2)","finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	c := &Client{Root: srv.URL, Endpoint: srv.URL + "/v1", Model: "qwen4", Support: qwen}
	a, ok := c.Complete(context.Background(), Request{Prefix: "def fib(n):\n    ", Suffix: "\n", MaxTokens: 32})
	if !ok || a.Text != "return fib(n-1) + fib(n-2)" {
		t.Fatalf("%q %v", a.Text, ok)
	}
}
