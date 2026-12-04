package nginx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chenpingonline/nginx-web/internal/domain"
	"github.com/chenpingonline/nginx-web/internal/fileutil"
	"github.com/chenpingonline/nginx-web/internal/pathsecurity"
	"github.com/chenpingonline/nginx-web/internal/platform"
)

type Paths = platform.Paths
type State = domain.State
type NginxStatus = domain.NginxStatus
type ApplyResult = domain.ApplyResult

// ConfigurationBlockedError identifies a candidate that cannot be validated.
// It is not a disk, application binary, or data-loading failure.
type ConfigurationBlockedError struct{ Err error }

func (e *ConfigurationBlockedError) Error() string { return e.Err.Error() }
func (e *ConfigurationBlockedError) Unwrap() error { return e.Err }

type ProxyRule = domain.ProxyRule
type CertificateMeta = domain.CertificateMeta
type Settings = domain.Settings

type Manager struct {
	paths Paths
	mu    sync.Mutex
}

func New(paths Paths) *Manager {
	if paths.NginxCacheDir == "" {
		paths.NginxCacheDir = filepath.Join(paths.VarDir, "cache")
	}
	return &Manager{paths: paths}
}

func (m *Manager) CheckBinary() error {
	info, err := os.Stat(m.paths.NginxBin)
	if err != nil {
		return fmt.Errorf("找不到应用自带的 Nginx: %w", err)
	}
	if info.Mode()&0o111 == 0 {
		return errors.New("应用自带的 Nginx 没有执行权限")
	}
	version, err := m.Version()
	if err != nil {
		return err
	}
	if version != domain.NginxVersion {
		return fmt.Errorf("Nginx 版本不匹配，期望 %s，实际 %s", domain.NginxVersion, version)
	}
	return nil
}

func (m *Manager) Version() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := m.runCommand(ctx, "-v")
	text := strings.TrimSpace(string(output))
	match := regexp.MustCompile(`nginx/([^\s]+)`).FindStringSubmatch(text)
	if len(match) == 2 {
		return match[1], nil
	}
	if err != nil {
		return "", fmt.Errorf("读取 Nginx 版本失败: %w: %s", err, text)
	}
	return "", fmt.Errorf("无法识别 Nginx 版本: %s", text)
}

func (m *Manager) Status(state State) NginxStatus {
	pid, running := m.runningPID()
	version, _ := m.Version()
	lines, _ := fileutil.TailLines(m.paths.NginxErrorLog, 80)
	var uptime *int64
	var workers *int
	if running {
		uptime, workers = processStats(pid)
	}
	return NginxStatus{
		Running:         running,
		PID:             pid,
		UptimeSeconds:   uptime,
		WorkerProcesses: workers,
		Version:         version,
		Ports:           domain.ActivePorts(state),
		ConfigPath:      m.paths.NginxMaster,
		LastError:       lastNginxError(lines),
	}
}

func lastNginxError(lines []string) string {
	for index := len(lines) - 1; index >= 0; index-- {
		lower := strings.ToLower(lines[index])
		if strings.Contains(lower, "[emerg]") || strings.Contains(lower, "[alert]") ||
			strings.Contains(lower, "[crit]") || strings.Contains(lower, "[error]") {
			return lines[index]
		}
	}
	return ""
}

func (m *Manager) IsRunning() bool {
	_, running := m.runningPID()
	return running
}

func (m *Manager) runningPID() (int, bool) {
	data, err := os.ReadFile(m.paths.NginxPID)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return 0, false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return 0, false
	}
	actual, err := filepath.EvalSymlinks(fmt.Sprintf("/proc/%d/exe", pid))
	if err == nil {
		expected, expectedErr := filepath.EvalSymlinks(m.paths.NginxBin)
		if expectedErr == nil && actual != expected {
			return 0, false
		}
	}
	return pid, true
}

func (m *Manager) TestCurrent() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.testConfigUnlocked(m.paths.NginxMaster)
}

func (m *Manager) Start(state State) (ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startUnlocked(state)
}

func (m *Manager) Reload(state State) (ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reloadUnlocked(state)
}

func (m *Manager) Stop() (ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pid, running := m.runningPID()
	if !running {
		_ = os.Remove(m.paths.NginxPID)
		return ApplyResult{Action: "stop", Message: "Nginx 已停止"}, nil
	}
	if err := syscall.Kill(pid, syscall.SIGQUIT); err != nil {
		return ApplyResult{}, fmt.Errorf("发送优雅停止信号失败: %w", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, alive := m.runningPID(); !alive {
			_ = os.Remove(m.paths.NginxPID)
			return ApplyResult{Action: "stop", Message: "Nginx 已优雅停止"}, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	time.Sleep(300 * time.Millisecond)
	if _, alive := m.runningPID(); alive {
		return ApplyResult{}, errors.New("Nginx 未能在超时时间内停止")
	}
	_ = os.Remove(m.paths.NginxPID)
	return ApplyResult{Action: "stop", Message: "Nginx 已停止"}, nil
}

func (m *Manager) ReopenLogs() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pid, running := m.runningPID()
	if !running {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		return fmt.Errorf("通知 Nginx 重新打开日志失败: %w", err)
	}
	return nil
}

func (m *Manager) Prepare(state State) (ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installStateUnlocked(state, false, nil)
}

func (m *Manager) Apply(state State) (ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installStateUnlocked(state, true, nil)
}

// RestoreBaseline revalidates fnOS grants before installing a previous activation.
func (m *Manager) RestoreBaseline(state State, activate bool) (ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if os.Getenv("FNPROXY_MODE") == "standalone" {
		return m.installStateUnlocked(state, activate, nil)
	}
	var paused []pathsecurity.PausedStaticPath
	return m.installStateUnlocked(state, activate, &paused)
}

const pausedStaticFile = ".paused-static.json"

func (m *Manager) PausedStaticPaths() []pathsecurity.PausedStaticPath {
	var paths []pathsecurity.PausedStaticPath
	raw, err := os.ReadFile(filepath.Join(m.paths.NginxConfD, pausedStaticFile))
	if err == nil {
		_ = json.Unmarshal(raw, &paths)
	}
	return paths
}

// TestState checks an isolated candidate without installing it.
func (m *Manager) TestState(state State) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state = domain.CloneState(state)
	return m.checkCandidate(&state, nil, nil)
}

// SourceWarnings checks the saved draft, including drafts never applied on this device.
func (m *Manager) SourceWarnings(state State, file string, line, occurrence int) ([]string, error) {
	return m.matchingNameWarnings(state, func(s serverSource) bool {
		return s.file == file && s.line == line && s.occurrence == occurrence
	})
}

func (m *Manager) RuleWarnings(state State, id string) ([]string, error) {
	return m.matchingNameWarnings(state, func(s serverSource) bool { return s.ruleID == id })
}

func (m *Manager) matchingNameWarnings(state State, matches func(serverSource) bool) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	warnings := []string{}
	state = domain.CloneState(state)
	_, err := m.checkCandidate(&state, nil, func(output, master, confD string) {
		for _, conflict := range diagnoseNames(output, master, confD, state) {
			if conflict.winner.file == "" {
				warnings = append(warnings, conflict.message+"尚无法判断是否涉及当前配置块。")
			} else if matches(conflict.winner) || matches(conflict.ignored) {
				warnings = append(warnings, conflict.message)
			}
		}
	})
	return warnings, err
}

