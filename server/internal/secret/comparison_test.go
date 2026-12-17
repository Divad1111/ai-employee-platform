package secret

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestComparisonAcrossReloadAndRotation(t *testing.T) {
	t.Setenv("AIE_SECRET_MASTER_KEY", strings.Repeat("test", 12))
	dir := t.TempDir()
	v, err := NewFileVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, value := range []string{"abcd-first-1234", "abcd-second-1234", "abcd-first-1234", ""} {
		r, err := v.Put("test", value)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	ids = append(ids, "missing")
	check := func(v *FileVault, want []int) {
		t.Helper()
		got := NewManager(v, nil, nil).EqualityClasses(ids)
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	check(v, []int{1, 2, 1, 0, 0})
	data, err := os.ReadFile(v.path)
	if err != nil || bytes.Contains(data, []byte("abcd-")) || bytes.Contains(bytes.ToLower(data), []byte("\"tag\"")) {
		t.Fatal("unexpected persisted data")
	}
	next, err := NewFileVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	if next.inner.byID[ids[0]].tag == v.inner.byID[ids[0]].tag {
		t.Fatal("stable comparison tag across processes")
	}
	check(next, []int{1, 2, 1, 0, 0})
	if err := next.Replace(ids[0], "abcd-second-1234"); err != nil {
		t.Fatal(err)
	}
	check(next, []int{1, 1, 3, 0, 0})
	if err := next.Delete(ids[0]); err != nil {
		t.Fatal(err)
	}
	check(next, []int{0, 2, 3, 0, 0})
}
