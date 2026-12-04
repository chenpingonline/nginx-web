package httpapi

import (
	"compress/gzip"
	"encoding/json"
	"github.com/chenpingonline/nginx-web/internal/domain"
	"github.com/chenpingonline/nginx-web/internal/service"
	webassets "github.com/chenpingonline/nginx-web/web"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGatewayCompatibilityHTMLAndScriptRewrite(t *testing.T) {
	prefix := "/app/nginx-web/proxy/router"
	html, err := rewriteGatewayHTML(`<html><head><script type="module" src="/static/js/index.js"></script><link href="//cdn.example/style.css" rel="stylesheet"></head><body><a href="/login">Login</a></body></html>`, prefix, domain.GatewayRoute{Target: "http://router.test", Compatibility: "subpath"})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`src="` + prefix + `/__gateway_compat.js"`, `src="` + prefix + `/static/js/index.js"`, `href="` + prefix + `/login"`, `href="//cdn.example/style.css"`} {
		if !strings.Contains(html, expected) {
			t.Fatalf("missing %s in %s", expected, html)
		}
	}
	if strings.Index(html, "__gateway_compat.js") > strings.Index(html, "/static/js/index.js") {
		t.Fatal("bootstrap runs after application script")
	}
	source := "/* __vite__mapDeps vite:preloadError */const router=make(routes.map(e=>wrap({element:render({children:e.element})})).concat(extra));const preload=function(e){return\"/\"+e};fetch(\"/Action/call\");window.location.href=\"/\";const routes2=[{path:\"/login\"}];"
	response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/javascript"}, "Etag": []string{"old"}}, Body: io.NopCloser(strings.NewReader(source))}
	if err := rewriteGatewayResponse(response, prefix, domain.GatewayRoute{Target: "http://router.test", Compatibility: "subpath"}); err != nil {
		t.Fatal(err)
	}
	rewritten, _ := io.ReadAll(response.Body)
	for _, expected := range []string{`make(routes.map(e=>wrap({element:render({children:e.element})})).concat(extra))`, `return"/"+e`, `fetch("/Action/call")`, `window.location.href="` + prefix + `/"`, `path:"/login"`} {
		if !strings.Contains(string(rewritten), expected) {
			t.Fatalf("missing %s in %s", expected, rewritten)
		}
	}
	if response.ContentLength != int64(len(rewritten)) || response.Header.Get("ETag") != "" || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("stale transformed response metadata")
	}
}

func TestGatewayCompatibilityRewriterHandlesCompressedCSSAndLeavesJSON(t *testing.T) {
	var body strings.Builder
	compressed := gzip.NewWriter(&body)
	compressed.Write([]byte(`a{background:url(/static/images/bg.png)}`))
	compressed.Close()
	response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/css"}, "Content-Encoding": []string{"gzip"}}, Body: io.NopCloser(strings.NewReader(body.String()))}
	if err := rewriteGatewayResponse(response, "/gateway/test", domain.GatewayRoute{Target: "http://router.test", Compatibility: "subpath"}); err != nil {
		t.Fatal(err)
	}
	actual, _ := io.ReadAll(response.Body)
	if string(actual) != `a{background:url(/gateway/test/static/images/bg.png)}` || response.Header.Get("Content-Encoding") != "" {
		t.Fatalf("bad CSS rewrite: %s", actual)
	}
	original := `{"message":"/Action/call"}`
	response = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(original))}
	if err := rewriteGatewayResponse(response, "/gateway/test", domain.GatewayRoute{Target: "http://router.test", Compatibility: "subpath"}); err != nil {
		t.Fatal(err)
	}
	actual, _ = io.ReadAll(response.Body)
	if string(actual) != original {
		t.Fatal("rewrote API data")
	}
}

