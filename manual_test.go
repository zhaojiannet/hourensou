package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestManualChangeDuringModelCallWins(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	id, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("改导出"), Status: ptrSt(store.Doing)})
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		e.st.UpdateTask(id, "", store.Patch{Status: ptrSt(store.Done), By: store.ByManual})
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"doing","stage":"verify","progress":90,"log":"等确认"}]}`, id), nil
	})
	s.now[writeTranscript(t, s, "s1", root, e.st.Now().Add(-time.Minute), "改导出", "claude:改好了")] = true
	s.tick(context.Background())
	if tk, _ := e.st.Task(id); tk.Status != store.Done || tk.Progress != 100 {
		t.Fatalf("模型运行期间手工标的完成被盖掉了: %+v", tk)
	}
}
