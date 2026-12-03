package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var customConfigNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,78}\.(conf|stream)$`)

func ValidateCustomConfigName(name string) error {
	if !customConfigNamePattern.MatchString(name) {
		return fmt.Errorf("自定义配置文件名 %q 不合法，请用字母或数字开头，主体限 1 到 79 个英文字母、数字、点、下划线或连字符，并以 .conf 或 .stream 结尾", name)
	}
	return nil
}

func (s *State) HasCustomConfig(name string) bool {
	for _, file := range s.CustomConfigs {
		if file.Name == name {
			return true
		}
	}
	return false
}

func ValidateCustomConfigs(configs []CustomConfig) error {
	if len(configs) > 100 {
		return errors.New("自定义配置文件最多支持 100 个")
	}
	seen := make(map[string]struct{}, len(configs))
	for _, config := range configs {
		if err := ValidateCustomConfigName(config.Name); err != nil {
			return err
		}
		key := strings.ToLower(config.Name)
		if _, exists := seen[key]; exists {
			return errors.New("存在重复的自定义配置文件名")
		}
		seen[key] = struct{}{}
		if strings.TrimSpace(config.Content) == "" {
			return fmt.Errorf("自定义配置文件 %q 不能为空", config.Name)
		}
		if _, err := config.RuntimeContent(); err != nil {
			return err
		}
		if len(config.Content) > 1024*1024 {
			return fmt.Errorf("自定义配置文件 %q 不能超过 1 MB", config.Name)
		}
	}
	return nil
}
