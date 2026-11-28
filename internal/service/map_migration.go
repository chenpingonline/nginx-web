package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/chenpingonline/nginx-web/internal/domain"
	"github.com/chenpingonline/nginx-web/internal/nginx"
)

type MapImportResult struct {
	domain.CustomConfig
	Moved    []string `json:"moved,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	NoFile   bool     `json:"no_file,omitempty"`
}

type MapSelection struct {
	Expected string `json:"expected_content"`
	Start    int    `json:"start"`
	Confirm  bool   `json:"confirm"`
}

func (s *AppService) ImportCustomFile(file domain.CustomConfig, save bool) (MapImportResult, error) {
	file.Name = strings.TrimSpace(file.Name)
	result := MapImportResult{CustomConfig: file}
	prepare := func(state *State) error {
		if err := domain.ValidateCustomConfigs([]domain.CustomConfig{file}); err != nil {
			return err
		}
		for _, existing := range state.CustomConfigs {
			if strings.EqualFold(existing.Name, file.Name) {
				return errors.New("存在重复的自定义配置文件名")
			}
		}
		if strings.HasSuffix(file.Name, ".conf") {
			if err := extractHTTPMaps(state, &result, nil); err != nil {
				return err
			}
		}
		if strings.TrimSpace(result.Content) == "" {
			result.NoFile = true
		} else {
			if !strings.HasSuffix(result.Content, "\n") {
				result.Content += "\n"
			}
			state.CustomConfigs = append(state.CustomConfigs, result.CustomConfig)
		}
		return nil
	}
	if save {
		err := s.updateState(prepare)
		return result, err
	}
	snapshot := s.store.Snapshot()
	err := prepare(&snapshot)
	return result, err
}

func (s *AppService) MigrateCustomMap(name string, selection MapSelection) (MapImportResult, error) {
	var result MapImportResult
	prepare := func(state *State) error {
		for i, file := range state.CustomConfigs {
			if file.Name != name {
				continue
			}
			if !strings.HasSuffix(name, ".conf") {
				return errors.New("只支持迁移 HTTP Map")
			}
			if file.Content != selection.Expected {
				return errors.New("源文件已更改，请刷新后重新选择 Map")
			}
			result = MapImportResult{CustomConfig: file}
			if err := extractHTTPMaps(state, &result, &selection.Start); err != nil {
				return err
			}
			if strings.TrimSpace(result.Content) == "" {
				// An explicit include may still reference this file by name.
				result.Content = "# Map 已迁移到全局设置。\n"
			}
			state.CustomConfigs[i] = result.CustomConfig
			return nil
		}
		return errors.New("找不到自定义配置文件")
	}
	if selection.Confirm {
		err := s.updateState(prepare)
		return result, err
	}
	snapshot := s.store.Snapshot()
	err := prepare(&snapshot)
	return result, err
}

func mapSourceOwners(state *State, file domain.CustomConfig, blocks []domain.HTTPVariableBlock) (map[string]string, []domain.CustomConfig) {
	owners := map[string]string{
		"$connection_upgrade": "Nginx 公共配置", "$fnproxy_client_host": "Nginx 公共配置",
		"$fnproxy_rule_id": "Nginx 公共配置", "$fnproxy_limit_policy": "Nginx 公共配置", "$fnproxy_waf_checked": "Nginx 公共配置",
	}
	for _, row := range state.Settings.Routing.Geos {
		owners[strings.ToLower(row.Variable)] = "全局 Geo"
	}
	for _, row := range state.Settings.Routing.Splits {
		owners[strings.ToLower(row.Variable)] = "全局 Split Clients"
	}
	var unreadable []domain.CustomConfig
	for _, other := range state.CustomConfigs {
		if other.Name == file.Name || !strings.HasSuffix(other.Name, ".conf") {
			continue
		}
		defs, err := domain.HTTPVariableBlocks(other.Content)
		if err != nil {
			unreadable = append(unreadable, other)
			continue
		}
		for _, d := range defs {
			owners[strings.ToLower(d.Variable)] = fmt.Sprintf("%s 第 %d 行", other.Name, d.Line)
		}
	}
	seen := map[string]int{}
	for _, d := range blocks {
		k := strings.ToLower(d.Variable)
		if first, ok := seen[k]; ok {
			owners[k] = fmt.Sprintf("同文件第 %d、%d 行", first, d.Line)
		} else {
			seen[k] = d.Line
		}
	}
	return owners, unreadable
}

// Snapshot checks and source removal run inside the same store update on save.
func extractHTTPMaps(state *State, result *MapImportResult, selected *int) error {
	file := result.CustomConfig
	blocks, err := domain.HTTPVariableBlocks(file.Content)
	if err != nil {
		if selected != nil {
			return err
		}
		if strings.Contains(file.Content, "map") {
			result.Warnings = append(result.Warnings, file.Name+" 无法解析，已保留原文："+err.Error())
		}
		return nil
	}
	if !slices.ContainsFunc(blocks, func(b domain.HTTPVariableBlock) bool { return b.Kind == "map" }) && selected == nil {
		return nil
	}
	owners, unreadable := mapSourceOwners(state, file, blocks)
	var remaining strings.Builder
	last := 0
	for _, block := range blocks {
		if block.Kind != "map" || (selected != nil && block.Start != *selected) {
			continue
		}
		reason := block.Issue
		if owner := owners[strings.ToLower(block.Variable)]; owner != "" {
			reason = "变量与" + owner + "中的定义冲突"
		}
		if reason == "" {
			for _, other := range unreadable {
				if strings.Contains(strings.ToLower(other.Content), strings.ToLower(block.Variable)) {
					reason = "无法核对 " + other.Name + " 中的同名变量"
					break
				}
			}
		}
		if reason == "" {
			if err := mergeHTTPMap(&state.Settings.Routing, block.Map); err != nil {
				reason = err.Error()
			}
		}
		if reason != "" {
			message := fmt.Sprintf("%s 第 %d 行 %s 已保留原文：%s", file.Name, block.Line, block.Variable, reason)
			if selected != nil {
				return errors.New(message)
			}
			result.Warnings = append(result.Warnings, message)
			continue
		}
		result.Moved = append(result.Moved, block.Variable)
		remaining.WriteString(file.Content[last:block.Start])
		last = block.End
	}
	if len(result.Moved) == 0 {
		if selected != nil {
			return errors.New("找不到所选的顶层 HTTP Map，请刷新后重试")
		}
		return nil
	}
	remaining.WriteString(file.Content[last:])
	result.Content = remaining.String()
	return nil
}

func sameHTTPMap(a, b domain.MapDefinition) bool {
	return strings.EqualFold(a.Variable, b.Variable) && a.Source == b.Source && a.Hostnames == b.Hostnames && a.Default == b.Default && slices.Equal(a.Entries, b.Entries)
}

func mergeHTTPMap(routing *domain.DynamicRoutingSettings, candidate domain.MapDefinition) error {
	rendered, err := domain.HTTPVariableBlocks(nginx.RenderHTTPMap(candidate))
	if err != nil || len(rendered) != 1 || rendered[0].Issue != "" || !sameHTTPMap(candidate, rendered[0].Map) {
		return errors.New("全局设置生成的 Map 与来源定义不一致")
	}
	matches := 0
	for _, m := range routing.Maps {
		if !strings.EqualFold(m.Variable, candidate.Variable) {
			continue
		}
		matches++
		if matches > 1 || !sameHTTPMap(m, candidate) {
			return errors.New("全局设置已有不同或重复的同名 Map")
		}
	}
	if matches == 1 {
		return nil
	}
	next := *routing
	next.Maps = append(next.Maps, candidate)
	if err := domain.ValidateRouting(next); err != nil {
		return err
	}
	*routing = next
	return nil
}
