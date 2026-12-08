package contract

// BrowseSearchHistoryRow 是 browse_search_history 表整行，对应 Rust `db::BrowseSearchHistoryRow`。
type BrowseSearchHistoryRow struct {
	ID    int64  `json:"id"`
	Word  string `json:"word"`
	Kind  string `json:"kind"`
	Order string `json:"order"`
	Mode  string `json:"mode"`
	// SMode 对应 Rust 的 s_mode（搜索排序档位）。
	SMode       string `json:"s_mode"`
	UsersIRI    string `json:"users_iri"`
	CreatorOnly bool   `json:"creator_only"`
	SearchedAt  string `json:"searched_at"`
}
