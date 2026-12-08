package contract

// SaucenaoSearchHistoryRow 是 saucenao_search_history 表整行，对应 Rust `db::SaucenaoSearchHistoryRow`。
type SaucenaoSearchHistoryRow struct {
	ID          int64  `json:"id"`
	SourceType  string `json:"source_type"`
	Source      string `json:"source"`
	Label       string `json:"label"`
	ResultCount int64  `json:"result_count"`
	SearchedAt  string `json:"searched_at"`
}
