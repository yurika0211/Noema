package transport

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"
)

// Android and other native clients send no Origin. Browsers must use the
// actual serving origin or one of the local development hosts.
func browserOrigin(r *http.Request) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 {
		return false
	}
	u, err := url.Parse(values[0])
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(values[0], "# \t,") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) && (u.Scheme == "https" || r.TLS == nil) {
		return true
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "localhost", "10.0.2.2", "::1":
		return true
	}
	return false
}

// Never accept URL credentials for the inspector or product state. Legacy
// clients can still use the two original read/upgrade endpoints.
func bindCredential(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		token, ok := strings.CutPrefix(h, "Bearer ")
		if !ok {
			return ""
		}
		return strings.TrimSpace(token)
	}
	if r.URL.Path != "/v1/ws" && r.URL.Path != "/v1/capabilities" {
		return ""
	}
	if h := strings.TrimSpace(r.Header.Get("X-API-Key")); h != "" {
		return h
	}
	if r.URL.Path == "/v1/ws" {
		for _, name := range websocket.Subprotocols(r) {
			if encoded, ok := strings.CutPrefix(name, "noema.bind."); ok {
				raw, err := base64.RawURLEncoding.DecodeString(encoded)
				if err != nil {
					return ""
				}
				return string(raw)
			}
		}
	}
	return strings.TrimSpace(r.URL.Query().Get("access_token"))
}
