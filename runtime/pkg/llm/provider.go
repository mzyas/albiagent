// Package llm defines a narrow, vendor-neutral LLM interface, rich intermediate
// representation (IR), standardized errors, and retry middleware with zero
// third-party SDK dependencies.
package llm

import (
	"context"
	"iter"
)

// Provider is the unified contract implemented by all vendor LLM adapters.
type Provider interface {
	// Name returns the provider identifier used for logging, routing, and errors.
	Name() string

	// Generate performs a synchronous, non-streaming model invocation.
	Generate(ctx context.Context, req *Request) (*Response, error)

	// Stream performs a streaming model invocation returning a Go 1.23+ iterator.
	Stream(ctx context.Context, req *Request) iter.Seq2[StreamEvent, error]
}
