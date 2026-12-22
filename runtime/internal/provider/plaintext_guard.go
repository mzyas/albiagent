package provider

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/vault"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

// ErrPlaintextCredentials is behind every refusal of plaintextCredentialGuard. errors.Is finds it through
// vault.RedactError, which keeps Is and nothing else.
var ErrPlaintextCredentials = errors.New("credentials refused over plaintext HTTP to another machine")

// providerHTTPClient is the client a provider sends with: c (DefaultHTTPClient when nil) behind
// plaintextCredentialGuard, unless allow (the provider's compat.allowPlaintextCredentials). Every provider
// request goes out through one of these, so none can skip the guard.
func providerHTTPClient(c *http.Client, providerID string, allow bool) *http.Client {
	if c == nil {
		c = DefaultHTTPClient
	}
	if allow {
		return c
	}
	cp := *c
	base := cp.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	cp.Transport = &plaintextCredentialGuard{provider: providerID, base: base}
	return &cp
}

// plaintextCredentialGuard refuses, without sending it, a request that would carry credentials over plain
// http:// to another machine: what openai-go v4 does for its own requests, for every request a provider makes.
// It is the innermost layer of a provider's client, after every layer that puts a header on, so it sees what
// goes out: the adapter's key, the headers bridgeTransport adds, the per-call URL, and each redirect hop
// (net/http calls the transport again for every hop).
type plaintextCredentialGuard struct {
	provider string
	base     http.RoundTripper
}

func (g *plaintextCredentialGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	if exposesCredentials(req) {
		if req.Body != nil {
			_ = req.Body.Close() // a RoundTripper closes the body, even when it fails
		}
		return nil, &llm.Error{
			Provider: g.provider,
			Kind:     llm.ErrInvalidReq,
			Message: fmt.Sprintf("Credentials are sent only over https://, and http://%s is plain HTTP to another machine. "+
				"Use an https:// address, or localhost for a server on this machine. To send them in the clear anyway, "+
				`set "allowPlaintextCredentials": true in this provider's compat in providers.json.`, req.URL.Host),
			Err: ErrPlaintextCredentials,
		}
	}
	return g.base.RoundTrip(req)
}

// exposesCredentials reports whether req carries credentials over plain http:// to a host that is not this
// machine: a header the vault takes for one (the same rule that keeps them out of providers.json), or the key
// query parameter Google accepts.
func exposesCredentials(req *http.Request) bool {
	if !strings.EqualFold(req.URL.Scheme, "http") || isLoopbackHost(req.URL.Hostname()) {
		return false
	}
	for name, values := range req.Header {
		if vault.IsCredentialHeader(name) && slices.ContainsFunc(values, func(v string) bool { return v != "" }) {
			return true
		}
	}
	return req.URL.Query().Get("key") != ""
}

// isLoopbackHost reports whether host is this machine by the rule openai-go v4 applies to plaintext
// credentials: localhost, or a literal loopback IP. A name that merely resolves to one does not count.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// unwrapPlaintextRefusal returns the guard's refusal on its own when err is one, as the bridge shows a
// provider's error (its message alone), without the *url.Error that client.Do puts around it, which repeats the
// URL, query and all. Any other error comes back as it is.
func unwrapPlaintextRefusal(err error) error {
	if refusal, ok := errors.AsType[*llm.Error](err); ok && errors.Is(refusal, ErrPlaintextCredentials) {
		return &bridgedProviderError{cause: refusal}
	}
	return err
}
