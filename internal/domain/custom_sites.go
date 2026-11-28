package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Site indexes count only top-level server blocks in this exact file revision.
// Byte ranges stay local to parsing and are never persisted across source edits.
type customSiteSpan struct {
	start, end int
	binding    string
}

func siteSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// Scan original bytes so surrounding comments, quoting and whitespace survive rendering.
// A # inside a word and delimiters inside quoted/escaped arguments are literal.
func customSites(text string, comment func(offset, count int)) ([]customSiteSpan, error) {
	return scanCustomFile(text, comment, nil)
}

// visit receives the original byte range and tokens at each delimiter. Tokens
// share the scanner's buffer and must be copied if retained.
func scanCustomFile(text string, comment func(offset, count int), visit func(depth int, delimiter byte, start, end int, words []string)) ([]customSiteSpan, error) {
	var sites []customSiteSpan
	var words []string
	var binding strings.Builder
	depth, directive, site := 0, 0, -1
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case siteSpace(c):
			i++
		case c == '#':
			if visit != nil {
				visit(depth, '#', i, i+1, words)
			}
			if depth == 0 && len(words) == 0 && comment != nil {
				comment(i, len(sites))
			}
			n := strings.IndexByte(text[i:], '\n')
			if n < 0 {
				i = len(text)
			} else {
				i += n + 1
			}
		case c == '{':
			if len(words) == 0 {
				return nil, errors.New("缺少配置块名称")
			}
			if depth == 0 && len(words) == 1 && words[0] == "server" {
				binding.Reset()
				site = len(sites)
				sites = append(sites, customSiteSpan{start: directive})
			}
			if visit != nil {
				visit(depth, c, directive, i+1, words)
			}
			depth++
			words = words[:0]
			i++
		case c == ';':
			if visit != nil {
				visit(depth, c, directive, i+1, words)
			}
			if depth == 1 && site >= 0 && len(words) > 0 && (words[0] == "server_name" || words[0] == "listen") {
				binding.WriteString(strings.Join(words, "\x00"))
				binding.WriteByte('\n')
			}
			words = words[:0]
			i++
		case c == '}':
			if depth == 0 || len(words) > 0 {
				return nil, errors.New("配置块右括号位置无效")
			}
			if visit != nil {
				visit(depth, c, directive, i+1, words)
			}
			depth--
			i++
			if depth == 0 && site >= 0 {
				sites[site].end = i
				sites[site].binding = binding.String()
				site = -1
			}
		default:
			start := i
			if len(words) == 0 {
				directive = i
			}
			var quote byte
			if c == '"' || c == '\'' {
				quote = c
				i++
			}
			for i < len(text) {
				ch := text[i]
				if ch == '\\' {
					if i+1 >= len(text) {
						return nil, errors.New("配置转义不完整")
					}
					i += 2
					continue
				}
				if quote != 0 {
					i++
					if ch == quote {
						quote = 0
						break
					}
					continue
				}
				if ch == '$' && i+1 < len(text) && text[i+1] == '{' {
					end := strings.IndexByte(text[i+2:], '}')
					if end < 0 {
						return nil, errors.New("变量未闭合")
					}
					i += end + 3
					continue
				}
				if siteSpace(ch) || ch == ';' || ch == '{' {
					break
				}
				i++
			}
			if quote != 0 {
				return nil, errors.New("配置引号未闭合")
			}
			if visit != nil && (c == '"' || c == '\'') && i < len(text) && !siteSpace(text[i]) && !strings.ContainsRune(";{)", rune(text[i])) {
				return nil, errors.New("引号后的参数缺少分隔符")
			}
			word := text[start:i]
			if c == '"' || c == '\'' {
				word = word[1 : len(word)-1]
			}
			words = append(words, word)
		}
	}
	if depth != 0 || len(words) != 0 {
		return nil, errors.New("配置块未闭合或缺少分号")
	}
	return sites, nil
}

// RuntimeContent preserves physical line numbers for Nginx diagnostics.
func (f CustomConfig) RuntimeContent() (string, error) {
	if len(f.DisabledServers) == 0 {
		return f.Content, nil
	}
	sites, err := customSites(f.Content, nil)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	last, previous := 0, -1
	for _, index := range f.DisabledServers {
		if !strings.HasSuffix(f.Name, ".conf") || index <= previous || index >= len(sites) {
			return "", fmt.Errorf("%s 的停用站点索引无效", f.Name)
		}
		site := sites[index]
		out.WriteString(f.Content[last:site.start])
		out.WriteByte(' ')
		out.WriteString(strings.Repeat("\n", strings.Count(f.Content[site.start:site.end], "\n")))
		last, previous = site.end, index
	}
	out.WriteString(f.Content[last:])
	return out.String(), nil
}

func (f *CustomConfig) SetSiteEnabled(start, end int, enabled bool) error {
	sites, err := customSites(f.Content, nil)
	if err != nil {
		return err
	}
	for i, b := range sites {
		if b.start != start || b.end != end {
			continue
		}
		pos, found := slices.BinarySearch(f.DisabledServers, i)
		if enabled && found {
			f.DisabledServers = slices.Delete(f.DisabledServers, pos, pos+1)
		}
		if !enabled && !found {
			f.DisabledServers = slices.Insert(f.DisabledServers, pos, i)
		}
		return nil
	}
	return errors.New("请选择一个完整的顶层 server 块")
}

