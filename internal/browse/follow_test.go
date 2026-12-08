package browse

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestUserFollowFormAndSuccessSignals(t *testing.T) {
	path, form := userFollowRequest(42, true, 0, nil)
	if path != "/bookmark_add.php" {
		t.Fatalf("关注 path = %q", path)
	}
	if form != "mode=add&type=user&user_id=42&tag=&restrict=0&format=json" {
		t.Fatalf("关注 form = %q", form)
	}
	if _, form = userFollowRequest(42, true, 1, nil); !strings.Contains(form, "restrict=1") {
		t.Fatalf("私密关注 restrict=1: %q", form)
	}
	// 人机验证 token 作为附加字段拼在 form 尾部（值做 percent-encode）。
	path, form = userFollowRequest(42, true, 0, new("abc&1="))
	wantTokenForm := "mode=add&type=user&user_id=42&tag=&restrict=0&format=json&recaptcha_enterprise_score_token=" +
		percentEncode("abc&1=")
	if path != "/bookmark_add.php" || form != wantTokenForm {
		t.Fatalf("token form = %q, want %q", form, wantTokenForm)
	}
	// 取消关注不带 recaptcha 字段（token 对取消无意义）。
	path, form = userFollowRequest(42, false, 0, new("t"))
	if path != "/rpc_group_setting.php" || form != "mode=del&type=bookuser&id=42" {
		t.Fatalf("取关 = %q %q", path, form)
	}

	if err := validateUserFollowResponse(bwTestJSON(t, `[]`), true); err != nil {
		t.Fatalf("关注空数组应成功: %v", err)
	}
	if err := validateUserFollowResponse(bwTestJSON(t, `{"type":"bookuser"}`), false); err != nil {
		t.Fatalf("取关 bookuser 应成功: %v", err)
	}
	// error=false 信封不影响成功信标判定。
	if err := validateUserFollowResponse(bwTestJSON(t, `{"error":false,"type":"bookuser"}`), false); err != nil {
		t.Fatalf("error=false + bookuser 应成功: %v", err)
	}
	for _, raw := range []string{`null`, `{}`, `{"error":true,"message":"rejected"}`, `["rejected"]`} {
		v := bwTestJSON(t, raw)
		if err := validateUserFollowResponse(v, true); err == nil {
			t.Fatalf("关注非成功信标必须失败: %s", raw)
		}
		if err := validateUserFollowResponse(v, false); err == nil {
			t.Fatalf("取关非成功信标必须失败: %s", raw)
		}
	}
}

func TestUserFollowRecaptchaGuidanceError(t *testing.T) {
	err := UserFollowRecaptchaGuidanceError()
	want := "客户端错误: 关注请求被 pixiv 拒绝：该账号关注前需通过人机验证，请点击作者页右上角按钮在浏览器中手动关注"
	if err.Error() != want {
		t.Fatalf("guidance 文案 = %q, want %q", err.Error(), want)
	}
}

func TestSetUserFollowValidation(t *testing.T) {
	a := New(nil, nil)
	ctx := context.Background()
	for _, tc := range []struct {
		id       int64
		restrict int64
	}{
		{0, 0}, {-1, 0}, {42, 2}, {42, -1},
	} {
		if _, err := a.SetUserFollow(ctx, tc.id, true, tc.restrict, nil); err == nil ||
			!strings.Contains(err.Error(), "关注参数无效") {
			t.Fatalf("id=%d restrict=%d: err = %v", tc.id, tc.restrict, err)
		}
	}
	// 合法参数进入装配错误（不发起网络请求）。
	if _, err := a.SetUserFollow(ctx, 42, true, 0, nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("合法参数应进入装配错误: %v", err)
	}
}

func TestFollowRecaptchaConfigUnassembled(t *testing.T) {
	a := New(nil, nil)
	if _, err := a.FollowRecaptchaConfig(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("未装配应返回 ErrNotConfigured: %v", err)
	}
}
