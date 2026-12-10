package agent

import (
	"math"
	"strings"
	"testing"

	"github.com/gbandszxc/Pyxidanthera/internal/config"
)

func TestEstimateTokensCJKAndASCII(t *testing.T) {
	ascii := EstimateTokens("hello world")
	cjk := EstimateTokens("这是一段中文字符")
	if cjk <= ascii {
		t.Fatalf("CJK 应按 1 token/字符估算：ascii=%d cjk=%d", ascii, cjk)
	}
	short := EstimateTokens("短")
	long := EstimateTokens("短文字更多内容")
	if long <= short {
		t.Fatalf("更长的文本估算不应下降：short=%d long=%d", short, long)
	}
	if EstimateTokens("") != 0 {
		t.Fatal("空串为 0")
	}
	if EstimateTokens("a") < 1 {
		t.Fatal("非空至少为 1")
	}
	text := strings.Repeat("a", 1_000)
	if got := EstimateTokens(text); got < 275 || got > 300 {
		t.Fatalf("ASCII 应至少 1/4 且不超过 10%% 余量：%d", got)
	}
}

func TestWindowBudgetAccountsForOutputAndMargin(t *testing.T) {
	if !RequestFits(100, 100, 1_000) {
		t.Fatal("应装得下")
	}
	if RequestFits(800, 300, 1_000) {
		t.Fatal("应超限")
	}
	if got := AvailableInput(1_000, 300); got != 444 {
		t.Fatalf("可用输入 = %d", got)
	}
	if got := AvailableInput(100, 300); got != 0 {
		t.Fatalf("不能下溢：%d", got)
	}
	window := AvailableInput(1_000, 100)
	if !RequestFits(100, 100, window+100+SafetyMarginTokens) {
		t.Fatal("边界应装得下")
	}
}

func TestAutoBudgetFormula(t *testing.T) {
	cases := map[uint32]uint32{0: 64, 3: 160, 10: 384}
	for chunks, want := range cases {
		if got := AutoCallBudget(chunks); got != want {
			t.Fatalf("chunks=%d 预算=%d, want %d", chunks, got, want)
		}
	}
	if DefaultBudgetConfig().CallBudget != 0 {
		t.Fatal("默认调用预算必须为自动公式")
	}
}

func TestBudgetTrackerExhaustsAndManualExtraOnlyIncreases(t *testing.T) {
	budget := NewBudgetTracker(2)
	if !budget.TryConsumeCall() || !budget.TryConsumeCall() {
		t.Fatal("前两次应成功")
	}
	if budget.TryConsumeCall() {
		t.Fatal("耗尽后必须拒绝")
	}
	before := budget.Snapshot()
	if before.Used != 2 || before.Remaining != 0 {
		t.Fatalf("快照 = %+v", before)
	}
	after := budget.AddManual(3, "manual resume")
	if after.ManualExtra != 3 || after.Limit != 5 || after.Remaining != 3 {
		t.Fatalf("追加后快照 = %+v", after)
	}
	if len(budget.ManualGrants()) != 1 {
		t.Fatal("必须记录一条追加")
	}
	if !budget.TryConsumeCall() {
		t.Fatal("追加后应可继续")
	}
	zero := budget.AddManual(0, "noop")
	if zero.ManualExtra != 3 || budget.Snapshot().Used != 3 {
		t.Fatalf("0 追加不改变预算：%+v", zero)
	}
}

func TestBudgetTrackerManualGrantSanitizesReason(t *testing.T) {
	budget := NewBudgetTracker(1)
	reason := "resume\x00\n" + strings.Repeat("长", 200)
	budget.AddManual(1, reason)
	grant := budget.ManualGrants()[0]
	if strings.ContainsRune(grant.Reason, '\x00') || strings.ContainsRune(grant.Reason, '\n') {
		t.Fatalf("原因码必须去掉控制字符：%q", grant.Reason)
	}
	if len([]rune(grant.Reason)) != 120 {
		t.Fatalf("原因码必须截到 120 字符：%d", len([]rune(grant.Reason)))
	}
}

