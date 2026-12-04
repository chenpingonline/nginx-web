package service

import (
	"context"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/chenpingonline/nginx-web/internal/domain"
	"github.com/chenpingonline/nginx-web/internal/gatewayclient"
	"github.com/chenpingonline/nginx-web/internal/platform"
)

// Inspect only declared local web services. Discovery has a shared deadline
// so an offline app cannot hold up the whole gateway page.
func recommendGatewayModes(parent context.Context, entries []platform.AppEntry) {
	var candidates []*platform.AppEntry
	for i := range entries {
		e := &entries[i]
		if e.Existing || e.GatewayURL != "" {
			continue
		}
		e.RecommendedMode = "subpath"
		if e.Target != "" {
			candidates = append(candidates, e)
		}
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	jobs := make(chan *platform.AppEntry)
	var workers sync.WaitGroup
	for range min(6, len(candidates)) {
		workers.Go(func() {
			for e := range jobs {
				if nativeGatewayPage(ctx, e.Target, "/app/nginx-web/proxy/"+e.Path+"/") {
					e.RecommendedMode = "native"
				}
			}
		})
	}
	for _, e := range candidates {
		select {
		case jobs <- e:
		case <-ctx.Done():
			close(jobs)
			workers.Wait()
			return
		}
	}
	close(jobs)
	workers.Wait()
}

func nativeGatewayPage(ctx context.Context, target, prefix string) bool {
	u, err := url.Parse(target)
	if err != nil || u.Hostname() != "127.0.0.1" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Forwarded-Prefix", strings.TrimSuffix(prefix, "/"))
	client := http.Client{
		Transport:     gatewayclient.Transport(domain.GatewayRoute{}),
		Timeout:       1200 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || kind != "text/html" {
		return false
	}
	return gatewayclient.NativePageLinks(resp.Body, u, prefix)
}
