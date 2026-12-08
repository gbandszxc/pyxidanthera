package api

import (
	"context"
	"strings"
	"testing"
)

// 未注入领域服务时，三个同步命令都必须返回「尚未装配」而不是 panic / 空结果。
func TestSyncUnassembled(t *testing.T) {
	service := NewSync()
	ctx := context.Background()

	if _, err := service.TestConnection(ctx, nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("TestConnection 错误 = %v", err)
	}
	if _, err := service.Upload(ctx, []string{"history"}, nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("Upload 错误 = %v", err)
	}
	if _, err := service.Download(ctx, []string{"history"}, nil); err == nil || !strings.Contains(err.Error(), "尚未装配") {
		t.Fatalf("Download 错误 = %v", err)
	}
}
