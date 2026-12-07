package collector

import (
	"encoding/json"
	"strings"
)

// Preserve legacy conditions explicitly rather than silently dropping unknown keys.
func legacyRuleMatches(r Rule, e Event, p Profile) bool {
	w := r.LegacyWhen
	for k := range w {
		switch k {
		case "assignee", "or_mentioned", "projects", "project_keys", "role_is_me", "event_types", "app_token", "table_id", "person_field", "value", "person_columns", "people", "mentioned_me":
		default:
			return false
		}
	}
	names := append([]string{p.DisplayName, p.FeishuName, p.FeishuOpenID, p.JiraAccount, p.MeegoUserKey}, p.Aliases...)
	mine := matchesAny(e.Item.Assignees, names)
	if e.Item.Source == "jira" && e.LeftScope && matchesAny(jiraAssigneeNames(object(e.Before["assignee"])), names) {
		mine = true
	}
	if cols := stringsOf(w["person_columns"]); len(cols) > 0 {
		people := []string{}
		for _, col := range cols {
			people = append(people, stringsOf(e.Item.Fields[col])...)
		}
		mine = matchesAny(people, names)
	}
	if f := text(w, "person_field"); f != "" {
		mine = matchesAny(stringsOf(cellText(e.Item.Fields[f])), names)
	}
	mentioned := boolean(e.Item.Fields, "mentioned_me", false)
	if e.Item.Source == "jira" {
		b, _ := json.Marshal(e.Item.Fields)
		for _, name := range append([]string{p.JiraAccount}, p.Aliases...) {
			if name != "" && strings.Contains(string(b), "[~"+name+"]") {
				mentioned = true
			}
		}
	}
	if text(w, "assignee") == "me" && !(mine || boolean(w, "or_mentioned", false) && mentioned) {
		return false
	}
	if value := text(w, "assignee"); value != "" && value != "me" && !matchesAny(e.Item.Assignees, []string{value}) {
		return false
	}
	if (boolean(w, "role_is_me", false) || text(w, "people") == "me" || text(w, "value") == "me") && !mine {
		return false
	}
	if boolean(w, "mentioned_me", false) && !mentioned && !mine {
		return false
	}
	if projects := stringsOf(w["projects"]); len(projects) > 0 && !contains(projects, text(object(e.Item.Fields["project"]), "key")) {
		return false
	}
	if projects := stringsOf(w["project_keys"]); len(projects) > 0 && !contains(projects, text(e.Item.Fields, "project_key")) {
		return false
	}
	if types := stringsOf(w["event_types"]); len(types) > 0 && !contains(types, text(e.Item.Fields, "event_type")) {
		return false
	}
	for _, k := range []string{"app_token", "table_id"} {
		if v := text(w, k); v != "" && v != text(e.Item.Fields, k) {
			return false
		}
	}
	return true
}
