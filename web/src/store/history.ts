import { unwrap } from "solid-js/store"
import { shouldKeepState, ObjStore, objStore, State } from "~/store/obj"
import { getGlobalPage, setGlobalPage } from "~/hooks"
import { encodePath } from "~/utils"

interface History {
  obj: object
  page: number
  scroll: number
}

const MAX_HISTORY_ENTRIES = 15

export const HistoryMap = new Map<string, History>()

const cloneSnapshot = (value: object) => {
  const raw = unwrap(value)
  try {
    return structuredClone(raw)
  } catch {
    return JSON.parse(JSON.stringify(raw))
  }
}

const touchHistory = (key: string, history: History) => {
  HistoryMap.delete(key)
  HistoryMap.set(key, history)
  while (HistoryMap.size > MAX_HISTORY_ENTRIES) {
    const oldestKey = HistoryMap.keys().next().value
    if (oldestKey === undefined) break
    HistoryMap.delete(oldestKey)
  }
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
  const obj = cloneSnapshot(objStore)
  if (objStore.state === State.FetchingMore) {
    obj.state = State.Folder
  }
  const key = getHistoryKey(path, page)
  const history = {
    obj,
    page: page ?? getGlobalPage(),
    scroll: window.scrollY,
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
    HistoryMap.delete(key)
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
