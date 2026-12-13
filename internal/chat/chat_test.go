package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type captured struct {
	body    map[string]any
	headers http.Header
	path    string
}

func server(t *testing.T, reply func(w http.ResponseWriter, body map[string]any)) (*httptest.Server, *[]captured) {
	t.Helper()
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, captured{body, r.Header.Clone(), r.URL.Path})
		reply(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func jsonReply(content string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		fmt.Fprintf(w, `{"model":"m1","choices":[{"message":{"content":%q,"reasoning_content":"r"}}]}`, content)
	}
}

func TestRequestShapeHeadersAndBareServerURL(t *testing.T) {
	srv, got := server(t, jsonReply("hi"))
	off := false
	b := New(Config{Endpoint: srv.URL + "/", Model: "qwen", APIKey: "k", EnableThinking: &off, SessionID: "s1"})
	c, err := b.Complete(context.Background(), []Message{{Role: User, Content: "x", Images: []string{"data:image/png;base64,AA"}}}, Options{})
	if err != nil || c.Content != "hi" || c.Model != "m1" || c.Reasoning != "r" {
		t.Fatal(c, err)
	}
	g := (*got)[0]
	if g.path != "/v1/chat/completions" || g.headers.Get("Authorization") != "Bearer k" || g.headers.Get("X-Session-Affinity") != "s1" {
		t.Errorf("%s %v", g.path, g.headers)
	}
	if g.body["max_tokens"] != float64(DefaultMaxOutputTokens) || g.body["temperature"] != nil || g.body["enable_thinking"] != false {
		t.Errorf("%v", g.body)
	}
	parts := g.body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if parts[1].(map[string]any)["type"] != "image_url" {
		t.Errorf("%v", parts)
	}
}

func TestKeylessServersGetNoAuthorizationAndBudgetIsSent(t *testing.T) {
	srv, got := server(t, jsonReply("hi"))
	budget := 512
	New(Config{Endpoint: srv.URL, ReasoningBudget: &budget}).Complete(context.Background(), []Message{{Role: User, Content: "x"}}, Options{})
	if (*got)[0].headers.Get("Authorization") != "" || (*got)[0].body["thinking_budget_tokens"] != float64(512) {
		t.Errorf("%v %v", (*got)[0].headers, (*got)[0].body)
	}
}

func TestOneBackendKeepsOneSessionID(t *testing.T) {
	srv, got := server(t, jsonReply("hi"))
	a, b := New(Config{Endpoint: srv.URL}), New(Config{Endpoint: srv.URL})
	a.Complete(context.Background(), nil, Options{})
	a.Complete(context.Background(), nil, Options{})
	b.Complete(context.Background(), nil, Options{})
	ids := []string{(*got)[0].headers.Get("X-Session-ID"), (*got)[1].headers.Get("X-Session-ID"), (*got)[2].headers.Get("X-Session-ID")}
	if ids[0] == "" || ids[0] != ids[1] || ids[0] == ids[2] || !strings.HasPrefix(ids[0], "hackl-") {
		t.Error(ids)
	}
}

