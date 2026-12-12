package jsonrpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"
)

func pair(t *testing.T, framing func(io.Reader, io.Writer) Framing, serverHandler Handler) (*Conn, *Conn) {
	t.Helper()
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	client := New(framing(ar, aw), nil)
	server := New(framing(br, bw), serverHandler)
	server.CancelMethod = "$/cancelRequest"
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); aw.Close(); bw.Close() })
	go client.Run(ctx)
	go server.Run(ctx)
	return client, server
}

func TestCallsReturnResultsAndErrorsInBothFramings(t *testing.T) {
	for name, framing := range map[string]func(io.Reader, io.Writer) Framing{"lines": Lines, "headers": Headers} {
		t.Run(name, func(t *testing.T) {
			client, _ := pair(t, framing, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if method == "add" {
					var p [2]int
					json.Unmarshal(params, &p)
					return p[0] + p[1], nil
				}
				return nil, &Error{Code: MethodNotFound, Message: "no " + method}
			})
			var sum int
			if err := client.Call(context.Background(), "add", [2]int{2, 3}, &sum); err != nil || sum != 5 {
				t.Fatalf("%d %v", sum, err)
			}
			var rpcErr *Error
			if err := client.Call(context.Background(), "nope", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != MethodNotFound {
				t.Fatal(err)
			}
		})
	}
}

func TestCancelNotificationEndsTheHandlersContext(t *testing.T) {
	started := make(chan struct{})
	client, _ := pair(t, Headers, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	done := make(chan error, 1)
	go func() { done <- client.Call(context.Background(), "slow", nil, nil) }()
	<-started
	client.Notify("$/cancelRequest", map[string]any{"id": 1})
	select {
	case err := <-done:
		var rpcErr *Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != RequestCancelled {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("not cancelled")
	}
}

func TestCallsFailWhenTheStreamEnds(t *testing.T) {
	r, w := io.Pipe()
	c := New(Lines(r, io.Discard), nil)
	go c.Run(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Call(context.Background(), "x", nil, nil) }()
	time.Sleep(20 * time.Millisecond)
	w.Close()
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
