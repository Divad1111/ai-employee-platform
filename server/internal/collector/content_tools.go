package collector

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

func (s *Service) readSheetTool(ctx context.Context, owner, identity string, a map[string]any) (any, error) {
	raw, name := text(a, "url"), text(a, "name")
	tab := text(a, "sheet_id")
	if raw != "" {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, errors.New("无效飞书链接")
		}
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil || len(query["sheet"]) > 1 || query.Has("sheet") && query.Get("sheet") == "" {
			return nil, errors.New("请在链接中指定唯一有效的工作表 ID")
		}
		if id := query.Get("sheet"); id != "" {
			if tab != "" && tab != id {
				return nil, errors.New("sheet_id 与链接指定的工作表不一致")
			}
			tab = id
		}
	}
	if region := text(a, "range_a1"); region != "" {
		// Raw values include headers and unfiltered rows. Never inherit a
		// platform App grant scoped to a configured target or personal rows.
		if raw == "" || boolean(a, "only_mine", false) || readKind(ctx) == "app" {
			return nil, errors.New("按范围读取原始单元格需要表格 URL 和独立读取权限，不支持仅本人筛选")
		}
		if id, _, ok := strings.Cut(region, "!"); ok {
			if tab != "" && tab != id {
				return nil, errors.New("range_a1 与指定的工作表不一致")
			}
		} else {
			region = tab + "!" + region
		}
		if err := validSheetRange(region); err != nil {
			return nil, err
		}
		token, err := s.spreadsheetToken(ctx, owner, identity, a)
		if err != nil {
			return nil, err
		}
		return s.Feishu(ctx, owner, identity, "GET", "/open-apis/sheets/v2/spreadsheets/"+token+"/values/"+region, nil, nil)
	}
	targets, err := list[Target](ctx, s.Store, owner, "target")
	if err != nil {
		return nil, err
	}
	var target *Target
	for _, t := range targets {
		if t.Source != "sheet" {
			continue
		}
		byName := raw == "" && name != "" && (strings.Contains(strings.ToLower(t.Name), strings.ToLower(name)) || t.ID == name)
		if (raw != "" && t.URL == raw) || byName {
			cp := t
			target = &cp
			break
		}
	}
	if target == nil {
		if raw == "" {
			return nil, errors.New("请提供表格 url 或已配置目标 name")
		}
		target = &Target{ID: "read", OwnerID: owner, Source: "sheet", URL: raw, Config: map[string]any{"discover_sheets": true, "only_mine": false, "range": "A1:AZ500", "header_row": 1}}
		ctx, err = s.configuredReadContext(ctx, owner, target.URL)
		if err != nil {
			return nil, err
		}
	}
	if target.Config == nil {
		target.Config = map[string]any{}
	}
	if identity != "" {
		target.Config["identity"] = identity
	}
	var readErr error
	ctx, _, readErr = s.targetReadContext(ctx, *target)
	if readErr != nil {
		return nil, readErr
	}
	if readKind(ctx) != "app" {
		target.Config["only_mine"] = boolean(a, "only_mine", false)
	}
	if tab != "" {
		if _, err := segment(tab); err != nil {
			return nil, err
		}
		if access, _ := ctx.Value(readContextKey{}).(*readIdentity); access != nil && access.Kind == "app" {
			allTabs := boolean(target.Config, "discover_sheets", false)
			if access.TargetID != target.ID || boolean(target.Config, "discover_wiki_siblings", false) || (!allTabs && !contains(selectedSheetIDs(*target), tab)) {
				return nil, errors.New("指定的工作表不在 App 授权范围内")
			}
		}
		target.Config["sheet_ids"] = []string{tab}
		target.Config["discover_sheets"] = false
		target.Config["discover_wiki_siblings"] = false
	}
	if tab == "" && !boolean(a, "refresh", true) && target.ID != "read" && boolean(a, "only_mine", false) {
		snapshot, e := s.readSnapshot(ctx, owner, target.ID)
		if e == nil {
			for _, item := range snapshot.Items {
				if item.ReadIdentity == "app" && !s.appTargetReadable(ctx, owner, item.TargetID) {
					return nil, errors.New("App 读取授权已撤销")
				}
			}
			profile, e := s.Profile(ctx, owner)
			if e != nil {
				return nil, e
			}
			return map[string]any{"rows": mySheetItems(snapshot.Items, profile), "cached": true, "updated_at": snapshot.ScannedAt}, nil
		}
		if !errors.Is(e, ErrNotFound) {
			return nil, e
		}
	}
	profile, err := s.Profile(ctx, owner)
	if err != nil {
		return nil, err
	}
	rows, err := s.fetchSheetRows(ctx, *target, profile, true)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"count": len(rows), "rows": rows, "cached": false}
	if tab != "" {
		out["sheet_id"] = tab
		if len(rows) == 0 && readKind(ctx) != "app" && !boolean(a, "only_mine", false) {
			out["hint"] = "未解析到数据行。可使用表格 URL 和 range_a1 读取原始单元格，核对表头和行号后再写入。"
		}
	}
	return out, nil
}

