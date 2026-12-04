package gatewayclient

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const pageLimit = 256 << 10

// A nil option means the probe has insufficient evidence to change that setting.
type PageAdvice struct {
	AutoFixLinks   *bool `json:"auto_fix_links"`
	UseGatewayBase *bool `json:"use_gateway_base"`
	PageFallback   *bool `json:"page_fallback"`
}

type pageEvidence struct {
	links     *bool
	base      string
	hasBase   bool
	hashLinks bool
	hasScript bool
	scripts   []string
	inline    string
}

func limitedBody(r io.Reader, limit int64) ([]byte, bool) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	return b, err == nil && int64(len(b)) <= limit
}

// NativePageLinks shares the discovery result with the interactive page probe.
func NativePageLinks(r io.Reader, target *url.URL, prefix string) bool {
	page := inspectPage(r, target, prefix, prefix)
	return page != nil && page.links != nil && !*page.links
}

func inspectPage(r io.Reader, target *url.URL, prefix, documentPath string) *pageEvidence {
	body, ok := limitedBody(r, pageLimit)
	if !ok {
		return nil
	}
	p := &pageEvidence{}
	base := &url.URL{Path: documentPath}
	var links []html.Attribute
	var modules, classic []string
	var inline strings.Builder
	tokens := html.NewTokenizer(bytes.NewReader(body))
	hasElement := false
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			if tokens.Err() != io.EOF {
				return nil
			}
			break
		}
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		hasElement = true
		tag := tokens.Token()
		var src, scriptType string
		for _, a := range tag.Attr {
			switch a.Key {
			case "src", "href", "action":
				value := strings.TrimSpace(a.Val)
				if tag.Data == "base" && a.Key == "href" && !p.hasBase {
					p.base, p.hasBase = value, true
					if u, err := base.Parse(value); err == nil {
						base = u
					}
				}
				if tag.Data == "a" && strings.HasPrefix(value, "#/") {
					p.hashLinks = true
				}
				if tag.Data == "script" && a.Key == "src" {
					src = value
				}
				links = append(links, html.Attribute{Key: tag.Data + "." + a.Key, Val: value})
			case "type":
				scriptType = strings.ToLower(strings.TrimSpace(a.Val))
			}
		}
		if tag.Data == "script" && (scriptType == "" || scriptType == "module" || scriptType == "text/javascript" || scriptType == "application/javascript") {
			p.hasScript = true
			if src != "" {
				if scriptType == "module" {
					modules = append(modules, src)
				} else {
					classic = append(classic, src)
				}
			} else if tokens.Next() == html.TextToken {
				inline.Write(tokens.Text())
				inline.WriteByte('\n')
			}
		}
	}
	if !hasElement {
		return nil
	}
	p.scripts = append(modules, classic...)
	p.inline = inline.String()
	for _, a := range links {
		if a.Val == "" || strings.HasPrefix(a.Val, "#") || strings.HasPrefix(a.Val, "?") {
			continue
		}
		u, err := url.Parse(a.Val)
		if err != nil {
			continue
		}
		if u.IsAbs() || u.Host != "" {
			if strings.EqualFold(target.Host, u.Host) {
				p.links = new(true)
				break
			}
			continue
		}
		public := base.ResolveReference(u)
		if a.Key == "base.href" {
			public = base
		}
		if public.Host != "" {
			continue
		}
		if !(strings.HasPrefix(public.Path, prefix) || public.Path == strings.TrimSuffix(prefix, "/")) {
			p.links = new(true)
			break
		}
		if strings.HasSuffix(a.Key, ".src") || a.Key == "base.href" || a.Key == "link.href" {
			p.links = new(false)
		}
	}
	return p
}

func sameProbeOrigin(home, u *url.URL) bool {
	return u.User == nil && u.Scheme == home.Scheme && strings.EqualFold(u.Host, home.Host)
}

// Only inspect JavaScript referenced by the page and served within this target.
func entryScript(home, documentURL *url.URL, prefix, base, src string) *url.URL {
	root := strings.TrimSuffix(home.Path, "/") + "/"
	document, err := documentURL.Parse(base)
	if err != nil {
		return nil
	}
	u, err := document.Parse(src)
	if err != nil || !sameProbeOrigin(home, u) {
		return nil
	}
	if strings.Contains(u.Path, "\\") || path.Clean(u.Path) != u.Path {
		return nil
	}
	if strings.HasPrefix(u.Path, prefix) {
		u.Path = root + strings.TrimPrefix(u.Path, prefix)
		u.RawPath = ""
	}
	ext := strings.ToLower(path.Ext(u.Path))
	if !strings.HasPrefix(u.Path, root) || (ext != ".js" && ext != ".mjs") {
		return nil
	}
	return u
}

var (
	historyCall = regexp.MustCompile(`\bhistory\s*:\s*createWebHistory\s*\(\s*\)`)
	hashCall    = regexp.MustCompile(`\bhistory\s*:\s*createWebHashHistory\s*\(|location\.pathname\s*\+\s*location\.search.{0,90}\.includes\(["']#["']\)`)
	// A relative entry script can still fetch API data from the origin root.
	rootRequest = regexp.MustCompile(`(?:\bfetch\s*\(|\baxios\.(?:get|post|put|delete|patch)\s*\(|\bbaseURL\s*:)\s*["'](/[^/"'?#][^"'?#]*)["']`)
	// Some bundled routers also read the route directly from "#/path?query".
	hashPath  = regexp.MustCompile(`\blocation\.hash\.replace\(\s*/\^#/\s*,\s*(?:""|'')\s*\)\.split\(\s*["']\?["']\s*\)\[0\]`)
	readsBase = regexp.MustCompile(`querySelector\(\s*["']base["']\s*\)`)
	// Visit only a declared, read-only landing page. Arbitrary hrefs can be actions.
	landingRoute = regexp.MustCompile(`(?:\bpath|["']path["'])\s*:\s*["']/(login|signin|dashboard|home|overview|welcome)["']`)
)

