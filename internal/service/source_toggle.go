package service

import (
	"errors"
	"strings"

	"github.com/chenpingonline/nginx-web/internal/domain"
)

func (s *AppService) ToggleSourceBlock(src ImportSource, enabled bool) (ApplyResult, error) {
	if err := domain.ValidateCustomConfigName(src.Name); err != nil {
		return ApplyResult{}, err
	}
	if !strings.HasSuffix(src.Name, ".conf") || src.Start < 0 || src.End <= src.Start || src.End > len(src.Expected) {
		return ApplyResult{}, errors.New("自定义 HTTP 配置块范围无效")
	}
	block := src.Expected[src.Start:src.End]
	return s.toggleApplied(enabled, func(draft, applied *State) error {
		for _, state := range []*State{draft, applied} {
			if !state.Settings.MenuEnabled("rules") || !state.Settings.MenuEnabled("config") {
				return errors.New("请先启用代理规则和配置管理")
			}
			var file *domain.CustomConfig
			for i := range state.CustomConfigs {
				if state.CustomConfigs[i].Name == src.Name {
					file = &state.CustomConfigs[i]
					break
				}
			}
			if file == nil {
				return errors.New("该自定义文件尚未应用或已移除，请检查配置")
			}
			start := src.Start
			if file.Content != src.Expected {
				if state == draft {
					return errors.New("源文件已更改，请刷新后重试")
				}
				// A raw site has no stable ID. Match an unchanged block in the
				// applied file only when its identity is unambiguous on both sides.
				if strings.Count(file.Content, block) != 1 || strings.Count(src.Expected, block) != 1 {
					return errors.New("无法唯一对应已应用的站点，请检查并应用该配置后再启停")
				}
				start = strings.Index(file.Content, block)
			}
			if err := file.SetSiteEnabled(start, start+len(block), enabled); err != nil {
				return err
			}
		}
		return nil
	})
}
