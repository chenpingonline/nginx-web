package gatewayclient

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/chenpingonline/nginx-web/internal/domain"
)

func adviceJSON(a *PageAdvice) string { b, _ := json.Marshal(a); return string(b) }

func TestPageAdviceForDeclaredHistoryRoutes(t *testing.T) {
	const prefix = "/app/nginx-web/proxy/demo"
	const entry = "<script type=module src='/app/nginx-web/proxy/demo/main.js'></script>"
	for _, tc := range []struct {
		name     string
		status   int
		page     string
		fallback *bool
	}{
		{"missing child", 404, "", new(true)},
		{"same entry", 200, entry, new(false)},
		{"different page", 200, "<script src='other.js'></script>", nil},
		{"requires login", 401, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("X-Forwarded-Prefix") != prefix {
					t.Errorf("unexpected request %s with prefix %q", r.Method, r.Header.Get("X-Forwarded-Prefix"))
				}
				w.Header().Set("Content-Type", "text/html")
				switch r.URL.Path {
				case "/service/":
					io.WriteString(w, entry)
				case "/service/main.js":
					w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
					io.WriteString(w, `const router={history:createWebHistory(),routes:[{"path":"/login"}]};fetch("/api/session")`)
				case "/service/login":
					if r.Header.Get("Accept") != "text/html" {
						t.Error("not a page navigation")
					}
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.page)
				default:
					t.Errorf("unexpected URL %q", r.URL)
				}
			}))
			defer server.Close()
			result := Probe(t.Context(), domain.GatewayRoute{Target: server.URL + "/service", Path: "demo"})
			want := &PageAdvice{AutoFixLinks: new(true), UseGatewayBase: new(true), PageFallback: tc.fallback}
			if result.Code != "connected" || !reflect.DeepEqual(result.Advice, want) {
				t.Errorf("advice = %s", adviceJSON(result.Advice))
			}
		})
	}
}

func TestProbePartialEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, kind, page string
		advice           *PageAdvice
	}{
		{"static relative links", "text/html", "<img src='img/logo.png'>", &PageAdvice{new(false), new(false), new(false)}},
		{"hash router", "text/html", `<script>const r={history:createWebHashHistory()}</script><img src="/logo.png">`, &PageAdvice{new(true), new(false), new(false)}},
		{"unknown router", "text/html", `<script>loadApp()</script><img src="/logo.png">`, &PageAdvice{AutoFixLinks: new(true)}},
		{"native base", "text/html", `<base href="/app/nginx-web/proxy/demo/"><script>loadApp()</script>`, &PageAdvice{AutoFixLinks: new(false), UseGatewayBase: new(false)}},
		{"JSON response", "application/json", "{}", nil},
		{"empty HTML", "text/html", "", nil},
		{"oversized HTML", "text/html", "<html>" + strings.Repeat("x", pageLimit), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					t.Errorf("unexpected request for %s", r.URL)
				}
				w.Header().Set("Content-Type", tc.kind)
				io.WriteString(w, tc.page)
			}))
			defer server.Close()
			result := Probe(t.Context(), domain.GatewayRoute{Target: server.URL, Path: "demo"})
			if result.HTTPStatus != 200 || !reflect.DeepEqual(result.Advice, tc.advice) {
				t.Errorf("advice = %s", adviceJSON(result.Advice))
			}
		})
	}
}

func TestEntryScriptStaysWithinTarget(t *testing.T) {
	home, _ := url.Parse("http://example.test/service/")
	for _, src := range []string{"https://example.test/service/app.js", "//other.test/service/app.js", "../admin.js", "%2e%2e/admin.js", "sub%5cadmin.js", "http://name@example.test/service/app.js", "app.png"} {
		if u := entryScript(home, home, "/app/nginx-web/proxy/demo/", "", src); u != nil {
			t.Errorf("%s resolved to %s", src, u)
		}
	}
}

func TestProbeFollowsLoginRedirectWithinService(t *testing.T) {
	const prefix = "/app/nginx-web/proxy/panel"
	var requests []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RequestURI())
		if r.Method != http.MethodGet || r.Header.Get("X-Forwarded-Prefix") != prefix || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected diagnostic request")
		}
		switch r.URL.Path {
		case "/device/":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "example"})
			http.Redirect(w, r, "ui/login?lang=zh", 302)
		case "/device/ui/login":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<link rel="stylesheet" href="/static/main.css"><script type="module" src="app.js"></script>`)
		case "/device/ui/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			io.WriteString(w, `const routes=[{path:"/login"}];const page=window.location.hash.replace(/^#/,"").split("?")[0]`)
		default:
			t.Errorf("unexpected path %s", r.URL)
		}
	}))
	defer server.Close()
	route := domain.GatewayRoute{Path: "panel", Target: server.URL + "/device", TLSFingerprint: Fingerprint(server.Certificate()), TLSTrustTarget: domain.GatewayTrustTarget(server.URL + "/device")}
	got := Probe(t.Context(), route)
	want := &PageAdvice{new(true), new(false), new(false)}
	if got.Code != "connected" || got.HTTPStatus != 302 || !reflect.DeepEqual(got.Advice, want) || !reflect.DeepEqual(requests, []string{"/device/", "/device/ui/login?lang=zh", "/device/ui/app.js"}) {
		t.Fatalf("got %s status %d advice %s requests %v", got.Code, got.HTTPStatus, adviceJSON(got.Advice), requests)
	}
}

func TestAdviceStopsAtRedirectBoundary(t *testing.T) {
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("left configured origin") }))
	defer outside.Close()
	for _, tc := range []struct {
		name, to string
		requests int
	}{
		{"external", outside.URL, 1}, {"outside service", "/elsewhere", 1},
		{"encoded traversal", "/svc/%2e%2e/other", 1}, {"same page with fragment", "#/login", 1},
		{"redirect limit", "next/", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count++; http.Redirect(w, r, tc.to, 307) }))
			defer server.Close()
			got := Probe(t.Context(), domain.GatewayRoute{Target: server.URL + "/svc", Path: "panel"})
			if got.Code != "connected" || got.Advice != nil || count != tc.requests {
				t.Fatalf("code %s advice %s requests %d", got.Code, adviceJSON(got.Advice), count)
			}
		})
	}
}
