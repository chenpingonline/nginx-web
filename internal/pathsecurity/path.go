package pathsecurity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chenpingonline/nginx-web/internal/domain"
	"golang.org/x/sys/unix"
)

// AuthorizedRoots returns the directories that fnOS has explicitly made
// available to the package user. Both variables use the platform path-list
// separator (":" on fnOS/Linux).
func AuthorizedRoots() []string {
	var roots []string
	for _, name := range []string{"TRIM_DATA_ACCESSIBLE_PATHS", "TRIM_DATA_SHARE_PATHS"} {
		for _, root := range filepath.SplitList(os.Getenv(name)) {
			if strings.TrimSpace(root) != "" {
				roots = append(roots, root)
			}
		}
	}
	return roots
}

// ValidateFile verifies that a user-supplied file resolves inside an fnOS
// authorized directory and is a readable regular file.
func ValidateFile(path string) error {
	return (&pathValidator{}).validateFile(path)
}

func (v *pathValidator) validateFile(path string) error {
	resolved, err := v.validateAuthorizedPath(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return errors.New("文件不存在或没有读取权限")
	}
	if !info.Mode().IsRegular() {
		return errors.New("路径必须指向普通文件")
	}
	if err := unix.Access(resolved, unix.R_OK); err != nil {
		return fmt.Errorf("应用用户没有文件读取权限，%s", authorizationAdvice())
	}
	return nil
}

// ValidateDirectory verifies that a user-supplied directory resolves inside
// an fnOS authorized directory. DAV roots additionally require write access.
func ValidateDirectory(path string, writable bool) error {
	return (&pathValidator{}).validateDirectory(path, writable)
}

func (v *pathValidator) validateDirectory(path string, writable bool) error {
	resolved, err := v.validateAuthorizedPath(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return errors.New("目录不存在或没有访问权限")
	}
	if !info.IsDir() {
		return errors.New("路径必须指向目录")
	}
	mode := uint32(unix.R_OK | unix.X_OK)
	if writable {
		mode |= unix.W_OK
	}
	if err := unix.Access(resolved, mode); err != nil {
		operation := "读取"
		if writable {
			operation = "读写"
		}
		return fmt.Errorf("应用用户没有目录%s权限，%s: %w", operation, authorizationAdvice(), err)
	}
	return nil
}

// ValidateState covers every external filesystem path emitted into generated
// Nginx configuration. Paths owned internally by the application are not
// user-controlled and are validated by platform.Paths instead.
func ValidateState(state domain.State) error {
	return validateStatePaths(&state, nil)
}

// PausedStaticPath describes an effective 403 location in the restored runtime.
type PausedStaticPath struct {
	RuleID   string `json:"rule_id"`
	RuleName string `json:"rule_name"`
	Path     string `json:"path"`
	Status   string `json:"status"`
}

// RestoreStaticPaths operates on a private runtime copy of the applied baseline.
func RestoreStaticPaths(state *domain.State, paused *[]PausedStaticPath) error {
	return validateStatePaths(state, paused)
}

var errDirectoryGrant = errors.New("路径不在已授权目录内")
var errGrantQuery = errors.New("目录授权待确认")

func validateStatePaths(state *domain.State, paused *[]PausedStaticPath) error {
	v := &pathValidator{}
	if state.Settings.TLS.ClientVerify != "" && state.Settings.TLS.ClientVerify != "off" {
		if err := v.validateFile(state.Settings.TLS.ClientCAFile); err != nil {
			return fmt.Errorf("客户端 CA 文件: %w", err)
		}
	}
	for i := range state.Rules {
		rule := &state.Rules[i]
		active := rule.Enabled && state.Settings.MenuEnabled("rules")
		if err := v.checkLocation(rule, &rule.RootLocation, "/", "prefix", active, paused); err != nil {
			return fmt.Errorf("规则 %q 的根 Location: %w", rule.Name, err)
		}
		for j := range rule.Locations {
			loc := &rule.Locations[j]
			if err := v.checkLocation(rule, &loc.Settings, loc.Path, loc.Match, active && loc.Enabled, paused); err != nil {
				return fmt.Errorf("规则 %q 的 Location %q: %w", rule.Name, loc.Path, err)
			}
		}
	}
	return nil
}

func (v *pathValidator) checkLocation(rule *domain.ProxyRule, settings *domain.LocationSettings, path, match string, active bool, paused *[]PausedStaticPath) error {
	if settings.BasicAuth {
		if err := v.validateFile(settings.BasicAuthFile); err != nil {
			return fmt.Errorf("Basic Auth 密码文件: %w", err)
		}
	}
	if settings.BackendType != "static" {
		return nil
	}
	if match == "exact" && settings.StaticAlias && !settings.DAV.Enabled && v.validateFile(settings.StaticPath) == nil {
		return nil
	}
	err := v.validateDirectory(settings.StaticPath, settings.DAV.Enabled)
	if err == nil {
		return nil
	}
	if paused == nil || (!errors.Is(err, errDirectoryGrant) && !errors.Is(err, errGrantQuery) && !errors.Is(err, os.ErrPermission)) {
		return fmt.Errorf("静态文件目录: %w", err)
	}
	if active {
		status := "待重新授权"
		if errors.Is(err, errGrantQuery) {
			status = "目录授权待确认"
		}
		*paused = append(*paused, PausedStaticPath{RuleID: rule.ID, RuleName: rule.Name, Path: path, Status: status})
	}
	*settings = domain.LocationSettings{BackendType: "return", ReturnCode: 403, UpstreamScheme: "http"}
	return nil
}

func (v *pathValidator) validateAuthorizedPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || strings.ContainsAny(path, "\x00\r\n") || !filepath.IsAbs(path) {
		return "", errors.New("必须填写安全的绝对路径")
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return "", errors.New("路径不能包含上级目录跳转")
		}
	}
	clean := filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", fmt.Errorf("无法访问路径: %w", err)
		}
		return "", errors.New("路径不存在或无法解析符号链接")
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", errors.New("无法解析绝对路径")
	}
	roots, err := v.authorizedRoots()
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			continue
		}
		rootResolved, resolveErr := filepath.EvalSymlinks(filepath.Clean(root))
		if resolveErr != nil {
			continue
		}
		relative, relErr := filepath.Rel(rootResolved, resolved)
		if relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("%w，%s", errDirectoryGrant, authorizationAdvice())
}

func authorizationAdvice() string {
	if os.Getenv("FNPROXY_MODE") == "standalone" {
		return "请检查目录是否可访问、目录权限和允许访问的目录设置"
	}
	return "请在飞牛应用设置中添加目录授权"
}
