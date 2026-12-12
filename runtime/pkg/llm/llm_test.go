package llm

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"strings"
	"testing"
	"time"
)

type stubProvider struct {
	name      string
	genFn     func(ctx context.Context, req *Request, call int) (*Response, error)
	streamFn  func(ctx context.Context, req *Request, call int) iter.Seq2[StreamEvent, error]
	genCalls  int
	strmCalls int
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Generate(ctx context.Context, req *Request) (*Response, error) {
	s.genCalls++
	return s.genFn(ctx, req, s.genCalls)
}

func (s *stubProvider) Stream(ctx context.Context, req *Request) iter.Seq2[StreamEvent, error] {
	s.strmCalls++
	return s.streamFn(ctx, req, s.strmCalls)
}

func TestClassifyHTTPStatusAndStreamError(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   ErrorKind
	}{
		{http.StatusTooManyRequests, `{"error":"rate limit"}`, ErrRateLimit},
		{http.StatusUnauthorized, `{"error":"bad key"}`, ErrAuth},
		{http.StatusForbidden, `{"error":"denied"}`, ErrAuth},
		{http.StatusServiceUnavailable, `down`, ErrOverloaded},
		{529, `{"error":{"type":"overloaded_error"}}`, ErrOverloaded},
		{http.StatusBadRequest, `{"error":{"code":"context_length_exceeded","message":"too long"}}`, ErrContextLength},
		{http.StatusBadRequest, `{"error":{"message":"prompt is too long: 210k > 200k"}}`, ErrContextLength},
		{http.StatusBadRequest, `{"error":{"message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."}}`, ErrContextLength},
		{http.StatusRequestEntityTooLarge, `{"error":{"message":"prompt is too long"}}`, ErrContextLength},
		{http.StatusUnprocessableEntity, `{"error":"input is too long"}`, ErrContextLength},
		{http.StatusBadRequest, `{"error":{"message":"invalid model"}}`, ErrInvalidReq},
		{http.StatusInternalServerError, `boom`, ErrUnknown},
	}
	for _, tc := range cases {
		if got := ClassifyHTTPStatus(tc.status, tc.body); got != tc.want {
			t.Errorf("ClassifyHTTPStatus(%d, %q) = %q, want %q", tc.status, tc.body, got, tc.want)
		}
	}

	if got := ClassifyStreamError("Overloaded", "overloaded_error"); got != ErrOverloaded {
		t.Fatalf("got %q, want overloaded", got)
	}
	if got := ClassifyStreamError("Your input exceeds the context window", "context_length_exceeded"); got != ErrContextLength {
		t.Fatalf("got %q, want context_length", got)
	}
	if got := ClassifyStreamError("Rate limit reached", ""); got != ErrRateLimit {
		t.Fatalf("got %q, want rate_limit", got)
	}
	if !OverflowMessage("Prompt Is Too Long") || !OverflowMessage("Input Token Count Exceeds The Maximum") {
		t.Fatal("OverflowMessage must normalize case internally")
	}
	if OverflowMessage("unrelated error") {
		t.Fatal("OverflowMessage matched unrelated error")
	}
}

func TestWithRetryGenerate(t *testing.T) {
	var slept []time.Duration
	stub := &stubProvider{
		name: "openai",
		genFn: func(_ context.Context, _ *Request, call int) (*Response, error) {
			if call <= 2 {
				return nil, &Error{
					Provider:   "openai",
					Kind:       ErrRateLimit,
					Status:     429,
					Message:    "slow down",
					RetryAfter: 120 * time.Second,
				}
			}
			return &Response{StopReason: StopEndTurn}, nil
		},
	}
	p := WithRetry(stub, RetryConfig{
		MaxRetries:    3,
		BaseDelay:     100 * time.Millisecond,
		MaxDelay:      5 * time.Second,
		MaxRetryAfter: 15 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	})
	resp, err := p.Generate(context.Background(), &Request{Model: "m"})
	if err != nil || resp.StopReason != StopEndTurn {
		t.Fatalf("unexpected result: resp=%+v err=%v", resp, err)
	}
	if stub.genCalls != 3 || len(slept) != 2 {
		t.Fatalf("expected 3 calls and 2 sleeps, got calls=%d sleeps=%v", stub.genCalls, slept)
	}
	if slept[0] != 15*time.Second || slept[1] != 15*time.Second {
		t.Fatalf("expected RetryAfter clamped to 15s, got %v", slept)
	}

	// Non-retryable error fails immediately without sleep.
	nonRetry := &stubProvider{
		name: "openai",
		genFn: func(_ context.Context, _ *Request, _ int) (*Response, error) {
			return nil, &Error{Provider: "openai", Kind: ErrAuth, Status: 401, Message: "bad key"}
		},
	}
	p2 := WithRetry(nonRetry, RetryConfig{
		MaxRetries: 3,
		Sleep:      func(context.Context, time.Duration) error { t.Fatal("should not sleep"); return nil },
	})
	_, err = p2.Generate(context.Background(), &Request{Model: "m"})
	if kind, ok := KindOf(err); !ok || kind != ErrAuth || nonRetry.genCalls != 1 {
		t.Fatalf("expected 1 call with ErrAuth, got %d err=%v", nonRetry.genCalls, err)
	}
}

