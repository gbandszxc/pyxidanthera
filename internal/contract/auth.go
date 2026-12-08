// 认证域跨 IPC 的响应 DTO（原 Rust commands/auth_cmds.rs 的 Value 形状）。
//
// 字段必须与前端 `api/host.ts` 的 AuthStatusResponse / AuthLoginResponse /
// AuthAccountsResponse 逐字对应：全部 snake_case，json/v2 大小写敏感。
package contract

// AuthUser 是登录用户信息，对应 Rust `pixiv::csrf::UserInfo` 的序列化形状。
type AuthUser struct {
	UserID     string `json:"user_id"`
	PixivID    string `json:"pixiv_id"`
	Name       string `json:"name"`
	ProfileImg string `json:"profile_img"`
}

// AuthStatusResponse 是 auth_status 的响应体。
//
// 未登录 / 校验失败时 Rust 只输出 `{"is_logged_in":false}`，因此用户字段用
// 指针 + omitzero（json/v2 的 omitempty 按序列化后的空串省略，无法区分
// 「指针为 nil」与「指针指向空串」）；校验成功时所有字段都会出现，保持旧契约。
type AuthStatusResponse struct {
	IsLoggedIn bool    `json:"is_logged_in"`
	UserID     *string `json:"user_id,omitzero"`
	PixivID    *string `json:"pixiv_id,omitzero"`
	Name       *string `json:"name,omitzero"`
	ProfileImg *string `json:"profile_img,omitzero"`
	// AvatarURL 是头像本地缓存的自定义协议 URL（pixiv-avatar）；无缓存时缺省。
	AvatarURL *string `json:"avatar_url,omitzero"`
}

// AuthLoginResponse 是 auth_login 的响应体（成功与非成功终态共用）。
//
// message 在所有终态都出现（成功为「登录成功」，取消缺省为「登录取消」）；
// user 仅在 success 时出现。terminal 状态不返回 user 字段。
type AuthLoginResponse struct {
	Status  string    `json:"status"`
	Message string    `json:"message"`
	User    *AuthUser `json:"user,omitzero"`
}

// AuthLoginManualResponse 是 auth_login_manual 成功响应体。
type AuthLoginManualResponse struct {
	Status  string   `json:"status"`
	Message string   `json:"message"`
	User    AuthUser `json:"user"`
}

// AuthLogoutResponse 是 auth_logout 响应体；warning 是非终态抓取任务提示。
type AuthLogoutResponse struct {
	Status          string  `json:"status"`
	FallbackApplied bool    `json:"fallback_applied"`
	Warning         *string `json:"warning,omitzero"`
}

// AuthSwitchResponse 是 auth_account_switch 响应体（Rust 无 fallback_applied 字段）。
type AuthSwitchResponse struct {
	Status  string  `json:"status"`
	Warning *string `json:"warning,omitzero"`
}

// AuthAccount 是账号索引条目（含 auth_accounts_list 派生的头像协议 URL）。
type AuthAccount struct {
	UserID     string  `json:"user_id"`
	PixivID    string  `json:"pixiv_id"`
	Name       string  `json:"name"`
	ProfileImg string  `json:"profile_img"`
	AvatarFile string  `json:"avatar_file"`
	AvatarURL  *string `json:"avatar_url,omitzero"`
	SavedAt    int64   `json:"saved_at"`
}

// AuthAccountsResponse 是 auth_accounts_list 响应体；未登录时 active 为 null。
type AuthAccountsResponse struct {
	Active   *string       `json:"active"`
	Accounts []AuthAccount `json:"accounts"`
}
