package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chenpingonline/nginx-web/internal/domain"
	nginxmanager "github.com/chenpingonline/nginx-web/internal/nginx"
)

func TestImmediateCustomToggleKeepsSiblingDraft(t *testing.T) {
	bin := os.Getenv("NGINX_TEST_BIN")
	if bin == "" {
		t.Skip("requires real nginx")
	}
	s := testService(t)
	s.paths.NginxBin = bin
	s.nginx = nginxmanager.New(s.paths)
	defer s.nginx.Stop()
	if err := os.MkdirAll(filepath.Dir(s.paths.MimeTypes), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.MimeTypes, []byte("types {}"), 0640); err != nil {
		t.Fatal(err)
	}
	const raw = "server { listen 19992; # 入口\n server_name example.test; return 200 'on'; }"
	file, err := s.SaveCustomConfig("", domain.CustomConfig{Name: "custom-toggle.conf", Content: raw + "server { listen 19993; return 200 'old'; }\n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply("baseline"); err != nil {
		t.Fatal(err)
	}
	draft := file
	draft.Content = strings.Replace(file.Content, "'old'", "'draft'", 1)
	if _, err := s.SaveCustomConfig(file.Name, draft); err != nil {
		t.Fatal(err)
	}
	toggle := func(enabled bool, block string) {
		t.Helper()
		current := s.State().CustomConfigs[0]
		src := ImportSource{Name: file.Name, Expected: current.Content, Start: 0, End: len(block)}
		if _, err := s.ToggleSourceBlock(src, enabled); err != nil {
			t.Fatal(err)
		}
		state := s.State()
		applied, known := s.appliedState(state)
		if !known || !state.Dirty || strings.Contains(applied.CustomConfigs[0].Content, "draft") || !strings.Contains(state.CustomConfigs[0].Content, "'draft'") {
			t.Fatal("draft or applied neighbour changed")
		}
	}
	toggle(false, raw)
	off := s.State().CustomConfigs[0]
	if off.Content != draft.Content || len(off.DisabledServers) != 1 {
		t.Fatal("disable changed source or lost status")
	}
	active, err := os.ReadFile(filepath.Join(s.paths.NginxConfD, file.Name))
	if err != nil || strings.Contains(string(active), "listen 19992") || !strings.Contains(string(active), "'old'") {
		t.Fatal(string(active), err)
	}
	toggle(true, raw)
	if s.State().CustomConfigs[0].Content != draft.Content {
		t.Fatal("raw source changed")
	}
}