func TestGatewayCompatibilityGzipOnlyStaticFiles(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-javascript")
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		defer compressed.Close()
		compressed.Write([]byte(`fetch("/Action/call")`))
	}))
	defer upstream.Close()
	_, svc, paths := gatewayTestAPI(t, upstream.URL)
	state := svc.State()
	state.GatewayRoutes[0].Compatibility = "subpath"
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(paths.StateFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.AppliedState(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(paths)
	if err != nil {
		t.Fatal(err)
	}
	api := New(svc, webassets.Assets)
	response := gatewayRequest(api, "GET", gatewayPrefix+"/proxy/music/static/js/app.js", "")
	if response.Code != 200 || response.Body.String() != `fetch("/Action/call")` || response.Header().Get("Content-Encoding") != "" {
		t.Fatalf("gzip-only resource failed: %d %s", response.Code, response.Body.String())
	}
}

func TestGatewayCompatibilityResourcesAcrossDeviceLayouts(t *testing.T) {
	prefix, target := "/app/nginx-web/proxy/camera", "https://192.168.1.50:8443/admin"
	for _, tc := range []struct{ in, want string }{
		{"/web/ui.js", prefix + "/web/ui.js"},
		{"/cgi-bin/status?x=1#video", prefix + "/cgi-bin/status?x=1#video"},
		{"https://192.168.1.50:8443/admin/api/status", prefix + "/api/status"},
		{"//192.168.1.50:8443/admin/icons/a.svg", prefix + "/icons/a.svg"},
		{"https://cdn.example/web/ui.js", "https://cdn.example/web/ui.js"},
		{"//cdn.example/web/ui.js", "//cdn.example/web/ui.js"},
		{"#/network", "#/network"}, {"?view=1", "?view=1"},
		{"../img/a.png", "../img/a.png"}, {"data:image/png;base64,AA", "data:image/png;base64,AA"},
		{prefix + "/web/ui.js", prefix + "/web/ui.js"},
		{"/api/a%2Fb", prefix + "/api/a%2Fb"},
	} {
		if got := gatewayResourceURL(tc.in, prefix, target); got != tc.want {
			t.Errorf("%s: got %s want %s", tc.in, got, tc.want)
		}
	}
	source := `<head><base href="/admin/"><meta http-equiv="refresh" content="1;url=/signin"><style>.x{background:url('/images/a.png')} @import "/themes/dark.css";</style><script type="application/json">{"url":"/static/data"}</script></head><body><img srcset="/images/a.png 1x, /images/b.png 2x"><form action="/cgi/login"><button formaction="/cgi/logout">out</button></form><script>fetch('/api/login');window.location.href='/start';</script><a href="#/network">Network</a></body>`
	got, err := rewriteGatewayHTML(source, prefix, domain.GatewayRoute{Target: target, Compatibility: "subpath"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`href="` + prefix + `/"`, `content="1;url=` + prefix + `/signin"`, `url('` + prefix + `/images/a.png')`, `@import "` + prefix + `/themes/dark.css"`, `/images/b.png 2x`, `action="` + prefix + `/cgi/login"`, `formaction="` + prefix + `/cgi/logout"`, `{"url":"/static/data"}`, `fetch('/api/login')`, `window.location.href='` + prefix + `/start'`, `href="#/network"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
}

func TestGatewayCompatibilityDoesNotRewriteBusinessStrings(t *testing.T) {
	prefix := "/app/nginx-web/proxy/router"
	source := `const message='location.href="/static/help"';/* location.href="/comments" */
// location.href="/comments"
const routes=[{path:"/login"}],external="https://cdn.example/static/a.js",payload={url:"/Action/call"};
window.location.href="/signin";import("/assets/page.js");export {page} from "/modules/page.js";`
	got := rewriteGatewayJS(source, prefix, "http://router.test")
	for _, want := range []string{`message='location.href="/static/help"'`, `/* location.href="/comments" */`, `// location.href="/comments"`, `path:"/login"`, `https://cdn.example/static/a.js`, `url:"/Action/call"`, `window.location.href="` + prefix + `/signin"`, `import("` + prefix + `/assets/page.js")`, `from "` + prefix + `/modules/page.js"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
}

func TestGatewayCompatibilityLegacyDeviceCharset(t *testing.T) {
	source := `<html><head><meta charset="gbk"><meta http-equiv="Content-Type" content="text/html; charset=gbk"></head><body>摄像头管理<img src="/images/logo.png"></body></html>`
	encoded, _, err := transform.String(simplifiedchinese.GBK.NewEncoder(), source)
	if err != nil {
		t.Fatal(err)
	}
	response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/html; charset=gbk"}}, Body: io.NopCloser(strings.NewReader(encoded))}
	if err := rewriteGatewayResponse(response, "/proxy/camera", domain.GatewayRoute{Target: "http://camera.test", Compatibility: "subpath"}); err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(response.Body)
	if !strings.Contains(string(data), "摄像头管理") || strings.Contains(string(data), "gbk") || response.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("invalid converted page: %s", data)
	}
}

func TestGatewayOptionalPageBase(t *testing.T) {
	const prefix = "/app/nginx-web/proxy/one"
	for _, tc := range []struct{ name, input, href string }{
		{"missing", "", prefix + "/"},
		{"target only", `<base target="_blank">`, prefix + "/"},
		{"existing", `<base href="/admin/ui/">`, prefix + "/ui/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `<head><meta http-equiv="Content-Security-Policy" content="base-uri 'self'"><script src="/app.js"></script>` + tc.input + `</head>`
			for _, mode := range []string{"", "subpath"} {
				result, err := rewriteGatewayHTML(source, prefix, domain.GatewayRoute{Target: "https://example.test/admin", UseGatewayBase: true, Compatibility: mode})
				if err != nil {
					t.Fatal(err)
				}
				i := strings.Index(result, "<base")
				if strings.Count(result, "<base") != 1 || !strings.Contains(result, `href="`+tc.href+`"`) || i < strings.Index(result, "Content-Security-Policy") || i > strings.Index(result, "app.js") {
					t.Fatalf("incorrect base or ordering: %s", result)
				}
				if strings.Contains(result, "__gateway_compat.js") != (mode == "subpath") {
					t.Fatalf("independent link setting lost: %s", result)
				}
			}
		})
	}
}

func TestGatewayPageFallback(t *testing.T) {
	const root = "/upstream/"
	var homeHits atomic.Int32
	var rootFails atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == root {
			homeHits.Add(1)
			if r.URL.RawQuery != "" || r.Header.Get("If-None-Match") != "" {
				t.Error("fallback sent deep-link query or validator")
			}
			if r.Header.Get("X-Forwarded-Prefix") != gatewayPrefix+"/proxy/music" {
				t.Error("missing gateway prefix")
			}
			if rootFails.Load() {
				http.Error(w, "home down", 503)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, "<title>Homepage</title>")
			return
		}
		if strings.HasSuffix(r.URL.Path, "data") {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(404)
		io.WriteString(w, "upstream 404")
	}))
	defer upstream.Close()
	api, svc, _ := gatewayTestAPI(t, upstream.URL+"/upstream")
	route, _ := svc.GatewayRoute("music")
	run := func(method, suffix, accept, mode, dest string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, gatewayPrefix+"/proxy/music/"+suffix, nil)
		r.Header.Set("X-Trim-Isadmin", "true")
		r.Header.Set("Accept", accept)
		r.Header.Set("Sec-Fetch-Mode", mode)
		r.Header.Set("Sec-Fetch-Dest", dest)
		r.Header.Set("If-None-Match", `"deep"`)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w
	}
	if w := run("GET", "view", "text/html", "navigate", "document"); w.Code != 404 || homeHits.Load() != 0 {
		t.Fatal("unconfigured service used fallback")
	}
	route.PageFallback = true
	if _, err := svc.SaveGatewayRoute(route.ID, route); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, suffix, accept, mode, dest string }{
		{"GET", "view/board?sort=1", "text/html", "navigate", "document"},
		{"GET", "login", "text/html", "", ""},
		{"GET", "view/", "text/html", "navigate", "iframe"},
	} {
		w := run(tc.method, tc.suffix, tc.accept, tc.mode, tc.dest)
		if w.Code != 200 || w.Body.String() != "<title>Homepage</title>" || w.Header().Get("Location") != "" {
			t.Fatalf("did not serve homepage in place: %d %s", w.Code, w.Body.String())
		}
	}
	hits := homeHits.Load()
	for _, tc := range []struct{ method, suffix, accept, mode, dest string }{
		{"GET", "api/missing", "text/html", "navigate", "document"},
		{"GET", "assets/noext", "text/html", "navigate", "document"},
		{"GET", "missing.css", "text/html", "navigate", "document"},
		{"GET", "data", "text/html", "navigate", "document"},
		{"GET", "resource", "text/html", "cors", "empty"},
		{"GET", "resource", "text/html", "", "script"},
		{"GET", "resource", "application/json", "", ""},
		{"GET", "resource", "text/html;q=0", "", ""},
		{"HEAD", "view", "text/html", "navigate", "document"},
		{"POST", "view", "text/html", "navigate", "document"},
	} {
		w := run(tc.method, tc.suffix, tc.accept, tc.mode, tc.dest)
		if w.Code != 404 || homeHits.Load() != hits {
			t.Fatalf("unexpected fallback for %+v: %d", tc, w.Code)
		}
	}
	rootFails.Store(true)
	w := run("GET", "view", "text/html", "navigate", "document")
	if w.Code != 404 || w.Body.String() != "upstream 404" || homeHits.Load() != hits+1 {
		t.Fatal("failed retry hid the original 404")
	}
}

