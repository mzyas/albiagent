package vault

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

const maskToken = "••••"

var (
	allowedQueryRe   = regexp.MustCompile(`^(api-version|version)$`)
	safeQueryValueRe = regexp.MustCompile(`^[0-9A-Za-z._-]{1,32}$`)
	credentialWords  = regexp.MustCompile(`accesskey|apikey|authentication|authorization|bearer|cookie|credential|passw|privatekey|secret|signature`)
	credentialParts  = map[string]struct{}{
		"auth":  {},
		"authn": {},
		"authz": {},
		"jwt":   {},
		"key":   {},
		"pwd":   {},
		"sig":   {},
	}
)

// ParseBaseURL validates a provider base URL with the vault's rules.
func ParseBaseURL(raw string, label string, api ...types.WireAPI) (*url.URL, error) {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return nil, NewError(ErrInvalid, fmt.Sprintf("%s is not a valid URL.", label))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" {
		return nil, NewError(ErrInvalid, fmt.Sprintf("%s is not a valid URL.", label))
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, NewError(ErrInvalid, fmt.Sprintf("%s must start with http:// or https://.", label))
	}
	if u.User != nil {
		return nil, NewError(ErrInvalid, fmt.Sprintf("%s must not embed credentials; put keys in the vault.", label))
	}
	if strings.Contains(raw, "#") {
		return nil, NewError(ErrInvalid, fmt.Sprintf("%s must not have a fragment (#…).", label))
	}
	var wireAPI types.WireAPI
	if len(api) > 0 {
		wireAPI = api[0]
	}
	if wireAPI == types.WireAPIAnthropicMessages && strings.Contains(raw, "?") {
		return nil, NewError(
			ErrInvalid,
			fmt.Sprintf("%s must not have a query string for an %s provider: the request path would end up inside it.", label, types.WireAPIAnthropicMessages),
		)
	}
	for _, pair := range parseQueryPairs(u.RawQuery) {
		if !isAllowedQueryParam(pair.name, pair.value) {
			return nil, NewError(
				ErrInvalid,
				fmt.Sprintf("%s may only contain a version query parameter (api-version or version); store credentials as the provider's API key in the vault.", label),
			)
		}
	}
	return u, nil
}

// PlaintextCredentialsAdvice says what to do about credentials that would go over plain http:// to another
// machine. PlaintextCredentialsProblem and the provider's client, which refuses such a request, both end with it.
const PlaintextCredentialsAdvice = "Use an https:// address, or localhost for a server on this machine. To send them in the clear anyway, " +
	`set "allowPlaintextCredentials": true in this provider's compat in providers.json.`

// PlaintextToAnotherMachine reports whether a request to u goes over plain http:// to a host that is not this
// machine, where credentials must not go. This machine is localhost or a literal loopback IP, the rule openai-go
// v4 applies to its own requests; a name that merely resolves to one does not count.
func PlaintextToAnotherMachine(u *url.URL) bool {
	return strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname())
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// PlaintextCredentialsProblem says why a provider with this base URL, auth and compat cannot work, or "" when it
// can: its client refuses every request that carries the key over plain http:// to another machine, so it cannot
// work with a key or without one. ProblemWith checks saved providers with it, the model-list probe unsaved values.
func PlaintextCredentialsProblem(u *url.URL, auth types.ProviderAuthMode, compat ProviderCompat) string {
	if auth == types.AuthModeNone || !PlaintextToAnotherMachine(u) || compat.AllowsPlaintextCredentials() {
		return ""
	}
	return "The base URL is plain http:// to another machine, and the API key is sent only over https://. " + PlaintextCredentialsAdvice
}

// IsCredentialHeader reports whether a header name looks like it carries a credential.
func IsCredentialHeader(name string) bool {
	lower := strings.ToLower(name)
	if credentialWords.MatchString(lower) {
		return true
	}
	for _, part := range strings.FieldsFunc(lower, func(r rune) bool {
		return r == '-' || r == '_' || r == '.'
	}) {
		if _, ok := credentialParts[part]; ok || strings.HasSuffix(part, "token") {
			return true
		}
	}
	return false
}

// MaskBaseURL masks non-version query parameters, embedded userinfo, and fragments for display.
func MaskBaseURL(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return maskToken
	}
	pairs := parseQueryPairs(u.RawQuery)
	hasUserInfo := u.User != nil
	hasHash := strings.Contains(value, "#")
	allAllowed := true
	for _, p := range pairs {
		if !isAllowedQueryParam(p.name, p.value) {
			allAllowed = false
			break
		}
	}
	if allAllowed && !hasUserInfo && !hasHash {
		return value
	}
	maskedPairs := make([]string, 0, len(pairs))
	for _, p := range pairs {
		val := maskToken
		if isAllowedQueryParam(p.name, p.value) {
			val = url.QueryEscape(p.value)
		}
		maskedPairs = append(maskedPairs, url.QueryEscape(p.name)+"="+val)
	}
	userInfo := ""
	if hasUserInfo {
		userInfo = maskToken + "@"
	}
	queryStr := ""
	if len(maskedPairs) > 0 {
		queryStr = "?" + strings.Join(maskedPairs, "&")
	}
	hashStr := ""
	if hasHash {
		hashStr = "#" + maskToken
	}
	return fmt.Sprintf("%s://%s%s%s%s%s", strings.ToLower(u.Scheme), userInfo, u.Host, u.EscapedPath(), queryStr, hashStr)
}

// MaskAPIKey returns a masked hint for display (first 3 and last 4 runes when >= 16 runes), or nil when empty.
func MaskAPIKey(key string) *string {
	if key == "" {
		return nil
	}
	runes := []rune(key)
	var hint string
	if len(runes) < 16 {
		hint = maskToken
	} else {
		hint = string(runes[:3]) + maskToken + string(runes[len(runes)-4:])
	}
	return &hint
}

// RedactError scrubs occurrences of secret (when length >= 8) from an error's message.
func RedactError(err error, secret string) error {
	if err == nil || len([]rune(secret)) < 8 {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, secret) {
		return err
	}
	hint := MaskAPIKey(secret)
	replacement := maskToken
	if hint != nil {
		replacement = *hint
	}
	return &redactedError{msg: strings.ReplaceAll(msg, secret, replacement), cause: err}
}

// redactedError is an error whose message has had a secret scrubbed out. It answers errors.Is as the error it
// replaces does, so a caller can still tell what kind of failure it was, but it does not expose that error:
// walking down to it would lead back to the text that held the secret.
type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Is(target error) bool { return errors.Is(e.cause, target) }

type queryPair struct {
	name  string
	value string
}

func parseQueryPairs(rawQuery string) []queryPair {
	if rawQuery == "" {
		return nil
	}
	parts := strings.Split(rawQuery, "&")
	out := make([]queryPair, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		nameRaw, valRaw, hasEq := strings.Cut(part, "=")
		name, err1 := url.QueryUnescape(nameRaw)
		if err1 != nil {
			name = nameRaw
		}
		val := ""
		if hasEq {
			var err2 error
			val, err2 = url.QueryUnescape(valRaw)
			if err2 != nil {
				val = valRaw
			}
		}
		out = append(out, queryPair{name: name, value: val})
	}
	return out
}

func isAllowedQueryParam(name, value string) bool {
	return allowedQueryRe.MatchString(strings.ToLower(name)) && safeQueryValueRe.MatchString(value)
}
