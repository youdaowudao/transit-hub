package system

// VersionResponse GET /api/system/version 响应。
// NewVersion 是 GitHub 上比当前更新的版本号，没有时为空；两个字段都只用于展示。
type VersionResponse struct {
	Version    string `json:"version"`
	NewVersion string `json:"newVersion"`
}

type UpgradeState string

const (
	UpgradeStateIdle      UpgradeState = "idle"
	UpgradeStateStarting  UpgradeState = "starting"
	UpgradeStateRunning   UpgradeState = "running"
	UpgradeStateSucceeded UpgradeState = "succeeded"
	UpgradeStateFailed    UpgradeState = "failed"
)

// UpgradeStartResponse POST /api/system/upgrade 响应。
type UpgradeStartResponse struct {
	State       UpgradeState `json:"state"`
	RequestedAt string       `json:"requestedAt"`
}

// AutoUpgradeResponse GET、PUT /api/system/auto-upgrade 响应。
// AttemptedVersion 是最近一次开始安装的版本，自动安装不会再装它；没有记录时为空。
type AutoUpgradeResponse struct {
	Enabled          bool   `json:"enabled"`
	AttemptedVersion string `json:"attemptedVersion"`
}

// UpgradeStatusResponse GET /api/system/upgrade 响应。
type UpgradeStatusResponse struct {
	State      UpgradeState `json:"state"`
	StartedAt  string       `json:"startedAt,omitempty"`
	FinishedAt string       `json:"finishedAt,omitempty"`
	ExitCode   *int         `json:"exitCode,omitempty"`
	Output     string       `json:"output,omitempty"`
}

type RestartState string

const (
	RestartStateIdle      RestartState = "idle"
	RestartStateStarting  RestartState = "starting"
	RestartStateRunning   RestartState = "running"
	RestartStateSucceeded RestartState = "succeeded"
	RestartStateFailed    RestartState = "failed"
)

// RestartStartResponse POST /api/system/restart 响应。
type RestartStartResponse struct {
	State       RestartState `json:"state"`
	RequestedAt string       `json:"requestedAt"`
}

// RestartStatusResponse GET /api/system/restart 响应。
type RestartStatusResponse struct {
	State      RestartState `json:"state"`
	StartedAt  string       `json:"startedAt,omitempty"`
	FinishedAt string       `json:"finishedAt,omitempty"`
	ExitCode   *int         `json:"exitCode,omitempty"`
	Output     string       `json:"output,omitempty"`
}

type RollbackState string

const (
	RollbackStateIdle      RollbackState = "idle"
	RollbackStateStarting  RollbackState = "starting"
	RollbackStateRunning   RollbackState = "running"
	RollbackStateSucceeded RollbackState = "succeeded"
	RollbackStateFailed    RollbackState = "failed"
)

// RollbackPoint 升级成功时记录的升级前版本；升级失败并恢复旧版本后保持原内容，缺失表示尚未成功升级过。
// SchemaVersion 是迁移文件名的数字前缀，由 deploy/update-source.sh 以 JSON 数字写入。
type RollbackPoint struct {
	Commit        string `json:"commit"`
	Version       string `json:"version"`
	SchemaVersion int    `json:"schemaVersion"`
	DumpPath      string `json:"dumpPath,omitempty"`
	CapturedAt    string `json:"capturedAt"`
}

// RollbackStartResponse POST /api/system/rollback 响应。
type RollbackStartResponse struct {
	State       RollbackState `json:"state"`
	RequestedAt string        `json:"requestedAt"`
}

// RollbackStatusResponse GET /api/system/rollback 响应。
// Point 为空表示当前没有可回滚的还原点，前端应禁用按钮。
type RollbackStatusResponse struct {
	State      RollbackState  `json:"state"`
	StartedAt  string         `json:"startedAt,omitempty"`
	FinishedAt string         `json:"finishedAt,omitempty"`
	ExitCode   *int           `json:"exitCode,omitempty"`
	Output     string         `json:"output,omitempty"`
	Point      *RollbackPoint `json:"point,omitempty"`
}
