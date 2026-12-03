package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chenpingonline/nginx-web/internal/domain"
)

func TestDashboardSeparatesDraftFromAppliedRules(t *testing.T) {
	s := testService(t)
	rule, err := s.CreateRule(domain.ProxyRule{Name: "Demo", Enabled: true, ListenPort: 19080, Domains: []string{"example.test"}, UpstreamScheme: "http", UpstreamHost: "127.0.0.1", UpstreamPort: 8080})
	if err != nil {
		t.Fatal(err)
	}
	applied := s.State()
	applied.Dirty = false
	now := time.Now().UTC()
	applied.LastAppliedAt = &now
	s.store.Update(func(state *State) error { state.LastAppliedAt = &now; return nil })
	data, _ := json.Marshal(applied)
	os.WriteFile(s.paths.AppliedState(), data, 0o600)
	d := s.Dashboard(60, "")
	if d.AppliedCount != 1 || d.Rules[0].ConfigState != "applied" {
		t.Fatalf("applied baseline incorrect: %+v", d.Rules)
	}
	if d.Rules[0].ListenAddress != "0.0.0.0:19080" || d.Rules[0].Entry != "example.test:19080" {
		t.Fatalf("HTTP listener must be independent from its domain entry: %+v", d.Rules[0])
	}
	s.store.Update(func(state *State) error { state.Rules[0].Enabled = false; state.Dirty = true; return nil })
	d = s.Dashboard(60, "")
	if d.AppliedCount != 1 || d.Rules[0].ConfigState != "pending" {
		t.Fatal("draft disabled treated as already stopped")
	}
	s.store.Update(func(state *State) error { state.Rules = nil; return nil })
	d = s.Dashboard(60, "")
	if len(d.Rules) != 1 || d.Rules[0].ID != rule.ID || d.Rules[0].ConfigState != "pending_delete" || d.Rules[0].ListenAddress != "0.0.0.0:19080" {
		t.Fatal("still forwarding deleted draft omitted")
	}
}

