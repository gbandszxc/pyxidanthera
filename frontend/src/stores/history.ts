import { defineStore } from "pinia";
import { ref } from "vue";
import { History, Library } from "../mygo";
import type { HistoryItem, HistoryListResponse } from "../api/host";

export type { HistoryItem } from "../api/host";

export type HistoryCategory = "all" | "novel" | "illustration";

export const useHistoryStore = defineStore("history", () => {
  const items = ref<HistoryItem[]>([]);
  const total = ref(0);
  const page = ref(1);
  const pageSize = ref(20);

  async function fetchHistory(category: HistoryCategory, keyword?: string) {
    // keyword 缺省传 null：生成客户端按位置传参，null 对应 Go 侧 *string 的 nil。
    const data = await History.list(category, page.value, pageSize.value, keyword ?? null) as HistoryListResponse;
    items.value = data.items;
    total.value = data.total;
  }

  async function deleteNovel(novelId: number, deleteFile = false) {
    await Library.novelDelete(novelId, deleteFile);
  }

  async function deleteNovelsBatch(novelIds: number[], deleteFile = false) {
    await Library.novelsBatchDelete(novelIds, deleteFile);
  }

  async function deleteAllNovels(deleteFile = false) {
    await Library.novelsDeleteAll(deleteFile);
  }

  async function deleteIllustration(artworkId: number, deleteFile = false) {
    await Library.illustrationDelete(artworkId, deleteFile);
  }

  async function deleteIllustrationsBatch(artworkIds: number[], deleteFile = false) {
    await Library.illustrationsBatchDelete(artworkIds, deleteFile);
  }

  async function deleteAllIllustrations(deleteFile = false) {
    await Library.illustrationsDeleteAll(deleteFile);
  }

  async function openNovelFile(novelId: number) {
    // 失败可能以 { error } 返回（旧 200+error 风格），也可能 reject string
    return Library.openNovelFile(novelId, null) as Promise<{ status?: string; error?: string }>;
  }

  async function openIllustrationFolder(artworkId: number) {
    return Library.openIllustrationFolder(artworkId) as Promise<{ status?: string; error?: string }>;
  }

  return {
    items,
    total,
    page,
    pageSize,
    fetchHistory,
    deleteNovel,
    deleteNovelsBatch,
    deleteAllNovels,
    deleteIllustration,
    deleteIllustrationsBatch,
    deleteAllIllustrations,
    openNovelFile,
    openIllustrationFolder,
  };
});
