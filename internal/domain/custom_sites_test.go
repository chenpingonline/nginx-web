package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestMigrateParkedCustomSites(t *testing.T) {
	const header = "# 注释\r\nupstream p { server 127.0.0.1:8080; }\n"
	const a = "server {\r\n listen 9000; # { }\r\n return 200 '\" #| }';\r\n}"
	const b = "server { listen 9001; return 200 ${host}; }"
	const c = "server { listen 9002; }"
	park := func(raw string) string {
		return legacySiteStart + strings.ReplaceAll(raw, "\n", "\n#|") + legacySiteEnd
	}
	broken := legacySiteStart + "server {\n# missing prefix\n#|}" + legacySiteEnd
	quoted := "map $host $v { default 'x\n" + park(c) + "'; }\n"
	st := State{SchemaVersion: 5, CustomConfigs: []CustomConfig{{Name: "custom-test.conf", Content: header + park(a) + b + park(c) + quoted + broken}}}
	if !UpgradeCustomSiteState(&st) || UpgradeCustomSiteState(&st) {
		t.Fatal("migration must be one-time")
	}
	f := st.CustomConfigs[0]
	want := header + a + b + c + quoted + broken
	if f.Content != want || !slices.Equal(f.DisabledServers, []int{0, 2}) {
		t.Fatalf("migration: %+v", f)
	}
	effective, err := f.RuntimeContent()
	if err != nil || !strings.Contains(effective, header) || strings.Contains(effective, "listen 9000") || !strings.Contains(effective, b) || !strings.HasSuffix(effective, quoted+broken) || strings.Count(effective, "\n") != strings.Count(want, "\n") {
		t.Fatal(effective, err)
	}
	for _, raw := range []string{c, a} {
		start := strings.Index(f.Content, raw)
		if err := f.SetSiteEnabled(start, start+len(raw), true); err != nil {
			t.Fatal(err)
		}
	}
	if active, err := f.RuntimeContent(); active != want || err != nil || f.Content != want {
		t.Fatal(active, err)
	}
}

func TestReconcileDisabledSitesAfterEdits(t *testing.T) {
	const a = "server { listen 9000; server_name a; return 200 'a'; }"
	const b = "server { listen 9001; server_name b; return 200 'b'; }"
	const c = "server { listen 9002; }"
	f := CustomConfig{Name: "custom-test.conf", Content: a + b, DisabledServers: []int{1}}
	for _, tc := range []struct {
		text     string
		disabled []int
	}{
		{c + a + b, []int{2}}, {b + a, []int{0}}, {a + strings.Replace(b, "9001", "9009", 1), []int{1}},
		{strings.Replace(b, "200", "204", 1) + a, []int{0}}, {a, nil}, {a + b + "\n# 说明", []int{1}},
	} {
		got, err := f.EditedSites(tc.text)
		if err != nil || !slices.Equal(got, tc.disabled) {
			t.Fatal(tc, got, err)
		}
	}
	if _, err := f.EditedSites(c + c); err == nil {
		t.Fatal("ambiguous replacement accepted")
	}
	if err := f.SetSiteEnabled(1, len(a), false); err == nil {
		t.Fatal("partial range accepted")
	}
	for _, idx := range [][]int{{-1}, {2}, {1, 1}, {1, 0}} {
		f.DisabledServers = idx
		if _, err := f.RuntimeContent(); err == nil {
			t.Fatal(idx)
		}
	}
	f.Content = a + a
	f.DisabledServers = []int{1}
	if _, err := f.EditedSites(a); err == nil {
		t.Fatal("ambiguous duplicate deletion accepted")
	}
	got, err := f.SitesAfterRemoval(0, len(a))
	if err != nil || !slices.Equal(got, []int{0}) {
		t.Fatal(got, err)
	}
	got, err = f.SitesAfterRemoval(len(a), 2*len(a))
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}