func TestOverviewReportsRecoverableAppliedConfiguration(t *testing.T) {
	s := testService(t)
	if s.Overview().AppliedKnown {
		t.Fatal("fresh state must not claim that a discard target exists")
	}

	now := time.Now().UTC()
	if err := s.store.Update(func(state *State) error {
		state.LastAppliedAt = &now
		state.Dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	applied := s.State()
	applied.Dirty = false
	data, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.AppliedState(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.Overview().AppliedKnown {
		t.Fatal("matching applied state must be reported as a safe discard target")
	}
}

func TestDashboardStreamListenersPreserveAddressesForPendingDeletes(t *testing.T) {
	s := testService(t)
	if err := s.store.Update(func(state *State) error {
		state.StreamRules = []domain.StreamRule{
			{ID: "111111111111", Name: "IPv6", Protocol: "tcp", Enabled: true, ListenAddress: "2001:db8::1", ListenPort: 9443, UpstreamHost: "127.0.0.1", UpstreamPort: 8080},
			{ID: "222222222222", Name: "IPv4", Protocol: "udp", Enabled: true, ListenAddress: "127.0.0.1", ListenPort: 5353, UpstreamHost: "127.0.0.1", UpstreamPort: 8080},
			{ID: "333333333333", Name: "Wildcard", Protocol: "tcp", Enabled: true, ListenAddress: "*", ListenPort: 9000, UpstreamHost: "127.0.0.1", UpstreamPort: 8080},
		}
		now := time.Now().UTC()
		state.LastAppliedAt = &now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(s.State())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.AppliedState(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"111111111111": "[2001:db8::1]:9443", "222222222222": "127.0.0.1:5353", "333333333333": "0.0.0.0:9000"}
	for _, phase := range []string{"applied", "pending_delete"} {
		if phase == "pending_delete" {
			if err := s.store.Update(func(state *State) error { state.StreamRules = nil; return nil }); err != nil {
				t.Fatal(err)
			}
		}
		d := s.Dashboard(60, "")
		if len(d.Rules) != len(want) {
			t.Fatalf("%s stream rules missing: %+v", phase, d.Rules)
		}
		for _, rule := range d.Rules {
			if rule.ListenAddress != want[rule.ID] || rule.ConfigState != phase {
				t.Fatalf("%s listener incorrect: %+v", phase, rule)
			}
			if rule.ID == "111111111111" && rule.Entry != "2001:db8::1:9443" {
				t.Fatalf("existing entry changed: %+v", rule)
			}
			encoded, err := json.Marshal(rule)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(encoded, &payload); err != nil || payload["listen_address"] != want[rule.ID] {
				t.Fatalf("listener API field missing or incorrect: %s (%v)", encoded, err)
			}
		}
	}
}

func TestDashboardTreatsLegacyNullStreamListsAsUnchanged(t *testing.T) {
	s := testService(t)
	_, err := s.CreateStreamRule(domain.StreamRule{Name: "Legacy TCP", Enabled: true, Protocol: "tcp", ListenPort: 19081, UpstreamHost: "127.0.0.1", UpstreamPort: 8080})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.store.Update(func(state *State) error { state.LastAppliedAt = &now; return nil }); err != nil {
		t.Fatal(err)
	}
	applied := s.State()
	applied.StreamRules[0].TrustedProxies = nil
	applied.StreamRules[0].Allow = nil
	applied.StreamRules[0].Deny = nil
	applied.StreamRules[0].SNIRoutes = nil
	encoded, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.AppliedState(), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.Dashboard(60, "").Rules[0].ConfigState; got != "applied" {
		t.Fatalf("empty-list normalization must not create a pending change: %s", got)
	}
	if err := s.store.Update(func(state *State) error { state.StreamRules[0].UpstreamPort = 8081; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := s.Dashboard(60, "").Rules[0].ConfigState; got != "pending" {
		t.Fatalf("actual target changes must still be pending: %s", got)
	}
}

func TestCertificateAlertsIncludeAppliedAndStreamReferences(t *testing.T) {
	now := time.Now()
	state := State{Certificates: []domain.CertificateMeta{
		{ID: "used", Name: "在用", NotBefore: now.Add(-time.Hour), NotAfter: now.Add(6 * 24 * time.Hour)},
		{ID: "unused", Name: "未用", NotAfter: now.Add(-time.Hour)},
		{ID: "future", Name: "尚未生效", NotBefore: now.Add(time.Hour), NotAfter: now.Add(365 * 24 * time.Hour)},
	}}
	applied := State{Rules: []domain.ProxyRule{{ID: "rule", Name: "旧配置", Enabled: true, TLS: true, CertificateID: "used"}}}
	state.StreamRules = []domain.StreamRule{{Name: "TLS 转发", Enabled: true, TLSMode: "terminate", CertificateID: "future"}}
	alerts := certificateAlerts(state, applied, now)
	if len(alerts) != 2 || alerts[0].Name != "在用" || alerts[1].Severity != "danger" {
		t.Fatalf("bad alerts: %+v", alerts)
	}
}

func TestDashboardKeepsLastApplyFailure(t *testing.T) {
	s := testService(t)
	if _, err := s.Apply("missing binary"); err == nil {
		t.Fatal("expected missing Nginx binary failure")
	}
	if s.Overview().LastApplyError == "" {
		t.Fatal("application failure missing from dashboard")
	}
}

func TestDashboardHTTPListenFamilies(t *testing.T) {
	for kind, want := range map[string]string{"": "0.0.0.0:9560", "ipv6": "[::]:9560", "dual": "0.0.0.0:9560, [::]:9560"} {
		if got := dashboardHTTPListenAddress(kind, 9560); got != want {
			t.Fatalf("%s: %s", kind, got)
		}
	}
}

func TestDashboardURLsPreserveSchemesAndIPv6(t *testing.T) {
	r := domain.ProxyRule{TLS: true, ListenPort: 9560, Domains: []string{"music.example.com", "2001:db8::1"}, UpstreamScheme: "http", UpstreamHost: "192.168.1.88", UpstreamPort: 4533}
	urls := dashboardEntryURLs(r)
	if len(urls) != 2 || urls[0] != "https://music.example.com:9560" || urls[1] != "https://[2001:db8::1]:9560" {
		t.Fatal(urls)
	}
	if got := dashboardTargetURL(r); got != "http://192.168.1.88:4533" {
		t.Fatal(got)
	}
	r.RootLocation = domain.LocationSettings{BackendType: "proxy", UpstreamScheme: "https", UpstreamHost: "::1", UpstreamPort: 8443}
	if got := dashboardTargetURL(r); got != "https://[::1]:8443" {
		t.Fatal(got)
	}
	r.RootLocation.UpstreamPoolID = "pool"
	if got := dashboardTargetURL(r); got != "" {
		t.Fatal("pool is not a direct URL", got)
	}
}

func TestDashboardListsCustomServersAndScopesTheirRequests(t *testing.T) {
	s := testService(t)
	httpFile := domain.CustomConfig{Name: "custom-http.conf", Content: `upstream api {server 127.0.0.1:8080;}
server {listen 19080; listen [::]:19080; server_name first.test; location / {proxy_pass http://api;} }
server {listen 19080; server_name second.test; return 204;}`}
	streamFile := domain.CustomConfig{Name: "dns.stream", Content: fmt.Sprintf("server {listen 127.0.0.1:19053 udp;\naccess_log %s fnproxy_stream_metrics_copied;\nproxy_pass 127.0.0.1:53;}", s.paths.StreamMetricsLog())}
	if err := os.WriteFile(filepath.Join(s.paths.NginxConfD, streamFile.Name), []byte(streamFile.Content), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.store.Update(func(st *State) error {
		st.CustomConfigs = []domain.CustomConfig{httpFile, streamFile}
		st.LastAppliedAt = &now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	applied := s.State()
	writeMigrationJSON(t, s.paths.AppliedState(), applied)
	s.setAppliedRuntime(applied)
	d := s.Dashboard(60, "")
	if len(d.Rules) != 3 || d.AppliedCount != 3 {
		t.Fatalf("custom dashboard rows: %+v", d.Rules)
	}
	rows := map[string]DashboardRule{}
	for _, r := range d.Rules {
		if r.ConfigState != "applied" {
			t.Fatalf("rule not applied: %+v", r)
		}
		if r.Name != r.SourceFile {
			t.Fatalf("custom rule name %q differs from source %q", r.Name, r.SourceFile)
		}
		if len(r.EntryURLs) > 0 {
			rows[r.EntryURLs[0]] = r
		} else {
			rows[r.SourceFile] = r
		}
	}
	first := rows["http://first.test:19080"]
	if first.Target != "api" || len(first.EntryURLs) != 1 || first.EntryURLs[0] != "http://first.test:19080" || rows[streamFile.Name].Protocol != "UDP" {
		t.Fatal(rows)
	}
	// A copied form rule ID and the default ID must both resolve to the Nginx-selected server.
	var log strings.Builder
	for _, r := range []struct {
		server, rule string
		status       int
	}{{"first.test", "copied", 404}, {"second.test", "default", 204}} {
		fmt.Fprintf(&log, `{"time":%f,"server":%q,"rule":%q,"listener":"http :19080","address":"127.0.0.1","status":%d}`+"\n", float64(now.UnixMilli()+1)/1000, r.server, r.rule, r.status)
	}
	if err := os.WriteFile(s.paths.MetricsLog(), []byte(log.String()), 0600); err != nil {
		t.Fatal(err)
	}
	s.metrics.Collect(now.Add(time.Second), nil, true)
	result := s.Dashboard(60, first.ID).Metrics
	if result.Counts.Requests != 1 || result.Counts.ClientErrors == nil || *result.Counts.ClientErrors != 1 || len(result.Analysis.Recent) != 1 || result.Analysis.Recent[0].Rule != first.ID {
		t.Fatalf("custom scope: %+v", result)
	}
	modified := httpFile
	modified.Content = "server {listen 19080; server_name new.test; return 200;}\n" + httpFile.Content
	if _, err := s.SaveCustomConfig(httpFile.Name, modified); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCustomConfig(streamFile.Name); err != nil {
		t.Fatal(err)
	}
	d = s.Dashboard(60, "")
	snapshot, err := s.Config()
	if err != nil || !slices.Contains(snapshot.CustomFiles, streamFile.Name) {
		t.Fatalf("missing applied source after draft deletion: %v, %v", snapshot.CustomFiles, err)
	}
	if !slices.Equal(d.StreamMetrics.LoggingRules, []string{rows[streamFile.Name].ID}) {
		t.Fatalf("custom stream log attributed to wrong rule: %v", d.StreamMetrics.LoggingRules)
	}
	if len(d.Rules) != 4 {
		t.Fatal(d.Rules)
	}
	for _, r := range d.Rules {
		if r.Name == streamFile.Name {
			if r.ConfigState != "pending_delete" {
				t.Fatal(r)
			}
			continue
		}
		if r.ConfigState != "pending" || (r.Name == "first.test" && (r.ID != first.ID || r.Counts == nil || r.Counts.Requests != 1)) {
			t.Fatal(r)
		}
	}
}