func probeGET(ctx context.Context, client *http.Client, u *url.URL, prefix, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if prefix != "" {
		req.Header.Set("X-Forwarded-Prefix", strings.TrimSuffix(prefix, "/"))
	}
	return client.Do(req)
}

// Follow only entry-page redirects. Script and subpage probes keep the original
// no-redirect policy, so a login challenge cannot masquerade as a working route.
func entryPageAdvice(ctx context.Context, client *http.Client, home *url.URL, prefix string, response *http.Response) *PageAdvice {
	document := home
	seen := map[string]bool{home.String(): true}
	for {
		switch response.StatusCode {
		case 301, 302, 303, 307, 308:
		default:
			return pageAdvice(ctx, client, home, document, prefix, response)
		}
		if len(seen) >= 4 {
			return nil
		}
		next, err := response.Location()
		if err != nil || !sameProbeOrigin(home, next) {
			return nil
		}
		next.Fragment, next.RawFragment = "", ""
		cleanPath := strings.TrimSuffix(next.Path, "/")
		if !strings.HasPrefix(next.Path, home.Path) || strings.ContainsAny(next.Path, "\\%") ||
			(cleanPath != "" && path.Clean(cleanPath) != cleanPath) || seen[next.String()] {
			return nil
		}
		seen[next.String()] = true
		nextResponse, err := probeGET(ctx, client, next, prefix, "text/html")
		if err != nil {
			return nil
		}
		defer nextResponse.Body.Close()
		document, response = next, nextResponse
	}
}

func pageAdvice(ctx context.Context, client *http.Client, home, document *url.URL, prefix string, response *http.Response) *PageAdvice {
	media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != http.StatusOK || media != "text/html" {
		return nil
	}
	documentPath := prefix + strings.TrimPrefix(document.Path, home.Path)
	p := inspectPage(response.Body, home, prefix, documentPath)
	if p == nil {
		return nil
	}
	advice := &PageAdvice{AutoFixLinks: p.links}
	if !p.hasScript {
		advice.UseGatewayBase, advice.PageFallback = new(false), new(false)
		return advice
	}
	if p.hasBase && p.base == prefix {
		advice.UseGatewayBase = new(false)
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var scripts strings.Builder
	scripts.WriteString(p.inline)
	seen := map[string]bool{}
	for _, src := range p.scripts {
		u := entryScript(home, document, prefix, p.base, src)
		if len(seen) >= 2 || ctx.Err() != nil {
			break
		}
		if u == nil || seen[u.String()] {
			continue
		}
		seen[u.String()] = true
		res, err := probeGET(ctx, client, u, prefix, "application/javascript, text/javascript")
		if err != nil {
			continue
		}
		kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if res.StatusCode == 200 && (kind == "application/javascript" || kind == "text/javascript" || kind == "application/x-javascript") {
			if body, ok := limitedBody(res.Body, 2<<20); ok {
				scripts.WriteByte('\n')
				scripts.Write(body)
			}
		}
		res.Body.Close()
	}
	code := scripts.String()
	if advice.AutoFixLinks == nil || !*advice.AutoFixLinks {
		for _, m := range rootRequest.FindAllStringSubmatch(code, -1) {
			if m[1] != strings.TrimSuffix(prefix, "/") && !strings.HasPrefix(m[1], prefix) {
				advice.AutoFixLinks = new(true)
				break
			}
		}
	}
	child := landingRoute.FindStringSubmatch(code)
	if hashCall.MatchString(code) || (len(child) > 0 && hashPath.MatchString(code)) {
		advice.UseGatewayBase, advice.PageFallback = new(false), new(false)
		return advice
	}
	defaultHistory, usesBase := historyCall.MatchString(code), readsBase.MatchString(code)
	usesHistory := defaultHistory || (strings.Contains(code, "popstate") && strings.Contains(code, "pushState") && (usesBase || len(child) > 0))
	if !usesHistory {
		if p.hashLinks {
			advice.UseGatewayBase, advice.PageFallback = new(false), new(false)
		}
		return advice
	}
	if (!p.hasBase || p.base == "/") && (defaultHistory || usesBase) {
		advice.UseGatewayBase = new(true)
	}
	if len(child) == 0 {
		return advice
	}
	subpage := home.JoinPath(child[1])
	res, err := probeGET(ctx, client, subpage, prefix, "text/html")
	if err != nil {
		return advice
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		advice.PageFallback = new(true)
		return advice
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode == 200 && kind == "text/html" {
		next := inspectPage(res.Body, home, prefix, prefix+child[1])
		if next != nil && (len(p.scripts) > 0 && slices.Equal(p.scripts, next.scripts) || p.inline != "" && p.inline == next.inline) {
			advice.PageFallback = new(false)
		}
	}
	return advice
}
