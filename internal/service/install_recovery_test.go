package service

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chenpingonline/nginx-web/internal/domain"
)

func recoveryRule(name string) ProxyRule {
	return ProxyRule{ID: domain.RandomID(), Name: name, Enabled: true, ListenPort: 19081,
		Domains: []string{name + ".test"}, UpstreamScheme: "http",
		UpstreamHost: "127.0.0.1", UpstreamPort: 8080}
}

func recoveryNginx(t *testing.T, s *AppService, check string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.paths.NginxBin), 0750); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \" $* \" in\n*' -v '*) echo 'nginx/" + domain.NginxVersion + "'; exit 0;;\n*' -t '*) " + check + ";;\nesac\nexit 97\n"
	if err := os.WriteFile(s.paths.NginxBin, []byte(script), 0750); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRecoveryPreservesFormAndBlocksAutomaticActivation(t *testing.T) {
	t.Setenv("FNPROXY_MODE", "standalone")
	root := t.TempDir()
	t.Setenv("FNPROXY_ALLOWED_PATHS", root)
	missing := filepath.Join(root, "missing")
	for _, variant := range []string{"missing-static-path", "bad-custom-include", "missing-applied-snapshot"} {
		t.Run(variant, func(t *testing.T) {
			s := testService(t)
			recoveryNginx(t, s, "echo missing-configuration-include >&2; exit 1")
			rule := recoveryRule("site")
			if variant == "missing-static-path" {
				rule.RootLocation.BackendType = "static"
				rule.RootLocation.StaticPath = missing
			}
			now := time.Now().UTC()
			err := s.store.Update(func(st *State) error {
				st.Rules = []ProxyRule{rule}
				st.RuntimeConfigVersion = runtimeConfigVersion
				if variant == "bad-custom-include" {
					st.CustomConfigs = []domain.CustomConfig{{Name: "custom-dependency.conf", Content: "include /missing-dependency;"}}
				}
				if variant != "missing-applied-snapshot" {
					st.LastAppliedAt = &now
					st.Dirty = false
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if variant != "missing-applied-snapshot" {
				base, _ := json.Marshal(s.store.Snapshot())
				if err := os.WriteFile(s.paths.AppliedState(), base, 0600); err != nil {
					t.Fatal(err)
				}
			}
			const active = "# preserve previous generated config"
			if err := os.WriteFile(s.paths.NginxMaster, []byte(active), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(s.paths.StateFile)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.PrepareUpgrade("0.5.2"); err == nil {
				t.Fatal("upgrade must still fail strictly")
			}
			result, err := s.PrepareInstall()
			if err != nil || result.Action != "recovery" || result.Output == "" {
				t.Fatalf("want recovery, got %v %v", result, err)
			}
			again, err := New(s.paths)
			if err != nil {
				t.Fatal(err)
			}
			if again.Overview().InstallRecoveryWarning == "" {
				t.Fatal("recovery warning not persisted")
			}
			if data, _ := os.ReadFile(s.paths.NginxMaster); string(data) != active {
				t.Fatal("active file unexpectedly changed")
			}
			for name, op := range map[string]func() error{
				"initialize": again.Initialize,
				"start":      func() error { _, e := again.NginxStart(); return e },
				"reload":     func() error { _, e := again.NginxReload(); return e },
				"toggle":     func() error { _, e := again.ToggleRule(rule.ID, false, false); return e },
			} {
				if err := op(); err == nil || !strings.Contains(err.Error(), "手动应用") {
					t.Fatalf("%s did not honor the gate: %v", name, err)
				}
			}
			if after, _ := os.ReadFile(s.paths.StateFile); string(after) != string(before) {
				t.Fatal("saved config was rewritten")
			}
		})
	}
}

func TestPrepareInstallDoesNotMaskMissingNginxBinary(t *testing.T) {
	s := testService(t)
	if err := s.store.Update(func(st *State) error { st.Rules = []ProxyRule{recoveryRule("site")}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareInstall(); err == nil || !strings.Contains(err.Error(), "找不到应用自带的 Nginx") {
		t.Fatalf("missing binary should fail: %v", err)
	}
	if _, err := os.Stat(s.installRecoveryPath()); !os.IsNotExist(err) {
		t.Fatal("wrote recovery marker")
	}
}

func TestRestoreBackupKeepsMissingPathAndAuthenticationAsDraft(t *testing.T) {
	t.Setenv("FNPROXY_MODE", "standalone")
	root := t.TempDir()
	t.Setenv("FNPROXY_ALLOWED_PATHS", root)
	src := testService(t)
	backup, err := src.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	static := recoveryRule("static-site")
	static.RootLocation.BackendType = "static"
	static.RootLocation.StaticPath = filepath.Join(root, "not-here")
	gated := recoveryRule("private-site")
	profile := domain.AuthProfile{ID: domain.RandomID(), Name: "test-auth", Realm: "Private",
		Users: []domain.AuthUser{{ID: domain.RandomID(), Username: "alice", PasswordHash: "$2a$10$7EqJtq98hPqEX7fNZaFWoO5qB2lYqoV4Q1R4Z8F1w7v5jM8mP2h4K", Enabled: true}}}
	gated.Authentication = domain.RuleAuthentication{Enabled: true, Mode: domain.AuthenticationModeBasic, ProfileID: profile.ID}
	backup.State.Rules = []ProxyRule{static, gated}
	backup.State.AuthProfiles = []domain.AuthProfile{profile}
	backup.State.CustomConfigs = []domain.CustomConfig{{Name: "custom-empty.conf", Content: "# retained raw config"}}
	dst := testService(t)
	if err := os.WriteFile(dst.paths.NginxMaster, []byte("# previous"), 0600); err != nil {
		t.Fatal(err)
	}
	draft, err := dst.RestoreBackup(backup)
	if err != nil {
		t.Fatal(err)
	}
	if !draft.Dirty || draft.RestoreWarning == "" || len(draft.Rules) != 2 ||
		len(draft.AuthProfiles) != 1 || draft.Rules[1].Authentication.ProfileID != profile.ID || !draft.Rules[1].Authentication.Enabled ||
		draft.Rules[0].RootLocation.StaticPath != static.RootLocation.StaticPath || len(draft.CustomConfigs) != 1 {
		t.Fatal("restored draft lost form, path, raw config or authentication")
	}
	if _, err := dst.Apply("unsafe"); err == nil || !strings.Contains(err.Error(), "静态文件目录") {
		t.Fatalf("runtime must still reject missing directory: %v", err)
	}
	f, err := os.Open(dst.paths.NginxMaster)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if active, _ := io.ReadAll(f); string(active) != "# previous" {
		t.Fatal("active config changed by restore")
	}
	if dst.Overview().InstallRecoveryWarning != "" {
		t.Fatal("backup import must not block an already active baseline")
	}
}

func TestReinstallIsolatesStaticGrantFromAppliedBaseline(t *testing.T) {
	t.Setenv("FNPROXY_MODE", "fnos")
	t.Setenv("TRIM_API_TOKEN", "")
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
	t.Setenv("TRIM_DATA_SHARE_PATHS", "")
	s := testService(t)
	recoveryNginx(t, s, "exit 0")
	rule := recoveryRule("files")
	rule.RootLocation = domain.LocationSettings{BackendType: "static", StaticPath: t.TempDir(), AutoIndex: true}
	other := recoveryRule("healthy")
	now := time.Now().UTC()
	if err := s.store.Update(func(st *State) error {
		st.Rules = []ProxyRule{rule, other}
		st.LastAppliedAt = &now
		st.RuntimeConfigVersion = runtimeConfigVersion
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	applied, err := json.Marshal(s.store.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.AppliedState(), applied, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Update(func(st *State) error {
		st.Rules[1].Domains = []string{"draft-only.test"}
		st.Dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.installRecoveryPath(), []byte("prior installation recovery"), 0600); err != nil {
		t.Fatal(err)
	}
	config := func(id string) string {
		t.Helper()
		files, err := filepath.Glob(filepath.Join(s.paths.NginxConfD, "*-"+id+".conf"))
		if err != nil || len(files) != 1 {
			t.Fatalf("missing config: %v %v", files, err)
		}
		raw, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.PrepareInstall(); err != nil {
			t.Fatal(err)
		}
		if err := s.checkInstallRecovery(); err != nil {
			t.Fatal(err)
		}
		if paused := s.nginx.PausedStaticPaths(); len(paused) != 1 || paused[0].RuleID != rule.ID {
			t.Fatalf("paused: %+v", paused)
		}
		if text := config(rule.ID); !strings.Contains(text, "return 403;") || strings.Contains(text, rule.RootLocation.StaticPath) {
			t.Fatal(text)
		}
		if text := config(other.ID); !strings.Contains(text, "healthy.test") || strings.Contains(text, "draft-only") {
			t.Fatal(text)
		}
	}
	if raw, _ := os.ReadFile(s.paths.AppliedState()); string(raw) != string(applied) || !s.store.Snapshot().Dirty {
		t.Fatal("recovery overwrote the baseline or lost draft")
	}
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", rule.RootLocation.StaticPath)
	if _, err := s.PrepareInstall(); err != nil {
		t.Fatal(err)
	}
	if len(s.nginx.PausedStaticPaths()) != 0 || !strings.Contains(config(rule.ID), "autoindex on;") {
		t.Fatal("restored grant did not recover the static site")
	}
}
