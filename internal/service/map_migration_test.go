package service

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/chenpingonline/nginx-web/internal/domain"
)

func TestImportMapsPreservesMixedSourceAndReportsEachFailure(t *testing.T) {
	s := testService(t)
	m := "map $http_upgrade $connection { default upgrade; \"\" close; }"
	geo := "geo $origin { default 0; }"
	conflict := "map $host $ORIGIN { default 1; }"
	advanced := "map $host $special { include extra.conf; }"
	comment := "map $host $notes { # keep this\n default ok; }"
	block := "server { listen 19123; return 200 $connection; }"
	before := "# 前置说明\r\n"
	rest := " # 尾注\r\n" + strings.Join([]string{geo, conflict, advanced, comment, block}, "\r\n") + "\r\n"
	file := domain.CustomConfig{Name: "custom-test.conf", Content: before + m + rest, DisabledServers: []int{0}}
	preview, err := s.ImportCustomFile(file, false)
	if err != nil || len(s.State().CustomConfigs) != 0 || len(s.State().Settings.Routing.Maps) != 0 {
		t.Fatal(preview, err)
	}
	result, err := s.ImportCustomFile(file, true)
	if err != nil || !reflect.DeepEqual(preview, result) || !slices.Equal(result.Moved, []string{"$connection"}) || len(result.Warnings) != 3 {
		t.Fatal(result, err)
	}
	state := s.State()
	if len(state.CustomConfigs) != 1 || state.CustomConfigs[0].Content != before+rest || !slices.Equal(state.CustomConfigs[0].DisabledServers, []int{0}) {
		t.Fatal(state.CustomConfigs)
	}
	row := state.Settings.Routing.Maps[0]
	if row.Default != "upgrade" || !slices.Equal(row.Entries, []domain.KeyValue{{Key: "", Value: "close"}}) {
		t.Fatal(row)
	}
	if _, err := s.ImportCustomFile(file, true); err == nil || len(s.State().Settings.Routing.Maps) != 1 {
		t.Fatal("duplicate source file", err)
	}
}

func TestExistingMapMigrationRequiresMatchingRevisionAndRechecksConflicts(t *testing.T) {
	s := testService(t)
	raw := "map $host $route { default primary; }"
	file, err := s.SaveCustomConfig("", domain.CustomConfig{Name: "custom-old.conf", Content: "# 中文\n" + raw + "\n"})
	if err != nil {
		t.Fatal(err)
	}
	sel := MapSelection{Expected: file.Content, Start: strings.Index(file.Content, "map ")}
	if _, err = s.MigrateCustomMap(file.Name, sel); err != nil || len(s.State().Settings.Routing.Maps) != 0 {
		t.Fatal(err)
	}
	other := domain.CustomConfig{Name: "custom-other.conf", Content: "map $host $ROUTE { default other; }"}
	if _, err = s.SaveCustomConfig("", other); err != nil {
		t.Fatal(err)
	}
	sel.Confirm = true
	if _, err = s.MigrateCustomMap(file.Name, sel); err == nil || len(s.State().Settings.Routing.Maps) != 0 || s.State().CustomConfigs[0].Content != file.Content {
		t.Fatal("conflict at confirmation", err)
	}
	if err = s.DeleteCustomConfig(other.Name); err != nil {
		t.Fatal(err)
	}
	stale := sel
	stale.Expected += " "
	if _, err = s.MigrateCustomMap(file.Name, stale); err == nil {
		t.Fatal("stale revision")
	}
	if _, err = s.MigrateCustomMap(file.Name, sel); err != nil {
		t.Fatal(err)
	}
	if s.State().CustomConfigs[0].Content != "# 中文\n\n" || len(s.State().Settings.Routing.Maps) != 1 {
		t.Fatal(s.State().CustomConfigs)
	}
	if _, err = s.MigrateCustomMap(file.Name, sel); err == nil {
		t.Fatal("stale retry")
	}
	for _, tc := range []struct {
		content string
		moved   bool
	}{
		{raw, true}, {"map $host $route { default other; }", false},
		{"map $host $route { default first; } map $host $ROUTE { default second; }", false},
	} {
		result, err := s.ImportCustomFile(domain.CustomConfig{Name: other.Name, Content: tc.content}, true)
		if err != nil || result.NoFile != tc.moved || (len(result.Moved) == 1) != tc.moved || len(s.State().Settings.Routing.Maps) != 1 {
			t.Fatal(result, err)
		}
		if !tc.moved {
			if len(result.Warnings) == 0 || strings.TrimSpace(result.Content) != tc.content {
				t.Fatal(result)
			}
			if err := s.DeleteCustomConfig(other.Name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestMapImportLeavesStreamAndMalformedSource(t *testing.T) {
	s := testService(t)
	for _, file := range []domain.CustomConfig{{Name: "custom-a.stream", Content: "map $host $route { default x; }\n"},
		{Name: "custom-a.conf", Content: "map $host $route { default x; }\nserver {\n"}} {
		r, err := s.ImportCustomFile(file, true)
		if err != nil || len(r.Moved) != 0 || r.Content != file.Content || len(s.State().Settings.Routing.Maps) != 0 {
			t.Fatal(r, err)
		}
		if strings.HasSuffix(file.Name, ".conf") && len(r.Warnings) == 0 {
			t.Fatal("missing parse warning")
		}
	}
}
