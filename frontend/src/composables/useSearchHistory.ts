import { shallowRef } from "vue";
import { errorMessage } from "../api/host";
import { notify } from "../ui/notify";

/** 关键词与以图识图共用的列表。刷新可以重叠，删除成功后所有更早的快照都失效。 */
export function useSearchHistory<T extends { id: number }>(
  list: () => Promise<T[]>,
  remove: (id: number) => Promise<number>,
) {
  const historyItems = shallowRef<T[]>([]);
  let revision = 0;

  async function refreshHistory() {
    const request = ++revision;
    try {
      const items = await list();
      if (request === revision) historyItems.value = items;
    } catch {
      // 历史读取失败保留最近一次快照，不干扰搜索。
    }
  }

  async function deleteHistory(item: T) {
    try {
      await remove(item.id);
      revision++;
      historyItems.value = historyItems.value.filter(entry => entry.id !== item.id);
    } catch (err) {
      notify(errorMessage(err));
    }
  }

  return { historyItems, refreshHistory, deleteHistory };
}
