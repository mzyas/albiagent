package provider

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const maxRedirects = 10

// DefaultHTTPClient is what the adapters, and the MCP HTTP transport, use unless given another
// client. It follows redirects only within the origin of the first request: these requests carry
// keys in headers, and conversations in bodies, that another host was never meant to see. Go itself
// drops only Authorization and Cookie, and only on a change of host name.
var DefaultHTTPClient = &http.Client{CheckRedirect: checkRedirect}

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