func TestStreamJoinsTextReasoningAndToolCallFragments(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"reasoning_content":"think "}}]}`,
		`{"choices":[{"delta":{"content":"Run"}}]}`,
		`{"choices":[{"delta":{"content":"ning."}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"run_command","arguments":"{\"cmd\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"make\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":5}}}`,
	}
	srv, got := server(t, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			fmt.Fprintf(w, "data: %s\r\n\r\n", c)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	var answer, reasoning strings.Builder
	c, err := New(Config{Endpoint: srv.URL}).Complete(context.Background(), nil, Options{
		OnDelta: func(k DeltaKind, s string) error {
			if k == Answer {
				answer.WriteString(s)
			} else {
				reasoning.WriteString(s)
			}
			return nil
		},
		Tools: []ToolSpec{{Name: "run_command", Parameters: map[string]any{"type": "object"}}},
	})
	if err != nil || c.Content != "Running." || answer.String() != "Running." || reasoning.String() != "think " {
		t.Fatal(c, err)
	}
	if len(c.ToolCalls) != 2 || c.ToolCalls[0].Arguments != `{"cmd":"make"}` || c.ToolCalls[1].Name != "read_file" || c.FinishReason != "tool_calls" {
		t.Errorf("%+v", c)
	}
	if c.Usage.PromptTokens != 7 || c.Usage.CachedTokens != 5 {
		t.Errorf("%+v", c.Usage)
	}
	body := (*got)[0].body
	if body["stream"] != true || body["tools"].([]any)[0].(map[string]any)["type"] != "function" {
		t.Errorf("%v", body)
	}
}

func TestErrorsNameTheEndpointAndWhereToSetTheKey(t *testing.T) {
	fastRetries(t)
	srv, _ := server(t, func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	})
	_, err := New(Config{Endpoint: srv.URL, APIKey: "SECRETKEY"}).Complete(context.Background(), nil, Options{})
	if err == nil || !strings.Contains(err.Error(), "the API key was rejected") || strings.Contains(err.Error(), "SECRETKEY") || !strings.Contains(err.Error(), "HACKL_API_KEY") {
		t.Error(err)
	}
	srv2, _ := server(t, func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(500)
		fmt.Fprint(w, "oops")
	})
	if _, err := New(Config{Endpoint: srv2.URL}).Complete(context.Background(), nil, Options{}); err == nil || !strings.Contains(err.Error(), "HTTP 500: the request failed.") {
		t.Error(err)
	}
	_, err = New(Config{Endpoint: "http://127.0.0.1:1"}).Complete(context.Background(), nil, Options{})
	if err == nil || !strings.Contains(err.Error(), "Cannot reach http://127.0.0.1:1/v1") || !strings.Contains(err.Error(), "refused") {
		t.Error(err)
	}
}

func TestCancellationIsNotAnEndpointFailure(t *testing.T) {
	block := make(chan struct{})
	srv, _ := server(t, func(w http.ResponseWriter, _ map[string]any) { <-block })
	defer close(block)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(Config{Endpoint: srv.URL}).Complete(ctx, nil, Options{}); err != context.Canceled {
		t.Error(err)
	}
}

func TestVisionIsReadFromPropsOrCapabilities(t *testing.T) {
	props := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/props" {
			fmt.Fprint(w, `{"modalities":{"vision":true}}`)
		}
	}))
	defer props.Close()
	if v := DetectVision(context.Background(), props.URL+"/v1", "", ""); v == nil || !*v {
		t.Error("props")
	}
	caps := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"a","capabilities":["completion"]},{"id":"b","capabilities":["vision"]}]}`)
			return
		}
		w.WriteHeader(404)
	}))
	defer caps.Close()
	if v := DetectVision(context.Background(), caps.URL, "b", ""); v == nil || !*v {
		t.Error("capabilities b")
	}
	if v := DetectVision(context.Background(), caps.URL, "a", ""); v == nil || *v {
		t.Error("capabilities a")
	}
}

// Qwen4's template knows low, high and xhigh only: a refused effort is
// dropped, and the request goes out again at the model's default.
func TestRefusedEffortIsDroppedAndReasoningGoesBack(t *testing.T) {
	srv, got := server(t, func(w http.ResponseWriter, body map[string]any) {
		if body["reasoning_effort"] == "medium" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"reasoning_effort \"medium\" is not supported by the chat template"}}`)
			return
		}
		jsonReply("hi")(w, body)
	})
	b := New(Config{Endpoint: srv.URL, ReasoningEffort: "medium"})
	history := []Message{{Role: User, Content: "x"}, {Role: Assistant, Content: "", Reasoning: "plan", ToolCalls: []ToolCall{{ID: "1", Name: "read_file", Arguments: "{}"}}}, {Role: Tool, Content: "ok", ToolCallID: "1"}}
	for range 2 {
		if c, err := b.Complete(context.Background(), history, Options{}); err != nil || c.Content != "hi" {
			t.Fatal(c, err)
		}
	}
	if len(*got) != 3 || (*got)[1].body["reasoning_effort"] != nil || (*got)[2].body["reasoning_effort"] != nil || (*got)[0].body["enable_thinking"] != nil {
		t.Fatalf("%d requests: %v", len(*got), (*got)[0].body)
	}
	if m := (*got)[2].body["messages"].([]any)[1].(map[string]any); m["reasoning_content"] != "plan" {
		t.Errorf("assistant step sent as %v", m)
	}
}

