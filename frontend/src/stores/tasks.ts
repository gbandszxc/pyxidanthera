import { defineStore } from "pinia";
import { computed, ref, shallowRef, watch } from "vue";
import { Tasks, events } from "../mygo";
import { isMyGo } from "../api/host";
import type { TaskMutationResult, TaskRow } from "../api/host";

// 保留旧导出名：视图层（TasksView）按 `Task` 引用任务行类型。
export type Task = TaskRow;
export function taskProgress(task: Task): number { return task.total > 0 ? Math.max(0, Math.min(1, task.done / task.total)) : 0; }
export function taskFailedCount(task: Task): number { try { const ids: unknown = JSON.parse(task.failed_ids || "[]"); return Array.isArray(ids) ? ids.length : 0; } catch { return 0; } }

export const useTaskStore = defineStore("tasks", () => {
  // 任务行只通过整批快照替换，避免为每一行建立深层响应式代理。
  const tasks = shallowRef<Task[]>([]);
  const syncFailed = ref(false);
  const activeTasks = computed(() => tasks.value.filter(task => ["running", "pending", "paused"].includes(task.status)));
  const representative = computed(() => {
    const order = ["running", "pending", "paused"];
    return [...activeTasks.value].sort((a, b) => order.indexOf(a.status) - order.indexOf(b.status) || a.created_at.localeCompare(b.created_at))[0];
  });
  let stopMonitor: (() => void) | null = null;
  let refreshPromise: Promise<void> | null = null;
  let refreshRequested = false;

  function fetchTasks(): Promise<void> {
    refreshRequested = true;
    if (!refreshPromise) {
      refreshPromise = (async () => {
        try {
          do {
            refreshRequested = false;
            const data = await Tasks.list(null) as { items: TaskRow[] };
            tasks.value = data.items || [];
            syncFailed.value = false;
            // 请求期间的进度事件或任务变更合并为一次尾随刷新，所有调用者等待最新快照。
          } while (refreshRequested);
        } catch (error) {
          syncFailed.value = true;
          throw error;
        } finally {
          refreshRequested = false;
          refreshPromise = null;
        }
      })();
    }
    return refreshPromise;
  }

  /** 应用级单一订阅；活跃任务或同步失败时保留 2 秒轮询兜底。 */
  function startMonitoring(): () => void {
    if (stopMonitor) return stopMonitor;
    if (!isMyGo()) return () => {};
    let disposed = false;
    let timer: ReturnType<typeof setInterval> | undefined;
    const subscriptions: (() => void)[] = [];
    const refresh = () => { if (!disposed) void fetchTasks().catch(() => {}); };
    const unwatch = watch(() => activeTasks.value.length > 0 || syncFailed.value, (poll) => {
      if (poll && !timer) timer = setInterval(refresh, 2000);
      if (!poll && timer) { clearInterval(timer); timer = undefined; }
    }, { immediate: true });
    stopMonitor = () => {
      disposed = true; unwatch();
      if (timer) clearInterval(timer);
      subscriptions.forEach(unlisten => unlisten());
      stopMonitor = null;
    };
    try {
      const unsubscribes = [events.taskProgress.on(refresh), events.taskDone.on(refresh)];
      if (disposed) for (const unlisten of unsubscribes) unlisten();
      else subscriptions.push(...unsubscribes);
    } catch {
      syncFailed.value = true;
    }
    refresh();
    return stopMonitor;
  }

  /** pages：仅单篇插画的部分页下载使用（0 起页码）；省略 = 全页。 */
  async function createTask(sourceType: string, sourceId: string, formats: string[], category = "novel", pages?: number[]) {
    // 业务失败时返回 { error }（旧 200+error 风格），由调用方判断。
    // pages 缺省传 null：生成客户端按位置传参，null 对应 Go 侧 nil（未指定），
    // 与空数组（显式「无页」）区分。
    return Tasks.create(sourceType, sourceId, formats, category, (pages ?? null) as unknown as number[]) as Promise<TaskMutationResult>;
  }

  async function pauseTask(taskId: string) {
    await Tasks.pause(taskId);
    await fetchTasks();
  }

  async function resumeTask(taskId: string) {
    await Tasks.resume(taskId);
    await fetchTasks();
  }

  async function cancelTask(taskId: string) {
    await Tasks.cancel(taskId);
    await fetchTasks();
  }

  async function retryFailed(taskId: string) {
    await Tasks.retryFailed(taskId);
    await fetchTasks();
  }

  async function deleteTask(taskId: string) {
    // 任务不存在时后端 reject '任务不存在'
    return Tasks.delete(taskId) as Promise<{ deleted: number }>;
  }

  async function deleteTasks(taskIds: string[]) {
    return Tasks.deleteMany(taskIds) as Promise<{ deleted: number }>;
  }

  async function deleteCompletedTasks() {
    return Tasks.deleteCompleted() as Promise<{ deleted: number }>;
  }

  return {
    tasks,
    activeTasks, representative, syncFailed, startMonitoring,
    fetchTasks,
    createTask,
    pauseTask,
    resumeTask,
    cancelTask,
    retryFailed,
    deleteTask,
    deleteTasks,
    deleteCompletedTasks,
  };
});
