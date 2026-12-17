package collector

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

func (s *Service) fetchSiblingSheets(ctx context.Context, t Target, p Profile, contentRead bool) ([]Item, error) {
	_, _, node, err := s.resolveRef(ctx, t.OwnerID, text(t.Config, "identity"), t.URL)
	if err != nil {
		return nil, err
	}
	if node == nil {
		return nil, errors.New("自动发现同级周计划需要 Wiki 链接")
	}
	space, parent := text(node, "space_id"), text(node, "parent_node_token")
	if _, err = segment(space); err != nil {
		return nil, err
	}
	nodes := []map[string]any{}
	page := ""
	for i := 0; i < 100; i++ {
		q := url.Values{"page_size": {"50"}}
		if parent != "" {
			q.Set("parent_node_token", parent)
		}
		if page != "" {
			q.Set("page_token", page)
		}
		data, e := s.Feishu(ctx, t.OwnerID, text(t.Config, "identity"), "GET", "/open-apis/wiki/v2/spaces/"+space+"/nodes", q, nil)
		if e != nil {
			return nil, e
		}
		for _, v := range array(data["items"]) {
			nodes = append(nodes, object(v))
		}
		if !boolean(data, "has_more", false) {
			break
		}
		next := text(data, "page_token")
		if next == "" || next == page || i == 99 {
			return nil, errors.New("同级周计划分页异常或超过上限")
		}
		page = next
	}
	out := []Item{}
	seen := map[string]bool{}
	for _, n := range nodes {
		kind := text(n, "obj_type")
		if kind != "sheet" && kind != "sheets" {
			continue
		}
		if needle := text(t.Config, "title_contains"); needle != "" && !strings.Contains(text(n, "title"), needle) {
			continue
		}
		token, err := segment(text(n, "obj_token"))
		if err != nil {
			return nil, err
		}
		if seen[token] {
			continue
		}
		seen[token] = true
		child := t
		child.Config = map[string]any{}
		for k, v := range t.Config {
			child.Config[k] = v
		}
		delete(child.Config, "discover_wiki_siblings")
		child.URL = "https://feishu.cn/sheets/" + token
		rows, err := s.fetchSheetRows(ctx, child, p, contentRead)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			rows[i].ID = t.ID + ":" + token + ":" + strings.TrimPrefix(rows[i].ID, t.ID+":")
			rows[i].Fields["工作簿"] = text(n, "title")
			if wikiToken, e := segment(text(n, "node_token")); e == nil {
				u, _ := url.Parse(rows[i].URL)
				rows[i].URL = "https://feishu.cn/wiki/" + wikiToken + "?" + u.RawQuery
			}
		}
		out = append(out, rows...)
	}
	if len(seen) == 0 {
		return nil, errors.New("未发现匹配标题的同级电子表格")
	}
	return out, nil
}