func TestGatewayHTMLReturnedForAssets(t *testing.T) {
	const content = "<!doctype html><html><head></head><body>Upstream fallback</body></html>"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/missing.css" {
			w.WriteHeader(http.StatusNotFound)
		}
		io.WriteString(w, content)
	}))
	defer upstream.Close()
	api, svc, _ := gatewayTestAPI(t, upstream.URL)
	route, _ := svc.GatewayRoute("music")
	route.Compatibility, route.UseGatewayBase = "subpath", true
	if _, err := svc.SaveGatewayRoute(route.ID, route); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, dest, accept string
		status             int
		asset              bool
	}{
		{"/custom/index.js", "script", "*/*", 200, true},
		{"/custom/index.css", "style", "text/css,*/*;q=0.1", 200, true},
		{"/module.mjs", "", "*/*", 200, true},
		{"/missing.css", "", "text/css", 404, true},
		{"/login", "document", "text/html", 200, false},
		{"/preview.js", "", "text/html", 200, false},
	} {
		r := httptest.NewRequest("GET", gatewayPrefix+"/proxy/music"+tc.path, nil)
		r.Header.Set("X-Trim-Isadmin", "true")
		r.Header.Set("Accept", tc.accept)
		r.Header.Set("Sec-Fetch-Dest", tc.dest)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: status %d", tc.path, w.Code)
		}
		if tc.asset {
			if w.Body.String() != content || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("%s: served HTML as executable content", tc.path)
			}
		} else if !strings.Contains(w.Body.String(), "__gateway_compat.js") {
			t.Fatalf("%s: document not adapted", tc.path)
		}
	}
}
