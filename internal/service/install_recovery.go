package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chenpingonline/nginx-web/internal/domain"
	"github.com/chenpingonline/nginx-web/internal/fileutil"
	nginxmanager "github.com/chenpingonline/nginx-web/internal/nginx"
)

var errNoAppliedBaseline = errors.New("无法确认升级前的已应用配置，已保留草稿，请检查配置记录")

func (s *AppService) installRecoveryPath() string {
	return filepath.Join(s.paths.VarDir, "install-recovery.txt")
}

func (s *AppService) installRecoveryReason() (string, error) {
	raw, err := os.ReadFile(s.installRecoveryPath())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取安装恢复状态失败: %w", err)
	}
	if len(raw) == 0 {
		return "请检查保留的配置", nil
	}
	return string(raw), nil
}

func (s *AppService) installRecoveryWarning() string {
	warning, err := s.installRecoveryReason()
	if err != nil {
		return err.Error()
	}
	return warning
}

func (s *AppService) checkInstallRecovery() error {
	reason, err := s.installRecoveryReason()
	if err != nil {
		return err
	}
	if reason != "" {
		return errors.New("安装已保留原配置，请修复后手动应用；未自动启动或重载 Nginx")
	}
	return nil
}

// PrepareInstall is used by the fnOS install callback, not by upgrades. A
// configuration that needs attention must not trigger package rollback; genuine
// file, binary and state loading errors still fail the install.
func (s *AppService) PrepareInstall() (ApplyResult, error) {
	result, err := s.PrepareUpgrade("")
	var blocked *nginxmanager.ConfigurationBlockedError
	state := s.store.Snapshot()
	hasPriorConfig := state.LastAppliedAt != nil || !sameToggleConfiguration(state, domain.DefaultState())
	if err == nil || !hasPriorConfig || (!errors.Is(err, errNoAppliedBaseline) && !errors.As(err, &blocked)) {
		return result, err
	}
	reason := err.Error()
	if binaryErr := s.nginx.CheckBinary(); binaryErr != nil {
		return ApplyResult{}, binaryErr
	}
	// This file persists across hook invocations. Write it before allowing
	// installation to succeed, so the start hook cannot run the old tree.
	if err := fileutil.WriteFileAtomic(s.installRecoveryPath(), []byte(reason), 0600); err != nil {
		return ApplyResult{}, fmt.Errorf("写入安装恢复状态失败: %w", err)
	}
	return installRecoveryResult(reason), nil
}

func installRecoveryResult(reason string) ApplyResult {
	return ApplyResult{Action: "recovery", Message: "安装已保留配置，未启用 Nginx；请进入管理页检查后手动应用", Output: reason}
}

func (s *AppService) clearInstallRecovery() error {
	err := os.Remove(s.installRecoveryPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