func (m *Manager) checkCandidate(state *State, paused *[]pathsecurity.PausedStaticPath, inspect func(output, master, confD string)) (string, error) {
	if err := domain.ValidateRuntimePorts(*state); err != nil {
		return "", err
	}
	if err := domain.ValidateState(*state); err != nil {
		return "", err
	}
	var pathErr error
	if paused == nil {
		pathErr = pathsecurity.ValidateState(*state)
	} else {
		pathErr = pathsecurity.RestoreStaticPaths(state, paused)
	}
	if pathErr != nil {
		return "", &ConfigurationBlockedError{Err: pathErr}
	}
	if err := m.paths.Ensure(); err != nil {
		return "", err
	}
	if err := m.CheckBinary(); err != nil {
		return "", err
	}

	// First validate a completely isolated candidate tree. This prevents a bad
	// form value from touching the active configuration directory.
	candidateRoot, err := os.MkdirTemp(m.paths.TmpDir, "fnproxy-candidate-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(candidateRoot)
	candidateConfD := filepath.Join(candidateRoot, "conf.d")
	if err := os.MkdirAll(candidateConfD, 0o750); err != nil {
		return "", err
	}
	candidateMaster, candidateFiles, err := m.render(*state, candidateConfD)
	if err != nil {
		return "", err
	}
	candidateMasterPath := filepath.Join(candidateRoot, "nginx.conf")
	if err := fileutil.WriteFileAtomic(candidateMasterPath, []byte(candidateMaster), 0o640); err != nil {
		return "", err
	}
	for name, content := range candidateFiles {
		if err := fileutil.WriteFileAtomic(filepath.Join(candidateConfD, name), []byte(content), 0o640); err != nil {
			return "", err
		}
	}
	output, err := m.testConfigUnlocked(candidateMasterPath)
	if err != nil {
		failure := fmt.Errorf("候选配置校验失败: %w\n%s", err, output)
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() > 0 {
			return "", &ConfigurationBlockedError{Err: failure}
		}
		return "", failure
	}
	if inspect != nil {
		inspect(output, candidateMasterPath, candidateConfD)
	}
	return output, nil
}

func (m *Manager) installStateUnlocked(state State, activate bool, paused *[]pathsecurity.PausedStaticPath) (ApplyResult, error) {
	state = domain.CloneState(state)
	if _, err := m.checkCandidate(&state, paused, nil); err != nil {
		return ApplyResult{}, err
	}

	// Render again with the final include path, then swap the whole conf.d
	// directory. A failed validation or activation restores the previous tree.
	persistentMaster, persistentFiles, err := m.render(state, m.paths.NginxConfD)
	if err != nil {
		return ApplyResult{}, err
	}
	newConfD := filepath.Join(m.paths.NginxConfigDir, ".conf.d-new-"+domain.RandomID())
	oldConfD := filepath.Join(m.paths.NginxConfigDir, ".conf.d-old-"+domain.RandomID())
	if err := os.MkdirAll(newConfD, 0o750); err != nil {
		return ApplyResult{}, err
	}
	defer os.RemoveAll(newConfD)
	// Swap the recovery status together with the config it describes.
	if paused != nil && len(*paused) != 0 {
		raw, err := json.Marshal(*paused)
		if err != nil {
			return ApplyResult{}, err
		}
		persistentFiles[pausedStaticFile] = string(raw)
	}
	for name, content := range persistentFiles {
		if err := fileutil.WriteFileAtomic(filepath.Join(newConfD, name), []byte(content), 0o640); err != nil {
			return ApplyResult{}, err
		}
	}
	newMaster := filepath.Join(m.paths.NginxConfigDir, ".nginx.conf-new-"+domain.RandomID())
	if err := fileutil.WriteFileAtomic(newMaster, []byte(persistentMaster), 0o640); err != nil {
		return ApplyResult{}, err
	}
	defer os.Remove(newMaster)

	oldMaster, oldMasterErr := os.ReadFile(m.paths.NginxMaster)
	hadOldMaster := oldMasterErr == nil
	if oldMasterErr != nil && !errors.Is(oldMasterErr, os.ErrNotExist) {
		return ApplyResult{}, oldMasterErr
	}
	hadOldConfD := false
	if _, statErr := os.Stat(m.paths.NginxConfD); statErr == nil {
		hadOldConfD = true
		if err := os.Rename(m.paths.NginxConfD, oldConfD); err != nil {
			return ApplyResult{}, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return ApplyResult{}, statErr
	}
	rollback := func() {
		_ = os.RemoveAll(m.paths.NginxConfD)
		if hadOldConfD {
			_ = os.Rename(oldConfD, m.paths.NginxConfD)
		} else {
			_ = os.MkdirAll(m.paths.NginxConfD, 0o750)
		}
		if hadOldMaster {
			_ = fileutil.WriteFileAtomic(m.paths.NginxMaster, oldMaster, 0o640)
		} else {
			_ = os.Remove(m.paths.NginxMaster)
		}
	}

	if err := os.Rename(newConfD, m.paths.NginxConfD); err != nil {
		rollback()
		return ApplyResult{}, err
	}
	if err := os.Rename(newMaster, m.paths.NginxMaster); err != nil {
		rollback()
		return ApplyResult{}, err
	}
	if output, err := m.testConfigUnlocked(m.paths.NginxMaster); err != nil {
		rollback()
		return ApplyResult{}, fmt.Errorf("持久配置校验失败: %w\n%s", err, output)
	}

	if !activate {
		_ = os.RemoveAll(oldConfD)
		return ApplyResult{Action: "prepare", Message: "Nginx 配置已生成并通过校验"}, nil
	}

	_, wasRunning := m.runningPID()
	var result ApplyResult
	if wasRunning {
		result, err = m.reloadUnlocked(state)
	} else {
		result, err = m.startUnlocked(state)
	}
	if err != nil {
		rollback()
		if wasRunning {
			_, _ = m.reloadUnlocked(State{})
		}
		return ApplyResult{}, fmt.Errorf("激活新配置失败，已恢复旧配置: %w", err)
	}
	_ = os.RemoveAll(oldConfD)
	result.Action = "apply"
	if wasRunning {
		result.Message = "配置已校验并平滑重载"
	} else {
		result.Message = "配置已校验，Nginx 已启动"
	}
	return result, nil
}

func (m *Manager) startUnlocked(state State) (ApplyResult, error) {
	if _, running := m.runningPID(); running {
		return ApplyResult{Action: "start", Message: "Nginx 已在运行"}, nil
	}
	validation, err := m.testConfigUnlocked(m.paths.NginxMaster)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("启动前配置校验失败: %w\n%s", err, validation)
	}
	if err := removeStaleUnixSocket(m.paths.StatusSocket()); err != nil {
		return ApplyResult{}, fmt.Errorf("清理 Nginx 状态 Socket 失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := m.runCommand(ctx, "-p", ensureTrailingSlash(m.paths.NginxPrefix), "-c", m.paths.NginxMaster)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("Nginx 启动失败: %w: %s", err, strings.TrimSpace(string(output)))
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pid, running := m.runningPID(); running {
			return ApplyResult{Action: "start", Message: fmt.Sprintf("Nginx 已启动，PID %d", pid), Output: strings.TrimSpace(string(output)), Warnings: m.nameWarnings(validation, state)}, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	lines, _ := fileutil.TailLines(m.paths.NginxErrorLog, 30)
	return ApplyResult{}, fmt.Errorf("Nginx 启动后未检测到主进程: %s", strings.Join(lines, "\n"))
}

func removeStaleUnixSocket(socketPath string) error {
	info, err := os.Lstat(socketPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("路径已被非 Socket 文件占用: %s", socketPath)
	}

	connection, err := net.DialTimeout("unix", socketPath, 300*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		return fmt.Errorf("Socket 正被其他进程使用: %s", socketPath)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("无法确认 Socket 是否失效: %w", err)
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *Manager) reloadUnlocked(state State) (ApplyResult, error) {
	if _, running := m.runningPID(); !running {
		return m.startUnlocked(state)
	}
	validation, err := m.testConfigUnlocked(m.paths.NginxMaster)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("重载前配置校验失败: %w\n%s", err, validation)
	}
	offset := fileutil.FileSize(m.paths.NginxErrorLog)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := m.runCommand(ctx, "-p", ensureTrailingSlash(m.paths.NginxPrefix), "-c", m.paths.NginxMaster, "-s", "reload")
	if err != nil {
		return ApplyResult{}, fmt.Errorf("发送重载信号失败: %w: %s", err, strings.TrimSpace(string(output)))
	}
	time.Sleep(700 * time.Millisecond)
	if _, running := m.runningPID(); !running {
		return ApplyResult{}, errors.New("重载后 Nginx 主进程已退出")
	}
	newLog := fileutil.ReadFileSegment(m.paths.NginxErrorLog, offset)
	lower := strings.ToLower(newLog)
	if strings.Contains(lower, "[emerg]") || strings.Contains(lower, "still could not bind") {
		return ApplyResult{}, fmt.Errorf("Nginx 拒绝了新配置: %s", strings.TrimSpace(newLog))
	}
	return ApplyResult{Action: "reload", Message: "Nginx 已平滑重载", Output: strings.TrimSpace(string(output)), Warnings: m.nameWarnings(validation, state)}, nil
}

func (m *Manager) testConfigUnlocked(configPath string) (string, error) {
	if _, err := os.Stat(configPath); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := m.runCommand(ctx, "-p", ensureTrailingSlash(m.paths.NginxPrefix), "-c", configPath, "-t")
	return strings.TrimSpace(string(output)), err
}

func (m *Manager) runCommand(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, m.paths.NginxBin, args...)
	cmd.Dir = m.paths.NginxPrefix
	libraryPath := filepath.Join(m.paths.AppDest, "lib")
	if current := os.Getenv("LD_LIBRARY_PATH"); current != "" {
		libraryPath += ":" + current
	}
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+libraryPath)
	return cmd.CombinedOutput()
}

func upstreamPoolIndex(state State) map[string]domain.UpstreamPool {
	pools := make(map[string]domain.UpstreamPool, len(state.UpstreamPools))
	for _, pool := range state.UpstreamPools {
		pools[pool.ID] = pool
	}
	return pools
}

func resolveRenderReferences(state *State) (map[string]CertificateMeta, map[string]domain.UpstreamPool, map[string]domain.RateLimitPolicy) {
	certs := make(map[string]CertificateMeta, len(state.Certificates))
	for _, cert := range state.Certificates {
		certs[cert.ID] = cert
	}
	pools := upstreamPoolIndex(*state)
	policies := make(map[string]domain.RateLimitPolicy, len(state.RateLimitPolicies))
	for _, policy := range state.RateLimitPolicies {
		policies[policy.ID] = policy
	}
	for index := range state.Rules {
		policy, exists := policies[state.Rules[index].RateLimitPolicyID]
		if !exists {
			state.Rules[index].RateLimit.Enabled = false
			continue
		}
		state.Rules[index].RateLimit = policy.Settings
		state.Rules[index].RateLimit.Enabled = true
	}
	return certs, pools, policies
}

// RuleConfig renders an individual draft even when it is disabled.
func (m *Manager) RuleConfig(state State, id string, stream bool) (string, error) {
	state = domain.CloneState(state)
	domain.ApplyStateDefaults(&state)
	// Disabled rules may still reference a hidden pool in their form preview.
	allPools := state.UpstreamPools
	state = domain.MenuRuntimeState(state)
	state.UpstreamPools = allPools
	certs, pools, _ := resolveRenderReferences(&state)
	if stream {
		for _, r := range state.StreamRules {
			if r.ID == id {
				return m.renderStreamRule(r, certs, state.Settings, pools)
			}
		}
	} else {
		for _, r := range state.Rules {
			if r.ID == id {
				return m.renderRuleServer(r, certs, pools, state.WAFInstances...)
			}
		}
	}
	return "", fmt.Errorf("指定的规则不存在")
}

func (m *Manager) render(state State, confDPath string) (string, map[string]string, error) {
	// Rules contain shared slices even when State is passed by value. Rendering
	// resolves policies and defaults only on a private copy, never on a snapshot.
	state = domain.CloneState(state)
	if err := domain.ValidateRuntimePorts(state); err != nil {
		return "", nil, err
	}
	domain.ApplyStateDefaults(&state)
	if err := domain.ValidateState(state); err != nil {
		return "", nil, err
	}
	state = domain.MenuRuntimeState(state)
	certs, pools, policies := resolveRenderReferences(&state)

	type group struct {
		port  int
		tls   bool
		rules []ProxyRule
	}
	groupsByPort := make(map[int]*group)
	for _, rule := range state.Rules {
		if !rule.Enabled {
			continue
		}
		item, ok := groupsByPort[rule.ListenPort]
		if !ok {
			item = &group{port: rule.ListenPort, tls: rule.TLS}
			groupsByPort[rule.ListenPort] = item
		}
		item.rules = append(item.rules, rule)
	}
	if state.Settings.MenuEnabled("rules") && len(groupsByPort) == 0 && state.Settings.DefaultHTTPPort >= domain.MinListenPort {
		groupsByPort[state.Settings.DefaultHTTPPort] = &group{port: state.Settings.DefaultHTTPPort, tls: false}
	}

	ports := make([]int, 0, len(groupsByPort))
	for port := range groupsByPort {
		ports = append(ports, port)
	}
	sort.Ints(ports)

	files := make(map[string]string)
	if state.Settings.MenuEnabled("errors") {
		files["000-monitoring.conf"] = fmt.Sprintf(`server {
    listen %s;
    server_name localhost;
    access_log off;
    location = /status { stub_status; }
    location / { return 404; }
}
`, nginxQuote("unix:"+m.paths.StatusSocket()))
	}
	if prelude := renderHTTPPrelude(state, m.paths.NginxCacheDir); prelude != "" {
		files["001-runtime-and-upstreams.conf"] = prelude
	}
	for _, port := range ports {
		item := groupsByPort[port]
		sort.Slice(item.rules, func(i, j int) bool {
			if item.rules[i].Name == item.rules[j].Name {
				return item.rules[i].ID < item.rules[j].ID
			}
			return item.rules[i].Name < item.rules[j].Name
		})

		for _, family := range []string{"ipv4", "ipv6"} {
			familyItem := *item
			familyItem.rules = nil
			hasCatchAll := false
			for _, rule := range item.rules {
				for _, selected := range domain.ListenFamilies(rule.ListenType) {
					if selected != family {
						continue
					}
					familyItem.rules = append(familyItem.rules, rule)
					if len(rule.Domains) == 1 && rule.Domains[0] == "*" {
						hasCatchAll = true
					}
				}
			}
			if hasCatchAll || (len(familyItem.rules) == 0 && (len(item.rules) > 0 || family == "ipv6")) {
				continue
			}
			if len(familyItem.rules) > 0 {
				familyItem.tls = familyItem.rules[0].TLS
			}
			defaultConf, err := m.renderDefaultServer(familyItem, certs, family)
			if err != nil {
				return "", nil, err
			}
			name := fmt.Sprintf("000-default-%05d.conf", port)
			if family == "ipv6" {
				name = fmt.Sprintf("000-default-%05d-ipv6.conf", port)
			}
			files[name] = defaultConf
		}

		for index, rule := range item.rules {
			content, err := m.renderRuleServer(rule, certs, pools, state.WAFInstances...)
			if err != nil {
				return "", nil, err
			}
			files[fmt.Sprintf("%03d-%05d-%s.conf", index+10, port, rule.ID)] = content
		}
	}
	if streamPrelude := renderStreamPrelude(state); streamPrelude != "" {
		files["001-stream-runtime.stream"] = streamPrelude
	}
	for index, rule := range state.StreamRules {
		if !rule.Enabled {
			continue
		}
		content, err := m.renderStreamRule(rule, certs, state.Settings, pools)
		if err != nil {
			return "", nil, err
		}
		files[fmt.Sprintf("%03d-%05d-%s.stream", index+10, rule.ListenPort, rule.ID)] = content
	}
	for _, config := range state.CustomConfigs {
		if _, exists := files[strings.ToLower(config.Name)]; exists {
			return "", nil, fmt.Errorf("自定义配置文件与系统生成文件重名: %s", config.Name)
		}
		content, err := config.RuntimeContent()
		if err != nil {
			return "", nil, err
		}
		files[config.Name] = content
	}

	workerProcesses := "auto"
	if state.Settings.WorkerProcesses > 0 {
		workerProcesses = strconv.Itoa(state.Settings.WorkerProcesses)
	}
	workerRlimit := ""
	if state.Settings.WorkerRlimitNofile > 0 {
		workerRlimit = fmt.Sprintf("worker_rlimit_nofile %d;\n", state.Settings.WorkerRlimitNofile)
	}
	var accessLogs []string
	if state.Settings.Logging.AccessEnabled {
		if state.Settings.MenuEnabled("logs") {
			accessLogs = append(accessLogs, fmt.Sprintf("access_log %s fnproxy buffer=%dk flush=%ds;", nginxQuote(m.paths.NginxAccessLog), state.Settings.Logging.AccessBufferKB, state.Settings.Logging.AccessFlushSec))
		}
		if state.Settings.MenuEnabled("topology") {
			accessLogs = append(accessLogs, fmt.Sprintf("access_log %s fnproxy_topology;", nginxQuote("syslog:server=unix:"+m.paths.TopologySocket()+",nohostname")))
		}
		if state.Settings.MenuEnabled("errors") {
			accessLogs = append(accessLogs, fmt.Sprintf("access_log %s fnproxy_metrics buffer=32k flush=1s;", nginxQuote(m.paths.MetricsLog())))
		}
	}
	if len(accessLogs) == 0 {
		accessLogs = append(accessLogs, "access_log off;")
	}
	accessLog := strings.Join(accessLogs, "\n    ")
	logFormat := `log_format fnproxy '$remote_addr - $remote_user [$time_local] "$request" '
                       '$status $body_bytes_sent "$http_referer" '
                       '"$http_user_agent" host="$host" upstream="$upstream_addr" '
                       'request_time=$request_time upstream_time=$upstream_response_time';`
	if state.Settings.Logging.CustomFormat != "" {
		logFormat = "log_format fnproxy " + nginxDirectiveQuote(state.Settings.Logging.CustomFormat) + ";"
	}
	// A separate, fixed format keeps aggregation independent of custom access logs.
	// It records only the normalized path (without query parameters), never client
	// addresses, headers, cookies, request bodies or credentials.
	logFormat += `
    map $request_id $fnproxy_waf_checked { default 0; }
    map $host $fnproxy_rule_id { default "default"; }
    log_format fnproxy_topology escape=json '{"rule":"$fnproxy_rule_id","server":"$server_name","scheme":"$scheme","port":"$server_port","address":"$server_addr","client":"$remote_addr","upstream":"$upstream_addr","bytes":$body_bytes_sent}';
    log_format fnproxy_metrics escape=json '{"time":$msec,"rule":"$fnproxy_rule_id","server":"$server_name","listener":"$scheme :$server_port","address":"$server_addr","method":"$request_method","uri":"$uri","status":$status,"bytes":$body_bytes_sent,"request_time":$request_time,"upstream":"$upstream_addr","upstream_status":"$upstream_status","upstream_header_time":"$upstream_header_time","upstream_time":"$upstream_response_time","limit_req_status":"$limit_req_status","limit_conn_status":"$limit_conn_status","limit_policy":"$fnproxy_limit_policy"}';`
	// Embed a bounded snapshot in the applied config so later edits or deletions
	// cannot rewrite the meaning of historical limit events.
	logFormat += "\n    map $fnproxy_rule_id $fnproxy_limit_policy { default \"\";\n"
	for _, rule := range state.Rules {
		policy, ok := policies[rule.RateLimitPolicyID]
		if !ok || !rule.Enabled {
			continue
		}
		snapshot, err := json.Marshal(domain.RateLimitSnapshot{ID: policy.ID, Name: policy.Name, RuleName: rule.Name, Settings: rule.RateLimit})
		if err != nil {
			return "", nil, err
		}
		logFormat += fmt.Sprintf("        %s %s;\n", nginxQuote(rule.ID), nginxQuote(base64.StdEncoding.EncodeToString(snapshot)))
	}
	logFormat += "    }\n"

	aio := "off"
	if state.Settings.FileAIO {
		aio = "on"
	}
	threadPool := ""
	if state.Settings.ThreadPoolThreads > 0 {
		threadPool = fmt.Sprintf("thread_pool fnproxy threads=%d max_queue=%d;", state.Settings.ThreadPoolThreads, state.Settings.ThreadPoolQueue)
		aio = "threads=fnproxy"
	}
	multiAccept := "off"
	if state.Settings.MultiAccept {
		multiAccept = "on"
	}
	master := fmt.Sprintf(`daemon on;
master_process on;
worker_processes %s;
%s
%s

pid %s;
error_log %s %s;

events {
    worker_connections %d;
    multi_accept %s;
}

http {
    include %s;
    default_type application/octet-stream;

    %s

    %s

    server_tokens off;
    sendfile on;
    aio %s;
    tcp_nopush on;
    keepalive_timeout 65s;
    client_header_timeout 15s;
    client_body_timeout 60s;
    send_timeout 60s;

    client_body_temp_path %s;
    proxy_temp_path %s;
    fastcgi_temp_path %s;
    scgi_temp_path %s;
    uwsgi_temp_path %s;

    ssl_protocols %s;
    %s
    ssl_session_cache shared:FNPROXY_SSL:%dm;
    ssl_session_timeout %dm;
    %s

%s

    gzip %s;
    gzip_comp_level %d;
    gzip_min_length %d;
    gzip_types %s;
    gzip_static %s;
    gunzip %s;

    map $http_host $fnproxy_client_host {
        default $http_host;
        ''      $host;
    }

    map $http_upgrade $connection_upgrade {
        default upgrade;
        ''      close;
    }

    include %s;
}
`, workerProcesses, workerRlimit, threadPool, nginxQuote(m.paths.NginxPID), nginxQuote(m.paths.NginxErrorLog), state.Settings.Logging.ErrorLevel, effectiveWorkerConnections(state.Settings), multiAccept, nginxQuote(m.paths.MimeTypes), logFormat, accessLog, aio, nginxQuote(filepath.Join(m.paths.NginxTempDir, "body")), nginxQuote(filepath.Join(m.paths.NginxTempDir, "proxy")), nginxQuote(filepath.Join(m.paths.NginxTempDir, "fastcgi")), nginxQuote(filepath.Join(m.paths.NginxTempDir, "scgi")), nginxQuote(filepath.Join(m.paths.NginxTempDir, "uwsgi")), strings.Join(state.Settings.TLS.Protocols, " "), renderTLSCiphers(state.Settings.TLS), state.Settings.TLS.SessionCacheMB, state.Settings.TLS.SessionTimeoutMinutes, renderTLSAdvanced(state.Settings.TLS), renderRealIP(state.Settings.RealIP), boolDirective(state.Settings.Gzip.Enabled), state.Settings.Gzip.Level, state.Settings.Gzip.MinLength, strings.Join(state.Settings.Gzip.Types, " "), boolDirective(state.Settings.Gzip.Static), boolDirective(state.Settings.Gzip.Gunzip), nginxQuote(filepath.Join(confDPath, "*.conf")))
	if hasStreamConfig(state) {
		master += fmt.Sprintf(`
stream {
    # fnproxy_stream_metrics_v1
    log_format fnproxy_stream '$remote_addr [$time_local] $protocol $status '
                              '$bytes_sent $bytes_received $session_time '
                              '"$upstream_addr" "$ssl_preread_server_name"';
    include %s;
}
`, nginxQuote(filepath.Join(confDPath, "*.stream")))
	}
	return master, files, nil
}

func hasStreamConfig(state State) bool {
	for _, config := range state.CustomConfigs {
		if strings.HasSuffix(config.Name, ".stream") {
			return true
		}
	}
	for _, rule := range state.StreamRules {
		if rule.Enabled {
			return true
		}
	}
	for _, pool := range state.UpstreamPools {
		if pool.Protocol == "stream" {
			return true
		}
	}
	return false
}

func streamTarget(pools map[string]domain.UpstreamPool, poolID, host string, port int) string {
	if poolID != "" {
		return pools[poolID].ConfigName()
	}
	if net.ParseIP(host) != nil && strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func renderUpstream(pool domain.UpstreamPool) string {
	var block strings.Builder
	fmt.Fprintf(&block, "upstream %s {\n", pool.ConfigName())
	switch pool.Strategy {
	case "least_conn":
		block.WriteString("    least_conn;\n")
	case "ip_hash":
		block.WriteString("    ip_hash;\n")
	case "hash":
		fmt.Fprintf(&block, "    hash %s consistent;\n", pool.HashKey)
	case "random":
		block.WriteString("    random two least_conn;\n")
	}
	for _, server := range pool.Servers {
		host := server.Host
		if net.ParseIP(host) != nil && strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		fmt.Fprintf(&block, "    server %s:%d weight=%d max_fails=%d fail_timeout=%ds", host, server.Port, server.Weight, server.MaxFails, server.FailTimeout)
		if server.Backup {
			block.WriteString(" backup")
		}
		if server.Down {
			block.WriteString(" down")
		}
		block.WriteString(";\n")
	}
	if pool.Protocol == "http" && pool.Keepalive > 0 {
		fmt.Fprintf(&block, "    keepalive %d;\n    keepalive_requests %d;\n    keepalive_time %ds;\n    keepalive_timeout %ds;\n", pool.Keepalive, pool.KeepaliveRequests, pool.KeepaliveTime, pool.KeepaliveTimeout)
	}
	block.WriteString("}\n\n")
	return withConfigComments(block.String(), pool.Comments)
}

func renderStreamPrelude(state State) string {
	pools := upstreamPoolIndex(state)
	var builder strings.Builder
	for _, rule := range state.StreamRules {
		if rule.Enabled && rule.AccessLog {
			fmt.Fprintf(&builder, `log_format fnproxy_stream_metrics_%s escape=json '{"time":$msec,"rule":"%s","listener":"$protocol :$server_port","address":"$server_addr","protocol":"$protocol","status":$status,"sent":$bytes_sent,"received":$bytes_received,"duration":$session_time,"client":"$remote_addr","upstream":"$upstream_addr","limit":"$limit_conn_status"}';
`, rule.ID, rule.ID)
		}
	}

	for _, pool := range state.UpstreamPools {
		if pool.Protocol != "stream" {
			continue
		}
		builder.WriteString(renderUpstream(pool))
	}
	for _, rule := range state.StreamRules {
		if !rule.Enabled {
			continue
		}
		if rule.MaxConnections > 0 {
			fmt.Fprintf(&builder, "limit_conn_zone $binary_remote_addr zone=fnproxy_stream_conn_%s:1m;\n", rule.ID)
		}
		if rule.TLSMode == "passthrough" && len(rule.SNIRoutes) > 0 {
			fmt.Fprintf(&builder, "map $ssl_preread_server_name $fnproxy_stream_backend_%s {\n", rule.ID)
			fmt.Fprintf(&builder, "    default %s;\n", streamTarget(pools, rule.UpstreamPoolID, rule.UpstreamHost, rule.UpstreamPort))
			for _, route := range rule.SNIRoutes {
				target := streamTarget(pools, route.UpstreamPoolID, route.UpstreamHost, route.UpstreamPort)
				for _, name := range route.ServerNames {
					fmt.Fprintf(&builder, "    %s %s;\n", name, target)
				}
			}
			builder.WriteString("}\n")
		}
	}
	return builder.String()
}

func (m *Manager) renderStreamRule(rule domain.StreamRule, certs map[string]CertificateMeta, settings Settings, pools map[string]domain.UpstreamPool) (string, error) {
	var builder strings.Builder
	builder.WriteString("server {\n")
	address := rule.ListenAddress
	if address == "*" {
		address = ""
	}
	if net.ParseIP(address) != nil && strings.Contains(address, ":") {
		address = "[" + address + "]"
	}
	listen := fmt.Sprintf("%s:%d", address, rule.ListenPort)
	if address == "" {
		listen = strconv.Itoa(rule.ListenPort)
	}
	fmt.Fprintf(&builder, "    listen %s", listen)
	if rule.Protocol == "udp" {
		builder.WriteString(" udp")
		if rule.Omissions == nil || !rule.Omissions.UDPReusePort {
			builder.WriteString(" reuseport")
		}
	}
	if rule.TLSMode == "terminate" {
		builder.WriteString(" ssl")
	}
	if rule.AcceptProxyProtocol {
		builder.WriteString(" proxy_protocol")
	}
	builder.WriteString(";\n")
	if rule.TLSMode == "terminate" {
		cert, ok := certs[rule.CertificateID]
		if !ok {
			return "", fmt.Errorf("Stream 规则 %s 引用的证书不存在", rule.Name)
		}
		certFile, keyFile := m.certificateFiles(cert.ID)
		if err := requireFiles(certFile, keyFile); err != nil {
			return "", err
		}
		fmt.Fprintf(&builder, "    ssl_certificate %s;\n    ssl_certificate_key %s;\n", nginxQuote(certFile), nginxQuote(keyFile))
	}
	if rule.TLSMode == "passthrough" {
		builder.WriteString("    ssl_preread on;\n")
	}
	for _, proxy := range rule.TrustedProxies {
		fmt.Fprintf(&builder, "    set_real_ip_from %s;\n", proxy)
	}
	for _, item := range rule.Allow {
		fmt.Fprintf(&builder, "    allow %s;\n", item)
	}
	for _, item := range rule.Deny {
		fmt.Fprintf(&builder, "    deny %s;\n", item)
	}
	target := streamTarget(pools, rule.UpstreamPoolID, rule.UpstreamHost, rule.UpstreamPort)
	if rule.TLSMode == "passthrough" && len(rule.SNIRoutes) > 0 {
		target = "$fnproxy_stream_backend_" + rule.ID
	}
	fmt.Fprintf(&builder, "    proxy_pass %s;\n", target)
	if rule.Omissions == nil || !rule.Omissions.ConnectTimeout || rule.ConnectTimeoutSeconds != 60 {
		fmt.Fprintf(&builder, "    proxy_connect_timeout %ds;\n", rule.ConnectTimeoutSeconds)
	}
	if rule.Omissions == nil || !rule.Omissions.ProxyTimeout || rule.ProxyTimeoutSeconds != 600 {
		fmt.Fprintf(&builder, "    proxy_timeout %ds;\n", rule.ProxyTimeoutSeconds)
	}
	if rule.Protocol == "udp" && rule.UDPResponses > 0 {
		fmt.Fprintf(&builder, "    proxy_responses %d;\n", rule.UDPResponses)
	}
	if rule.ProxyProtocol {
		builder.WriteString("    proxy_protocol on;\n")
	}
	if rule.MaxConnections > 0 {
		fmt.Fprintf(&builder, "    limit_conn fnproxy_stream_conn_%s %d;\n", rule.ID, rule.MaxConnections)
	}
	if rule.AccessLog && settings.MenuEnabled("logs") {
		fmt.Fprintf(&builder, "    access_log %s fnproxy_stream;\n", nginxQuote(m.paths.NginxStreamLog))
	}
	if rule.AccessLog && settings.MenuEnabled("errors") {
		fmt.Fprintf(&builder, "    access_log %s fnproxy_stream_metrics_%s buffer=32k flush=1s;\n", nginxQuote(m.paths.StreamMetricsLog()), rule.ID)
	} else if !rule.AccessLog || !settings.MenuEnabled("logs") {
		if rule.Omissions == nil || !rule.Omissions.AccessLog || rule.AccessLog {
			builder.WriteString("    access_log off;\n")
		}
	}
	builder.WriteString("}\n")
	return withConfigComments(builder.String(), rule.Comments), nil
}

func effectiveWorkerConnections(settings Settings) int {
	value := settings.WorkerConnections
	if settings.WorkerRlimitNofile > 0 {
		return value
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err == nil && limit.Cur > 0 && uint64(value) > limit.Cur {
		return int(limit.Cur)
	}
	return value
}

func boolDirective(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func renderTLSCiphers(settings domain.TLSSettings) string {
	if strings.TrimSpace(settings.Ciphers) == "" {
		return ""
	}
	return fmt.Sprintf("ssl_ciphers %s;", nginxQuote(settings.Ciphers))
}

func renderTLSAdvanced(settings domain.TLSSettings) string {
	var lines []string
	if settings.OCSPStapling {
		lines = append(lines, "ssl_stapling on;", "ssl_stapling_verify on;")
	}
	if settings.ClientVerify != "off" {
		lines = append(lines,
			"ssl_client_certificate "+nginxQuote(settings.ClientCAFile)+";",
			"ssl_verify_client "+settings.ClientVerify+";",
			fmt.Sprintf("ssl_verify_depth %d;", settings.ClientVerifyDepth),
		)
	}
	return strings.Join(lines, "\n    ")
}

func renderRealIP(settings domain.RealIPSettings) string {
	if !settings.Enabled {
		return ""
	}
	var lines []string
	for _, proxy := range settings.TrustedProxies {
		lines = append(lines, "    set_real_ip_from "+proxy+";")
	}
	lines = append(lines, "    real_ip_header "+settings.Header+";", "    real_ip_recursive "+boolDirective(settings.Recursive)+";")
	return strings.Join(lines, "\n")
}

// RenderHTTPMap is shared by configuration generation and lossless import checks.
func RenderHTTPMap(item domain.MapDefinition) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "map %s %s {\n", item.Source, item.Variable)
	if item.Hostnames {
		builder.WriteString("    hostnames;\n")
	}
	fmt.Fprintf(&builder, "    default %s;\n", nginxDirectiveQuote(item.Default))
	for _, entry := range item.Entries {
		fmt.Fprintf(&builder, "    %s %s;\n", nginxDirectiveQuote(entry.Key), nginxDirectiveQuote(entry.Value))
	}
	builder.WriteString("}\n")
	return builder.String()
}

func renderHTTPPrelude(state State, cacheRoot string) string {
	var builder strings.Builder
	for _, item := range state.Settings.Routing.Maps {
		builder.WriteString(RenderHTTPMap(item))
		builder.WriteByte('\n')
	}
	for _, item := range state.Settings.Routing.Geos {
		source := ""
		if item.Source != "" {
			source = item.Source + " "
		}
		fmt.Fprintf(&builder, "geo %s%s {\n", source, item.Variable)
		fmt.Fprintf(&builder, "    default %s;\n", nginxDirectiveQuote(item.Default))
		for _, entry := range item.Entries {
			fmt.Fprintf(&builder, "    %s %s;\n", entry.Key, nginxDirectiveQuote(entry.Value))
		}
		builder.WriteString("}\n\n")
	}
	for _, item := range state.Settings.Routing.Splits {
		fmt.Fprintf(&builder, "split_clients %s %s {\n", nginxDirectiveQuote(item.Source), item.Variable)
		for _, entry := range item.Entries {
			fmt.Fprintf(&builder, "    %s %s;\n", entry.Key, nginxDirectiveQuote(entry.Value))
		}
		builder.WriteString("}\n\n")
	}
	for _, pool := range state.UpstreamPools {
		if pool.Protocol != "http" {
			continue
		}
		builder.WriteString(renderUpstream(pool))
	}
	for _, rule := range state.Rules {
		if !rule.Enabled {
			continue
		}
		if rule.RateLimit.Enabled {
			fmt.Fprintf(&builder, "limit_req_zone $binary_remote_addr zone=fnproxy_req_%s:1m rate=%dr/s;\n", rule.ID, rule.RateLimit.RequestsPerSecond)
			if rule.RateLimit.Connections > 0 {
				fmt.Fprintf(&builder, "limit_conn_zone $binary_remote_addr zone=fnproxy_conn_%s:1m;\n", rule.ID)
			}
		}
		cacheItems := []struct {
			id    string
			cache domain.CacheSettings
		}{{rule.ID, rule.RootLocation.Cache}}
		for _, location := range rule.Locations {
			if !location.Enabled {
				continue
			}
			cacheItems = append(cacheItems, struct {
				id    string
				cache domain.CacheSettings
			}{rule.ID + "_" + location.ID, location.Settings.Cache})
		}
		for _, item := range cacheItems {
			if item.cache.Enabled {
				fmt.Fprintf(&builder, "proxy_cache_path %s levels=1:2 keys_zone=fnproxy_cache_%s:%dm max_size=%dm inactive=%dm use_temp_path=off;\n", nginxQuote(filepath.Join(cacheRoot, item.id)), item.id, item.cache.KeysZoneMB, item.cache.MaxSizeMB, item.cache.InactiveMinutes)
			}
		}
	}
	return builder.String()
}

func (m *Manager) renderDefaultServer(item struct {
	port  int
	tls   bool
	rules []ProxyRule
}, certs map[string]CertificateMeta, family string) (string, error) {
	var builder strings.Builder
	builder.WriteString("server {\n")
	if item.tls {
		if len(item.rules) == 0 {
			return "", errors.New("HTTPS 监听端口缺少可用证书")
		}
		cert, ok := certs[item.rules[0].CertificateID]
		if !ok {
			return "", errors.New("默认 HTTPS 站点找不到证书")
		}
		certFile, keyFile := m.certificateFiles(cert.ID)
		if err := requireFiles(certFile, keyFile); err != nil {
			return "", err
		}
		writeHTTPListeners(&builder, family, item.port, " ssl default_server")
		builder.WriteString("    http2 on;\n")
		fmt.Fprintf(&builder, "    ssl_certificate %s;\n", nginxQuote(certFile))
		fmt.Fprintf(&builder, "    ssl_certificate_key %s;\n", nginxQuote(keyFile))
	} else {
		writeHTTPListeners(&builder, family, item.port, " default_server")
	}
	builder.WriteString("    server_name _;\n")
	builder.WriteString("    return 404;\n")
	builder.WriteString("}\n")
	return builder.String(), nil
}

func (m *Manager) renderRuleServer(rule ProxyRule, certs map[string]CertificateMeta, pools map[string]domain.UpstreamPool, instances ...domain.WAFInstance) (string, error) {
	var builder strings.Builder
	catchAll := len(rule.Domains) == 1 && rule.Domains[0] == "*"
	builder.WriteString("server {\n")
	listenSuffix := ""
	if rule.TLS {
		listenSuffix += " ssl"
	}
	if catchAll {
		listenSuffix += " default_server"
	}
	for _, family := range domain.ListenFamilies(rule.ListenType) {
		host := rule.ListenIPv4
		if family == "ipv6" {
			host = rule.ListenIPv6
			if host == "" {
				host = "::"
			}
			host = "[" + host + "]"
		}
		if host != "" {
			host += ":"
		}
		fmt.Fprintf(&builder, "    listen %s%d%s;\n", host, rule.ListenPort, listenSuffix)
	}
	if rule.DefaultType != "" {
		fmt.Fprintf(&builder, "    default_type %s;\n", rule.DefaultType)
	}
	if (rule.TLS && rule.HTTP2) || (!rule.TLS && rule.CleartextHTTP2) {
		builder.WriteString("    http2 on;\n")
	}
	serverNames := rule.Domains
	if catchAll {
		serverNames = []string{"_"}
	}
	fmt.Fprintf(&builder, "    server_name %s;\n", strings.Join(serverNames, " "))
	fmt.Fprintf(&builder, "    set $fnproxy_rule_id %s;\n", nginxQuote(rule.ID))
	var waf *domain.WAFInstance
	for _, instance := range instances {
		for _, site := range instance.Sites {
			if site == rule.ID {
				waf = &instance
				if err := m.writeWAF(&builder, instance, rule); err != nil {
					return "", err
				}
			}
		}
	}
	if rule.Authentication.Enabled {
		authLocation := "/_nginx_web_internal_auth_" + rule.ID
		fmt.Fprintf(&builder, "    auth_request %s;\n", authLocation)
		fmt.Fprintf(&builder, "\n    location = %s {\n", authLocation)
		builder.WriteString("        internal;\n")
		builder.WriteString("        auth_request off;\n")
		builder.WriteString("        proxy_pass_request_body off;\n")
		builder.WriteString("        proxy_set_header Content-Length \"\";\n")
		builder.WriteString("        proxy_set_header Authorization $http_authorization;\n")
		proxyTarget := fmt.Sprintf("http://unix:%s:/internal/basic-auth/%s", m.paths.SocketPath, rule.Authentication.ProfileID)
		fmt.Fprintf(&builder, "        proxy_pass %s;\n", nginxQuote(proxyTarget))
		builder.WriteString("    }\n")
	}

	if rule.TLS {
		cert, ok := certs[rule.CertificateID]
		if !ok {
			return "", fmt.Errorf("规则 %s 引用的证书不存在", rule.Name)
		}
		certFile, keyFile := m.certificateFiles(cert.ID)
		if err := requireFiles(certFile, keyFile); err != nil {
			return "", fmt.Errorf("规则 %s: %w", rule.Name, err)
		}
		fmt.Fprintf(&builder, "    ssl_certificate %s;\n", nginxQuote(certFile))
		fmt.Fprintf(&builder, "    ssl_certificate_key %s;\n", nginxQuote(keyFile))
	}

	bodySize, err := rule.RequestBodySize()
	if err != nil {
		return "", err
	}
	if !rule.InheritNginxBodySize || bodySize != "1m" {
		fmt.Fprintf(&builder, "    client_max_body_size %s;\n", bodySize)
	}

	if rule.RedirectToHTTPS {
		targetPort := ""
		if rule.RedirectHTTPSPort != 443 {
			targetPort = ":" + strconv.Itoa(rule.RedirectHTTPSPort)
		}
		fmt.Fprintf(&builder, "    return 308 https://$host%s$request_uri;\n", targetPort)
		builder.WriteString("}\n")
		return withConfigComments(builder.String(), rule.Comments), nil
	}

	if err := m.renderHTTPLocation(&builder, rule, "/", "prefix", rule.RootLocation, rule.ID, waf, 0, pools); err != nil {
		return "", err
	}
	for index, location := range rule.Locations {
		if !location.Enabled {
			continue
		}
		if err := m.renderHTTPLocation(&builder, rule, location.Path, location.Match, location.Settings, rule.ID+"_"+location.ID, waf, index+1, pools); err != nil {
			return "", err
		}
	}
	builder.WriteString("}\n")
	return withConfigComments(builder.String(), rule.Comments), nil
}

func (m *Manager) renderHTTPLocation(builder *strings.Builder, rule ProxyRule, path, match string, settings domain.LocationSettings, cacheID string, waf *domain.WAFInstance, branch int, pools map[string]domain.UpstreamPool) error {
	prefix := ""
	switch match {
	case "exact":
		prefix = "= "
	case "priority_prefix":
		prefix = "^~ "
	case "regex_i":
		prefix = "~* "
	case "regex":
		prefix = "~ "
	}
	fmt.Fprintf(builder, "\n    location %s%s {\n", prefix, nginxDirectiveQuote(path))
	if waf != nil {
		if settings.BackendType == "proxy" || settings.BackendType == "" {
			target := strconv.Itoa(branch)
			m.writeInspectorProxy(builder, *waf, rule, target)
			fmt.Fprintf(builder, "    }\n    location @fnproxy_checked_%s {\n", target)
		} else {
			builder.WriteString("        error_page 418 = @fnproxy_inspect;\n        if ($fnproxy_waf_checked = 0) { return 418; }\n")
		}
	}
	if settings.DefaultType != "" {
		fmt.Fprintf(builder, "        default_type %s;\n", settings.DefaultType)
	}
	if c := settings.ConditionalReturn; c != nil {
		fmt.Fprintf(builder, "        if (%s = %s) { return %d %s; }\n", c.Variable, c.Equals, c.Code, nginxDirectiveQuote(c.Text))
	}
	if settings.LimitReqZone != "" {
		fmt.Fprintf(builder, "        limit_req zone=%s;\n", settings.LimitReqZone)
	}
	if settings.LimitReqStatus != 0 {
		fmt.Fprintf(builder, "        limit_req_status %d;\n", settings.LimitReqStatus)
	}
	for _, rewrite := range settings.Rewrites {
		fmt.Fprintf(builder, "        rewrite %s %s %s;\n", nginxDirectiveQuote(rewrite.Pattern), nginxDirectiveQuote(rewrite.Replacement), rewrite.Flag)
	}
	for _, address := range settings.Allow {
		fmt.Fprintf(builder, "        allow %s;\n", address)
	}
	for _, address := range settings.Deny {
		fmt.Fprintf(builder, "        deny %s;\n", address)
	}
	if settings.BasicAuth {
		fmt.Fprintf(builder, "        auth_basic %s;\n", nginxQuote(settings.BasicAuthRealm))
		fmt.Fprintf(builder, "        auth_basic_user_file %s;\n", nginxQuote(settings.BasicAuthFile))
	}
	if settings.AuthRequest != "" {
		fmt.Fprintf(builder, "        auth_request %s;\n", nginxDirectiveQuote(settings.AuthRequest))
	}
	if settings.SecureLink.Enabled {
		fmt.Fprintf(builder, "        secure_link $arg_%s,$arg_expires;\n", settings.SecureLink.Argument)
		fmt.Fprintf(builder, "        secure_link_md5 \"$secure_link_expires$uri %s\";\n", escapeNginxQuoted(settings.SecureLink.Secret))
		builder.WriteString("        if ($secure_link = \"\") { return 403; }\n")
		builder.WriteString("        if ($secure_link = \"0\") { return 410; }\n")
	}
	if settings.DAV.Enabled {
		fmt.Fprintf(builder, "        dav_methods %s;\n", strings.Join(settings.DAV.Methods, " "))
		if settings.DAV.CreateFullPutPath {
			builder.WriteString("        create_full_put_path on;\n")
		}
		fmt.Fprintf(builder, "        min_delete_depth %d;\n", settings.DAV.MinDeleteDepth)
	}
	for _, filter := range settings.SubFilters {
		fmt.Fprintf(builder, "        sub_filter %s %s;\n", nginxQuote(filter.Search), nginxQuote(filter.Replacement))
	}
	if len(settings.SubFilters) > 0 {
		fmt.Fprintf(builder, "        sub_filter_once %s;\n", onOff(settings.SubFilterOnce))
		extraTypes := make([]string, 0, len(settings.SubFilterTypes))
		for _, mimeType := range settings.SubFilterTypes {
			if mimeType != "text/html" {
				extraTypes = append(extraTypes, mimeType)
			}
		}
		if len(extraTypes) > 0 {
			fmt.Fprintf(builder, "        sub_filter_types %s;\n", strings.Join(extraTypes, " "))
		}
	}
	if settings.AdditionBefore != "" {
		fmt.Fprintf(builder, "        add_before_body %s;\n", nginxDirectiveQuote(settings.AdditionBefore))
	}
	if settings.AdditionAfter != "" {
		fmt.Fprintf(builder, "        add_after_body %s;\n", nginxDirectiveQuote(settings.AdditionAfter))
	}
	if settings.Mirror != "" {
		fmt.Fprintf(builder, "        mirror %s;\n", nginxDirectiveQuote(settings.Mirror))
		fmt.Fprintf(builder, "        mirror_request_body %s;\n", onOff(settings.MirrorRequestBody))
	}
	if settings.SSI {
		builder.WriteString("        ssi on;\n")
	}
	if len(settings.ValidReferers) > 0 {
		referers := strings.Join(settings.ValidReferers, " ")
		if settings.NativeRefererArgs {
			referers = nginxArguments(settings.ValidReferers)
		}
		fmt.Fprintf(builder, "        valid_referers %s;\n", referers)
		if settings.DenyInvalidReferer {
			builder.WriteString("        if ($invalid_referer) { return 403; }\n")
		}
	}
	for _, header := range settings.ResponseHeaders {
		always := ""
		if header.Always {
			always = " always"
		}
		fmt.Fprintf(builder, "        add_header %s %s%s;\n", header.Name, nginxDirectiveQuote(header.Value), always)
	}

	if settings.Expires != "" && (settings.BackendType == "proxy" || settings.BackendType == "static") {
		fmt.Fprintf(builder, "        expires %s;\n", settings.Expires)
	}
	switch settings.BackendType {
	case "static":
		directive := "root"
		if settings.StaticAlias {
			directive = "alias"
		}
		fmt.Fprintf(builder, "        %s %s;\n", directive, nginxQuote(settings.StaticPath))
		if len(settings.IndexFiles) > 0 {
			fmt.Fprintf(builder, "        index %s;\n", nginxArguments(settings.IndexFiles))
		}
		for _, code := range []int{403, 404} {
			if page, ok := settings.ErrorPages[code]; ok {
				mode := ""
				if page.UseTargetStatus {
					mode = " ="
				}
				fmt.Fprintf(builder, "        error_page %d%s %s;\n", code, mode, nginxArguments([]string{page.Path}))
			}
		}
		if settings.AutoIndex {
			builder.WriteString("        autoindex on;\n")
			if settings.AutoIndexFormat != "" {
				fmt.Fprintf(builder, "        autoindex_format %s;\n", settings.AutoIndexFormat)
			}
			if settings.AutoIndexExactSize != nil {
				fmt.Fprintf(builder, "        autoindex_exact_size %s;\n", onOff(*settings.AutoIndexExactSize))
			}
			if settings.AutoIndexLocaltime != nil {
				fmt.Fprintf(builder, "        autoindex_localtime %s;\n", onOff(*settings.AutoIndexLocaltime))
			}
			builder.WriteString("        charset utf-8;\n")
		}
		if len(settings.TryFiles) > 0 {
			quoted := make([]string, 0, len(settings.TryFiles))
			for _, value := range settings.TryFiles {
				quoted = append(quoted, nginxDirectiveQuote(value))
			}
			fmt.Fprintf(builder, "        try_files %s;\n", strings.Join(quoted, " "))
		}
	case "return":
		if settings.ReturnTarget == "" {
			fmt.Fprintf(builder, "        return %d;\n", settings.ReturnCode)
		} else {
			fmt.Fprintf(builder, "        return %d %s;\n", settings.ReturnCode, nginxDirectiveQuote(settings.ReturnTarget))
		}
	case "grpc":
		grpcScheme := "grpc"
		if settings.UpstreamScheme == "https" {
			grpcScheme = "grpcs"
		}
		fmt.Fprintf(builder, "        grpc_pass %s;\n", renderHTTPBackend(pools, settings, grpcScheme))
	case "fastcgi":
		fmt.Fprintf(builder, "        fastcgi_pass %s;\n", renderHTTPBackend(pools, settings, ""))
		if settings.GatewayParams != nil {
			writeGatewayParams(builder, settings.BackendType, *settings.GatewayParams)
			break
		}
		builder.WriteString("        fastcgi_param QUERY_STRING $query_string;\n")
		builder.WriteString("        fastcgi_param REQUEST_METHOD $request_method;\n")
		builder.WriteString("        fastcgi_param CONTENT_TYPE $content_type;\n")
		builder.WriteString("        fastcgi_param CONTENT_LENGTH $content_length;\n")
		builder.WriteString("        fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\n")
		builder.WriteString("        fastcgi_param REQUEST_URI $request_uri;\n")
		builder.WriteString("        fastcgi_param SERVER_PROTOCOL $server_protocol;\n")
		builder.WriteString("        fastcgi_param REMOTE_ADDR $remote_addr;\n")
		builder.WriteString("        fastcgi_param SERVER_NAME $server_name;\n")
	case "uwsgi":
		fmt.Fprintf(builder, "        uwsgi_pass %s;\n", renderHTTPBackend(pools, settings, ""))
		if settings.GatewayParams != nil {
			writeGatewayParams(builder, settings.BackendType, *settings.GatewayParams)
			break
		}
		builder.WriteString("        uwsgi_param QUERY_STRING $query_string;\n")
		builder.WriteString("        uwsgi_param REQUEST_METHOD $request_method;\n")
		builder.WriteString("        uwsgi_param CONTENT_TYPE $content_type;\n")
		builder.WriteString("        uwsgi_param CONTENT_LENGTH $content_length;\n")
		builder.WriteString("        uwsgi_param REQUEST_URI $request_uri;\n")
		builder.WriteString("        uwsgi_param SERVER_PROTOCOL $server_protocol;\n")
		builder.WriteString("        uwsgi_param REMOTE_ADDR $remote_addr;\n")
		builder.WriteString("        uwsgi_param SERVER_NAME $server_name;\n")
	case "scgi":
		fmt.Fprintf(builder, "        scgi_pass %s;\n", renderHTTPBackend(pools, settings, ""))
		if settings.GatewayParams != nil {
			writeGatewayParams(builder, settings.BackendType, *settings.GatewayParams)
			break
		}
		builder.WriteString("        scgi_param CONTENT_LENGTH $content_length;\n")
		builder.WriteString("        scgi_param SCGI 1;\n")
		builder.WriteString("        scgi_param REQUEST_METHOD $request_method;\n")
		builder.WriteString("        scgi_param REQUEST_URI $request_uri;\n")
		builder.WriteString("        scgi_param QUERY_STRING $query_string;\n")
		builder.WriteString("        scgi_param SERVER_PROTOCOL $server_protocol;\n")
		builder.WriteString("        scgi_param REMOTE_ADDR $remote_addr;\n")
	case "memcached":
		builder.WriteString("        set $memcached_key $uri;\n")
		fmt.Fprintf(builder, "        memcached_pass %s;\n", renderHTTPBackend(pools, settings, ""))
	case "access": // Access directives above use the inherited content handler.
	case "status":
		builder.WriteString("        stub_status;\n")
	default:
		target := renderHTTPBackend(pools, settings, settings.UpstreamScheme)
		if settings.UpstreamPath != "" {
			if waf == nil {
				target += settings.UpstreamPath
			} else {
				// Nginx forbids a URI in a named proxy location. Apply the same
				// prefix replacement after inspection, retaining the query string.
				pattern := "(?s)^" + regexp.QuoteMeta(path) + "(.*)$"
				fmt.Fprintf(builder, "        rewrite %s %s$1 break;\n", nginxDirectiveQuote(pattern), settings.UpstreamPath)
			}
		}
		fmt.Fprintf(builder, "        proxy_pass %s;\n", target)
		if redirect := settings.ProxyRedirect; redirect != nil && redirect.PoolID == settings.UpstreamPoolID {
			if redirect.Disabled {
				builder.WriteString("        proxy_redirect off;\n")
			} else {
				// Match Nginx's default redirect translation for the pre-import upstream name.
				from := settings.UpstreamScheme + "://" + redirect.OriginalHost
				to := path
				if settings.UpstreamPath == "" {
					from += "/"
					to = "/"
				} else {
					from += settings.UpstreamPath
				}
				fmt.Fprintf(builder, "        proxy_redirect %s %s;\n", nginxDirectiveQuote(from), nginxDirectiveQuote(to))
			}
		}
		m.renderProxySettings(builder, rule, settings, cacheID)
	}
	builder.WriteString("    }\n")
	return nil
}

func renderHTTPBackend(pools map[string]domain.UpstreamPool, settings domain.LocationSettings, scheme string) string {
	if settings.UpstreamPoolID != "" {
		backend := pools[settings.UpstreamPoolID].ConfigName()
		if scheme != "" {
			return scheme + "://" + backend
		}
		return backend
	}
	host := settings.UpstreamHost
	if net.ParseIP(host) != nil && strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	backend := fmt.Sprintf("%s:%d", host, settings.UpstreamPort)
	if scheme != "" {
		return scheme + "://" + backend
	}
	return backend
}

func renderRateLimits(builder *strings.Builder, rule ProxyRule) {
	if rule.RateLimit.Enabled {
		fmt.Fprintf(builder, "        limit_req zone=fnproxy_req_%s burst=%d%s;\n", rule.ID, rule.RateLimit.Burst, map[bool]string{true: " nodelay", false: ""}[rule.RateLimit.NoDelay])
		if rule.RateLimit.Connections > 0 {
			fmt.Fprintf(builder, "        limit_conn fnproxy_conn_%s %d;\n", rule.ID, rule.RateLimit.Connections)
		}
		if rule.RateLimit.DownloadKBps > 0 {
			fmt.Fprintf(builder, "        limit_rate %dk;\n", rule.RateLimit.DownloadKBps)
		}
	}
}

func (m *Manager) renderProxySettings(builder *strings.Builder, rule ProxyRule, settings domain.LocationSettings, cacheID string) {
	version := settings.ProxyHTTPVersion
	if version == "" {
		version = "1.1"
	}
	if !settings.InheritProxyDefaults || settings.ProxyHTTPVersion != "" {
		fmt.Fprintf(builder, "        proxy_http_version %s;\n", version)
	}
	if !settings.ExplicitProxyHeaders {
		if rule.PreserveHost {
			builder.WriteString("        proxy_set_header Host $fnproxy_client_host;\n")
		} else {
			builder.WriteString("        proxy_set_header Host $proxy_host;\n")
		}
		builder.WriteString("        proxy_set_header X-Real-IP $remote_addr;\n")
		builder.WriteString("        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n")
		builder.WriteString("        proxy_set_header X-Forwarded-Proto $scheme;\n")
		builder.WriteString("        proxy_set_header X-Forwarded-Host $fnproxy_client_host;\n")
		builder.WriteString("        proxy_set_header X-Forwarded-Port $server_port;\n")
		if rule.WebSocket {
			builder.WriteString("        proxy_set_header Upgrade $http_upgrade;\n")
			builder.WriteString("        proxy_set_header Connection $connection_upgrade;\n")
		} else {
			builder.WriteString("        proxy_set_header Connection \"\";\n")
		}
	}
	for _, header := range settings.RequestHeaders {
		fmt.Fprintf(builder, "        proxy_set_header %s %s;\n", header.Name, nginxDirectiveQuote(header.Value))
	}
	if rule.Authentication.Enabled && !rule.Authentication.ForwardAuthorization {
		builder.WriteString("        proxy_set_header Authorization \"\";\n")
	}
	// Auto-imported locations inherit absent directives from the surrounding
	// Nginx context. Explicit location values and rule-level edits still apply.
	writeTimeout := func(name string, local, parent int) {
		if local == 0 {
			if settings.InheritProxyDefaults && parent == 60 {
				return
			}
			local = parent
		}
		fmt.Fprintf(builder, "        %s %ds;\n", name, local)
	}
	writeTimeout("proxy_connect_timeout", settings.ConnectTimeoutSeconds, rule.ConnectTimeoutSeconds)
	writeTimeout("proxy_read_timeout", settings.ReadTimeoutSeconds, rule.ReadTimeoutSeconds)
	writeTimeout("proxy_send_timeout", settings.SendTimeoutSeconds, rule.SendTimeoutSeconds)
	if settings.ProxyBuffering != nil {
		fmt.Fprintf(builder, "        proxy_buffering %s;\n", onOff(*settings.ProxyBuffering))
	} else if rule.Streaming || rule.WebSocket {
		builder.WriteString("        proxy_buffering off;\n")
	}
	if settings.ProxyRequestBuffering != nil {
		fmt.Fprintf(builder, "        proxy_request_buffering %s;\n", onOff(*settings.ProxyRequestBuffering))
	} else if rule.Streaming {
		builder.WriteString("        proxy_request_buffering off;\n")
	}
	renderRateLimits(builder, rule)
	if settings.Cache.Enabled {
		fmt.Fprintf(builder, "        proxy_cache fnproxy_cache_%s;\n", cacheID)
		fmt.Fprintf(builder, "        proxy_cache_valid %ds;\n", settings.Cache.ValidSeconds)
		if settings.Cache.SliceKB == 0 {
			fmt.Fprintf(builder, "        proxy_cache_key %s;\n", nginxDirectiveQuote(settings.Cache.Key))
		}
		if len(settings.Cache.Bypass) > 0 {
			fmt.Fprintf(builder, "        proxy_cache_bypass %s;\n", nginxArguments(settings.Cache.Bypass))
			fmt.Fprintf(builder, "        proxy_no_cache %s;\n", nginxArguments(settings.Cache.Bypass))
		}
		if settings.Cache.UseStale {
			builder.WriteString("        proxy_cache_use_stale error timeout updating http_500 http_502 http_503 http_504;\n")
		}
		if settings.Cache.SliceKB > 0 {
			fmt.Fprintf(builder, "        slice %dk;\n", settings.Cache.SliceKB)
			builder.WriteString("        proxy_set_header Range $slice_range;\n")
			builder.WriteString("        proxy_cache_key \"$scheme$request_method$host$request_uri$slice_range\";\n")
		}
	}
	if settings.UpstreamScheme == "https" {
		fmt.Fprintf(builder, "        proxy_ssl_server_name %s;\n", onOff(settings.ProxySSLServerName == nil || *settings.ProxySSLServerName))
		sslName := settings.UpstreamHost
		if settings.UpstreamPoolID != "" {
			sslName = "$host"
		}
		fmt.Fprintf(builder, "        proxy_ssl_name %s;\n", sslName)
		if rule.VerifyUpstreamTLS {
			caBundle := "/etc/ssl/certs/ca-certificates.crt"
			fmt.Fprintf(builder, "        proxy_ssl_trusted_certificate %s;\n", nginxQuote(caBundle))
			builder.WriteString("        proxy_ssl_verify on;\n")
			builder.WriteString("        proxy_ssl_verify_depth 5;\n")
		} else {
			builder.WriteString("        proxy_ssl_verify off;\n")
		}
	}
}

func (m *Manager) certificateFiles(id string) (string, string) {
	base := filepath.Join(m.paths.CertificateDir, id)
	return filepath.Join(base, "fullchain.pem"), filepath.Join(base, "privkey.pem")
}

func requireFiles(paths ...string) error {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("缺少文件 %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s 不是普通文件", path)
		}
	}
	return nil
}

func nginxQuote(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`)
	return `"` + replacer.Replace(value) + `"`
}

// Quote only arguments that need it, keeping Nginx variable expansion intact.
func nginxArguments(values []string) string {
	args := make([]string, len(values))
	for i, value := range values {
		args[i] = value
		if value == "" || strings.ContainsAny(value, " \t\n\r\\\"'{};#") {
			args[i] = nginxDirectiveQuote(value)
		}
	}
	return strings.Join(args, " ")
}

func writeGatewayParams(b *strings.Builder, protocol string, params []domain.HeaderSetting) {
	for _, p := range params {
		fmt.Fprintf(b, "        %s_param %s %s;\n", protocol, p.Name, nginxDirectiveQuote(p.Value))
	}
}

func nginxDirectiveQuote(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + replacer.Replace(value) + `"`
}

func escapeNginxQuoted(value string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(value)
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func ensureTrailingSlash(path string) string {
	if strings.HasSuffix(path, string(os.PathSeparator)) {
		return path
	}
	return path + string(os.PathSeparator)
}

func writeHTTPListeners(builder *strings.Builder, listenType string, port int, suffix string) {
	for _, family := range domain.ListenFamilies(listenType) {
		if family == "ipv6" {
			fmt.Fprintf(builder, "    listen [::]:%d%s;\n", port, suffix)
		} else {
			fmt.Fprintf(builder, "    listen %d%s;\n", port, suffix)
		}
	}
}
