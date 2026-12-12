/** 普通检查适用于事件、路由等随异步回调变化的状态，避免一直被收窄到第一次的字面值。 */
export function check(value: unknown, message: string): void {
  if (!value) throw new Error(message);
}

/** 后续代码需要用到已检查的节点或数据时，保留类型收窄。 */
export function assert(value: unknown, message: string): asserts value {
  check(value, message);
}