func TestWithRetryStream(t *testing.T) {
	t.Run("retries transient error before first event", func(t *testing.T) {
		var slept []time.Duration
		stub := &stubProvider{
			name: "anthropic",
			streamFn: func(_ context.Context, _ *Request, call int) iter.Seq2[StreamEvent, error] {
				return func(yield func(StreamEvent, error) bool) {
					if call == 1 {
						yield(StreamEvent{}, &Error{Provider: "anthropic", Kind: ErrOverloaded, Status: 529, Message: "busy"})
						return
					}
					if !yield(StreamEvent{Type: EventTextDelta, Delta: "ok"}, nil) {
						return
					}
					yield(StreamEvent{Type: EventDone, StopReason: StopEndTurn}, nil)
				}
			},
		}
		p := WithRetry(stub, RetryConfig{
			MaxRetries: 2,
			BaseDelay:  50 * time.Millisecond,
			Sleep: func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			},
		})
		var got strings.Builder
		for ev, err := range p.Stream(context.Background(), &Request{Model: "m"}) {
			if err != nil {
				t.Fatal(err)
			}
			got.WriteString(ev.Delta)
		}
		if got.String() != "ok" || stub.strmCalls != 2 || len(slept) != 1 || slept[0] != 50*time.Millisecond {
			t.Fatalf("got=%q calls=%d slept=%v", got.String(), stub.strmCalls, slept)
		}
	})

	t.Run("never retries after yielding an event", func(t *testing.T) {
		stub := &stubProvider{
			name: "openai",
			streamFn: func(_ context.Context, _ *Request, _ int) iter.Seq2[StreamEvent, error] {
				return func(yield func(StreamEvent, error) bool) {
					if !yield(StreamEvent{Type: EventTextDelta, Delta: "partial"}, nil) {
						return
					}
					yield(StreamEvent{}, &Error{Provider: "openai", Kind: ErrRateLimit, Status: 429, Message: "mid-stream"})
				}
			},
		}
		p := WithRetry(stub, RetryConfig{
			MaxRetries: 3,
			Sleep:      func(context.Context, time.Duration) error { t.Fatal("must not retry after partial output"); return nil },
		})
		var seenErr error
		for _, err := range p.Stream(context.Background(), &Request{Model: "m"}) {
			if err != nil {
				seenErr = err
			}
		}
		if seenErr == nil || stub.strmCalls != 1 {
			t.Fatalf("expected 1 attempt with error, got calls=%d err=%v", stub.strmCalls, seenErr)
		}
	})

	t.Run("stops cleanly on early break and ctx cancel", func(t *testing.T) {
		cleanedUp := false
		stub := &stubProvider{
			name: "gemini",
			streamFn: func(_ context.Context, _ *Request, _ int) iter.Seq2[StreamEvent, error] {
				return func(yield func(StreamEvent, error) bool) {
					defer func() { cleanedUp = true }()
					if !yield(StreamEvent{Type: EventTextDelta, Delta: "a"}, nil) {
						return
					}
					yield(StreamEvent{Type: EventTextDelta, Delta: "b"}, nil)
				}
			},
		}
		p := WithRetry(stub, DefaultRetryConfig())
		for ev, err := range p.Stream(context.Background(), &Request{Model: "m"}) {
			if err != nil {
				t.Fatal(err)
			}
			if ev.Delta == "a" {
				break
			}
		}
		if !cleanedUp || stub.strmCalls != 1 {
			t.Fatalf("expected cleanup on early break, cleanedUp=%v calls=%d", cleanedUp, stub.strmCalls)
		}

		ctx, cancel := context.WithCancel(context.Background())
		retryCancel := &stubProvider{
			name: "openai",
			streamFn: func(_ context.Context, _ *Request, _ int) iter.Seq2[StreamEvent, error] {
				return func(yield func(StreamEvent, error) bool) {
					yield(StreamEvent{}, &Error{Provider: "openai", Kind: ErrRateLimit, Status: 429, Message: "429"})
				}
			},
		}
		pCancel := WithRetry(retryCancel, RetryConfig{
			MaxRetries: 3,
			BaseDelay:  time.Second,
			Sleep: func(ctx context.Context, _ time.Duration) error {
				cancel()
				return ctx.Err()
			},
		})
		var lastErr error
		for _, err := range pCancel.Stream(ctx, &Request{Model: "m"}) {
			lastErr = err
		}
		if !errors.Is(lastErr, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", lastErr)
		}
	})
}
