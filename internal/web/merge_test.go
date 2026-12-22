package web

import (
	"testing"

	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestMergeKeepsPrivacyDatesAndChain(t *testing.T) {
	f := setup(t)
	add := func(title string, p store.Patch) int64 {
		p.Title = &title
		id, err := f.st.AddTask("/w/m", "s1", p)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	merge := func(from, into int64) store.Task {
		if err := f.st.MergeTask(from, into); err != nil {
			t.Fatal(err)
		}
		tk, _ := f.st.Task(into)
		return tk
	}
	secret, open := add("私", store.Patch{Private: ptr(true)}), add("公", store.Patch{})
	if tk := merge(secret, open); !tk.Private {
		t.Fatal("不公开的并进公开的，内容不能跟着公开")
	}
	now := f.st.Now().Unix()
	early := add("早", store.Patch{Status: ptr(store.Done), At: now - 86400*9})
	late := add("晚", store.Patch{Status: ptr(store.Done), At: now - 86400, Follows: &open})
	if tk := merge(late, early); tk.DoneAt != now-86400 || tk.Follows != open {
		t.Fatalf("完成时间取晚的，接着哪条也要留下: %+v", tk)
	}
	a := add("A", store.Patch{Status: ptr(store.Done)})
	b := add("B", store.Patch{Status: ptr(store.Done), Follows: &a})
	c := add("C", store.Patch{Status: ptr(store.Done), Follows: &b})
	merge(a, c)
	tb, _ := f.st.Task(b)
	tc, _ := f.st.Task(c)
	if tb.Follows == c && tc.Follows == b {
		t.Fatal("B、C 互相接着，绕成一圈了")
	}
}
