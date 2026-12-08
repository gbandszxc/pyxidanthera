// 任务域的命令与 `tasks_list` 等均返回 `Value`（`{items}` / `{status}` / `{error}` 等，
// 形状由实现单元按 Rust 行为构造）；任务进度与终态事件的载荷类型见 events.go 的
// TaskProgress / TaskDone。
package contract