func (s *Service) searchWikiTool(ctx context.Context, owner, identity string, a map[string]any) (any, error) {
	question := text(a, "question")
	if question == "" {
		return nil, errors.New("请提供 question")
	}
	limit := min(100, max(1, integer(a, "limit", 5)))
	results := []Item{}
	seen := map[string]bool{}
	add := func(items []Item) {
		for _, item := range items {
			if seen[item.ExternalID] {
				continue
			}
			haystack := strings.ToLower(item.Title + "\n" + item.Content)
			matched := strings.Contains(haystack, strings.ToLower(question))
			if !matched {
				for _, term := range strings.Fields(question) {
					if strings.Contains(haystack, strings.ToLower(term)) {
						matched = true
						break
					}
				}
			}
			if matched {
				seen[item.ExternalID] = true
				results = append(results, item)
			}
		}
	}
	roots := []string{}
	if root := text(a, "root_url"); root != "" {
		roots = append(roots, root)
	}
	if boolean(a, "include_configured", true) {
		items, err := s.Items(ctx, owner)
		if err != nil {
			return nil, err
		}
		docs := []Item{}
		for _, item := range items {
			if item.Source == "wiki" {
				docs = append(docs, item)
			}
		}
		add(docs)
		targets, err := list[Target](ctx, s.Store, owner, "target")
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			if target.Source == "wiki" && target.MigrationNote == "" && boolean(target.Config, "search_only", false) && !contains(roots, target.URL) {
				roots = append(roots, target.URL)
			}
		}
	}
	for _, root := range roots {
		rootCtx, err := s.configuredReadContext(ctx, owner, root)
		if err != nil {
			return nil, err
		}
		depth, count := 5, min(1000, max(1, integer(a, "max_nodes", 80)))
		if access, ok := rootCtx.Value(readContextKey{}).(*readIdentity); ok && access.Kind == "app" {
			approved, e := load[Target](ctx, s.Store, owner, "target", access.TargetID)
			if e != nil {
				return nil, e
			}
			depth = min(depth, integer(approved.Config, "max_depth", 3))
			if !boolean(approved.Config, "recursive", false) {
				depth = 0
			}
			count = min(count, integer(approved.Config, "max_nodes", 200))
		}
		nodes, err := s.wikiTree(rootCtx, owner, identity, root, depth > 0, depth, count)
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			kind, token := text(node, "obj_type"), text(node, "obj_token")
			item := Item{ExternalID: token, Title: text(node, "title"), Source: "wiki", URL: "https://feishu.cn/wiki/" + text(node, "node_token")}
			if kind == "docx" || kind == "doc" {
				if boolean(a, "read_content", true) {
					content, e := s.readDocument(rootCtx, owner, identity, kind, token)
					if e != nil {
						return nil, e
					}
					item.Content = content
				}
			} else if (kind == "sheet" || kind == "sheets") && boolean(a, "include_sheets", true) {
				profile, e := s.Profile(ctx, owner)
				if e != nil {
					return nil, e
				}
				t := Target{ID: "search", OwnerID: owner, Source: "sheet", URL: "https://feishu.cn/sheets/" + token, Config: map[string]any{"identity": identity, "discover_sheets": true, "only_mine": false}}
				rows, e := s.fetchSheetRows(rootCtx, t, profile, true)
				if e != nil {
					return nil, e
				}
				parts := []string{}
				for _, row := range rows {
					parts = append(parts, row.Title+" "+fieldSearchText(row.Fields))
				}
				item.Content = strings.Join(parts, "\n")
			} else {
				continue
			}
			add([]Item{item})
		}
	}
	for i := range results {
		runes := []rune(results[i].Content)
		if len(runes) > 4000 {
			results[i].Content = string(runes[:4000])
		}
	}
	return map[string]any{"items": results[:min(limit, len(results))], "count": len(results), "question": question, "source": "本人配置的快照与指定 Wiki 范围"}, nil
}

func mySheetItems(items []Item, p Profile) []Item {
	out := []Item{}
	for _, item := range items {
		if matchesAny(item.Assignees, append([]string{p.DisplayName, p.FeishuName, p.JiraAccount}, p.Aliases...)) {
			out = append(out, item)
		}
	}
	return out
}

func fieldSearchText(fields map[string]any) string {
	values := []string{}
	for k, v := range fields {
		values = append(values, k+": "+cellText(v))
	}
	return strings.Join(values, " ")
}

// readWhiteboards returns boards referenced by document blocks. The same user
// token is used for each request, including nested resources.
func (s *Service) readWhiteboards(ctx context.Context, owner, identity, documentID string) ([]map[string]any, error) {
	boards := []map[string]any{}
	pageToken := ""
	for page := 0; page < 50; page++ {
		q := url.Values{"page_size": {"500"}}
		if pageToken != "" {
			q.Set("page_token", pageToken)
		}
		data, err := s.Feishu(ctx, owner, identity, "GET", "/open-apis/docx/v1/documents/"+documentID+"/blocks", q, nil)
		if err != nil {
			return nil, err
		}
		for _, v := range array(data["items"]) {
			board := object(object(v)["board"])
			id := text(board, "token")
			if id == "" {
				continue
			}
			if _, err := segment(id); err != nil {
				return nil, err
			}
			nodes, err := s.Feishu(ctx, owner, identity, "GET", "/open-apis/board/v1/whiteboards/"+id+"/nodes", nil, nil)
			if err != nil {
				return nil, err
			}
			boards = append(boards, map[string]any{"token": id, "data": nodes})
		}
		if !boolean(data, "has_more", false) {
			return boards, nil
		}
		next := text(data, "page_token")
		if next == "" || next == pageToken {
			return nil, errors.New("文档块分页游标异常")
		}
		pageToken = next
	}
	return nil, errors.New("文档块超过读取上限")
}
