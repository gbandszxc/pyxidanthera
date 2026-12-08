package contract

// UpdateCheckInfo 是更新检查结果（IPC 返回体，字段保持 snake_case）。
type UpdateCheckInfo struct {
	HasUpdate      bool   `json:"has_update"`
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	ReleaseURL     string `json:"release_url"`
	Platform       string `json:"platform"`
	// PackageType 无更新或平台无包类型时为 null（Rust Option 未 skip）。
	PackageType *string `json:"package_type"`
}

// UpdateProgress 是 `Update.Download` 通道载荷：下载进度。
type UpdateProgress struct {
	// Phase 是下载阶段标签。
	Phase          string  `json:"phase"`
	FileName       string  `json:"file_name"`
	Downloaded     uint64  `json:"downloaded"`
	Total          uint64  `json:"total"`
	BytesPerSecond float64 `json:"bytes_per_second"`
}

// UpdateDownloadResult 是更新包下载结果。
type UpdateDownloadResult struct {
	Path        string `json:"path"`
	PackageType string `json:"package_type"`
}
