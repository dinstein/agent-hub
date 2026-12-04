package mcp

import "strings"

// AuthParam reads the first named auth parameter in a WWW-Authenticate value.
func AuthParam(h, name string) (value string) {
	scanAuthFields(h, func(key, val string, parameter bool) bool {
		if parameter && strings.EqualFold(key, name) {
			value = val
			return false
		}
		return true
	})
	return value
}

// InsufficientBearerScope recognizes an RFC 6750 scope rejection, and only
// takes scopes from the same Bearer challenge. A rejection with no usable
// scope still does not warrant refreshing the same grant.
func InsufficientBearerScope(headers []string) ([]string, bool) {
	for _, header := range headers {
		var bearer bool
		var code, scopes string
		scanAuthFields(header, func(key, value string, parameter bool) bool {
			if !parameter {
				if bearer && code == "insufficient_scope" {
					return false
				}
				bearer = strings.EqualFold(key, "Bearer")
				code, scopes = "", ""
			} else if bearer {
				switch strings.ToLower(key) {
				case "error":
					code = value
				case "scope":
					scopes = value
				}
			}
			return true
		})
		if bearer && code == "insufficient_scope" {
			return OAuthScopes(scopes), true
		}
	}
	return nil, false
}

// OAuthScopes parses a space-separated scope set. RFC 6749 section 3.3
// excludes quotes, backslashes and non-printable bytes from scope tokens.
func OAuthScopes(raw string) []string {
	scopes := strings.Fields(raw)
	for _, scope := range scopes {
		for _, c := range scope {
			if c < '!' || c > '~' || c == '"' || c == '\\' {
				return nil
			}
		}
	}
	return scopes
}

// scanAuthFields reads schemes and their token or quoted parameters.
// Commas inside quoted values cannot split a challenge.
func scanAuthFields(h string, visit func(key, value string, parameter bool) bool) {
	i := 0
	for i < len(h) {
		// Skip separators and whitespace.
		for i < len(h) && (h[i] == ',' || h[i] == ' ' || h[i] == '\t') {
			i++
		}
		start := i
		for i < len(h) && h[i] != '=' && h[i] != ',' && h[i] != ' ' && h[i] != '\t' {
			i++
		}
		key := h[start:i]
		// Skip optional whitespace before '='.
		j := i
		for j < len(h) && (h[j] == ' ' || h[j] == '\t') {
			j++
		}
		if j >= len(h) || h[j] != '=' {
			// A bare token: an auth-scheme name ("Bearer") or a param with
			// no value. Move on.
			i = j
			if key != "" && !visit(key, "", false) {
				return
			}
			continue
		}
		i = j + 1
		for i < len(h) && (h[i] == ' ' || h[i] == '\t') {
			i++
		}
		var val string
		if i < len(h) && h[i] == '"' {
			i++
			var b strings.Builder
			for i < len(h) && h[i] != '"' {
				if h[i] == '\\' && i+1 < len(h) {
					i++
				}
				b.WriteByte(h[i])
				i++
			}
			if i < len(h) {
				i++ // closing quote
			}
			val = b.String()
		} else {
			s := i
			for i < len(h) && h[i] != ',' && h[i] != ' ' && h[i] != '\t' {
				i++
			}
			val = h[s:i]
		}
		if !visit(key, strings.TrimSpace(val), true) {
			return
		}
	}
}