// A gateway that restarts or is briefly overloaded gets the request again
// instead of ending the agent turn, and a real refusal is not repeated.
func TestTransientFailuresAreRetried(t *testing.T) {
	fastRetries(t)
	calls := 0
	srv, _ := server(t, func(w http.ResponseWriter, body map[string]any) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		jsonReply("hi")(w, body)
	})
	if c, err := New(Config{Endpoint: srv.URL}).Complete(context.Background(), nil, Options{}); err != nil || c.Content != "hi" || calls != 3 {
		t.Fatalf("%v %v after %d calls", c, err, calls)
	}
	refused, _ := server(t, func(w http.ResponseWriter, _ map[string]any) {
		calls++
		w.WriteHeader(http.StatusBadRequest)
	})
	calls = 0
	if _, err := New(Config{Endpoint: refused.URL}).Complete(context.Background(), nil, Options{}); err == nil || calls != 1 {
		t.Fatalf("400 sent %d times", calls)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	if _, err := New(Config{Endpoint: gone.URL}).Complete(context.Background(), nil, Options{}); err == nil || !strings.Contains(err.Error(), "Cannot reach") {
		t.Fatalf("closed server: %v", err)
	}
}

func fastRetries(t *testing.T) {
	saved := RetryDelays
	RetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { RetryDelays = saved })
}

func TestAToolCallPastItsLimitEndsTheStream(t *testing.T) {
	srv, _ := server(t, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"a\\\"\"}}]}}]}\n\n")
		for range 50 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\",\\\"end_line\\\":7845\"}}]}}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	_, err := New(Config{Endpoint: srv.URL}).Complete(context.Background(), nil, Options{
		OnDelta:          func(DeltaKind, string) error { return nil },
		Tools:            []ToolSpec{{Name: "read_file", Parameters: map[string]any{"type": "object"}}},
		MaxCallArguments: 200,
	})
	if !errors.Is(err, ErrCallTooLong) {
		t.Fatal(err)
	}
}

func TestEachToolHasItsOwnArgumentLimit(t *testing.T) {
	// The same 600 characters of arguments for two tools: read_file takes
	// few, create_file many.
	stream := func(name string) func(http.ResponseWriter, map[string]any) {
		return func(w http.ResponseWriter, _ map[string]any) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":%q,\"arguments\":\"{\\\"path\\\":\\\"a\\\"\"}}]}}]}\n\n", name)
			for range 50 {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\",\\\"end_line\\\":7845\"}}]}}]}\n\n")
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
		}
	}
	tools := []ToolSpec{{Name: "read_file", MaxArguments: 200}, {Name: "create_file"}}
	for name, cut := range map[string]bool{"read_file": true, "create_file": false} {
		srv, _ := server(t, stream(name))
		_, err := New(Config{Endpoint: srv.URL}).Complete(context.Background(), nil, Options{
			OnDelta: func(DeltaKind, string) error { return nil }, Tools: tools, MaxCallArguments: 40000,
		})
		var long *CallTooLong
		if errors.As(err, &long) != cut || (cut && (long.Name != name || long.Limit != 200)) {
			t.Fatal(name, err)
		}
	}
}
