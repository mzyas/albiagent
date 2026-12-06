package provider

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
)

const (
	maxRedirects = 10
	agentName    = "albiagent"
)

// DefaultHTTPClient is what the adapters, and the MCP HTTP transport, use unless given another
// client. It follows redirects only within the origin of the first request: these requests carry
// keys in headers, and conversations in bodies, that another host was never meant to see. Go itself
// drops only Authorization and Cookie, and only on a change of host name. It also names this agent
// in the User-Agent of every request (see UserAgent), so a vendor can tell Albiagent from any other
// Go program.
var DefaultHTTPClient = &http.Client{
	CheckRedirect: checkRedirect,
	Transport:     userAgentTransport{base: http.DefaultTransport},
}

// agentVersion is what the binary was built as; empty until SetAgentVersion is called.
var agentVersion atomic.Value

// SetAgentVersion tells the HTTP client which version to name in its User-Agent. A command line sets it
// once at start, from the version stamped into the build.
func SetAgentVersion(version string) {
	agentVersion.Store(strings.TrimSpace(version))
}

// UserAgent is the User-Agent sent by DefaultHTTPClient: the agent's name and version, "dev" for a
// build that was not stamped with one.
func UserAgent() string {
	version, _ := agentVersion.Load().(string)
	if version == "" {
		version = "dev"
	}
	return agentName + "/" + version
}

// userAgentTransport names this agent on each request that did not name itself. A request that sets
// User-Agent, even to nothing, keeps what it set.
type userAgentTransport struct {
	base http.RoundTripper
}

func (t userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, named := req.Header["User-Agent"]; !named {
		// A RoundTripper must not change the request it is given.
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", UserAgent())
	}
	return t.base.RoundTrip(req)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("stopped after too many redirects")
	}
	if !sameOrigin(via[0].URL, req.URL) {
		return errors.New("refused a redirect to another origin; set the URL to the final address")
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		switch {
		case u.Port() != "":
			return u.Port()
		case strings.EqualFold(u.Scheme, "https"):
			return "443"
		default:
			return "80"
		}
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}
