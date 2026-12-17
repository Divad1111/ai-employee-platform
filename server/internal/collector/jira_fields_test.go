package collector

import "testing"

func TestJiraDevelopmentStatusSnapshotComparison(t *testing.T) {
	value := func(address, count, stale string) string {
		return `{summaryBean=com.atlassian.jira.plugin.devstatus.rest.SummaryBean@` + address + `[summary={}], devSummaryJson={"cachedValue":{"summary":{"repository":{"overall":{"count":` + count + `}}}},"isStale":` + stale + `}}`
	}
	item := func(v string) Item {
		return Item{ID: "issue-1", Source: "jira", Fields: map[string]any{"customfield_10000": v, "summary": "Task"}}
	}
	old := item(value("73b158fe", "0", "false"))
	next := item(value("1bd28c3b", "0", "true"))
	old.Fields["lastViewed"] = "2026-11-19T09:52:42.928+08:00"
	next.Fields["lastViewed"] = "2026-11-19T13:47:53.885+08:00"
	old.Fields["watches"] = map[string]any{"isWatching": false, "watchCount": 1}
	next.Fields["watches"] = map[string]any{"isWatching": true, "watchCount": 2}
	next.Fields["votes"] = map[string]any{"hasVoted": true, "votes": 1}
	if got := changed(comparableFields(old), comparableFields(next)); len(got) != 0 {
		t.Fatalf("volatile values caused change: %v", got)
	}
	next = item(value("ab1234", "1", "false"))
	if got := changed(comparableFields(old), comparableFields(next)); len(got) != 1 || got[0] != "customfield_10000" {
		t.Fatalf("real development change lost: %v", got)
	}
	next = item(value("73b158fe", "0", "false"))
	next.Fields["customfield_10105"] = "business change"
	if got := changed(comparableFields(old), comparableFields(next)); len(got) != 1 || got[0] != "customfield_10105" {
		t.Fatalf("custom field change lost: %v", got)
	}
	old.Source, next.Source = "sheet", "sheet"
	delete(old.Fields, "lastViewed")
	delete(old.Fields, "watches")
	next.Fields = map[string]any{"customfield_10000": value("1bd28c3b", "0", "true"), "summary": "Task"}
	if got := changed(comparableFields(old), comparableFields(next)); len(got) != 1 {
		t.Fatal("normalization leaked to other source")
	}
}
