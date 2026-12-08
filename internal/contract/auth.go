// 认证域的命令全部返回 `Value` 原样转发的对象（`{is_logged_in}` / `{status,message,user}`
// / `{active,accounts}` 等），线上形状由实现单元按 Rust 行为构造，本包不给强类型 DTO，
// 以免丢未知字段改变前端可见契约。
package contract
