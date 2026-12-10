package browse

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"

	"github.com/gbandszxc/pyxidanthera/internal/pixiv"
)

// UserFollowRecaptchaGuidanceError 是关注终态 400（铸 token 重试后仍被拒 /
// 无法铸 token）的统一回退文案：pixiv 对部分账号关注强制人机验证，原生侧
// 无法自行生成 reCAPTCHA token，引导浏览器手动关注（ADR 0055）。
func UserFollowRecaptchaGuidanceError() error {
	return clientError("关注请求被 pixiv 拒绝：该账号关注前需通过人机验证，请点击作者页右上角按钮在浏览器中手动关注")
}

// userFollowRequest 构造关注 / 取消关注请求：
// 关注 = 旧式表单 /bookmark_add.php；recaptchaToken 非 nil 时追加
// recaptcha_enterprise_score_token 字段（缺 token 恒 400，ADR 0055）。
// 取消 = /rpc_group_setting.php（token 对取消无意义，忽略）。
func userFollowRequest(id int64, followed bool, restrict int64, recaptchaToken *string) (path, form string) {
	if followed {
		form = fmt.Sprintf("mode=add&type=user&user_id=%d&tag=&restrict=%d&format=json", id, restrict)
		if recaptchaToken != nil {
			form += "&recaptcha_enterprise_score_token=" + percentEncode(*recaptchaToken)
		}
		return "/bookmark_add.php", form
	}
	return "/rpc_group_setting.php", fmt.Sprintf("mode=del&type=bookuser&id=%d", id)
}

// validateUserFollowResponse 校验关注写操作成功信标，非成功信标不得回显成功。
// 响应含 error 键时先按 ajax 信封提取（真值 error → API error）；关注成功 =
// 空数组 []，取消关注成功 = `{"type":"bookuser"}`。
func validateUserFollowResponse(value any, followed bool) error {
	if obj := jsonObj(value); obj != nil {
		if _, exists := obj["error"]; exists {
			if _, err := extractFormEnvelope(value); err != nil {
				return err
			}
		}
	}
	success := false
	if followed {
		arr := jsonArr(value)
		success = arr != nil && len(arr) == 0
	} else if obj := jsonObj(value); obj != nil {
		typ, _ := obj["type"].(string)
		success = typ == "bookuser"
	}
	if success {
		return nil
	}
	return clientError("关注操作未成功，请刷新作者资料后重试")
}

// FollowRecaptchaConfig 返回关注人机验证配置（主页 preloaded state 解析，
// 随 csrf 上下文 30 分钟缓存）：FollowRequiresToken == true 时命令层把铸
// token 前置；SiteKey 供 WebView 铸造。
func (a *API) FollowRecaptchaConfig(ctx context.Context) (pixiv.RecaptchaPageConfig, error) {
	web, err := a.webSessionContext(ctx)
	if err != nil {
		return pixiv.RecaptchaPageConfig{}, err
	}
	return web.Recaptcha, nil
}

// SetUserFollow 执行关注 / 取消关注（旧式表单写端点，需主站 csrf token）。
// recaptchaToken：pixiv 对开启人机验证的账号关注恒 400，命令层捕获后经内置
// WebView 铸 token 携带重试（编排见 ADR 0055）；本方法只负责带 token 发送与
// 终态校验。两端点 4xx 均为确定性失败，走不重试的 PostFormOnce。
func (a *API) SetUserFollow(ctx context.Context, id int64, followed bool, restrict int64, recaptchaToken *string) (json.RawMessage, error) {
	if id <= 0 || (restrict != 0 && restrict != 1) {
		return nil, clientError("关注参数无效")
	}
	client, err := a.clientOrErr()
	if err != nil {
		return nil, err
	}
	token, err := a.webCSRFToken(ctx)
	if err != nil {
		return nil, err
	}
	path, form := userFollowRequest(id, followed, restrict, recaptchaToken)
	result, err := func() (json.RawMessage, error) {
		text, err := client.PostFormOnce(ctx, path, &token, form)
		if err != nil {
			return nil, err
		}
		var value any
		if err := jsonv2.Unmarshal([]byte(text), &value); err != nil {
			return nil, clientError("关注操作响应异常，请刷新后重试")
		}
		if err := validateUserFollowResponse(value, followed); err != nil {
			return nil, err
		}
		return marshalWire(map[string]bool{"is_followed": followed})
	}()
	if err != nil && isAuthOrClient(err) {
		a.InvalidateSessionCaches()
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}