func TestUnlimitedTrackerNeverBlocks(t *testing.T) {
	budget := NewBudgetTracker(0)
	for range 10_000 {
		if !budget.TryConsumeCall() {
			t.Fatal("0 上限表示不限制")
		}
	}
	if budget.Remaining() != math.MaxUint32 {
		t.Fatalf("不限时剩余应为 MaxUint32：%d", budget.Remaining())
	}
}

func TestBudgetConfigDefaultsAndSettingsClamp(t *testing.T) {
	want := BudgetConfig{
		ContextWindow: 32_768,
		OutputLimit:   16_384,
		CompactPct:    75,
		RecentTokens:  4_096,
		SummaryTokens: 2_048,
		CallBudget:    0,
	}
	if DefaultBudgetConfig() != want {
		t.Fatalf("默认配置 = %+v", DefaultBudgetConfig())
	}
	settings := &config.Settings{
		TranslationAgentContextWindow:       1_000,
		TranslationAgentOutputCap:           999_999,
		TranslationAgentCompactPercent:      10,
		TranslationAgentRecentHistoryTokens: 1,
		TranslationAgentSummaryTokens:       1_000_000,
		TranslationCallBudget:               -1,
	}
	got := DefaultBudgetConfig().FromSettings(settings)
	if got.ContextWindow != 16_384 || got.OutputLimit != 262_144 {
		t.Fatalf("窗口 / 输出上限未收敛：%+v", got)
	}
	if got.CompactPct != 50 || got.RecentTokens != 512 || got.SummaryTokens != 65_536 {
		t.Fatalf("压缩参数未收敛：%+v", got)
	}
	if got.CallBudget != 0 {
		t.Fatalf("负预算收敛到 0：%d", got.CallBudget)
	}
}

func TestBudgetConfigNormalizeAndThreshold(t *testing.T) {
	config := BudgetConfig{ContextWindow: 100, OutputLimit: 200, CompactPct: 99}.Normalized()
	if config.ContextWindow != 1_024 || config.OutputLimit != 200 || config.CompactPct != 90 {
		t.Fatalf("归一化 = %+v", config)
	}
	config = BudgetConfig{ContextWindow: 2_000, OutputLimit: 4_000, CompactPct: 75}.Normalized()
	if config.OutputLimit != 2_000 {
		t.Fatalf("输出上限不能超过窗口：%+v", config)
	}
	config = BudgetConfig{ContextWindow: 32_768, OutputLimit: 16_384, CompactPct: 75}.Normalized()
	if got := config.AvailableInput(); got != 16_128 {
		t.Fatalf("可用输入 = %d", got)
	}
	if got := config.CompactThreshold(); got != 12_096 {
		t.Fatalf("压缩阈值 = %d", got)
	}
}

func TestTruncateToTokensKeepsLimitAndUnicodeBoundaries(t *testing.T) {
	text := strings.Repeat("中文", 100)
	truncated := TruncateToTokens(text, 100)
	if EstimateTokens(truncated) > 100 {
		t.Fatalf("截断后仍超限：%d", EstimateTokens(truncated))
	}
	if !strings.HasPrefix(text, truncated) {
		t.Fatal("必须保留前缀")
	}
	if strings.ContainsRune(truncated, '\uFFFD') {
		t.Fatal("不能切断多字节字符")
	}
	if got := TruncateToTokens("short", 100); got != "short" {
		t.Fatalf("未超限应原样返回：%q", got)
	}
}

func TestTurnToolBudgetReserveAndFloor(t *testing.T) {
	config := BudgetConfig{ContextWindow: 32_768, OutputLimit: 16_384, RecentTokens: 4_096, SummaryTokens: 2_048}
	available := AvailableInput(config.ContextWindow, config.OutputLimit)
	if available != 16_128 {
		t.Fatalf("可用输入 = %d", available)
	}
	if got, want := TurnToolBudget(config, 500), available-500-6_144; got != want {
		t.Fatalf("预算 = %d, want %d", got, want)
	}
	tiny := BudgetConfig{ContextWindow: 1_024, OutputLimit: 512, RecentTokens: 8_192, SummaryTokens: 65_536}
	if got := TurnToolBudget(tiny, 10_000); got != minTurnToolTokens {
		t.Fatalf("极小窗口必须落在地板 %d：%d", minTurnToolTokens, got)
	}
}
