package agent

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"

	"github.com/gbandszxc/Pyxidanthera/internal/llm"
)

func TestJobStateTerminalAndWriteRules(t *testing.T) {
	if !JobStateCompleted.IsTerminal() || JobStateRunning.IsTerminal() {
		t.Fatal("终态判定不符合 Rust")
	}
	if JobStateDeleted.AcceptsWrites() || !JobStateCancelled.AcceptsWrites() {
		t.Fatal("写入规则不符合 Rust")
	}
	if got := JobStateAwaitingConfirmation.String(); got != "awaiting_confirmation" {
		t.Fatalf("状态字符串 = %q", got)
	}
	if JobStateAwaitingConfirmation.ToContract() != "awaiting_confirmation" {
		t.Fatal("契约转换必须保持字符串")
	}
}

func TestPhaseAndRoleDefaults(t *testing.T) {
	if len(AllPhases) != 7 {
		t.Fatalf("阶段数 = %d", len(AllPhases))
	}
	if AllPhases[0].String() != "prepare_source" || AllPhases[6].String() != "publish" {
		t.Fatal("阶段顺序或字符串不符")
	}
	cases := map[Role]Phase{
		RoleMain:       PhaseTranslate,
		RoleTranslator: PhaseTranslate,
		RoleReviewer:   PhaseReview,
		RoleScanner:    PhasePrepareConstraints,
		"":             PhaseTranslate,
	}
	for role, want := range cases {
		if got := role.DefaultPhase(); got != want {
			t.Fatalf("角色 %q 默认阶段 = %q, want %q", role, got, want)
		}
	}
}

func TestTokenUsageAddAndLLMMapping(t *testing.T) {
	usage := TokenUsageFromLLM(llm.Usage{Input: 3, Output: 5, Total: 8})
	if usage != (TokenUsage{Input: 3, Output: 5, Total: 8}) {
		t.Fatalf("映射 = %+v", usage)
	}
	usage.Add(TokenUsage{Input: 1, Output: 2, Total: 3})
	if usage != (TokenUsage{Input: 4, Output: 7, Total: 11}) {
		t.Fatalf("累计 = %+v", usage)
	}
	usage.Add(TokenUsage{Input: ^uint64(0), Output: ^uint64(0), Total: ^uint64(0)})
	if usage.Input != ^uint64(0) || usage.Output != ^uint64(0) {
		t.Fatalf("累计必须饱和而不是溢出：%+v", usage)
	}
}

func TestPreviewHelpers(t *testing.T) {
	owner := CurrentWork{Role: RoleTranslator}
	preview := Preview{Summary: "译", Reasoning: "想", Owner: &owner}
	if preview.IsEmpty() || preview.LenBytes() != len("译想") {
		t.Fatalf("预览长度 / 空判定不符: %+v", preview)
	}
	cleared := preview.ClearedText()
	if !cleared.IsEmpty() || cleared.Owner == nil || cleared.Owner.Role != RoleTranslator {
		t.Fatalf("清空必须保留归属: %+v", cleared)
	}
}

func TestStateJSONMatchesRustSerde(t *testing.T) {
	type payload struct {
		Counts  JobCounts     `json:"counts"`
		Usage   TokenUsage    `json:"usage"`
		Attempt AttemptBudget `json:"attempts"`
		Error   SafeError     `json:"error"`
		Current CurrentWork   `json:"current"`
		Preview Preview       `json:"preview"`
	}
	source := `{
		"counts":{"pages":2,"chunks":3,"translated":1,"reviewed":1,"needs_repair":0,"terms":4,"skipped":1},
		"usage":{"input":10,"output":5,"total":15},
		"attempts":{"model_calls":3,"limit":64,"manual_extra":2,"exits":1},
		"error":{"code":"content_refused","message":"拒绝","step":"translate"},
		"current":{"page":3,"chunk_id":"c0001","role":"translator"},
		"preview":{"summary":"预览","reasoning":"思考"}
	}`
	var decoded payload
	if err := json.Unmarshal([]byte(source), &decoded); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if decoded.Counts.Skipped != 1 || decoded.Usage.Total != 15 || decoded.Attempt.ManualExtra != 2 {
		t.Fatalf("字段名必须大小写敏感地对应 snake_case: %+v", decoded)
	}
	if decoded.Current.Page == nil || *decoded.Current.Page != 3 || decoded.Current.Role != RoleTranslator {
		t.Fatalf("当前工作位置不符: %+v", decoded.Current)
	}
	if decoded.Preview.Owner != nil || decoded.Preview.Summary != "预览" {
		t.Fatalf("预览不符: %+v", decoded.Preview)
	}

	encoded, err := json.Marshal(CurrentWork{Role: RoleScanner})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"role":"scanner"}` {
		t.Fatalf("缺省字段必须省略: %s", encoded)
	}
	encoded, err = json.Marshal(Preview{Summary: "a", Reasoning: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"summary":"a","reasoning":"b"}` {
		t.Fatalf("预览编码不符: %s", encoded)
	}
}

func TestCancelTokenIsSharedIdempotentAndPropagates(t *testing.T) {
	token := NewCancelToken()
	child := token.Child()
	if child.IsCancelled() {
		t.Fatal("初始状态不应取消")
	}
	select {
	case <-child.Done():
		t.Fatal("未取消时 Done 不应关闭")
	default:
	}
	token.Cancel()
	token.Cancel()
	if !child.IsCancelled() {
		t.Fatal("父取消必须传播到子")
	}
	select {
	case <-child.Done():
	case <-time.After(time.Second):
		t.Fatal("已取消应立即可观察")
	}
}

func TestCancelTokenZeroValueAndBind(t *testing.T) {
	var zero CancelToken
	zero.Cancel()
	if zero.IsCancelled() {
		t.Fatal("零值令牌不能被取消")
	}
	if zero.Done() != nil {
		t.Fatal("零值令牌 Done 应为 nil")
	}
	bound, cancel := zero.Bind(context.Background())
	defer cancel()
	if err := bound.Err(); err != nil {
		t.Fatalf("零值令牌不应取消 context: %v", err)
	}

	token := NewCancelToken()
	bound, cancel = token.Bind(context.Background())
	defer cancel()
	child := token.Child()
	child.Cancel()
	select {
	case <-bound.Done():
	case <-time.After(time.Second):
		t.Fatal("令牌取消必须结束绑定的 context")
	}
}

func TestJobScopeAndStateContractConversions(t *testing.T) {
	scope := JobScope{NovelID: 11, JobID: "20261024210000-abc123", Generation: 1}
	if scope.NovelID != 11 || scope.Generation != 1 {
		t.Fatalf("scope = %+v", scope)
	}
	if JobStateRunning.ToContract() != "running" || PhaseTranslate.ToContract() != "translate" {
		t.Fatal("契约转换字符串不符")
	}
	if RoleTranslator.ToContract() != "translator" {
		t.Fatal("角色契约转换不符")
	}
	counts := JobCounts{Pages: 1, Skipped: 2}.ToContract()
	if counts.Pages != 1 || counts.Skipped != 2 {
		t.Fatalf("计数契约转换 = %+v", counts)
	}
}
