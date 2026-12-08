package store

import (
	"context"
	"encoding/json/jsontext"
	"testing"
)

func TestTaskPagesColumnPersists(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	withPages := NewTaskInsert()
	withPages.TaskID = "p1"
	withPages.SourceType = "single"
	withPages.SourceID = "1"
	withPages.Category = "illustration"
	withPages.Pages = "[0,2]"
	withPages.CreatedAt = NowISO()
	withPages.UpdatedAt = NowISO()
	if err := db.InsertTask(ctx, withPages); err != nil {
		t.Fatalf("InsertTask(p1): %v", err)
	}
	task, err := db.GetTask(ctx, "p1")
	if err != nil || task.Pages != "[0,2]" {
		t.Errorf("pages = %v (%v)，期望 [0,2]", task, err)
	}

	// 未指定时默认空数组（= 全部页）。
	withDefaults := NewTaskInsert()
	withDefaults.TaskID = "p2"
	withDefaults.SourceType = "single"
	withDefaults.SourceID = "1"
	withDefaults.CreatedAt = NowISO()
	withDefaults.UpdatedAt = NowISO()
	if err := db.InsertTask(ctx, withDefaults); err != nil {
		t.Fatalf("InsertTask(p2): %v", err)
	}
	task, err = db.GetTask(ctx, "p2")
	if err != nil || task.Pages != "[]" {
		t.Errorf("默认 pages = %v (%v)，期望 []", task, err)
	}
}

func TestTaskBatchDeleteMissingIsAllOrNothing(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()
	now := NowISO()

	insert := func(id string) {
		t.Helper()
		row := NewTaskInsert()
		row.TaskID = id
		row.SourceType = "single"
		row.SourceID = "1"
		row.CreatedAt = now
		row.UpdatedAt = now
		if err := db.InsertTask(ctx, row); err != nil {
			t.Fatalf("InsertTask(%s): %v", id, err)
		}
	}
	insert("a")
	insert("b")

	// 有 missing → 整批不删。
	deleted, missing, err := db.DeleteTasks(ctx, []string{"a", "missing"})
	if err != nil {
		t.Fatalf("DeleteTasks: %v", err)
	}
	if deleted != 0 || len(missing) != 1 || missing[0] != "missing" {
		t.Errorf("有缺失时 = (%d,%v)，期望 (0,[missing])", deleted, missing)
	}
	if task, err := db.GetTask(ctx, "a"); err != nil || task == nil {
		t.Errorf("整批未删但 a 不见了: %v", err)
	}

	// 全存在 → 删除（重复 id 去重）。
	deleted, missing, err = db.DeleteTasks(ctx, []string{"a", "b", "a"})
	if err != nil {
		t.Fatalf("DeleteTasks: %v", err)
	}
	if deleted != 2 || len(missing) != 0 {
		t.Errorf("全存在时 = (%d,%v)，期望 (2,[])", deleted, missing)
	}
	if _, err := db.GetTask(ctx, "a"); err == nil {
		t.Errorf("a 未被删除")
	}

	// 空列表 no-op。
	if deleted, missing, err := db.DeleteTasks(ctx, nil); err != nil || deleted != 0 || missing == nil {
		t.Errorf("空列表 = (%d,%v,%v)，期望 (0,空切片,nil)", deleted, missing, err)
	}
}

func TestUpdateTaskFieldsDynamic(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()

	row := NewTaskInsert()
	row.TaskID = "t1"
	row.SourceType = "series"
	row.SourceID = "9"
	row.CreatedAt = NowISO()
	row.UpdatedAt = NowISO()
	if err := db.InsertTask(ctx, row); err != nil {
		t.Fatalf("InsertTask: %v", err)
	}

	if err := db.UpdateTaskFields(ctx, "t1", []TaskField{
		{Name: "status", Value: "running"},
		{Name: "done", Value: int64(2)},
		{Name: "failed_ids", Value: jsontext.Value(`"[1,2]"`)},
	}); err != nil {
		t.Fatalf("UpdateTaskFields: %v", err)
	}
	task, err := db.GetTask(ctx, "t1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != "running" || task.Done != 2 || task.FailedIDs != "[1,2]" {
		t.Errorf("动态更新结果 = %+v", task)
	}

	// 空 fields 是 no-op。
	if err := db.UpdateTaskFields(ctx, "t1", nil); err != nil {
		t.Errorf("空 fields 应 no-op: %v", err)
	}

	// list + category 过滤。
	tasks, err := db.ListTasks(ctx, "")
	if err != nil || len(tasks) != 1 {
		t.Errorf("ListTasks 全部 = %d (%v)", len(tasks), err)
	}
	tasks, err = db.ListTasks(ctx, "illustration")
	if err != nil || len(tasks) != 0 {
		t.Errorf("ListTasks(illustration) = %d (%v)，期望空", len(tasks), err)
	}
}

func TestDeleteCompletedTasksOnlyDone(t *testing.T) {
	db, _ := newTestDB(t)
	ctx := context.Background()
	now := NowISO()

	for _, tc := range []struct{ id, status string }{
		{"d1", "done"}, {"d2", "done"}, {"f1", "failed"}, {"r1", "running"},
	} {
		row := NewTaskInsert()
		row.TaskID = tc.id
		row.SourceType = "single"
		row.SourceID = "1"
		row.Status = tc.status
		row.CreatedAt = now
		row.UpdatedAt = now
		if err := db.InsertTask(ctx, row); err != nil {
			t.Fatalf("InsertTask(%s): %v", tc.id, err)
		}
	}

	if n, err := db.DeleteCompletedTasks(ctx); err != nil || n != 2 {
		t.Errorf("删除已完成任务 = (%d,%v)，期望 2", n, err)
	}
	tasks, err := db.ListTasks(ctx, "")
	if err != nil || len(tasks) != 2 {
		t.Errorf("剩余任务 = %d (%v)，期望 2", len(tasks), err)
	}
	if _, err := db.GetTask(ctx, "f1"); err != nil {
		t.Errorf("failed 任务不应被删除: %v", err)
	}
}
