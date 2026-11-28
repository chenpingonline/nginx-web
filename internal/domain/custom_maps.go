package domain

import (
	"fmt"
	"strings"
)

// HTTPVariableBlock describes a declaration in the exact revision being edited.
type HTTPVariableBlock struct {
	Kind, Variable   string
	Start, End, Line int
	Map              MapDefinition
	Issue            string
}

var mapUnescape = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\'`, `'`, `\t`, "\t", `\r`, "\r", `\n`, "\n")

func HTTPVariableBlocks(text string) ([]HTTPVariableBlock, error) {
	var blocks []HTTPVariableBlock
	var active *HTTPVariableBlock
	var hasDefault, hasEntry, headerComment bool
	var literalKeys map[string]bool
	line, last := 1, 0
	_, err := scanCustomFile(text, nil, func(depth int, delim byte, start, end int, words []string) {
		if depth == 0 {
			if delim == '#' {
				if len(words) > 0 {
					headerComment = true
				}
				return
			}
			comment := headerComment
			headerComment = false
			if delim != '{' || len(words) == 0 {
				return
			}
			kind := words[0]
			if kind != "map" && kind != "geo" && kind != "split_clients" {
				return
			}
			line += strings.Count(text[last:start], "\n")
			last = start
			variable := words[len(words)-1]
			blocks = append(blocks, HTTPVariableBlock{Kind: kind, Variable: variable, Start: start, Line: line})
			active = &blocks[len(blocks)-1]
			if kind == "map" {
				active.Map = MapDefinition{Name: strings.TrimPrefix(variable, "$"), Variable: variable, Entries: []KeyValue{}}
				hasDefault, hasEntry = false, false
				literalKeys = make(map[string]bool)
				if len(words) != 3 {
					active.Issue = "Map 参数无法完整转换"
				} else {
					active.Map.Source = words[1]
				}
				if comment {
					active.Issue = "保留 Map 内的注释"
				}
			}
			return
		}
		if active == nil {
			return
		}
		if depth == 1 && delim == '}' {
			active.End = end
			active = nil
			return
		}
		if active.Kind != "map" || active.Issue != "" {
			return
		}
		if delim == '#' {
			active.Issue = "保留 Map 内的注释"
			return
		}
		if delim != ';' || len(words) == 0 {
			active.Issue = "Map 中有无法转换的配置块"
			return
		}
		key := mapUnescape.Replace(words[0])
		switch {
		case len(words) == 1 && key == "hostnames" && !hasEntry && !active.Map.Hostnames:
			active.Map.Hostnames = true
		case key == "include" || len(words) != 2:
			active.Issue = fmt.Sprintf("无法完整转换 %s 指令", key)
		case key == "default":
			if hasDefault {
				active.Issue = "存在重复的 default 条目"
				return
			}
			active.Map.Default = mapUnescape.Replace(words[1])
			hasDefault = true
		default:
			if !strings.HasPrefix(key, "~") {
				// Nginx matches literal keys case-insensitively and consumes a
				// leading backslash when matching a literal reserved word.
				literal := strings.TrimPrefix(key, `\`)
				// Nginx folds ASCII bytes; Unicode spelling is otherwise literal.
				literal = strings.Map(func(r rune) rune {
					if r >= 'A' && r <= 'Z' {
						return r + ('a' - 'A')
					}
					return r
				}, literal)
				if literalKeys[literal] {
					active.Issue = fmt.Sprintf("重复的匹配项 %q", key)
					return
				}
				literalKeys[literal] = true
			}
			active.Map.Entries = append(active.Map.Entries, KeyValue{Key: key, Value: mapUnescape.Replace(words[1])})
			hasEntry = true
		}
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}