// Reconcile status before accepting a whole-file edit. Match unchanged text first,
// then a unique listener/name, and finally a single in-place block replacement.
func (f CustomConfig) EditedSites(content string) ([]int, error) {
	if len(f.DisabledServers) == 0 || content == f.Content {
		return slices.Clone(f.DisabledServers), nil
	}
	old, err := customSites(f.Content, nil)
	if err != nil {
		return nil, err
	}
	next, err := customSites(content, nil)
	if err != nil {
		return nil, err
	}
	// A raw deletion cannot identify which of several identical copies was
	// removed if they had different states. Row deletion supplies an exact range.
	if len(next) < len(old) {
		type counts struct{ old, off, next int }
		count := map[string]counts{}
		for i, b := range old {
			key := f.Content[b.start:b.end]
			v := count[key]
			v.old++
			if _, ok := slices.BinarySearch(f.DisabledServers, i); ok {
				v.off++
			}
			count[key] = v
		}
		for _, b := range next {
			key := content[b.start:b.end]
			v := count[key]
			v.next++
			count[key] = v
		}
		for _, v := range count {
			if v.off > 0 && v.off < v.old && v.next > 0 && v.next < v.old {
				return nil, errors.New("相同站点的启停状态不同，请从规则列表删除指定站点")
			}
		}
	}
	match := make(map[int]int)
	used := make(map[int]bool)
	pair := func(i, j int) { match[i] = j; used[j] = true }
	// Byte-identical prefixes and suffixes also disambiguate duplicate blocks.
	left, right := 0, 0
	for left < len(f.Content) && left < len(content) && f.Content[left] == content[left] {
		left++
	}
	for right < len(f.Content)-left && right < len(content)-left && f.Content[len(f.Content)-1-right] == content[len(content)-1-right] {
		right++
	}
	byStart := make(map[int]int, len(next))
	for j, b := range next {
		byStart[b.start] = j
	}
	for i, b := range old {
		start := b.start
		if b.end > left {
			if b.start < len(f.Content)-right {
				continue
			}
			start += len(content) - len(f.Content)
		}
		if j, ok := byStart[start]; ok && f.Content[b.start:b.end] == content[next[j].start:next[j].end] {
			pair(i, j)
		}
	}
	for _, binding := range []bool{false, true} {
		key := func(text string, b customSiteSpan) string {
			if binding {
				return b.binding
			}
			return text[b.start:b.end]
		}
		prior, after := map[string][]int{}, map[string][]int{}
		for i, b := range old {
			if _, ok := match[i]; !ok {
				k := key(f.Content, b)
				prior[k] = append(prior[k], i)
			}
		}
		for j, b := range next {
			if !used[j] {
				k := key(content, b)
				after[k] = append(after[k], j)
			}
		}
		for k, items := range prior {
			if k != "" && len(items) == 1 && len(after[k]) == 1 {
				pair(items[0], after[k][0])
			}
		}
	}
	var disabled []int
	for _, i := range f.DisabledServers {
		if i < 0 || i >= len(old) {
			return nil, errors.New("停用站点索引无效")
		}
		if j, ok := match[i]; ok {
			disabled = append(disabled, j)
			continue
		}
		if len(used) == len(next) {
			continue // Selected site was removed.
		}
		b := old[i]
		if j, ok := byStart[b.start]; ok && !used[j] && b.start <= left && f.Content[b.end:] == content[next[j].end:] {
			pair(i, j)
			disabled = append(disabled, j)
			continue
		}
		return nil, errors.New("修改后无法唯一定位停用站点，请分步修改站点或先移除该站点")
	}
	slices.Sort(disabled)
	return disabled, nil
}

const legacySiteStart = "# nginx-web:disabled-server-v1\n#|"
const legacySiteEnd = "\n# nginx-web:end-disabled-server\n"

// Only migrate exact wrappers written by the old application, at top level.
// Malformed wrappers and ordinary comments remain inert and untouched.
func UpgradeCustomSiteState(s *State) bool {
	if s.SchemaVersion != 5 {
		return false
	}
	for i := range s.CustomConfigs {
		f := &s.CustomConfigs[i]
		if !strings.HasSuffix(f.Name, ".conf") || !strings.Contains(f.Content, legacySiteStart) || len(f.DisabledServers) > 0 {
			continue
		}
		var out strings.Builder
		last := 0
		var indexes []int
		_, err := customSites(f.Content, func(at, count int) {
			if at < last || !strings.HasPrefix(f.Content[at:], legacySiteStart) {
				return
			}
			start := at + len(legacySiteStart)
			n := strings.Index(f.Content[start:], legacySiteEnd)
			if n < 0 {
				return
			}
			body := f.Content[start : start+n]
			raw := strings.ReplaceAll(body, "\n#|", "\n")
			if strings.ReplaceAll(raw, "\n", "\n#|") != body {
				return
			}
			b, err := customSites(raw, nil)
			if err != nil || len(b) != 1 || b[0].start != 0 || b[0].end != len(raw) {
				return
			}
			out.WriteString(f.Content[last:at])
			out.WriteString(raw)
			last = start + n + len(legacySiteEnd)
			indexes = append(indexes, count+len(indexes))
		})
		if err == nil && len(indexes) > 0 {
			out.WriteString(f.Content[last:])
			f.Content, f.DisabledServers = out.String(), indexes
		}
	}
	s.SchemaVersion = SchemaVersion
	return true
}

// The editor submits an explicit deletion range, so even identical siblings
// keep the state belonging to their own occurrence.
func (f CustomConfig) SitesAfterRemoval(start, end int) ([]int, error) {
	if len(f.DisabledServers) == 0 {
		return nil, nil
	}
	sites, err := customSites(f.Content, nil)
	if err != nil {
		return nil, err
	}
	var disabled []int
	removed := 0
	for i, b := range sites {
		if b.end > start && b.start < end {
			if b.start < start || b.end > end {
				return nil, errors.New("请选择完整的站点")
			}
			removed++
			continue
		}
		if _, found := slices.BinarySearch(f.DisabledServers, i); found {
			disabled = append(disabled, i-removed)
		}
	}
	return disabled, nil
}
