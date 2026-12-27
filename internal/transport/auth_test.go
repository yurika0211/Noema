package transport

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/yurika0211/Noema/internal/eventlog"
	"github.com/yurika0211/Noema/internal/protocol"
)

func TestBrowserOrigin(t *testing.T) {
	for origin, ok := range map[string]bool{
		"http://localhost:8123": true, "https://[::1]:8100": true, "http://10.0.2.2": true,
		"http://lan.test:8787": true, "https://localhost.evil.invalid": false, "http://127.0.0.11": false,
		"http://localhost@other.invalid": false, "http://localhost/": false, "null": false, "": false, "http://10.0.2.2?test": false,
	} {
		r := httptest.NewRequest("GET", "http://lan.test:8787/v1/ws", nil)
		r.Header.Set("Origin", origin)
		if browserOrigin(r) != ok {
			t.Error(origin)
		}
		r.Header.Add("Origin", "http://localhost")
		if browserOrigin(r) {
			t.Error("duplicate origin")
		}
	}
}

func TestWebSocketSubprotocolBind(t *testing.T) {
	const key = "合成 key/+"
	s := &Server{APIKey: key, Engine: &stubEngine{sessionID: "web"}, Log: eventlog.New()}
	ts := httptest.NewServer(s.withAuth(s.routes()))
	defer ts.Close()
	d := websocket.Dialer{Subprotocols: []string{protocol.Version, "noema.bind." + base64.RawURLEncoding.EncodeToString([]byte(key))}}
	c, resp, err := d.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/v1/ws", http.Header{"Origin": {ts.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Subprotocol() != protocol.Version || strings.Contains(resp.Header.Get("Sec-WebSocket-Protocol"), "bind") || readEnv(t, c).Type != protocol.TypeHello {
		t.Fatal("bind handshake")
	}
}

func TestPrivateAPIBearerOnly(t *testing.T) {
	srv := &Server{APIKey: "secret"}
	handler := srv.withAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, path := range []string{"/v1/activity/", "/v1/inspector/records", "/v1/decisions/"} {
		for auth, want := range map[string]int{"": 401, "secret": 401, "Bearer nope": 401, "Bearer secret": 204} {
			r := httptest.NewRequest("GET", path+"?access_token=secret", nil)
			r.Header.Set("Authorization", auth)
			r.Header.Set("X-API-Key", "secret")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s: %d want %d", path, w.Code, want)
			}
		}
	}
}
