package llm

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"iter"
	"time"
)

const (
	defaultBaseDelay     = 500 * time.Millisecond
	defaultMaxDelay      = 30 * time.Second
	defaultMaxRetryAfter = 60 * time.Second
)

// RetryConfig controls exponential-backoff retries in WithRetry.
type RetryConfig struct {
	MaxRetries    int
	BaseDelay     time.Duration
	MaxDelay      time.Duration
	MaxRetryAfter time.Duration
	Jitter        float64
	Sleep         func(ctx context.Context, d time.Duration) error
}

// DefaultRetryConfig returns production defaults for retrying transient rate limits
// and overloaded responses.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxRetries:    3,
		BaseDelay:     defaultBaseDelay,
		MaxDelay:      defaultMaxDelay,
		MaxRetryAfter: defaultMaxRetryAfter,
		Jitter:        0.2,
	}
}

type retryProvider struct {
	inner Provider
	cfg   RetryConfig
}

// WithRetry wraps p to automatically retry ErrRateLimit and ErrOverloaded failures
// using exponential backoff, jitter, and optional Retry-After delays. For Stream,
// retries only occur before the first StreamEvent is yielded to the caller.
func WithRetry(p Provider, cfg RetryConfig) Provider {
	if p == nil || cfg.MaxRetries <= 0 {
		return p
	}
	return &retryProvider{inner: p, cfg: cfg}
}

func (r *retryProvider) Name() string {
	return r.inner.Name()
}

func (r *retryProvider) Generate(ctx context.Context, req *Request) (*Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := r.inner.Generate(ctx, req)
		if err == nil {
			return resp, nil
		}
		if attempt >= r.cfg.MaxRetries || ctx.Err() != nil || !IsRetryable(err) {
			return nil, err
		}
		if sleepErr := r.sleep(ctx, r.computeDelay(attempt, err)); sleepErr != nil {
			return nil, sleepErr
		}
	}
}

func (r *retryProvider) Stream(ctx context.Context, req *Request) iter.Seq2[StreamEvent, error] {
	return func(yield func(StreamEvent, error) bool) {
		for attempt := 0; ; attempt++ {
			emitted := false
			var retryErr error
			for ev, err := range r.inner.Stream(ctx, req) {
				if err != nil {
					if !emitted && attempt < r.cfg.MaxRetries && ctx.Err() == nil && IsRetryable(err) {
						retryErr = err
						break
					}
					yield(StreamEvent{}, err)
					return
				}
				emitted = true
				if !yield(ev, nil) {
					return
				}
			}
			if retryErr == nil {
				return
			}
			if sleepErr := r.sleep(ctx, r.computeDelay(attempt, retryErr)); sleepErr != nil {
				yield(StreamEvent{}, sleepErr)
				return
			}
		}
	}
}

func (r *retryProvider) sleep(ctx context.Context, d time.Duration) error {
	if r.cfg.Sleep != nil {
		return r.cfg.Sleep(ctx, d)
	}
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *retryProvider) computeDelay(attempt int, err error) time.Duration {
	base := r.cfg.BaseDelay
	if base <= 0 {
		base = defaultBaseDelay
	}
	maxDelay := r.cfg.MaxDelay
	if maxDelay <= 0 {
		maxDelay = defaultMaxDelay
	}
	maxRA := r.cfg.MaxRetryAfter
	if maxRA <= 0 {
		maxRA = defaultMaxRetryAfter
	}

	delay := base
	for range min(max(attempt, 0), 30) {
		if delay > maxDelay/2 {
			delay = maxDelay
			break
		}
		delay *= 2
	}
	if delay > maxDelay {
		delay = maxDelay
	}
	if r.cfg.Jitter > 0 {
		j := min(r.cfg.Jitter, 1.0)
		factor := 1.0 + (cryptoRandFloat64()*2.0-1.0)*j
		delay = min(max(time.Duration(float64(delay)*factor), 0), maxDelay)
	}
	if llmErr, ok := errors.AsType[*Error](err); ok && llmErr.RetryAfter > 0 {
		ra := min(llmErr.RetryAfter, maxRA)
		if ra > delay {
			delay = ra
		}
	}
	return delay
}

func cryptoRandFloat64() float64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0.5
	}
	v := binary.LittleEndian.Uint64(buf[:])
	return float64(v>>11) / (1 << 53)
}
