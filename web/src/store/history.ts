import { unwrap } from "solid-js/store"
import { shouldKeepState, ObjStore, objStore, State } from "~/store/obj"
import { getGlobalPage, setGlobalPage } from "~/hooks"
import { encodePath, getDynamicHistoryItemBudget } from "~/utils"

interface History {
  obj: object
  page: number
  scroll: number
  itemCount: number
}

export const HistoryMap = new Map<string, History>()

let totalCachedItems = 0

const estimateSnapshotItems = (snapshot: any): number => {
  const listLen = Array.isArray(snapshot?.objs) ? snapshot.objs.length : 0
  return Math.max(1, listLen + 1)
}

const removeHistoryEntry = (key: string) => {
  const existing = HistoryMap.get(key)
  if (!existing) return
  totalCachedItems = Math.max(0, totalCachedItems - existing.itemCount)
  HistoryMap.delete(key)
}

const evictToDynamicBudget = (protectedKey?: string) => {
  const itemBudget = getDynamicHistoryItemBudget()
  if (itemBudget <= 0) {
    HistoryMap.clear()
    totalCachedItems = 0
    return
  }
  while (totalCachedItems > itemBudget && HistoryMap.size > 0) {
    const oldestKey = HistoryMap.keys().next().value
    if (oldestKey === undefined) break
    // Allow a single active snapshot if it fits within 2x budget; otherwise drop it too.
    if (
      oldestKey === protectedKey &&
      HistoryMap.size === 1 &&
      totalCachedItems <= itemBudget * 2
    ) {
      break
    }
    removeHistoryEntry(oldestKey)
  }
}

const cloneSnapshot = (value: object) => {
  const raw = unwrap(value)
  try {
    return structuredClone(raw)
  } catch {
    return JSON.parse(JSON.stringify(raw))
  }
}

const touchHistory = (key: string, history: History) => {
  removeHistoryEntry(key)
  HistoryMap.set(key, history)
  totalCachedItems += history.itemCount
  evictToDynamicBudget(key)
}

const waitForNextFrame = () => {
  return new Promise((resolve) => setTimeout(resolve))
}

export const getHistoryKey = (path: string, page?: number) => {
  const pathname = encodePath(path)
  return page && page > 1 ? `${pathname}?page=${page}` : pathname
}

export const recordHistory = (path: string, page?: number) => {
  if (
    ![State.FetchingMore, State.Folder, State.File].includes(objStore.state)
  ) {
    return
  }
  if (getDynamicHistoryItemBudget() <= 0) {
    HistoryMap.clear()
    totalCachedItems = 0
    return
  }
  const obj = cloneSnapshot(objStore)
  if (objStore.state === State.FetchingMore) {
    obj.state = State.Folder
  }
  const key = getHistoryKey(path, page)
  const history: History = {
    obj,
    page: page ?? getGlobalPage(),
    scroll: window.scrollY,
    itemCount: estimateSnapshotItems(obj),
  }
  touchHistory(key, history)
  console.log(`record history: [${key}]`)
}

export const recoverHistory = async (path: string, page?: number) => {
  const key = getHistoryKey(path, page)
  const history = HistoryMap.get(key)
  if (!history) return
  touchHistory(key, history)
  setGlobalPage(history.page)
  shouldKeepState() || ObjStore.setState(State.Initial)
  await waitForNextFrame()
  ObjStore.set(cloneSnapshot(history.obj))
  await waitForNextFrame()
  window.scroll({ top: history.scroll })
}

export const hasHistory = (path: string, page?: number) => {
  const key = getHistoryKey(path, page)
  return HistoryMap.has(key)
}

export const clearHistory = (path: string, page?: number) => {
  const key = getHistoryKey(path, page)
  if (hasHistory(path, page)) {
    removeHistoryEntry(key)
    console.log(`clear history: [${key}]`)
  }
}

document.addEventListener(
  "click",
  (e) => {
    let target = e.target as HTMLElement
    let link = target.closest("a")
    let path = link?.getAttribute("href")
    if (path && path.startsWith("/")) {
      clearHistory(decodeURIComponent(path))
    }
  },
  true,
)
